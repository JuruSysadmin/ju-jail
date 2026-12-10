package sandbox

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"runner/internal/jailer"
)

func TestAdmissionReleaseWaitsForGuestShutdownAcknowledgment(t *testing.T) {
	process := cleanGuestExit{done: make(chan struct{})}
	entered, reply := make(chan struct{}), make(chan struct{})
	replyGuest := sync.OnceFunc(func() { close(reply) })
	client := shutdownAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-reply
		w.WriteHeader(http.StatusNoContent)
	}))
	var notify func()
	newBoot := errors.New("replacement reached provisioning")
	m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, released func()) (*Sandbox, Evidence, error) {
		if notify != nil {
			return nil, Evidence{}, newBoot
		}
		notify = released
		return &Sandbox{
			process: process, client: client, guestCanStop: true,
			stopGate: make(chan struct{}, 1), shutdownTimeout: spec.ShutdownTimeout,
		}, Evidence{}, nil
	})
	spec := admissionSpec("reuse")
	spec.ShutdownTimeout = 5 * time.Second
	s, _, err := m.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	expired := make(chan struct{})
	go func() {
		defer close(expired)
		s.expirationStop()
	}()
	t.Cleanup(func() { <-expired })
	// Unblock the HTTP handler even if an assertion fails.
	defer replyGuest()
	select {
	case <-entered:
	case <-expired:
		t.Fatal("expiry returned before requesting guest shutdown")
	}
	notify()
	close(process.done)
	assertPendingReleaseDuringGuestRequest(t, m, s, spec)

	replyGuest()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	exit, err := s.Wait(ctx)
	if err != nil || !exit.Released || !exit.Reaped || exit.Code != 0 {
		t.Fatalf("acknowledged guest exit: %+v, %v", exit, err)
	}
	if _, _, err := m.Start(ctx, spec); !errors.Is(err, newBoot) {
		t.Fatalf("Released did not permit immediate reuse of the ID and reservation: %v", err)
	}
	if exit, err := s.Stop(ctx); err != nil || !exit.Released || exit.Code != 0 {
		t.Fatalf("Stop changed the final result: %+v, %v", exit, err)
	}
}

func assertPendingReleaseDuringGuestRequest(t *testing.T, m *Manager, s *Sandbox, spec Spec) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	exit, err := s.Wait(ctx)
	if exit.Released || !exit.Reaped || !exit.CleanupPending || exit.Code != 0 ||
		!errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, jailer.ErrUnexpectedExit) {
		t.Errorf("Wait published final release before CtrlAltDel returned: %+v, %v", exit, err)
	}
	stopCtx, stopCancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stopCancel()
	if exit, err := s.Stop(stopCtx); exit.Released || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop concurrent with expiry published early release: %+v, %v", exit, err)
	}
	assertOwned(t, m, spec.ID, s)
	requireDenial(t, m, admissionSpec("other"), "sandboxes")
	if _, _, err := m.Start(t.Context(), spec); !errors.Is(err, ErrSandboxExists) {
		t.Fatalf("could reuse the old socket before CtrlAltDel returned: %v", err)
	}
}

func TestAdmissionObservesReleaseBeforeHandleHandoff(t *testing.T) {
	var calls int
	bootErr := errors.New("boot failed after the process exited")
	m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, notify func()) (*Sandbox, Evidence, error) {
		calls++
		s, p := expiryHandle(spec, notify)
		p.stopOnce.Do(func() { close(p.done); close(p.stopStarted) })
		p.completeCleanup()
		return s, Evidence{}, bootErr
	})
	spec := admissionSpec("early-release")
	for range 2 {
		s, _, err := m.Start(t.Context(), spec)
		if s == nil || !errors.Is(err, bootErr) {
			t.Fatalf("start did not preserve its outcome: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		exit, err := s.Wait(ctx)
		cancel()
		if err != nil || !exit.Released || exit.Code != 23 {
			t.Fatalf("observer missed completed release: %+v, %v", exit, err)
		}
	}
	if calls != 2 || len(m.entries) != 0 || m.used != (resourceCharge{}) {
		t.Fatalf("early release did not return the reservation once: calls=%d used=%+v", calls, m.used)
	}
}
