package jailer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"runner/internal/firecracker"

	"github.com/google/go-cmp/cmp"
)

func TestCleanupCanRecoverAfterWorkspaceRestored(t *testing.T) {
	c := fixture(t, "normal")
	p, err := Start(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(c.BaseDir, c.ID)
	saved := filepath.Join(c.BaseDir, "saved")
	if err := os.Rename(original, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stop(t.Context()); err == nil {
		t.Fatal("expected workspace identity error")
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, original); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stop(t.Context()); err != nil {
		t.Fatalf("cleanup recovery failed after restoring workspace: %v", err)
	}
	absent(t, c)
}

// A released process handle makes both signal operations fail. Keeping the
// exit notification open isolates the unbounded consumer wait after Kill.
func TestStopReturnsAfterSignalFailure(t *testing.T) {
	child, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Release(); err != nil {
		t.Fatal(err)
	}
	p := &Process{child: child, timeout: time.Second, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result := make(chan error, 1)
	go func() {
		_, err := p.Stop(ctx)
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		// Release the old implementation's waiter before failing the test.
		close(p.done)
		if err := <-result; err != nil {
			t.Logf("released old waiter: %v", err)
		}
		t.Fatal("Stop blocked after cancellation and failed Kill")
	}
}

// completedProcess supplies only the cleanup boundary. No subprocess is needed
// to exercise retries after the process is already known to have exited.
func completedProcess(release func() error) *Process {
	done := make(chan struct{})
	close(done)
	return &Process{
		timeout: time.Second,
		done:    done,
		exited:  true,
		exit:    Exit{Code: 0, Requested: true},
		release: release,
	}
}

func TestCleanupPartialAndConcurrentRecovery(t *testing.T) {
	c := fixture(t, "partial")
	w, err := reserve(c)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(c.ID, "partial")
	if err := w.base.WriteFile(file, []byte("owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("injected partial cleanup failure")
	var calls atomic.Int32
	entered := make(chan struct{})
	unblock := make(chan struct{})
	finish := w.release()
	p := completedProcess(func() error {
		switch calls.Add(1) {
		case 1:
			return errors.Join(fault, w.base.Remove(file))
		case 2:
			close(entered)
			<-unblock
		}
		return finish()
	})
	exit, err := p.Stop(t.Context())
	if !errors.Is(err, fault) || !exit.Exited || exit.ResourcesReleased {
		t.Fatalf("expected reaped process with pending cleanup: %+v, %v", exit, err)
	}
	if _, err := w.base.Stat(c.ID); err != nil {
		t.Fatalf("lost root descriptor: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.BaseDir, file)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial cleanup did not remove file: %v", err)
	}

	results := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := p.Stop(t.Context())
			results <- err
		}()
	}
	<-entered
	close(unblock)
	for range 8 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}

	if got := calls.Load(); got != 2 {
		t.Fatalf("cleanup calls = %d, want 2", got)
	}
	if _, err := w.base.Stat("."); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("descriptor not released: %v", err)
	}
	absent(t, c)
}

func TestCleanupPermanentFailureRetainsOwnership(t *testing.T) {
	c := fixture(t, "permanent")
	w, err := reserve(c)
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("permanent cleanup failure")
	p := completedProcess(func() error { return fault })
	for range 3 {
		exit, err := p.Stop(t.Context())
		if !errors.Is(err, fault) || !exit.Exited || exit.ResourcesReleased {
			t.Fatalf("lost pending cleanup state: %+v, %v", exit, err)
		}
	}
	if _, err := w.base.Stat(c.ID); err != nil {
		t.Fatalf("lost workspace: %v", err)
	}
	if err := w.release()(); err != nil {
		t.Fatal(err)
	}
}

func TestPendingCleanupWaitHonorsDeadline(t *testing.T) {
	entered := make(chan struct{})
	unblock := make(chan struct{})
	var attempts atomic.Int32
	var release sync.Once
	unblockCleanup := func() { release.Do(func() { close(unblock) }) }
	p := completedProcess(func() error {
		if attempts.Add(1) == 1 {
			close(entered)
		}
		<-unblock
		return nil
	})
	p.timeout = 50 * time.Millisecond
	t.Cleanup(func() {
		unblockCleanup()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		if _, err := p.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range 2 {
		exit, err := p.Stop(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || !exit.Exited || exit.ResourcesReleased {
			t.Fatalf("expected cleanup wait deadline: %+v, %v", exit, err)
		}
	}
	<-entered
	unblockCleanup()
	final, err := p.Wait(ctx)
	if err != nil || !final.ResourcesReleased || final.Code != 0 || !final.Requested || attempts.Load() != 1 {
		t.Fatalf("cleanup was not shared or exit changed: %+v, %v, attempts=%d", final, err, attempts.Load())
	}
}

func controlledProcess(t *testing.T, kill func(*os.Process) error) *Process {
	t.Helper()
	c := fixture(t, "force")
	w, err := reserve(c)
	if err != nil {
		t.Fatal(err)
	}
	// This test supplies a failure at the signal boundary while using the
	// same executable, reaper and Unix API readiness as the public startup.
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), c.JailerPath, c.args()...) // #nosec G204 -- private test helper and fixed arguments.
	if err := cmd.Start(); err != nil {
		t.Fatal(errors.Join(err, w.release()()))
	}
	p := &Process{
		child:       cmd.Process,
		timeout:     50 * time.Millisecond,
		done:        make(chan struct{}),
		release:     w.release(),
		killProcess: func() error { return kill(cmd.Process) },
		exit:        Exit{Code: -1},
	}
	go p.reap(cmd)
	t.Cleanup(func() {
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		// Kill can be observed as an unexpected exit when the test itself
		// releases the process. All resources must still be released.
		exit, err := p.Wait(ctx)
		if !exit.Exited || !exit.ResourcesReleased {
			t.Errorf("helper cleanup incomplete: %+v, %v", exit, err)
		}
		absent(t, c)
	})
	client, err := firecracker.NewClient(c.SocketPath(), time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.ready(ctx, client); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFailedKillReturnsAndLaterExitIsReaped(t *testing.T) {
	p := controlledProcess(t, func(*os.Process) error { return syscall.EPERM })
	// A watchdog proves that the consumer returns while the child is alive.
	done := make(chan error, 1)
	go func() {
		_, err := p.Stop(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.EPERM) {
			t.Fatalf("lost Kill cause: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not return after failed Kill")
	}
	select {
	case <-p.Done():
		t.Fatal("signal failure was mistaken for exit")
	default:
	}
	if err := p.child.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("expected live owned process: %v", err)
	}
	if err := p.child.Kill(); err != nil {
		t.Fatal(err)
	}
	exit, err := p.Wait(t.Context())
	if !exit.Exited || !exit.ResourcesReleased || exit.Code != -1 || exit.Forced {
		t.Fatalf("later exit not preserved: %+v, %v", exit, err)
	}
	var waitErr *exec.ExitError
	if !errors.As(exit.WaitErr, &waitErr) || !errors.Is(err, exit.WaitErr) {
		t.Fatalf("original Wait error missing: %v", exit.WaitErr)
	}

	if err := p.child.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("process not reaped: %v", err)
	}
}

func TestDeadlineLeavesProcessOwned(t *testing.T) {
	// The boundary acknowledges Kill without terminating the controlled
	// child, modeling delayed exit independently of kernel scheduling.
	var kills atomic.Int32
	p := controlledProcess(t, func(*os.Process) error {
		kills.Add(1)
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	exit, err := p.Stop(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || exit.Exited || exit.ResourcesReleased {
		t.Fatalf("expected live process after caller deadline: %+v, %v", exit, err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("Stop exceeded consumer deadline watchdog")
	}
	select {
	case <-p.Done():
		t.Fatal("deadline abandoned the active process")
	default:
	}
	retry, err := p.Stop(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || retry.Exited || retry.ResourcesReleased || kills.Load() != 1 {
		t.Fatalf("retry repeated Kill or lost ownership: %+v, %v, kills=%d", retry, err, kills.Load())
	}
	if err := p.child.Kill(); err != nil {
		t.Fatal(err)
	}
	final, err := p.Wait(t.Context())
	if err != nil || !final.Exited || !final.ResourcesReleased {
		t.Fatalf("process not reaped after delayed exit: %+v, %v", final, err)
	}
}

func TestStopHasPostKillBudgetWithoutCallerDeadline(t *testing.T) {
	p := controlledProcess(t, func(*os.Process) error { return nil })
	done := make(chan error, 1)
	go func() {
		_, err := p.Stop(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected internal post-Kill deadline: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop exceeded its internal wait budget")
	}
}

func TestRepeatedStopPreservesFinalExit(t *testing.T) {
	c := fixture(t, "force")
	c.ShutdownTimeout = 50 * time.Millisecond
	p, err := Start(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	final, err := p.Stop(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		got, err := p.Stop(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(got.WaitErr, final.WaitErr) {
			t.Fatal("Wait cause changed")
		}
		want := final
		want.WaitErr = nil
		got.WaitErr = nil
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("final exit (-want +got):\n%s", diff)
		}
	}
	absent(t, c)
}

func TestWorkspaceReplacedBetweenCleanupAttempts(t *testing.T) {
	c := fixture(t, "replacement")
	w, err := reserve(c)
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("initial cleanup failure")
	var calls int
	release := w.release()
	p := completedProcess(func() error {
		calls++
		if calls == 1 {
			return fault
		}
		return release()
	})
	if _, err := p.Stop(t.Context()); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	original := filepath.Join(c.BaseDir, c.ID)
	saved := filepath.Join(c.BaseDir, "owned")
	if err := os.Rename(original, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(original, "foreign")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, err := p.Stop(t.Context())
	if err == nil || exit.ResourcesReleased {
		t.Fatal("accepted replacement workspace")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("removed foreign resource: %v", err)
	}
	if err := os.Rename(original, filepath.Join(c.BaseDir, "foreign")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, original); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	absent(t, c)
}

func TestCanceledStopReturnsWhileProcessIsAlive(t *testing.T) {
	p := controlledProcess(t, func(*os.Process) error { return syscall.EPERM })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	exit, err := p.Stop(ctx)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("expected cancellation and Kill cause: %v", err)
	}
	if exit.Exited || exit.ResourcesReleased || !exit.Requested {
		t.Fatalf("lost owned process state: %+v", exit)
	}
	if err := p.child.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("process should remain supervised: %v", err)
	}
}

func TestCleanupCancelledBeforeAttempt(t *testing.T) {
	var calls atomic.Int32
	p := completedProcess(func() error {
		calls.Add(1)
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	exit, err := p.Stop(ctx)
	if !errors.Is(err, context.Canceled) || exit.ResourcesReleased {
		t.Fatalf("expected pending resources on cancellation: %+v, %v", exit, err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("cleanup ran after cancellation: %d", got)
	}
	exit, err = p.Stop(t.Context())
	if err != nil || !exit.ResourcesReleased {
		t.Fatalf("cleanup not recovered: %+v, %v", exit, err)
	}
}

func TestReleaseNotificationFollowsSuccessfulCleanup(t *testing.T) {
	blocked := errors.New("cleanup temporarily blocked")
	var calls, notifications atomic.Int32
	p := completedProcess(func() error {
		if calls.Add(1) == 1 {
			return blocked
		}
		return nil
	})
	p.onRelease = func() { notifications.Add(1) }
	if exit, err := p.Stop(t.Context()); exit.ResourcesReleased || !errors.Is(err, blocked) || notifications.Load() != 0 {
		t.Fatalf("failed cleanup released ownership: %+v, %v", exit, err)
	}
	for range 2 {
		if exit, err := p.Stop(t.Context()); !exit.ResourcesReleased || err != nil || notifications.Load() != 1 {
			t.Fatalf("successful cleanup did not notify exactly once: %+v, %v", exit, err)
		}
	}
}

func TestReleaseNotificationDoesNotHoldProcessLock(t *testing.T) {
	p := completedProcess(func() error { return nil })
	entered := make(chan Exit, 1)
	proceed := make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	defer resume()
	p.onRelease = func() {
		exit, _ := p.result(nil)
		entered <- exit
		<-proceed
	}
	p.mu.Lock()
	p.beginRelease()
	finished := p.releaseDone
	p.mu.Unlock()
	select {
	case exit := <-entered:
		if !exit.Exited || exit.ResourcesReleased {
			t.Errorf("received final release before notification finished: %+v", exit)
		}
	case <-time.After(time.Second):
		t.Fatal("release notification could not read process state")
	}
	stopCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if exit, err := p.Stop(stopCtx); !exit.Exited || exit.ResourcesReleased || !errors.Is(err, context.Canceled) {
		t.Errorf("Stop observed completion while notification was in flight: %+v, %v", exit, err)
	}
	resume()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("cleanup attempt did not publish the result")
	}
	if exit, err := p.Wait(t.Context()); err != nil || !exit.ResourcesReleased {
		t.Fatalf("release did not complete after notification: %+v, %v", exit, err)
	}
}
