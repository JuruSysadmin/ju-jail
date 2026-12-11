package localapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"runner/internal/sandbox"
)

type testGuest struct {
	mu    sync.Mutex
	files map[string][]byte
	done  bool
	block chan struct{}
}

func (g *testGuest) Status() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Now().Add(time.Minute), g.done
}

func (g *testGuest) Stop(context.Context) (sandbox.Exit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.done = true
	return sandbox.Exit{Reaped: true, Released: true}, nil
}

func (g *testGuest) Exec(ctx context.Context, cmd sandbox.Command) (sandbox.Result, error) {
	if cmd.Path == "/block" {
		g.block <- struct{}{}
		<-ctx.Done()
		close(g.block)
		return sandbox.Result{}, ctx.Err()
	}
	if cmd.Path != "/bin/echo" || cmd.Timeout != time.Second {
		return sandbox.Result{}, sandbox.ErrInvalidCommand
	}
	return sandbox.Result{Stdout: []byte("probe\n"), ExitCode: 7}, nil
}

func (g *testGuest) WriteFile(_ context.Context, name string, contents []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files[name] = contents
	return nil
}

func (g *testGuest) ReadFile(_ context.Context, name string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if value, ok := g.files[name]; ok {
		return value, nil
	}
	return nil, fs.ErrNotExist
}

func (g *testGuest) Upload(ctx context.Context, name string, source io.Reader) error {
	data, err := io.ReadAll(source)
	if err != nil {
		return err
	}
	return g.WriteFile(ctx, name, data)
}

func (g *testGuest) Download(ctx context.Context, name string, destination io.Writer) error {
	data, err := g.ReadFile(ctx, name)
	if err != nil {
		return err
	}
	if _, err := io.Copy(destination, bytes.NewReader(data)); err != nil {
		return err
	}
	if name == "bad" {
		return sandbox.ErrFileIntegrity
	}
	return nil
}

func newTestSupervisor(t *testing.T) (*supervisor, *testGuest) {
	t.Helper()
	records, err := openLedger(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := records.close(); err != nil {
			t.Error(err)
		}
	})
	guest := &testGuest{files: make(map[string][]byte), block: make(chan struct{}, 1)}
	var lock sync.Mutex
	var instanceID string
	s := &supervisor{
		records: records, maxTTL: 60,
		start: func(_ context.Context, id string, _ time.Duration) (time.Time, error) {
			lock.Lock()
			defer lock.Unlock()
			if instanceID != "" {
				return time.Time{}, &sandbox.CapacityError{Resource: "test"}
			}
			instanceID = id
			return time.Now().UTC().Add(time.Minute), nil
		},
		lookup: func(id string) (session, bool) {
			lock.Lock()
			defer lock.Unlock()
			_, done := guest.Status()
			if id == instanceID && !done {
				return guest, true
			}
			return nil, false
		},
	}
	s.ready.Store(true)
	return s, guest
}

func testFrontend(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	dir, err := os.MkdirTemp("", "jj-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(dir, "api.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Geteuid()) // #nosec G115 -- Linux getuid returns uid_t.
	private := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- private.Serve(peerListener{UnixListener: l, uid: uid}) }()
	t.Cleanup(func() {
		if err := private.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("private HTTP shutdown: %v", err)
		}
	})
	front := httptest.NewUnstartedServer(nil)
	front.Config.Handler = frontendProxy(front.Listener.Addr().String(), newPeerTransport(path, uid))
	front.Start()
	t.Cleanup(front.Close)
	return front
}

func request(t *testing.T, ctx context.Context, client *http.Client, method, address, media, key string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func jsonRequest[T problem | sandboxReply | sandbox.Result](t *testing.T, front *httptest.Server, method, path, key, body string, status int, result *T) {
	t.Helper()
	res := request(t, t.Context(), front.Client(), method, front.URL+path, "application/json", key, strings.NewReader(body))
	defer func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if res.StatusCode != status {
		t.Fatalf("%s %s: status=%d, want=%d", method, path, res.StatusCode, status)
	}
	if result != nil {
		if err := json.NewDecoder(res.Body).Decode(result); err != nil {
			t.Fatal(err)
		}
	}
}

func createTestGuest(t *testing.T, front *httptest.Server) sandboxReply {
	t.Helper()
	var result sandboxReply
	jsonRequest(t, front, "POST", "/v1/sandboxes", "create-1", `{"profile":"offline","ttl_seconds":60}`, 201, &result)
	if !idPattern.MatchString(result.ID) || result.State != "ready" || result.ExpiresAt.IsZero() {
		t.Fatalf("creation result = %+v", result)
	}
	return result
}

func TestEndToEndLocalAPI(t *testing.T) {
	service, _ := newTestSupervisor(t)
	front := testFrontend(t, service.handler())
	jsonRequest[problem](t, front, "GET", "/healthz", "", "", 204, nil)
	jsonRequest[problem](t, front, "GET", "/readyz", "", "", 204, nil)
	created := createTestGuest(t, front)
	if replay := createTestGuest(t, front); replay != created {
		t.Fatal("idempotent replay changed creation result")
	}
	var conflict problem
	jsonRequest(t, front, "POST", "/v1/sandboxes", "create-1", `{"profile":"offline","ttl_seconds":5}`, 409, &conflict)
	if conflict.Code != "idempotency_conflict" {
		t.Fatalf("wrong problem: %+v", conflict)
	}
	path := "/v1/sandboxes/" + created.ID
	var command sandbox.Result
	jsonRequest(t, front, "POST", path+"/exec", "", `{"path":"/bin/echo","timeout_ns":1000000000}`, 200, &command)
	if command.ExitCode != 7 || string(command.Stdout) != "probe\n" {
		t.Fatalf("incorrect command response: %+v", command)
	}
	checkFileAPI(t, front, path+"/files?path=small", []byte("small"), "")
	checkFileAPI(t, front, path+"/files/stream?path=large", bytes.Repeat([]byte{12, 35, 46, 179, 0, 255}, (30<<20)/6), "ok")
	checkFileAPI(t, front, path+"/files/stream?path=bad", []byte("unverified"), "file_integrity")
	jsonRequest[problem](t, front, "DELETE", path, "", "", 204, nil)
	jsonRequest[problem](t, front, "DELETE", path, "", "", 204, nil)
	var closed sandboxReply
	jsonRequest(t, front, "GET", path, "", "", 200, &closed)
	if closed.State != "released" {
		t.Fatalf("expected released: %+v", closed)
	}
}

func checkFileAPI(t *testing.T, front *httptest.Server, path string, data []byte, trailer string) {
	t.Helper()
	res := request(t, t.Context(), front.Client(), "PUT", front.URL+path, "application/octet-stream", "", bytes.NewReader(data))
	defer func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("upload status = %d", res.StatusCode)
	}
	out := request(t, t.Context(), front.Client(), "GET", front.URL+path, "", "", nil)
	defer func() {
		if err := out.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	hash := sha256.New()
	n, err := io.Copy(hash, out.Body)
	want := sha256.Sum256(data)
	if err != nil || out.StatusCode != 200 || n != int64(len(data)) || !bytes.Equal(hash.Sum(nil), want[:]) {
		t.Fatalf("download failed: size=%d, status=%d, err=%v", n, out.StatusCode, err)
	}
	if out.Trailer.Get(resultTrailer) != trailer {
		t.Fatalf("trailer = %q, want %q", out.Trailer.Get(resultTrailer), trailer)
	}
}

func TestHTTPBoundaryAndCancellation(t *testing.T) {
	service, guest := newTestSupervisor(t)
	front := testFrontend(t, service.handler())
	created := createTestGuest(t, front)
	path := front.URL + "/v1/sandboxes/" + created.ID
	res := request(t, t.Context(), front.Client(), "POST", path+"/exec", "application/json", "", strings.NewReader(`{"path":"/a","path":"/b"}`))
	defer func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	var p problem
	if err := json.NewDecoder(res.Body).Decode(&p); err != nil || res.StatusCode != 400 {
		t.Fatalf("bad JSON response %d: %v", res.StatusCode, err)
	}
	ids := res.Header.Values("X-Request-ID")
	if len(ids) != 1 || p.RequestID != ids[0] {
		t.Fatal("uncorrelated problem")
	}
	checkLoopbackRules(t, front)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", path+"/exec", strings.NewReader(`{"path":"/block"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	done := make(chan error, 1)
	go func() {
		response, err := front.Client().Do(req)
		if response != nil {
			err = errors.Join(err, response.Body.Close())
		}
		done <- err
	}()
	<-guest.block
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("client cancellation: %v", err)
	}
	select {
	case <-guest.block:
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not receive client cancellation")
	}
}

func checkLoopbackRules(t *testing.T, front *httptest.Server) {
	t.Helper()
	for _, invalid := range []string{"0.0.0.0:8080", "[::]:8080", "192.0.2.1:8080", "localhost:8080"} {
		if _, err := loopbackAddress(invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", front.URL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "untrusted.example"
	res, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil || res.StatusCode != 400 {
		t.Fatalf("invalid authority response %d: %v", res.StatusCode, err)
	}
}

func TestFileBodyLimitAlsoAppliesToChunkedRequests(t *testing.T) {
	service, guest := newTestSupervisor(t)
	front := testFrontend(t, service.handler())
	created := createTestGuest(t, front)
	target := front.URL + "/v1/sandboxes/" + created.ID + "/files?path=limit"
	for _, source := range []io.Reader{
		bytes.NewReader(make([]byte, sandbox.MaxFileBytes+1)),
		struct{ io.Reader }{bytes.NewReader(make([]byte, sandbox.MaxFileBytes+1))},
	} {
		res := request(t, t.Context(), front.Client(), "PUT", target, "application/octet-stream", "", source)
		var p problem
		err := json.NewDecoder(res.Body).Decode(&p)
		if err := errors.Join(err, res.Body.Close()); err != nil || res.StatusCode != 413 || p.Code != "size_limit" {
			t.Fatalf("file limit: status=%d, problem=%+v, error=%v", res.StatusCode, p, err)
		}
	}
	if _, err := guest.ReadFile(t.Context(), "limit"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("oversized payload changed workspace: %v", err)
	}
}
