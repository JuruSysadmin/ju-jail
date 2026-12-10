package jailer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"runner/internal/firecracker"
)

// Start delivers ownership after readiness. On failure it rolls back. A non-nil
// Process alongside an error retains pending exit or cleanup: keep that handle,
// observe Wait, and retry Stop after addressing the reported error.
func Start(ctx context.Context, c Config) (*Process, error) {
	ctx, cancel := context.WithTimeout(ctx, c.StartupTimeout)
	defer cancel()
	if err := c.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := firecracker.NewClient(c.socket(), c.StartupTimeout, min(c.StartupTimeout, 250*time.Millisecond))
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	w, err := reserve(c)
	if err != nil {
		return nil, fmt.Errorf("reserve workspace: %w", err)
	}
	// Startup cancellation is handled by readiness and rollback. Only the supervisor signals the child.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), c.JailerPath, c.args()...) // #nosec G204 -- validated operator-owned executable and fixed jailer argv.
	cmd.Stderr = os.Stderr
	p := &Process{
		timeout: c.ShutdownTimeout,
		done:    make(chan struct{}),
		exit:    Exit{Code: -1},
		release: w.release(),
	}
	if err := cmd.Start(); err != nil {
		p.mu.Lock()
		p.exited = true
		p.exit.Err = err
		p.beginRelease()
		close(p.done)
		p.mu.Unlock()
		return rollback(ctx, p, err)
	}
	p.child = cmd.Process
	p.killProcess = cmd.Process.Kill
	go p.reap(cmd)
	if err := p.ready(ctx, client); err != nil {
		return rollback(ctx, p, err)
	}
	return p, nil
}

func rollback(ctx context.Context, p *Process, startErr error) (*Process, error) {
	// Rollback must remain possible even when startup was canceled. Its waits
	// use the configured stop budgets, while the process reaper stays owned.
	exit, err := p.Stop(context.WithoutCancel(ctx))
	err = errors.Join(startErr, err)
	if exit.Exited && exit.ResourcesReleased {
		return nil, err
	}
	return p, err
}

func (p *Process) reap(cmd *exec.Cmd) {
	waitErr := cmd.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exited = true
	err := waitErr
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if p.stopping && ok && status.Signaled() && (status.Signal() == syscall.SIGTERM || p.forced && status.Signal() == syscall.SIGKILL) {
		err = nil
	}
	if !p.stopping {
		err = errors.Join(ErrUnexpectedExit, err)
	}
	p.exit = Exit{
		Code:      cmd.ProcessState.ExitCode(),
		WaitErr:   waitErr,
		Requested: p.stopping,
		Forced:    p.forced,
		Err:       err,
	}
	p.beginRelease()
	close(p.done)
}

func (p *Process) ready(ctx context.Context, client *firecracker.Client) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		version, err := client.GetVersion(ctx)
		if err == nil {
			if version.FirecrackerVersion != "1.17.0" {
				return fmt.Errorf("%w: %q", ErrIncompatibleVersion, version.FirecrackerVersion)
			}
			p.mu.Lock()
			exited := p.exited
			p.mu.Unlock()
			if exited {
				_, exitErr := p.result(nil)
				return errors.Join(ErrUnexpectedExit, exitErr)
			}
			return ctx.Err()
		}
		select {
		case <-p.done:
			_, exitErr := p.result(nil)
			return errors.Join(ErrUnexpectedExit, exitErr)
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

// Stop requests SIGTERM once, waits up to ShutdownTimeout, then escalates to
// SIGKILL and waits up to another ShutdownTimeout. The caller's context can
// shorten either wait. A failed kill returns immediately. A successful signal
// does not imply exit: Exited and ResourcesReleased describe the observed state.
// Pending processes remain owned and reaped asynchronously. Repeated Stop calls
// retry failed kills and cleanup, never Wait or signals after observed exit.
// Cleanup runs once per attempt and can outlive this call's bounded wait.
func (p *Process) Stop(ctx context.Context) (Exit, error) {
	grace, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	p.mu.Lock()
	var signalErr error
	if !p.stopping && !p.exited {
		signalErr = p.child.Signal(syscall.SIGTERM)
		if signalErr == nil {
			p.stopping = true
		}
	}
	p.mu.Unlock()
	select {
	case <-p.done:
		exit, err := p.recoverResources(grace)
		return exit, errors.Join(signalErr, err)
	case <-grace.Done():
	}
	if err := p.force(); err != nil {
		return p.result(errors.Join(signalErr, ctx.Err(), err))
	}
	final, cancelFinal := context.WithTimeout(ctx, p.timeout)
	defer cancelFinal()
	select {
	case <-p.done:
		exit, err := p.recoverResources(final)
		return exit, errors.Join(signalErr, err)
	case <-final.Done():
		return p.result(errors.Join(signalErr, final.Err()))
	}
}

func (p *Process) force() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited || p.forced {
		return nil
	}
	kill := p.killProcess
	if kill == nil {
		kill = p.child.Kill
	}
	err := kill()
	if err == nil {
		p.forced = true
	}
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
