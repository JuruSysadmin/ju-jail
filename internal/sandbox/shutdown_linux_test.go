package sandbox

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"runner/internal/firecracker"
	"runner/internal/jailer"
)

type cleanGuestExit struct {
	done chan struct{}
}

func (p cleanGuestExit) Done() <-chan struct{} { return p.done }
func (p cleanGuestExit) Wait(ctx context.Context) (jailer.Exit, error) {
	select {
	case <-p.done:
		return jailer.Exit{Exited: true, ResourcesReleased: true}, jailer.ErrUnexpectedExit
	case <-ctx.Done():
		return jailer.Exit{}, ctx.Err()
	}
}
func (p cleanGuestExit) Stop(ctx context.Context) (jailer.Exit, error) { return p.Wait(ctx) }

func TestConcurrentGuestShutdownRequestsOnce(t *testing.T) {
	p := cleanGuestExit{done: make(chan struct{})}
	var requests atomic.Int32
	client := shutdownAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/actions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if requests.Add(1) == 1 {
			close(p.done)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	s := &Sandbox{
		process: p, client: client, guestCanStop: true,
		stopGate: make(chan struct{}, 1), shutdownTimeout: time.Second,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			exit, err := s.Stop(ctx)
			if !exit.Reaped || !exit.Released {
				err = errors.Join(err, errors.New("shutdown did not release resources"))
			}
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("shutdown requests: %d", requests.Load())
	}
	if exit, err := s.Wait(ctx); err != nil || !exit.Released {
		t.Fatalf("guest exit changed: %+v; %v", exit, err)
	}
}

func shutdownAPI(t *testing.T, handler http.Handler) *firecracker.Client {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "jj-stop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(base); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(base, "api.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: handler}
	serve := make(chan error, 1)
	go func() { serve <- srv.Serve(listener) }()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
		if err := <-serve; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	client, err := firecracker.NewClient(path, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}
