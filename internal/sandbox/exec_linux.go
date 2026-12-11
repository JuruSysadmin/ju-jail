package sandbox

import (
	"context"
	"errors"
	"time"

	"runner/internal/guest"
)

// Exec runs a single bounded command in the guest. Nonzero exit is a
// result. An indeterminate error after submission can coexist with a
// cancellation or transport error. Exec never resubmits a command.
func (s *Sandbox) Exec(ctx context.Context, command Command) (Result, error) {
	result := Result{ExitCode: -1}
	err := s.withGuestOperation(ctx, nil, func(run context.Context) error {
		var err error
		result, err = guest.Execute(run, s.execSocket, command)
		return err
	})
	return result, err
}

func (s *Sandbox) withGuestOperation(ctx context.Context, unavailable error, operation func(context.Context) error) error {
	ctx, cancelTTL := context.WithDeadlineCause(ctx, s.execDeadline, ErrSandboxClosed)
	defer cancelTTL()
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	release, err := s.beginExec(run, cancel, unavailable)
	if err != nil {
		return err
	}
	defer release()

	// Join the VMM watcher before relinquishing the Manager's reference.
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-s.process.Done():
			cancel(ErrSandboxClosed)
		case <-run.Done():
		}
	}()
	err = operation(run)
	cause := context.Cause(run)
	cancel(nil)
	<-watched
	if !errors.Is(err, ErrTransport) {
		return err
	}
	select {
	case <-s.process.Done():
		cause = errors.Join(cause, ErrSandboxClosed)
	default:
	}
	if !time.Now().Before(s.execDeadline) {
		cause = errors.Join(cause, ErrSandboxClosed)
	}
	return executionTransportError(err, cause)
}

func (s *Sandbox) beginExec(ctx context.Context, cancel context.CancelCauseFunc, unavailable error) (func(), error) {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	select {
	case <-s.process.Done():
		return nil, ErrSandboxClosed
	default:
	}
	if s.execClosing || (!s.execDeadline.IsZero() && !time.Now().Before(s.execDeadline)) {
		return nil, ErrSandboxClosed
	}
	if unavailable != nil {
		return nil, unavailable
	}
	if s.execSocket == "" || s.holdGuestRequest == nil {
		return nil, ErrExecUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, context.Cause(ctx))
	}
	if s.execCancel != nil {
		return nil, ErrExecBusy
	}
	release := s.holdGuestRequest()
	if release == nil {
		return nil, ErrSandboxClosed
	}
	s.execCancel = cancel
	return func() {
		s.execMu.Lock()
		s.execCancel = nil
		s.execMu.Unlock()
		release()
	}, nil
}

func (s *Sandbox) closeExec() {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	s.execClosing = true
	if s.execCancel != nil {
		s.execCancel(ErrSandboxClosed)
	}
}

// The guest transport can report endpoint paths in low-level errors.
// Consumers receive the outcome and cancellation classifications.
func executionTransportError(err, cause error) error {
	result := ErrTransport
	if errors.Is(cause, ErrSandboxClosed) {
		result = errors.Join(result, ErrSandboxClosed)
	}
	for _, class := range []error{ErrOutcomeUnknown, ErrGuestProtocolVersion, ErrGuestProtocol, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, class) && !errors.Is(result, class) {
			result = errors.Join(result, class)
		}
	}
	return result
}
