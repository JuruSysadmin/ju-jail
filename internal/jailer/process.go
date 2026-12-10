// Package jailer supervises one foreground jailer and its exec'd VMM.
package jailer

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"
)

type Config struct {
	ID              string
	JailerPath      string
	FirecrackerPath string
	BaseDir         string
	UID             uint32
	GID             uint32
	StartupTimeout  time.Duration
	ShutdownTimeout time.Duration
}

var (
	ErrIncompatibleVersion = errors.New("incompatible Firecracker version")
	ErrUnsupported         = errors.New("jailer requires Linux")
	ErrUnexpectedExit      = errors.New("unexpected process exit")
)

type Exit struct {
	// Exited means the process has been reaped or failed to start.
	Exited bool
	// ResourcesReleased is true only after workspace removal and descriptor close.
	ResourcesReleased bool
	Code              int
	WaitErr           error
	Forced            bool
	Requested         bool
	Err               error
}

// Process supervises exit and resource release. Start returns it after readiness
// or alongside an error when rollback leaves ownership pending.
// The supervisor retains workspace ownership until cleanup succeeds.
// Call Stop again to retry pending cleanup, including after an error from Start.
type Process struct {
	child       *os.Process
	timeout     time.Duration
	done        chan struct{}
	mu          sync.Mutex
	stopping    bool
	exited      bool
	forced      bool
	exit        Exit
	release     func() error
	releaseDone chan struct{}
	releaseErr  error
	released    bool
	// killProcess permits deterministic failure injection at the OS signal boundary.
	killProcess func() error
}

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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseErr = err
	if err == nil {
		p.released = true
		p.release = nil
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
