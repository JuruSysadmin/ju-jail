// Package jailer supervises one foreground jailer and its exec'd VMM.
package jailer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"runner/internal/guestnet"
)

type Config struct {
	ID               string
	JailerPath       string
	FirecrackerPath  string
	BaseDir          string
	UID              uint32
	GID              uint32
	StartupTimeout   time.Duration
	ShutdownTimeout  time.Duration
	socketGeneration string
	netNSPath        string
	// Network is an admitted guest network lease. Nil leaves the VMM offline.
	Network *guestnet.Lease
	// Resources is required for guest boots. The zero policy is used by
	// the low-level, API-only jailer smoke.
	Resources ResourcePolicy
	// PrepareGuest populates the reserved chroot before exec. The root is
	// borrowed for the call. The supervisor owns rollback of its contents.
	PrepareGuest func(context.Context, *os.Root) error
	// Console consumes stdout. The writer must return promptly.
	Console io.Writer
	// OnRelease is called once after all acquired resources are freed.
	// It runs without the Process lock and must return promptly without
	// waiting for this cleanup attempt to finish.
	OnRelease func()
}

var validID = regexp.MustCompile("^[A-Za-z0-9-]{1,64}$")

// ValidateIdentity checks identifiers before a consumer reserves resources.
func ValidateIdentity(id string, uid, gid uint32) error {
	if !validID.MatchString(id) || uid == 0 || gid == 0 || uid == ^uint32(0) || gid == ^uint32(0) {
		return errors.New("invalid jailer ID or unprivileged UID/GID")
	}
	return nil
}

func (c Config) guestRoot() string {
	return filepath.Join(c.ID, filepath.Base(c.FirecrackerPath), c.ID, "root")
}

// SocketPath returns the host endpoint of a successfully started jailer.
func (c Config) SocketPath() string {
	return filepath.Join(c.BaseDir, c.guestRoot(), c.apiSocketName())
}

func (c Config) apiSocketName() string {
	if c.socketGeneration == "" {
		return "api.sock"
	}
	return "a" + c.socketGeneration
}

func (c Config) guestSocketPath() string {
	return filepath.Join(c.BaseDir, c.guestRoot(), "v"+c.socketGeneration)
}

var (
	ErrIncompatibleVersion = errors.New("incompatible Firecracker version")
	ErrUnsupported         = errors.New("jailer requires Linux")
	ErrUnexpectedExit      = errors.New("unexpected process exit")
)

type Exit struct {
	// Exited means the process has been reaped or failed to start.
	Exited bool
	// ResourcesReleased confirms removal of all owned resources and descriptor close.
	ResourcesReleased bool
	Code              int
	WaitErr           error
	Forced            bool
	Requested         bool
	Err               error
}

// Process supervises exit and resource release. Start returns it after readiness
// or alongside an error when rollback leaves ownership pending.
// The supervisor retains workspace and cgroup ownership until cleanup succeeds.
// Call Stop again to retry pending cleanup, including after an error from Start.
type Process struct {
	apiSocket, guestSocket string
	child                  *os.Process
	timeout                time.Duration
	done                   chan struct{}
	mu                     sync.Mutex
	stopping               bool
	exited                 bool
	forced                 bool
	exit                   Exit
	release                func() error
	releaseDone            chan struct{}
	releaseErr             error
	released               bool
	onRelease              func()
	// killProcess permits deterministic failure injection at the OS signal boundary.
	killProcess func() error
}

// SocketPath returns this process generation's Firecracker API endpoint.
func (p *Process) SocketPath() string { return p.apiSocket }

// GuestSocketPath returns the endpoint to configure for this generation's vsock.
func (p *Process) GuestSocketPath() string { return p.guestSocket }

// Done closes when the process is reaped or fails to start. Resource cleanup
// may still be pending; inspect Wait or Stop for its outcome.
func (p *Process) Done() <-chan struct{} { return p.done }

// Wait observes exit and the current cleanup attempt without retrying it.
// Done closes after reap, which can precede resource release. Cancellation
// limits the caller's wait and leaves ownership with the supervisor.
func (p *Process) Wait(ctx context.Context) (Exit, error) {
	select {
	case <-p.done:
	case <-ctx.Done():
		return p.result(ctx.Err())
	}
	p.mu.Lock()
	releaseDone := p.releaseDone
	p.mu.Unlock()
	if releaseDone != nil {
		select {
		case <-releaseDone:
		case <-ctx.Done():
			return p.result(ctx.Err())
		}
	}
	return p.result(nil)
}

func (p *Process) result(operationErr error) (Exit, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := p.exit
	result.Exited = p.exited
	if !p.exited {
		result.Requested = p.stopping
		result.Forced = p.forced
	}
	result.ResourcesReleased = p.released
	result.Err = errors.Join(p.exit.Err, p.releaseErr, operationErr)
	return result, result.Err
}

// Called with mu held. At most one cleanup attempt runs at a time. Failed
// attempts retain the closure owning the workspace and its root descriptor.
func (p *Process) beginRelease() {
	if p.released || p.release == nil {
		return
	}
	if p.releaseDone != nil {
		select {
		case <-p.releaseDone:
		default:
			return
		}
	}
	p.releaseDone = make(chan struct{})
	go p.releaseResources(p.releaseDone)
}

func (p *Process) releaseResources(done chan struct{}) {
	err := p.release()
	// releaseDone stays open until notification and publication finish,
	// so a concurrent Stop cannot start a duplicate cleanup attempt.
	if err == nil && p.onRelease != nil {
		p.onRelease()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseErr = err
	if err == nil {
		p.released = true
		p.release = nil
		p.onRelease = nil
	}
	close(done)
}

func (p *Process) recoverResources(ctx context.Context) (Exit, error) {
	if err := ctx.Err(); err != nil {
		return p.result(err)
	}
	p.mu.Lock()
	p.beginRelease()
	done := p.releaseDone
	p.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return p.result(ctx.Err())
		}
	}
	return p.result(nil)
}
