package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"runner/internal/jailer"
)

func TestStopAndTTLRetainExecutionOwnership(t *testing.T) {
	for _, expire := range []bool{false, true} {
		name := "stop"
		if expire {
			name = "ttl"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { checkExecutionOwnership(t, expire) })
		})
	}
}

func checkExecutionOwnership(t *testing.T, expire bool) {
	t.Helper()
	var process *expiryProcess
	newBoot := errors.New("replacement admitted")
	m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
		if process != nil {
			return nil, Evidence{}, newBoot
		}
		s, p := expiryHandle(spec, release)
		s.execSocket = "/old-instance/exec.sock"
		s.guestFiles = true
		s.guestStreams = true
		process = p
		return s, Evidence{}, nil
	})
	spec := admissionSpec("same-id")
	spec.TTL = time.Second
	s, _, err := m.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	run, allowReturn, requestDone := blockGuestTransfer(t, s)
	defer close(allowReturn)
	assertGuestOperationsDenied(t, s, ErrExecBusy)
	endShutdown := s.holdGuestRequest()
	if endShutdown == nil {
		t.Fatal("shutdown request could not hold its own socket reference")
	}

	stopped := make(chan Exit, 1)
	if !expire {
		go func() {
			exit, err := s.Stop(t.Context())
			if err != nil {
				t.Error(err)
			}
			stopped <- exit
		}()
	}
	<-process.stopStarted
	if !errors.Is(context.Cause(run), ErrSandboxClosed) {
		t.Errorf("shutdown left execution running: %v", context.Cause(run))
	}
	assertGuestOperationsDenied(t, s, ErrSandboxClosed)
	close(process.allowRelease)
	<-process.released
	endShutdown()
	assertExecutionRetainsReservation(t, m, s, spec)
	allowReturn <- struct{}{}
	if err := <-requestDone; !errors.Is(err, ErrSandboxClosed) ||
		(!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)) {
		t.Errorf("transfer returned %v", err)
	}
	if exit, err := s.Wait(t.Context()); err != nil || !exit.Reaped || !exit.Released {
		t.Errorf("Wait did not observe complete release: %+v, %v", exit, err)
	}
	if !expire {
		if exit := <-stopped; !exit.Released {
			t.Errorf("Stop did not report release: %+v", exit)
		}
	}
	assertExecutionReservationReusable(t, m, s, spec, newBoot)
}

func blockGuestTransfer(t *testing.T, s *Sandbox) (context.Context, chan struct{}, <-chan error) {
	t.Helper()
	// Simulate a synchronous transfer callback blocked in a caller Reader.
	// The operation must keep its reservation even after the VM exits.
	started, allowReturn := make(chan context.Context, 1), make(chan struct{})
	requestDone := make(chan error, 1)
	go func() {
		requestDone <- s.withGuestOperation(t.Context(), s.streamAvailability(), func(run context.Context) error {
			started <- run
			<-allowReturn
			return errors.Join(ErrTransport, run.Err())
		})
	}()
	var run context.Context
	select {
	case run = <-started:
	case err := <-requestDone:
		t.Fatalf("transfer did not start: %v", err)
	}
	return run, allowReturn, requestDone
}

func assertGuestOperationsDenied(t *testing.T, s *Sandbox, want error) {
	t.Helper()
	if _, err := s.Exec(t.Context(), Command{Path: "/bin/true"}); !errors.Is(err, want) {
		t.Errorf("Exec: %v, want %v", err, want)
	}
	if _, err := s.ReadFile(t.Context(), "result"); !errors.Is(err, want) {
		t.Errorf("ReadFile: %v, want %v", err, want)
	}
	if err := s.WriteFile(t.Context(), "result", nil); !errors.Is(err, want) {
		t.Errorf("WriteFile: %v, want %v", err, want)
	}
	if err := s.Upload(t.Context(), "result", nil); !errors.Is(err, want) {
		t.Errorf("Upload: %v, want %v", err, want)
	}
	if err := s.Download(t.Context(), "result", io.Discard); !errors.Is(err, want) {
		t.Errorf("Download: %v, want %v", err, want)
	}
}

func assertExecutionRetainsReservation(t *testing.T, m *Manager, s *Sandbox, spec Spec) {
	t.Helper()
	assertOwned(t, m, spec.ID, s)
	requireDenial(t, m, admissionSpec("other"), "sandboxes")
	if _, _, err := m.Start(t.Context(), spec); !errors.Is(err, ErrSandboxExists) {
		t.Errorf("stale execution could access replacement socket: %v", err)
	}
}

func assertExecutionReservationReusable(t *testing.T, m *Manager, s *Sandbox, spec Spec, newBoot error) {
	t.Helper()
	if _, _, err := m.Start(t.Context(), spec); !errors.Is(err, newBoot) {
		t.Errorf("same ID and capacity could not be reused: %v", err)
	}
	assertGuestOperationsDenied(t, s, ErrSandboxClosed)
}

func TestExecutionTransportErrorsExposeDomainCauses(t *testing.T) {
	privateEndpoint := &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: "/private-instance/agent.sock", Net: "unix"}, Err: context.DeadlineExceeded}
	transport := errors.Join(privateEndpoint, ErrOutcomeUnknown, context.DeadlineExceeded)
	err := executionTransportError(transport, ErrSandboxClosed)
	for _, want := range []error{ErrTransport, ErrOutcomeUnknown, ErrSandboxClosed, context.DeadlineExceeded} {
		if !errors.Is(err, want) {
			t.Errorf("missing %v in %v", want, err)
		}
	}
	var socketError *net.OpError
	if errors.As(err, &socketError) {
		t.Fatalf("consumer error exposed the private socket: %v", err)
	}
}
