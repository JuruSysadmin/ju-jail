package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"runner/internal/firecracker"
	"runner/internal/guestnet"
	"runner/internal/jailer"
)

const bootArgs = "console=ttyS0 8250.nr_uarts=1 reboot=k panic=1 pci=off root=/dev/vda rw systemd.show_status=1 systemd.log_color=0 systemd.unit=multi-user.target"

type Evidence struct {
	// VMMReady measures jailer exec and API discovery, after artifact preparation.
	VMMReady time.Duration
	// Userspace measures from the InstanceStart request to the console marker.
	Userspace                                      time.Duration
	VMMStarted, InstanceStarted, UserspaceObserved bool
	AgentReady                                     bool
	AgentReadyAfterStart, AgentHandshake           time.Duration
}

type Exit struct {
	Stopping, Reaped, CleanupPending, Released bool
	Code                                       int
	Forced                                     bool
}

type supervisedProcess interface {
	Done() <-chan struct{}
	Wait(context.Context) (jailer.Exit, error)
	Stop(context.Context) (jailer.Exit, error)
}

type bootConfigAPI interface {
	ConfigureMachine(context.Context, firecracker.MachineConfig) error
	ConfigureBootSource(context.Context, firecracker.BootSource) error
	ConfigureDrive(context.Context, firecracker.Drive) error
	ConfigureVsock(context.Context, firecracker.VsockConfig) error
	ConfigureNetwork(context.Context, firecracker.NetworkInterface) error
}

type instanceAPI interface {
	bootConfigAPI
	StartInstance(context.Context) error
	DescribeInstance(context.Context) (firecracker.InstanceInfo, error)
}

// Sandbox owns a single foreground instance, including rollback that could
// not finish by its deadline. The caller may observe it or retry Stop.
type Sandbox struct {
	process           supervisedProcess
	client            *firecracker.Client
	stopGate          chan struct{}
	shutdownTimeout   time.Duration
	guestCanStop      bool
	holdGuestRequest  func() func()
	execSocket        string
	guestFiles        bool
	guestStreams      bool
	execDeadline      time.Time
	execMu            sync.Mutex
	execClosing       bool
	execCancel        context.CancelCauseFunc
	released          <-chan struct{}
	shutdownRequested bool // guarded by stopGate
	guestShutdownSent atomic.Bool
	expirationMu      sync.Mutex
	expirationErr     error
}

// Status observes the instance's expiry and whether it still accepts guest work.
// Call after Manager.Start returns the handle.
func (s *Sandbox) Status() (time.Time, bool) {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	select {
	case <-s.process.Done():
		return s.execDeadline, true
	default:
		return s.execDeadline, s.execClosing || !time.Now().Before(s.execDeadline)
	}
}

// start provisions an admitted sandbox. A nil handle means no outstanding
// ownership; otherwise the manager keeps the handle even on failure.
func start(ctx context.Context, spec Spec, policy jailer.ResourcePolicy, released func()) (*Sandbox, Evidence, error) {
	if err := checkWorkspaceMount(spec.BaseDir); err != nil {
		return nil, Evidence{}, err
	}
	if err := verifyExecutables(ctx, spec); err != nil {
		return nil, Evidence{}, err
	}
	stream := &console{observed: make(chan time.Time, 1)}
	var vmmStart time.Time
	cfg := jailer.Config{
		ID: spec.ID, BaseDir: spec.BaseDir, FirecrackerPath: spec.Firecracker, JailerPath: spec.Jailer,
		UID: spec.UID, GID: spec.GID, StartupTimeout: spec.VMMTimeout, ShutdownTimeout: spec.ShutdownTimeout,
		Console: stream, Resources: policy, OnRelease: released, Network: spec.network,
		PrepareGuest: func(ctx context.Context, root *os.Root) error {
			err := spec.prepare(ctx, root)
			vmmStart = time.Now()
			return err
		},
	}
	p, err := jailer.Start(ctx, cfg)
	if p == nil {
		return nil, Evidence{}, err
	}
	s := &Sandbox{process: p, stopGate: make(chan struct{}, 1), shutdownTimeout: spec.ShutdownTimeout}
	if err != nil {
		// jailer.Start already attempted rollback and retained ownership.
		return s, Evidence{}, err
	}
	e := Evidence{VMMStarted: true, VMMReady: time.Since(vmmStart)}
	startup, cancel := context.WithTimeout(ctx, spec.BootTimeout)
	defer cancel()
	s.client, err = firecracker.NewClient(p.SocketPath(), spec.BootTimeout, min(spec.BootTimeout, 5*time.Second))
	if err == nil {
		err = s.boot(startup, spec, stream, &e, p.GuestSocketPath())
		s.client.CloseIdleConnections()
	}
	if err != nil {
		return s.rollback(ctx, e, err)
	}
	s.guestCanStop = true
	return s, e, nil
}

func verifyExecutables(ctx context.Context, spec Spec) error {
	if err := checkArtifact(ctx, spec.Jailer, io.Discard, digest{SHA256: spec.Profile.jailer}); err != nil {
		return err
	}
	return checkArtifact(ctx, spec.Firecracker, io.Discard, digest{SHA256: spec.Profile.vmm})
}

func (s *Sandbox) boot(ctx context.Context, spec Spec, stream *console, e *Evidence, socket string) error {
	since, err := provision(ctx, s.client, spec, filepath.Base(socket), stream, e)
	if err != nil {
		return err
	}
	e.Userspace, err = awaitUserspace(ctx, stream.observed, s.process.Done(), since)
	e.UserspaceObserved = err == nil
	if err != nil || !spec.Profile.agent {
		return err
	}
	e.AgentHandshake, err = awaitAgent(ctx, socket, s.process.Done())
	if err == nil {
		e.AgentReady = true
		if spec.Profile.agentExec {
			s.execSocket = socket
			s.guestFiles = spec.Profile.agentFiles
			s.guestStreams = spec.Profile.agentStreams
		}
		e.AgentReadyAfterStart = time.Since(since)
	}
	return err
}

func provision(ctx context.Context, api instanceAPI, spec Spec, guestSocket string, stream *console, e *Evidence) (time.Time, error) {
	if err := configureInstance(ctx, api, spec, guestSocket); err != nil {
		return time.Time{}, err
	}
	since := time.Now()
	stream.armed.Store(true)
	if err := api.StartInstance(ctx); err != nil {
		return time.Time{}, err
	}
	e.InstanceStarted = true
	info, err := api.DescribeInstance(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if info.State != firecracker.InstanceRunning || info.ID != spec.ID {
		return time.Time{}, fmt.Errorf("unexpected instance identity/state: %q %q", info.ID, info.State)
	}
	return since, nil
}

func configureInstance(ctx context.Context, api bootConfigAPI, spec Spec, guestSocket string) error {
	machine := firecracker.MachineConfig{VCPUCount: spec.Profile.cpus, MemSizeMiB: spec.Profile.memory}
	if err := api.ConfigureMachine(ctx, machine); err != nil {
		return err
	}
	if spec.network != nil {
		if err := api.ConfigureNetwork(ctx, firecracker.NetworkInterface{ID: "eth0", HostDev: guestnet.TAPName, GuestMAC: guestnet.MAC}); err != nil {
			return err
		}
	}
	args, kernel := bootArgs, "/"+kernelName
	if spec.network != nil {
		args += spec.network.BootArgs()
	}
	if err := api.ConfigureBootSource(ctx, firecracker.BootSource{KernelImagePath: kernel, BootArgs: &args}); err != nil {
		return err
	}
	path, readOnly := "/"+diskName, false
	if err := api.ConfigureDrive(ctx, firecracker.Drive{ID: "rootfs", IsRootDevice: true, PathOnHost: &path, IsReadOnly: &readOnly}); err != nil {
		return err
	}
	if spec.Profile.agent {
		cfg := firecracker.VsockConfig{GuestCID: 3, UDSPath: "/" + guestSocket}
		if err := api.ConfigureVsock(ctx, cfg); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sandbox) rollback(ctx context.Context, e Evidence, err error) (*Sandbox, Evidence, error) {
	if errors.Is(err, firecracker.ErrOutcomeUnknown) {
		err = fmt.Errorf("uncertain VMM mutation; stopping instance without replay: %w", err)
	}
	// Startup cancellation cannot prevent rollback. Stop supplies its own
	// shutdown deadline and retains ownership if rollback is incomplete.
	exit, stopErr := s.Stop(context.WithoutCancel(ctx))
	if exit.Released {
		return nil, e, errors.Join(err, stopErr)
	}
	return s, e, errors.Join(err, stopErr)
}

// Wait observes the process exit and complete release of sandbox ownership.
func (s *Sandbox) Wait(ctx context.Context) (Exit, error) {
	exit, err := s.process.Wait(ctx)
	exit, err = s.observeRelease(ctx, exit, err)
	if !exit.ResourcesReleased {
		s.expirationMu.Lock()
		err = errors.Join(err, s.expirationErr)
		s.expirationMu.Unlock()
	}
	return outcome(exit, exit.Requested || s.guestShutdownSent.Load()), err
}

func (s *Sandbox) expirationStop() {
	// Expiry initiates a new shutdown operation with its own bounded
	// context. The request context may have ended long before expiry.
	ctx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout)
	defer cancel()
	exit, err := s.Stop(ctx)
	if err != nil && !exit.Released {
		s.expirationMu.Lock()
		s.expirationErr = fmt.Errorf("automatic sandbox expiry: %w", err)
		s.expirationMu.Unlock()
	}
}

// Stop bounds the caller's entire wait by ShutdownTimeout or an earlier
// caller deadline, including time spent waiting for another Stop. The
// supervisor retains ownership until reap and cleanup are complete.
func (s *Sandbox) Stop(ctx context.Context) (Exit, error) {
	ctx, cancel := context.WithTimeout(ctx, s.shutdownTimeout)
	defer cancel()
	select {
	case s.stopGate <- struct{}{}:
		defer func() { <-s.stopGate }()
	case <-ctx.Done():
		exit, err := s.Wait(ctx)
		return exit, errors.Join(err, ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		exit, waitErr := s.Wait(ctx)
		return exit, errors.Join(waitErr, err)
	}
	s.closeExec()
	var guestErr error
	if s.guestCanStop && !s.shutdownRequested {
		s.shutdownRequested = true
		if exit, done, err := s.stopGuest(ctx); done {
			exit, err = s.observeRelease(ctx, exit, err)
			return outcome(exit, true), err
		} else {
			guestErr = err
		}
	}
	exit, err := s.process.Stop(ctx)
	exit, err = s.observeRelease(ctx, exit, err)
	return outcome(exit, true), errors.Join(guestErr, err)
}

func (s *Sandbox) stopGuest(ctx context.Context) (jailer.Exit, bool, error) {
	select {
	case <-s.process.Done():
		// Stop on the supervisor observes or retries pending cleanup within
		// the time remaining. There is no guest left to signal or wait for.
		return jailer.Exit{}, false, nil
	default:
	}
	// Keep half of the remaining budget for supervisor termination and reap.
	deadline, _ := ctx.Deadline() // Stop always supplies a deadline.
	grace, cancel := context.WithTimeout(ctx, time.Until(deadline)/2)
	defer cancel()
	err := s.requestGuestShutdown(grace)
	if err != nil {
		return jailer.Exit{}, false, err
	}
	exit, err := s.process.Wait(grace)
	if exit.ResourcesReleased {
		return exit, true, err
	}
	if exit.Exited && !errors.Is(err, context.DeadlineExceeded) {
		return exit, exit.ResourcesReleased, err
	}
	return exit, false, nil
}

func (s *Sandbox) requestGuestShutdown(ctx context.Context) error {
	if s.holdGuestRequest != nil {
		release := s.holdGuestRequest()
		if release == nil {
			// The supervisor has already completed cleanup. Stop will
			// observe its result without opening an old instance socket.
			return nil
		}
		defer release()
	}
	err := s.client.SendCtrlAltDel(ctx)
	s.client.CloseIdleConnections()
	if err == nil {
		s.guestShutdownSent.Store(true)
	}
	return err
}

// The supervisor may finish cleanup while a guest operation still owns
// access to an instance socket. Report final release only after the
// Manager returns the reservation.
func (s *Sandbox) observeRelease(ctx context.Context, exit jailer.Exit, err error) (jailer.Exit, error) {
	if exit.ResourcesReleased && s.released != nil {
		select {
		case <-s.released:
		default:
			select {
			case <-s.released:
			case <-ctx.Done():
				exit.ResourcesReleased = false
				return exit, errors.Join(err, ctx.Err())
			}
		}
	}
	return exit, s.exitError(ctx, exit, err)
}

func (s *Sandbox) exitError(ctx context.Context, exit jailer.Exit, err error) error {
	// An acknowledged guest shutdown can exit cleanly without a host signal.
	// Suppress only the supervisor's unsolicited-exit classification.
	if s.guestShutdownSent.Load() && exit.ResourcesReleased && exit.Code == 0 &&
		exit.WaitErr == nil && ctx.Err() == nil && errors.Is(err, jailer.ErrUnexpectedExit) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

func outcome(exit jailer.Exit, stopping bool) Exit {
	return Exit{
		Stopping: stopping && !exit.Exited, Reaped: exit.Exited,
		CleanupPending: exit.Exited && !exit.ResourcesReleased,
		Released:       exit.ResourcesReleased, Code: exit.Code, Forced: exit.Forced,
	}
}
