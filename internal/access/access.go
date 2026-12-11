package access

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

const (
	ModeLocal       = "local"
	ModeCloudflare  = "cloudflare-access"
	assertionHeader = "Cf-Access-Jwt-Assertion"
	refreshInterval = time.Hour
	requestTimeout  = 5 * time.Second
	maxJWKSBytes    = 64 << 10
)

var principalIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,128}$`)

// Scope is one operation that an operator may grant to a service principal.
type Scope string

const (
	ScopeSandboxCreate     Scope = "sandbox:create"
	ScopeSandboxRead       Scope = "sandbox:read"
	ScopeSandboxExec       Scope = "sandbox:exec"
	ScopeSandboxFilesRead  Scope = "sandbox:files:read"
	ScopeSandboxFilesWrite Scope = "sandbox:files:write"
	ScopeSandboxStop       Scope = "sandbox:stop"
)

// Principal is the stable Ju-Jail identity derived from a verified Access token.
type Principal struct {
	ID     string  `json:"id"`
	Scopes []Scope `json:"scopes"`
}

// Binding maps a Cloudflare Service Token Client ID to operator-owned grants.
type Binding struct {
	ServiceIdentity string    `json:"service_identity"`
	Principal       Principal `json:"principal"`
}

// Verifier validates Cloudflare Access application tokens and maps service
// identities to principals. Its JWKS refresh goroutine is owned by ctx.
type Verifier struct {
	teamDomain string
	audience   string
	bindings   map[string]Principal
	keys       keyfunc.Keyfunc
}

type accessClaims struct {
	Type       string `json:"type"`
	CommonName string `json:"common_name"`
	jwt.RegisteredClaims
}

var errJWKSResponseLimit = errors.New("cloudflare Access JWKS response exceeds limit")

type boundedHTTPTransport struct {
	base http.RoundTripper
}

func (t boundedHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil || response.Body == nil {
		return response, err
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, maxJWKSBytes+1))
	closeErr := response.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read Cloudflare Access JWKS response: %w", readErr)
	}
	if int64(len(body)) > maxJWKSBytes {
		return nil, errJWKSResponseLimit
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close Cloudflare Access JWKS response: %w", closeErr)
	}
	response.Body = io.NopCloser(strings.NewReader(string(body)))
	return response, nil
}

// NewVerifier builds a verifier using only the configured Cloudflare team
// domain as the key source. A failed JWKS fetch leaves verification without
// usable signing keys, so requests fail closed while refresh continues.
func NewVerifier(ctx context.Context, teamDomain, audience string, bindings []Binding, logger *slog.Logger) (*Verifier, error) {
	teamDomain = strings.TrimSuffix(strings.TrimSpace(teamDomain), "/")
	u, err := url.Parse(teamDomain)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasSuffix(u.Hostname(), ".cloudflareaccess.com") || u.Port() != "" {
		return nil, errors.New("access team domain must be an HTTPS Cloudflare Access team origin")
	}
	if audience == "" || strings.TrimSpace(audience) != audience {
		return nil, errors.New("access application audience is required")
	}
	byIdentity := make(map[string]Principal, len(bindings))
	for _, binding := range bindings {
		if !validBinding(binding) {
			return nil, errors.New("access bindings require service identity, principal ID, and scopes")
		}
		if _, exists := byIdentity[binding.ServiceIdentity]; exists {
			return nil, errors.New("duplicate Access service identity binding")
		}
		if err := validateScopes(binding.Principal.Scopes); err != nil {
			return nil, err
		}
		principal := Principal{ID: binding.Principal.ID, Scopes: append([]Scope(nil), binding.Principal.Scopes...)}
		byIdentity[binding.ServiceIdentity] = principal
	}

	return newVerifier(ctx, teamDomain, audience, byIdentity, teamDomain+"/cdn-cgi/access/certs", logger)
}

// ValidateBindings checks operator-owned service identity mappings without
// performing network I/O.
func ValidateBindings(bindings []Binding) error {
	if len(bindings) == 0 {
		return errors.New("at least one Access service identity binding is required")
	}
	seen := make(map[string]struct{}, len(bindings))
	for _, binding := range bindings {
		if !validBinding(binding) {
			return errors.New("access bindings require service identity, principal ID, and scopes")
		}
		if _, exists := seen[binding.ServiceIdentity]; exists {
			return errors.New("duplicate Access service identity binding")
		}
		seen[binding.ServiceIdentity] = struct{}{}
		if err := validateScopes(binding.Principal.Scopes); err != nil {
			return err
		}
	}
	return nil
}

func validBinding(binding Binding) bool {
	return len(binding.ServiceIdentity) > 0 && len(binding.ServiceIdentity) <= 256 &&
		principalIDPattern.MatchString(binding.Principal.ID) && len(binding.Principal.Scopes) > 0
}

func newVerifier(ctx context.Context, teamDomain, audience string, bindings map[string]Principal, jwksURL string, logger *slog.Logger) (*Verifier, error) {
	if logger == nil {
		logger = slog.Default()
	}
	client := &http.Client{
		Timeout: requestTimeout, Transport: boundedHTTPTransport{base: http.DefaultTransport},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	keys, err := keyfunc.NewDefaultOverrideCtx(ctx, []string{jwksURL}, keyfunc.Override{
		Client: client, HTTPTimeout: requestTimeout, RefreshInterval: refreshInterval,
		RefreshUnknownKID: rate.NewLimiter(rate.Every(5*time.Second), 1),
		RateLimitWaitMax:  requestTimeout,
		RefreshErrorHandlerFunc: func(_ string) func(context.Context, error) {
			return func(ctx context.Context, err error) {
				logger.WarnContext(ctx, "cloudflare Access signing keys refresh failed", "error", err)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("initialize Cloudflare Access signing keys: %w", err)
	}
	return &Verifier{teamDomain: teamDomain, audience: audience, bindings: bindings, keys: keys}, nil
}

// Authenticate verifies the signed application JWT and returns its mapped
// service principal. User tokens and unbound service tokens are rejected.
func (v *Verifier) Authenticate(raw string) (Principal, error) {
	identity, err := v.Verify(raw)
	if err != nil {
		return Principal{}, err
	}
	principal, ok := v.bindings[identity]
	if !ok {
		return Principal{}, errors.New("unknown Cloudflare Access service identity")
	}
	return Principal{ID: principal.ID, Scopes: append([]Scope(nil), principal.Scopes...)}, nil
}

// Verify validates the signed application JWT and returns its service token
// Client ID (Cloudflare's common_name claim). It does not grant permissions.
func (v *Verifier) Verify(raw string) (string, error) {
	if raw == "" || len(raw) > 16<<10 {
		return "", errors.New("missing or oversized Access assertion")
	}
	claims := new(accessClaims)
	token, err := jwt.ParseWithClaims(raw, claims, v.keys.Keyfunc,
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.teamDomain), jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(),
		jwt.WithLeeway(0),
	)
	if err != nil || token == nil || !token.Valid {
		return "", errors.New("invalid Cloudflare Access assertion")
	}
	if claims.Type != "app" || claims.CommonName == "" || claims.Subject != "" {
		return "", errors.New("assertion is not a Cloudflare Access service token")
	}
	return claims.CommonName, nil
}

func validateScopes(scopes []Scope) error {
	seen := make(map[Scope]struct{}, len(scopes))
	for _, scope := range scopes {
		switch scope {
		case ScopeSandboxCreate, ScopeSandboxRead, ScopeSandboxExec, ScopeSandboxFilesRead, ScopeSandboxFilesWrite, ScopeSandboxStop:
		default:
			return fmt.Errorf("unknown Ju-Jail scope %q", scope)
		}
		if _, exists := seen[scope]; exists {
			return fmt.Errorf("duplicate Ju-Jail scope %q", scope)
		}
		seen[scope] = struct{}{}
	}
	return nil
}
