package sandbox

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"runner/internal/firecracker"
	"runner/internal/jailer"
)

type pendingCleanup struct {
	done, release chan struct{}
	deadlines     chan time.Time
	exit          jailer.Exit
}

func (p *pendingCleanup) Done() <-chan struct{}                         { return p.done }
func (p *pendingCleanup) Stop(ctx context.Context) (jailer.Exit, error) { return p.Wait(ctx) }
func (p *pendingCleanup) Wait(ctx context.Context) (jailer.Exit, error) {
	deadline, _ := ctx.Deadline()
	p.deadlines <- deadline
	exit := p.exit
	select {
	case <-p.release:
		exit.ResourcesReleased = true
		return exit, exit.WaitErr
	case <-ctx.Done():
		return exit, errors.Join(exit.WaitErr, ctx.Err())
	}
}

func TestStopDeadlineAfterVMMExit(t *testing.T) {
	cause := errors.New("VMM exited with failure")
	p := &pendingCleanup{
		done: make(chan struct{}), release: make(chan struct{}), deadlines: make(chan time.Time, 4),
		exit: jailer.Exit{Exited: true, Code: 23, WaitErr: cause},
	}
	close(p.done)
	s := &Sandbox{process: p, stopGate: make(chan struct{}, 1), guestCanStop: true, shutdownTimeout: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		exit Exit
		err  error
	}
	stopped := make(chan result, 1)
	go func() {
		exit, err := s.Stop(ctx)
		stopped <- result{exit, err}
	}()

	select {
	case deadline := <-p.deadlines:
		if deadline.IsZero() {
			cancel()
			<-stopped
			t.Fatal("Stop entered pending cleanup without a deadline")
		}
	case <-time.After(time.Second):
		t.Fatal("Stop never reached cleanup")
	}
	select {
	case out := <-stopped:
		if !errors.Is(out.err, context.DeadlineExceeded) || !errors.Is(out.err, cause) ||
			!out.exit.Reaped || !out.exit.CleanupPending || out.exit.Released || out.exit.Code != 23 {
			t.Fatalf("timeout lost the original exit or ownership: %+v, %v", out.exit, out.err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not return while cleanup was blocked")
	}

	close(p.release)
	if exit, err := s.Stop(ctx); !exit.Released || exit.Code != 23 || !errors.Is(err, cause) {
		t.Fatalf("retry lost exit result or did not recover: %+v, %v", exit, err)
	}
}

func TestStopSharesDeadlineWithGuestAndConcurrentCaller(t *testing.T) {
	p := &pendingCleanup{
		done: make(chan struct{}), release: make(chan struct{}), deadlines: make(chan time.Time, 8),
		exit: jailer.Exit{Exited: true, Code: 0},
	}
	entered, releaseHandler := make(chan struct{}), make(chan struct{})
	defer close(releaseHandler)
	var requests atomic.Int32
	client := shutdownAPI(t, http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		first := requests.Add(1) == 1
		if first {
			close(entered)
		}
		<-releaseHandler
	}))
	s := &Sandbox{process: p, client: client, stopGate: make(chan struct{}, 1), guestCanStop: true, shutdownTimeout: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	first := make(chan error, 1)
	go func() {
		_, err := s.Stop(ctx)
		first <- err
	}()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("Stop exited before guest request: %v", err)
	case <-time.After(time.Second):
		t.Fatal("guest request did not start")
	}

	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if _, err := s.Stop(expired); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued Stop ignored caller deadline: %v", err)
	}
	if got := <-p.deadlines; !got.Before(deadline) {
		t.Fatalf("queued Stop did not observe its own deadline: %v", got)
	}
	select {
	case got := <-p.deadlines:
		if !got.Equal(deadline) {
			t.Fatalf("supervisor got a different deadline: %v, want %v", got, deadline)
		}
	case <-time.After(time.Second):
		t.Fatal("guest timeout prevented VMM fallback")
	}
	if err := <-first; !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, firecracker.ErrOutcomeUnknown) {
		t.Fatalf("lost timeout or uncertainty: %v", err)
	}
	close(p.release)
	close(p.done)
	if exit, err := s.Stop(t.Context()); !exit.Released || err != nil || requests.Load() != 1 {
		t.Fatalf("retry repeated guest request or lost ownership: %+v, %v, calls=%d", exit, err, requests.Load())
	}
}

func TestQueuedStopUsesInternalBudget(t *testing.T) {
	p := &pendingCleanup{done: make(chan struct{}), release: make(chan struct{}), deadlines: make(chan time.Time, 1)}
	s := &Sandbox{process: p, stopGate: make(chan struct{}, 1), shutdownTimeout: 10 * time.Millisecond}
	// Occupy the gate just as an in-progress Stop would.
	s.stopGate <- struct{}{}
	defer func() { <-s.stopGate }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := s.Stop(ctx)
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatalf("queued Stop waited beyond its own budget: %v", <-result)
	}
}

func TestGuestWaitLeavesTimeForVMMTermination(t *testing.T) {
	p := &pendingCleanup{
		done: make(chan struct{}), release: make(chan struct{}), deadlines: make(chan time.Time, 2),
	}
	client := shutdownAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	s := &Sandbox{process: p, client: client, stopGate: make(chan struct{}, 1), guestCanStop: true, shutdownTimeout: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	exit, err := s.Stop(ctx)
	if !s.guestShutdownSent.Load() || !errors.Is(err, context.DeadlineExceeded) || exit.Reaped || exit.Released {
		t.Fatalf("expected acknowledged guest request with VMM still owned: %+v, %v", exit, err)
	}
	if len(p.deadlines) != 2 {
		t.Fatalf("expected guest wait and VMM fallback, got %d operations", len(p.deadlines))
	}
	guestDeadline, vmmDeadline := <-p.deadlines, <-p.deadlines
	if !guestDeadline.Before(deadline) || !vmmDeadline.Equal(deadline) {
		t.Fatalf("guest deadline %v, VMM deadline %v, caller deadline %v", guestDeadline, vmmDeadline, deadline)
	}
}

func TestStopAlreadyCanceledDoesNotStartGuestShutdown(t *testing.T) {
	p := &pendingCleanup{done: make(chan struct{}), release: make(chan struct{}), deadlines: make(chan time.Time, 1)}
	s := &Sandbox{process: p, stopGate: make(chan struct{}, 1), guestCanStop: true, shutdownTimeout: time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if exit, err := s.Stop(ctx); !errors.Is(err, context.Canceled) || exit.Released || s.shutdownRequested {
		t.Fatalf("pre-canceled Stop began shutdown or claimed release: %+v, %v", exit, err)
	}
}
