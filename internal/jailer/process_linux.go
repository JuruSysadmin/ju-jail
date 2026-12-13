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
	"runner/internal/guestnet"
)

// Start delivers ownership after readiness. On failure it rolls back. A non-nil
// Process alongside an error retains pending exit or cleanup: keep that handle,
// observe Wait, and retry Stop after addressing the reported error.
func Start(ctx context.Context, c Config) (*Process, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := c.withSocketGeneration()
	if err != nil {
		return nil, fmt.Errorf("allocate socket generation: %w", err)
	}
	client, err := firecracker.NewClient(c.SocketPath(), c.StartupTimeout, min(c.StartupTimeout, 250*time.Millisecond))
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	p, group, err := prepareProcess(ctx, &c)
	if err != nil {
		if p == nil {
			return nil, err
		}
		return noChild(ctx, p, err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.StartupTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return noChild(ctx, p, err)
	}
	// Startup cancellation is handled by readiness and rollback. Only the supervisor signals the child.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), c.JailerPath, c.args()...) // #nosec G204 -- validated operator-owned executable and fixed jailer argv.
	cmd.Stderr = os.Stderr
	cmd.Stdout = c.Console
	cmd.WaitDelay = c.ShutdownTimeout
	// Terminal signals belong to the foreground owner. The supervisor
	// signals its child explicitly after the owner's cancellation.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := startChild(cmd, group); err != nil {
		return noChild(ctx, p, err)
	}
	p.child = cmd.Process
	p.killProcess = cmd.Process.Kill
	go p.reap(cmd)
	if err := p.ready(ctx, client); err != nil {
		return rollback(ctx, p, err)
	}
	if group != nil {
		if err := group.verifyVMM(cmd.Process.Pid, c.Resources.limits); err != nil {
			return rollback(ctx, p, fmt.Errorf("verify cgroup before handing off VMM: %w", err))
		}
	}
	if err := ctx.Err(); err != nil {
		return rollback(ctx, p, err)
	}
	return p, nil
}

func startChild(cmd *exec.Cmd, group *cgroup) error {
	if group == nil {
		return cmd.Start()
	}
	dir, err := group.leaf.Open(".")
	if err != nil {
		return fmt.Errorf("open jailer cgroup for launch: %w", err)
	}
	// Atomic placement keeps the jailer in its leaf even if the supervisor
	// dies before the jailer can write its own PID to cgroup.procs.
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(dir.Fd()) // #nosec G115 -- os.File returns an open Linux file descriptor.
	err = cmd.Start()
	// A successful Start always transfers the child to the reaper.
	_ = dir.Close()
	return err
}

func prepareProcess(ctx context.Context, c *Config) (*Process, *cgroup, error) {
	w, err := reserve(*c)
	if w.base == nil {
		return nil, nil, fmt.Errorf("reserve workspace: %w", err)
	}
	p := &Process{
		apiSocket: c.SocketPath(), guestSocket: c.guestSocketPath(),
		timeout:   c.ShutdownTimeout,
		done:      make(chan struct{}),
		exit:      Exit{Code: -1},
		release:   w.release(),
		onRelease: c.OnRelease,
	}
	if err != nil {
		return p, nil, fmt.Errorf("identify reserved workspace: %w", err)
	}
	var group *cgroup
	if c.Resources.root != "" {
		group, err = reserveCgroup(ctx, c.Resources, c.ID)
		if group != nil {
			p.release = group.releaseBefore(p.release)
		}
		if err != nil {
			return p, nil, fmt.Errorf("prepare resource limits: %w", err)
		}
	}
	if err := prepareGuest(ctx, *c, w); err != nil {
		return p, nil, fmt.Errorf("prepare jailed files: %w", err)
	}
	if c.Network != nil {
		if err := prepareNetwork(ctx, c, p, w); err != nil {
			return p, group, err
		}
	}
	return p, group, nil
}

func prepareNetwork(ctx context.Context, c *Config, p *Process, w workspace) error {
	root, err := w.base.OpenRoot(w.id)
	if err != nil {
		return fmt.Errorf("open workspace for guest network: %w", err)
	}
	network, err := guestnet.Prepare(ctx, *c.Network, c.UID, c.GID, root)
	err = errors.Join(err, root.Close())
	if network != nil {
		previous := p.release
		p.release = func() error {
			if err := network.Release(); err != nil {
				return err
			}
			return previous()
		}
		c.netNSPath = network.NamespacePath()
	}
	if err != nil {
		return fmt.Errorf("prepare guest network: %w", err)
	}
	return nil
}

func prepareGuest(ctx context.Context, c Config, w workspace) error {
	if c.PrepareGuest == nil {
		return nil
	}
	path := c.guestRoot()
	if err := w.base.MkdirAll(path, 0o755); err != nil {
		return err
	}
	root, err := w.base.OpenRoot(path)
	if err != nil {
		return err
	}
	return errors.Join(c.PrepareGuest(ctx, root), root.Close())
}

func noChild(ctx context.Context, p *Process, err error) (*Process, error) {
	p.mu.Lock()
	p.exited = true
	p.exit.Err = err
	p.beginRelease()
	close(p.done)
	p.mu.Unlock()
	return rollback(ctx, p, nil)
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

// Stop shares one budget across SIGTERM, SIGKILL, reap and cleanup.
// ShutdownTimeout caps the supplied context, which can have an earlier
// deadline. A successful signal does not imply exit.
// Pending processes remain owned and reaped asynchronously. Repeated Stop calls
// retry failed kills and cleanup, never Wait or signals after observed exit.
// Cleanup runs once per attempt and can outlive this call's bounded wait.
func (p *Process) Stop(ctx context.Context) (Exit, error) {
	stop, cancel := context.WithTimeout(ctx, p.timeout)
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
	// Reserve part of the remaining budget to observe SIGKILL and cleanup.
	deadline, _ := stop.Deadline()
	grace, cancelGrace := context.WithTimeout(stop, time.Until(deadline)/2)
	defer cancelGrace()
	select {
	case <-p.done:
		exit, err := p.recoverResources(stop)
		return exit, errors.Join(signalErr, err)
	case <-grace.Done():
	}
	if err := p.force(); err != nil {
		return p.result(errors.Join(signalErr, stop.Err(), err))
	}
	select {
	case <-p.done:
		exit, err := p.recoverResources(stop)
		return exit, errors.Join(signalErr, err)
	case <-stop.Done():
		return p.result(errors.Join(signalErr, stop.Err()))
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
