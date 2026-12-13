//go:build linux

// Package localapi exposes the operator's sandbox HTTP API over a local socket.
package localapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"runner/internal/access"
	"runner/internal/sandbox"
)

const (
	maxJSON       = 48 << 10
	maxRequests   = 16
	resultTrailer = "Ju-Jail-Result"
)

var (
	idPattern         = regexp.MustCompile(`^j[a-z2-7]{26}$`)
	keyPattern        = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,128}$`)
	templateIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
)

type createRequest struct {
	TemplateID string  `json:"template_id"`
	TTL        int     `json:"ttl_seconds,omitempty"`
	VCPUCount  *uint8  `json:"vcpu_count,omitempty"`
	MemoryMiB  *uint64 `json:"memory_mib,omitempty"`
}

type launchSpec struct {
	TemplateID     string
	TTL            int
	VCPUs          uint8
	MemoryMiB      uint64
	recoveryCgroup string
	networked      bool
}

type sandboxReply struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

type problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Code      string `json:"code"`
	RequestID string `json:"request_id"`
}

type fault struct {
	status int
	code   string
}

func writeProblem(w http.ResponseWriter, f fault) {
	id := w.Header().Get("X-Request-ID")
	writeJSON(w, f.status, "application/problem+json", problem{
		Type: "urn:ju-jail:problem:" + f.code, Title: http.StatusText(f.status),
		Status: f.status, Code: f.code, RequestID: id,
	})
}

func writeJSON[T problem | sandboxReply | sandbox.Result | transferReply](w http.ResponseWriter, status int, media string, object T) {
	w.Header().Set("Content-Type", media)
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(object); err != nil {
		// A failed write has already broken the response. No retry is safe.
		return
	}
}

func decodeJSON[T createRequest | sandbox.Command | transferRequest](w http.ResponseWriter, r *http.Request, target *T, max int64) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errMedia
	}
	r.Body = http.MaxBytesReader(w, r.Body, max)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Join(errInput, err)
	}
	if err := jsonv2.Unmarshal(body, target, jsonv2.RejectUnknownMembers(true), json.FormatDurationAsNano(true)); err != nil {
		return errInput
	}
	return nil
}

func binaryBody(w http.ResponseWriter, r *http.Request, max int64) (io.Reader, error) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/octet-stream" {
		return nil, errMedia
	}
	if r.ContentLength > max {
		return nil, sandbox.ErrFileLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, max)
	return r.Body, nil
}

func requestPath(raw string) (string, error) {
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) != 1 || len(query["path"]) != 1 {
		return "", errInput
	}
	return query["path"][0], nil
}

type session interface {
	sessionControl
	fileOperations
	streamOperations
}

type sessionControl interface {
	Status() (time.Time, bool)
	Stop(context.Context) (sandbox.Exit, error)
	Exec(context.Context, sandbox.Command) (sandbox.Result, error)
}

type fileOperations interface {
	ReadFile(context.Context, string) ([]byte, error)
	WriteFile(context.Context, string, []byte) error
}

type streamOperations interface {
	Upload(context.Context, string, io.Reader) error
	Download(context.Context, string, io.Writer) error
}

type supervisor struct {
	start          func(context.Context, string, launchSpec) (time.Time, error)
	lookup         func(string) (session, bool)
	templates      map[string]loadedTemplate
	records        *ledger
	logger         *slog.Logger
	authMode       string
	principals     map[string]access.Principal
	transfers      *transfers
	disk           *diskGuard
	admission      sync.Mutex
	ready          atomic.Bool
	maxTTL         int
	recoveryCgroup string
}

func (s *supervisor) handler() http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", s.readiness)
	mux.HandleFunc("POST /v1/sandboxes", s.create)
	mux.HandleFunc("GET /v1/sandboxes/{id}", s.inspect)
	mux.HandleFunc("DELETE /v1/sandboxes/{id}", s.stop)
	mux.HandleFunc("POST /v1/sandboxes/{id}/exec", s.exec)
	mux.HandleFunc("GET /v1/sandboxes/{id}/files", s.readFile)
	mux.HandleFunc("PUT /v1/sandboxes/{id}/files", s.writeFile)
	mux.HandleFunc("GET /v1/sandboxes/{id}/files/stream", s.download)
	mux.HandleFunc("PUT /v1/sandboxes/{id}/files/stream", s.upload)
	mux.HandleFunc("POST /v1/sandboxes/{id}/files/transfers", s.startTransfer)
	mux.HandleFunc("PUT /v1/sandboxes/{id}/files/transfers/{transfer}", s.completeTransfer)
	mux.HandleFunc("DELETE /v1/sandboxes/{id}/files/transfers/{transfer}", s.cancelTransfer)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, fault{http.StatusNotFound, "not_found"})
	})
	return ingress(s.internalIdentity(mux))
}

type principalContextKey struct{}

func (s *supervisor) internalIdentity(next http.Handler) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		observed := &auditResponseWriter{ResponseWriter: w}
		principalID := ""
		defer func(ctx context.Context) {
			if s.logger == nil {
				return
			}
			s.auditRequest(ctx, observed, r, principalID, started)
		}(r.Context())
		if r.URL.Path == "/readyz" && r.Method == http.MethodGet {
			next.ServeHTTP(observed, r)
			return
		}
		if r.Header.Get("X-Ju-Jail-Auth-Mode") != s.authMode {
			writeError(observed, errAuthMode)
			return
		}
		if s.authMode == access.ModeLocal {
			next.ServeHTTP(observed, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, access.Principal{})))
			return
		}
		identity := r.Header.Get("X-Ju-Jail-Service-Identity")
		principal, ok := s.principals[identity]
		if !ok || identity == "" {
			writeProblem(observed, fault{http.StatusUnauthorized, "unauthorized"})
			return
		}
		principalID = principal.ID
		next.ServeHTTP(observed, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal)))
	})
}

func (s *supervisor) auditRequest(ctx context.Context, observed *auditResponseWriter, r *http.Request, principalID string, started time.Time) {
	attrs := []any{
		"request_id", observed.Header().Get("X-Request-ID"),
		"operation", operationName(r), "result", observed.status,
		"duration_ms", time.Since(started).Milliseconds(),
	}
	if principalID != "" {
		attrs = append(attrs, "principal_id", principalID)
	}
	if id := sandboxIDFromPath(r.URL.Path); id != "" {
		attrs = append(attrs, "sandbox_id", id)
	}
	if observed.status == http.StatusUnauthorized || observed.status == http.StatusForbidden {
		attrs = append(attrs, "authorization", "denied")
	}
	s.logger.InfoContext(ctx, "sandbox API request", attrs...)
}

type auditResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *auditResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func operationName(r *http.Request) string {
	id := sandboxIDFromPath(r.URL.Path)
	filesPath := strings.HasSuffix(r.URL.Path, "/files") || strings.HasSuffix(r.URL.Path, "/files/stream")
	switch r.Method {
	case http.MethodPost:
		if r.URL.Path == "/v1/sandboxes" {
			return "sandbox.create"
		}
		if strings.HasSuffix(r.URL.Path, "/exec") {
			return "sandbox.exec"
		}
	case http.MethodGet:
		if filesPath {
			return "sandbox.files.read"
		}
		if id != "" && strings.Count(r.URL.Path, "/") == 3 {
			return "sandbox.read"
		}
	case http.MethodPut:
		if filesPath {
			return "sandbox.files.write"
		}
	case http.MethodDelete:
		if id != "" && strings.Count(r.URL.Path, "/") == 3 {
			return "sandbox.stop"
		}
	default:
	}
	return "sandbox.unknown"
}

func sandboxIDFromPath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" || parts[1] != "sandboxes" || !idPattern.MatchString(parts[2]) {
		return ""
	}
	return parts[2]
}

func principalFor(r *http.Request) access.Principal {
	principal, _ := r.Context().Value(principalContextKey{}).(access.Principal)
	return principal
}

func requireScope(r *http.Request, scope access.Scope) bool {
	principal := principalFor(r)
	if principal.ID == "" {
		return true
	}
	for _, granted := range principal.Scopes {
		if granted == scope {
			return true
		}
	}
	return false
}

func ingress(next http.Handler) http.HandlerFunc {
	slots := make(chan struct{}, maxRequests)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", strings.ToLower(rand.Text()))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			writeProblem(w, fault{http.StatusMethodNotAllowed, "method_not_allowed"})
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			writeProblem(w, fault{http.StatusTooManyRequests, "request_limit"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 130*time.Second)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

var (
	errInput       = errors.New("invalid request")
	errMedia       = errors.New("unsupported content type")
	errMissing     = errors.New("sandbox not found")
	errClosed      = errors.New("sandbox has been released")
	errUnavailable = errors.New("supervisor unavailable")
	errConflict    = errors.New("idempotency key conflict")
	errPending     = errors.New("creation in progress")
	errAuthMode    = errors.New("frontend and supervisor authentication modes differ")
)

func writeError(w http.ResponseWriter, err error) {
	writeProblem(w, classify(err))
}

func classify(err error) fault {
	var size *http.MaxBytesError
	switch {
	case errors.Is(err, errTransferExpired):
		return fault{http.StatusGone, "transfer_expired"}
	case errors.Is(err, errTransferCapacity):
		return fault{http.StatusServiceUnavailable, "capacity"}
	case errors.Is(err, errObjectStore):
		return fault{http.StatusBadGateway, "object_storage_unavailable"}
	case errors.Is(err, sandbox.ErrOutcomeUnknown), errors.Is(err, errUncertain):
		return fault{http.StatusBadGateway, "outcome_unknown"}
	case errors.As(err, &size), errors.Is(err, sandbox.ErrFileLimit):
		return fault{http.StatusRequestEntityTooLarge, "size_limit"}
	case errors.Is(err, context.DeadlineExceeded):
		return fault{http.StatusGatewayTimeout, "deadline_exceeded"}
	case errors.Is(err, context.Canceled):
		return fault{http.StatusRequestTimeout, "canceled"}
	case errors.Is(err, errInput), errors.Is(err, sandbox.ErrInvalidCommand), errors.Is(err, sandbox.ErrFilePath):
		return fault{http.StatusBadRequest, "invalid_request"}
	case errors.Is(err, errMedia):
		return fault{http.StatusUnsupportedMediaType, "unsupported_media_type"}
	case errors.Is(err, errAuthMode), errors.Is(err, errUnavailable):
		return fault{http.StatusServiceUnavailable, "supervisor_unavailable"}
	case errors.Is(err, errMissing), errors.Is(err, fs.ErrNotExist), errors.Is(err, sandbox.ErrExecutableNotFound):
		return fault{http.StatusNotFound, "not_found"}
	case errors.Is(err, errClosed), errors.Is(err, sandbox.ErrSandboxClosed):
		return fault{http.StatusGone, "sandbox_closed"}
	default:
		return classifyOperation(err)
	}
}

func classifyOperation(err error) fault {
	var capacity *sandbox.CapacityError
	switch {
	case errors.Is(err, errObjectMissing):
		return fault{http.StatusConflict, "object_missing"}
	case errors.Is(err, errConflict):
		return fault{http.StatusConflict, "idempotency_conflict"}
	case errors.Is(err, errPending):
		return fault{http.StatusConflict, "operation_in_progress"}
	case errors.Is(err, sandbox.ErrExecBusy):
		return fault{http.StatusConflict, "sandbox_busy"}
	case errors.Is(err, sandbox.ErrFileNoSpace):
		return fault{http.StatusInsufficientStorage, "storage_quota"}
	case errors.Is(err, sandbox.ErrFileChanged), errors.Is(err, sandbox.ErrFileIntegrity):
		return fault{http.StatusConflict, "file_integrity"}
	case errors.Is(err, sandbox.ErrOutputLimit):
		return fault{http.StatusUnprocessableEntity, "output_limit"}
	case errors.Is(err, sandbox.ErrFileType), errors.Is(err, sandbox.ErrCommandStart), errors.Is(err, fs.ErrPermission):
		return fault{http.StatusUnprocessableEntity, "guest_operation_rejected"}
	case errors.As(err, &capacity):
		return fault{http.StatusServiceUnavailable, "capacity"}
	case errors.Is(err, sandbox.ErrTransport):
		return fault{http.StatusBadGateway, "guest_transport"}
	case errors.Is(err, errUnavailable):
		return fault{http.StatusServiceUnavailable, "supervisor_unavailable"}
	default:
		return fault{http.StatusInternalServerError, "operation_failed"}
	}
}
