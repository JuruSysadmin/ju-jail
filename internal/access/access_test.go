package access

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestAuthenticateCloudflareServiceToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const (
		issuer   = "https://unit.cloudflareaccess.com"
		audience = "test-audience"
		kid      = "test-key"
	)
	server := jwksServer(t, kid, &key.PublicKey)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verifier, err := newVerifier(ctx, issuer, audience, map[string]Principal{
		"service-client-id.access": {ID: "nextjs-agents", Scopes: []Scope{ScopeSandboxCreate, ScopeSandboxRead}},
	}, server.URL, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	token := signedAccessToken(t, key, kid, issuer, audience, "service-client-id.access", "", time.Now().Add(time.Minute))
	principal, err := verifier.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	if principal.ID != "nextjs-agents" || len(principal.Scopes) != 2 || principal.Scopes[0] != ScopeSandboxCreate {
		t.Fatalf("unexpected principal: %+v", principal)
	}
}

func TestAuthenticateRejectsInvalidServiceTokens(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://unit.cloudflareaccess.com"
	server := jwksServer(t, "test-key", &key.PublicKey)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verifier, err := newVerifier(ctx, issuer, "test-audience", map[string]Principal{
		"service-client-id.access": {ID: "nextjs-agents", Scopes: []Scope{ScopeSandboxRead}},
	}, server.URL, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"bad signature":    signedAccessToken(t, mustRSAKey(t), "test-key", issuer, "test-audience", "service-client-id.access", "", time.Now().Add(time.Minute)),
		"wrong issuer":     signedAccessToken(t, key, "test-key", "https://other.cloudflareaccess.com", "test-audience", "service-client-id.access", "", time.Now().Add(time.Minute)),
		"wrong audience":   signedAccessToken(t, key, "test-key", issuer, "other-audience", "service-client-id.access", "", time.Now().Add(time.Minute)),
		"expired":          signedAccessToken(t, key, "test-key", issuer, "test-audience", "service-client-id.access", "", time.Now().Add(-time.Minute)),
		"unknown identity": signedAccessToken(t, key, "test-key", issuer, "test-audience", "unknown.access", "", time.Now().Add(time.Minute)),
		"user token":       signedAccessToken(t, key, "test-key", issuer, "test-audience", "", "user-subject", time.Now().Add(time.Minute)),
		"unknown key ID":   signedAccessToken(t, key, "unknown-key", issuer, "test-audience", "service-client-id.access", "", time.Now().Add(time.Minute)),
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := verifier.Authenticate(token); err == nil {
				t.Fatal("Authenticate accepted an invalid token")
			}
		})
	}
	if _, err := verifier.Authenticate(""); err == nil {
		t.Fatal("Authenticate accepted an empty token")
	}
	if _, err := verifier.Authenticate("not.a.jwt"); err == nil {
		t.Fatalf("Authenticate malformed token error=%v", err)
	}
	none := jwt.NewWithClaims(jwt.SigningMethodNone, accessClaims{
		Type: "app", CommonName: "service-client-id.access", RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, Audience: jwt.ClaimStrings{"test-audience"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		},
	})
	unsigned, err := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Authenticate(unsigned); err == nil {
		t.Fatal("Authenticate accepted alg=none")
	}
}

func TestVerifierRefreshesForRotatedKey(t *testing.T) {
	oldKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://unit.cloudflareaccess.com"
	content := jwkSetJSON(t, "old-key", &oldKey.PublicKey)
	var mu sync.RWMutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.RLock()
		defer mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(content)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verifier, err := newVerifier(ctx, issuer, "test-audience", nil, server.URL, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	content = jwkSetJSON(t, "new-key", &newKey.PublicKey)
	mu.Unlock()
	token := signedAccessToken(t, newKey, "new-key", issuer, "test-audience", "service-client-id.access", "", time.Now().Add(time.Minute))
	if identity, err := verifier.Verify(token); err != nil || identity != "service-client-id.access" {
		t.Fatalf("verify rotated signing key: identity=%q err=%v", identity, err)
	}
}

func TestVerifierRejectsOversizedJWKS(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	body := append(jwkSetJSON(t, "test-key", &key.PublicKey), bytes.Repeat([]byte(" "), maxJWKSBytes+1)...)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verifier, err := newVerifier(ctx, "https://unit.cloudflareaccess.com", "test-audience", nil, server.URL, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	token := signedAccessToken(t, key, "test-key", "https://unit.cloudflareaccess.com", "test-audience", "service-client-id.access", "", time.Now().Add(time.Minute))
	if _, err := verifier.Verify(token); err == nil {
		t.Fatal("verifier accepted a key from an oversized JWKS response")
	}
}

func TestVerifierRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name     string
		team     string
		audience string
		binding  map[string]Principal
	}{
		{
			name:     "http team",
			team:     "http://unit.cloudflareaccess.com",
			audience: "aud",
			binding:  map[string]Principal{"x": {ID: "p", Scopes: []Scope{ScopeSandboxRead}}},
		},
		{
			name:     "wrong domain",
			team:     "https://example.com",
			audience: "aud",
			binding:  map[string]Principal{"x": {ID: "p", Scopes: []Scope{ScopeSandboxRead}}},
		},
		{
			name:    "missing audience",
			team:    "https://unit.cloudflareaccess.com",
			binding: map[string]Principal{"x": {ID: "p", Scopes: []Scope{ScopeSandboxRead}}},
		},
		{
			name:     "unknown scope",
			team:     "https://unit.cloudflareaccess.com",
			audience: "aud",
			binding:  map[string]Principal{"x": {ID: "p", Scopes: []Scope{"sandbox:admin"}}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bindings := make([]Binding, 0, len(test.binding))
			for identity, principal := range test.binding {
				bindings = append(bindings, Binding{ServiceIdentity: identity, Principal: principal})
			}
			if _, err := NewVerifier(context.Background(), test.team, test.audience, bindings, slog.Default()); err == nil {
				t.Fatal("NewVerifier accepted invalid configuration")
			}
		})
	}
}

func jwksServer(t *testing.T, kid string, key *rsa.PublicKey) *httptest.Server {
	t.Helper()
	data := jwkSetJSON(t, kid, key)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server
}

func jwkSetJSON(t *testing.T, kid string, key *rsa.PublicKey) []byte {
	t.Helper()
	modulus := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	exponent := base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1})
	data, err := json.Marshal(map[string]any{"keys": []any{map[string]string{
		"kid": kid, "kty": "RSA", "alg": "RS256", "use": "sig", "n": modulus, "e": exponent,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func signedAccessToken(t *testing.T, key *rsa.PrivateKey, kid, issuer, audience, commonName, subject string, expires time.Time) string {
	t.Helper()
	claims := accessClaims{Type: "app", CommonName: commonName, RegisteredClaims: jwt.RegisteredClaims{
		Issuer: issuer, Subject: subject, Audience: jwt.ClaimStrings{audience},
		ExpiresAt: jwt.NewNumericDate(expires), IssuedAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
	}}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func mustRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
