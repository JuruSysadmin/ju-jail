//go:build unix

package firecracker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testTimeout = 5 * time.Second

func socketPath(t *testing.T) string {
	t.Helper()
	// A fixed short parent avoids TMPDIR and test-name lengths on Linux/macOS.
	dir, err := os.MkdirTemp("/tmp", "jj-fc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return filepath.Join(dir, "api.sock")
}

func listenUnix(t *testing.T, path string, server *http.Server) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()

	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("server exit: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("server did not exit")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("socket cleanup: expected missing socket, got %v", err)
		}
	})
}

func newTestClient(t *testing.T, path string) *Client {
	t.Helper()
	client, err := NewClient(path, time.Second, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func serveUnix(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	path := socketPath(t)
	listenUnix(t, path, &http.Server{Handler: handler, ReadHeaderTimeout: testTimeout})
	return newTestClient(t, path)
}

func TestNewClientRejectsInvalidOptions(t *testing.T) {
	if _, err := NewClient("http://127.0.0.1:8080", time.Second, time.Second); err == nil {
		t.Error("accepted URL as socket path")
	}
	path := socketPath(t)
	if _, err := NewClient(path, 0, time.Second); err == nil {
		t.Error("accepted zero dial timeout")
	}
	if _, err := NewClient(path, time.Second, -time.Second); err == nil {
		t.Error("accepted negative request timeout")
	}
}

func TestMissingSocketPreservesCause(t *testing.T) {
	client := newTestClient(t, socketPath(t))
	err := client.StartInstance(t.Context())
	if !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("expected missing socket before transmission, got %v", err)
	}
}

func TestConnectionRefusedPreservesCause(t *testing.T) {
	path := socketPath(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	// Leave a socket with no listener.
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	client := newTestClient(t, path)
	if _, err := client.GetVersion(t.Context()); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("expected connection refused, got %v", err)
	}
}

func TestCancellationAfterMutationReachedServer(t *testing.T) {
	started := make(chan struct{})
	client := serveUnix(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Errorf("read mutation: %v", err)
		}
		close(started)
		<-r.Context().Done()
	}))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.StartInstance(ctx) }()
	select {
	case <-started:
		cancel()
	case <-time.After(testTimeout):
		t.Fatal("mutation never reached server")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("expected cancellation with unknown outcome, got %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("client did not exit after cancel")
	}
}

func TestRequestTimeoutWhileReadingResponse(t *testing.T) {
	path := socketPath(t)
	listenUnix(t, path, &http.Server{
		ReadHeaderTimeout: testTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush headers: %v", err)
			}
			<-r.Context().Done()
		}),
	})
	client, err := NewClient(path, time.Second, 250*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	_, err = client.GetVersion(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected request timeout, got %v", err)
	}
}

func TestRejectsRedirectsAndNeverDialsTCP(t *testing.T) {
	var tcpCalls atomic.Int32
	tcp := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		tcpCalls.Add(1)
	}))
	defer tcp.Close()

	for _, location := range []string{"/elsewhere", tcp.URL} {
		t.Run(location, func(t *testing.T) {
			var unixCalls atomic.Int32
			client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if unixCalls.Add(1) > 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}))
			var apiErr *HTTPError
			err := client.StartInstance(t.Context())
			if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect {
				t.Fatalf("expected HTTP 307, got %v", err)
			}
			if got := unixCalls.Load(); got != 1 {
				t.Errorf("expected one Unix request, got %d", got)
			}
		})
	}

	// Even an arbitrary TCP authority passed directly to the private
	// transport cannot bypass its pinned Unix dialer.
	client := newTestClient(t, socketPath(t))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tcp.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.transport.RoundTrip(req)
	if resp != nil {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Unix socket error for TCP URL, got %v", err)
	}
	if got := tcpCalls.Load(); got != 0 {
		t.Errorf("expected no TCP requests, got %d", got)
	}
}

func TestMutationIsNotRetriedOnReusedConnection(t *testing.T) {
	var calls, accepted atomic.Int32
	path := socketPath(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			writeResponse(t, w, http.StatusOK, `{"firecracker_version":"1.17.0"}`)
		case 2:
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Errorf("read mutation: %v", err)
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack test connection: %v", err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		default:
			t.Error("unexpected retry")
			w.WriteHeader(http.StatusNoContent)
		}
	})
	listenUnix(t, path, &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: testTimeout,
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				accepted.Add(1)
			}
		},
	})
	client := newTestClient(t, path)
	if _, err := client.GetVersion(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.StartInstance(t.Context()); !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, io.EOF) {
		t.Fatalf("expected unknown outcome with EOF, got %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("expected two requests, got %d", got)
	}
	if got := accepted.Load(); got != 1 {
		t.Errorf("expected a single reused connection, got %d", got)
	}
}

func TestCloseIdleConnectionsDoesNotCancelActiveRequest(t *testing.T) {
	path := socketPath(t)
	started := make(chan struct{})
	release := make(chan struct{})
	listenUnix(t, path, &http.Server{
		ReadHeaderTimeout: testTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
				writeResponse(t, w, http.StatusOK, `{"firecracker_version":"1.17.0"}`)
			}
		}),
	})
	client := newTestClient(t, path)

	done := make(chan error, 1)
	go func() {
		_, err := client.GetVersion(t.Context())
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatal("request did not start")
	}
	client.CloseIdleConnections()
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testTimeout):
		t.Fatal("active request did not complete")
	}
}

func TestCloseIdleConnectionsReleasesSocket(t *testing.T) {
	path := socketPath(t)
	closed := make(chan struct{}, 1)
	listenUnix(t, path, &http.Server{
		ReadHeaderTimeout: testTimeout,
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				closed <- struct{}{}
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeResponse(t, w, http.StatusOK, `{"firecracker_version":"1.17.0"}`)
		}),
	})
	client := newTestClient(t, path)
	if _, err := client.GetVersion(t.Context()); err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	select {
	case <-closed:
	case <-time.After(testTimeout):
		t.Fatal("idle connection did not close")
	}
}
