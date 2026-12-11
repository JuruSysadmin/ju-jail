package sandbox

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"runner/internal/jailer"
)

const sandboxHostMemory = 512 << 20

func admissionSpec(id string) Spec {
	hash := strings.Repeat("a", 64)
	return Spec{
		ID: id, UID: 1, GID: 1, BaseDir: "/work", Firecracker: "/bin/firecracker", Jailer: "/bin/jailer",
		Kernel: "/guest/vmlinux", RootFS: "/guest/disk", VMMTimeout: time.Second, BootTimeout: time.Second,
		ShutdownTimeout: time.Second,
		Profile:         Profile{cpus: 1, memory: 256, kernel: digest{hash, 1}, rootFS: digest{hash, 1 << 30}, vmm: hash, jailer: hash},
		Resources:       jailer.ResourceLimits{CPUQuota: time.Second, CPUPeriod: time.Second, MemoryBytes: sandboxHostMemory, TaskLimit: 64},
	}
}

func admissionManager(capacity Capacity, launch launchSandbox) *Manager {
	capacity.DefaultTTL, capacity.MaxTTL = time.Minute, 2*time.Minute
	return newManager("/sys/fs/cgroup/test.service", capacity, launch)
}

func oneSandbox() Capacity {
	return Capacity{MaxSandboxes: 1, CPUMillicores: 1000, HostMemoryBytes: sandboxHostMemory}
}

func requireDenial(t *testing.T, m *Manager, spec Spec, resource string) {
	t.Helper()
	s, _, err := m.Start(t.Context(), spec)
	var denied *CapacityError
	if s != nil || !errors.As(err, &denied) || denied.Resource != resource {
		t.Fatalf("expected %s capacity denial, got %v", resource, err)
	}
}

func TestAdmissionRejectsExcessBeforeProvisioning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		capacity  Capacity
		dimension string
	}{
		{"slots", oneSandbox(), "sandboxes"},
		{"CPU", Capacity{MaxSandboxes: 2, CPUMillicores: 1999, HostMemoryBytes: 2 * sandboxHostMemory}, "CPU"},
		{"memory", Capacity{MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2*sandboxHostMemory - 1}, "host memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				provisioning, resume := make(chan struct{}), make(chan struct{})
				complete := make(chan error, 1)
				failed := errors.New("controlled provisioning failure")
				m := admissionManager(tc.capacity, func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, _ func()) (*Sandbox, Evidence, error) {
					if spec.ID == "first" {
						close(provisioning)
						<-resume
					}
					return nil, Evidence{}, failed
				})
				go func() {
					_, _, err := m.Start(t.Context(), admissionSpec("first"))
					complete <- err
				}()
				<-provisioning
				requireDenial(t, m, admissionSpec("second"), tc.dimension)
				if _, _, err := m.Start(t.Context(), admissionSpec("first")); !errors.Is(err, ErrSandboxExists) {
					t.Errorf("duplicate ID: %v", err)
				}
				close(resume)
				if err := <-complete; !errors.Is(err, failed) {
					t.Fatalf("first startup: %v", err)
				}
				if _, _, err := m.Start(t.Context(), admissionSpec("second")); !errors.Is(err, failed) {
					t.Fatalf("reservation after failed startup: %v", err)
				}
			})
		})
	}
}

func TestAdmissionIntegerAccounting(t *testing.T) {
	limits := admissionSpec("limits").Resources
	limits.CPUQuota, limits.CPUPeriod = time.Millisecond, 3*time.Millisecond
	charge, err := chargeFor(limits)
	if err != nil || charge.cpu != 334 || charge.memory != sandboxHostMemory {
		t.Fatalf("incorrect CPU rounding or memory charge: %+v, %v", charge, err)
	}
	for _, resource := range []string{"CPU", "memory"} {
		t.Run(resource, func(t *testing.T) {
			m := admissionManager(Capacity{MaxSandboxes: 2, CPUMillicores: math.MaxUint64, HostMemoryBytes: math.MaxUint64}, nil)
			r, err := m.reserve(t.Context(), "first", resourceCharge{cpu: math.MaxUint64 - 1, memory: math.MaxUint64 - 1}, time.Minute, false)
			if err != nil {
				t.Fatal(err)
			}
			charge := resourceCharge{cpu: 1, memory: 2}
			if resource == "CPU" {
				charge = resourceCharge{cpu: 2, memory: 1}
			}
			_, err = m.reserve(t.Context(), "second", charge, time.Minute, false)
			var denied *CapacityError
			if !errors.As(err, &denied) {
				t.Fatalf("ledger overflowed: %v", err)
			}
			m.finishProvision(r, nil)
			if m.used != (resourceCharge{}) {
				t.Fatalf("unbalanced ledger: %+v", m.used)
			}
		})
	}
}

func TestAdmissionStartupCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelAfter time.Duration
		want        error
	}{
		{"TTL", 2 * time.Second, ErrTTLExpired},
		{"caller deadline", time.Second / 2, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := admissionManager(oneSandbox(), func(ctx context.Context, _ Spec, _ jailer.ResourcePolicy, _ func()) (*Sandbox, Evidence, error) {
					<-ctx.Done()
					return nil, Evidence{}, ctx.Err()
				})
				spec := admissionSpec("startup")
				spec.TTL = time.Second
				ctx, cancel := context.WithTimeout(t.Context(), tc.cancelAfter)
				defer cancel()
				before := time.Now()
				h, _, err := m.Start(ctx, spec)
				if h != nil || !errors.Is(err, tc.want) || time.Since(before) != min(spec.TTL, tc.cancelAfter) {
					t.Fatalf("unexpected startup cancellation after %v: %v", time.Since(before), err)
				}
				if len(m.entries) != 0 {
					t.Fatal("released startup still reserved capacity")
				}
			})
		})
	}
}

type expiryProcess struct {
	done                  chan struct{}
	released              chan struct{}
	stopStarted           chan struct{}
	allowRelease          chan struct{}
	notify                func()
	stopOnce, releaseOnce sync.Once
}

func expiryHandle(spec Spec, notify func()) (*Sandbox, *expiryProcess) {
	p := &expiryProcess{
		done: make(chan struct{}), released: make(chan struct{}), stopStarted: make(chan struct{}),
		allowRelease: make(chan struct{}), notify: notify,
	}
	return &Sandbox{process: p, shutdownTimeout: spec.ShutdownTimeout, stopGate: make(chan struct{}, 1)}, p
}

func (p *expiryProcess) Done() <-chan struct{} { return p.done }

func (p *expiryProcess) Wait(ctx context.Context) (jailer.Exit, error) {
	select {
	case <-p.released:
		return jailer.Exit{Exited: true, ResourcesReleased: true, Code: 23}, nil
	case <-ctx.Done():
		select {
		case <-p.done:
			return jailer.Exit{Exited: true, Code: 23}, ctx.Err()
		default:
			return jailer.Exit{}, ctx.Err()
		}
	}
}

func (p *expiryProcess) Stop(ctx context.Context) (jailer.Exit, error) {
	p.stopOnce.Do(func() { close(p.done); close(p.stopStarted) })
	select {
	case <-p.allowRelease:
		p.completeCleanup()
	case <-ctx.Done():
	}
	return p.Wait(ctx)
}

func (p *expiryProcess) completeCleanup() {
	p.releaseOnce.Do(func() { p.notify(); close(p.released) })
}

func TestAdmissionExpiryRetainsPendingCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p *expiryProcess
		m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
			s, process := expiryHandle(spec, release)
			p = process
			return s, Evidence{}, nil
		})
		spec := admissionSpec("expiring")
		spec.TTL = time.Second
		ctx, cancel := context.WithCancel(t.Context())
		h, _, err := m.Start(ctx, spec)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		<-p.stopStarted
		stop, deadline := context.WithTimeout(t.Context(), time.Millisecond)
		defer deadline()
		if exit, err := h.Stop(stop); exit.Released || !exit.Reaped || exit.Code != 23 || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("concurrent Stop did not preserve exit and deadline: %+v, %v", exit, err)
		}
		// Move the virtual clock beyond the one automatic Stop deadline.
		finished, finish := context.WithTimeout(t.Context(), 2*time.Second)
		defer finish()
		<-finished.Done()
		synctest.Wait()
		requireDenial(t, m, admissionSpec("next"), "sandboxes")
		assertOwned(t, m, spec.ID, h)
		if h.expirationErr == nil {
			t.Fatal("expiry failed to record the cleanup timeout")
		}
		close(p.allowRelease)
		if exit, err := h.Stop(t.Context()); err != nil || !exit.Released || !exit.Reaped || exit.Code != 23 {
			t.Fatalf("cleanup retry did not preserve exit: %+v, %v", exit, err)
		}
		next, _, err := m.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		close(p.allowRelease)
		if exit, err := next.Stop(t.Context()); err != nil || !exit.Released {
			t.Fatalf("new sandbox: %+v, %v", exit, err)
		}
	})
}

func TestAdmissionStartupErrorRetainsHandleAndCreditsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("provisioning failed with pending cleanup")
		var process *expiryProcess
		m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
			h, p := expiryHandle(spec, release)
			process = p
			return h, Evidence{}, failure
		})
		spec := admissionSpec("reuse")
		h, _, err := m.Start(t.Context(), spec)
		first := process
		if h == nil || !errors.Is(err, failure) {
			t.Fatalf("startup error lost the cleanup handle: %v", err)
		}
		assertOwned(t, m, spec.ID, h)
		requireDenial(t, m, admissionSpec("next"), "sandboxes")
		// Model a supervisor cleanup completing asynchronously without a waiter.
		first.completeCleanup()
		if _, ok := m.Lookup(spec.ID); ok {
			t.Fatal("released handle stayed indexed")
		}
		_, _, err = m.Start(t.Context(), spec)
		if !errors.Is(err, failure) {
			t.Fatalf("new sandbox was not admitted: %v", err)
		}
		first.notify()
		requireDenial(t, m, admissionSpec("next"), "sandboxes")
		process.completeCleanup()
		after, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		<-after.Done()
		synctest.Wait()
		select {
		case <-first.stopStarted:
			t.Fatal("expiry ran after completed cleanup")
		case <-process.stopStarted:
			t.Fatal("expiry ran after the second cleanup")
		default:
		}
	})
}

func TestAdmissionExpiryReturnsCapacityWithoutConsumerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var process *expiryProcess
		m := admissionManager(oneSandbox(), func(ctx context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
			boot, cancel := context.WithTimeout(ctx, spec.TTL/2)
			defer cancel()
			<-boot.Done()
			h, p := expiryHandle(spec, release)
			process = p
			close(p.allowRelease)
			return h, Evidence{}, nil
		})
		spec := admissionSpec("expiring")
		spec.TTL = time.Second
		start := time.Now()
		h, _, err := m.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		<-process.released
		if time.Since(start) != spec.TTL {
			t.Fatalf("TTL measured from wrong instant: %v", time.Since(start))
		}
		exit, err := h.Wait(t.Context())
		if err != nil || !exit.Released || !exit.Reaped || exit.Code != 23 {
			t.Fatalf("expiry result: %+v, %v", exit, err)
		}
		next, _, err := m.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		if exit, err := next.Stop(t.Context()); err != nil || !exit.Released {
			t.Fatalf("subsequent sandbox: %+v, %v", exit, err)
		}
	})
}

func TestInvalidAdmissionDoesNotReserveCapacity(t *testing.T) {
	m := admissionManager(oneSandbox(), nil)
	for _, alter := range []func(*Spec){
		func(s *Spec) { s.TTL = -time.Second },
		func(s *Spec) { s.TTL = 3 * time.Minute },
		func(s *Spec) { s.Resources.MemoryBytes = 256 << 20 },
		func(s *Spec) { s.Resources.CPUPeriod = 0 },
	} {
		spec := admissionSpec("invalid")
		alter(&spec)
		if _, _, err := m.Start(t.Context(), spec); err == nil || len(m.entries) != 0 {
			t.Fatalf("invalid spec reached admission: %v", err)
		}
	}
}

func assertOwned(t *testing.T, m *Manager, id string, h *Sandbox) {
	t.Helper()
	if owned, ok := m.Lookup(id); !ok || owned != h {
		t.Fatalf("manager lost pending sandbox %q", id)
	}
}

func TestAdmissionConcurrentStartsReserveExactlyOneSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		provisioning := make(chan string, 2)
		m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
			provisioning <- spec.ID
			<-resume
			h, p := expiryHandle(spec, release)
			close(p.allowRelease)
			return h, Evidence{}, nil
		})
		type result struct {
			s   *Sandbox
			err error
		}
		results := make(chan result, 2)
		for _, id := range []string{"first", "second"} {
			go func() {
				h, _, err := m.Start(t.Context(), admissionSpec(id))
				results <- result{h, err}
			}()
		}
		synctest.Wait()
		close(resume)
		rejected, admitted := <-results, <-results
		var denied *CapacityError
		if !errors.As(rejected.err, &denied) || rejected.s != nil || admitted.err != nil || admitted.s == nil || len(provisioning) != 1 {
			t.Fatalf("expected a single admission: rejected=%v, admitted=%v, launched=%d", rejected.err, admitted.err, len(provisioning))
		}
		if exit, err := admitted.s.Stop(t.Context()); err != nil || !exit.Released {
			t.Fatalf("admitted sandbox cleanup: %+v, %v", exit, err)
		}
	})
}

func TestAdmissionKeepsIDUntilProvisioningUnwindsAfterReap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cleaned := make(chan struct{})
		resume := make(chan struct{})
		complete := make(chan error, 1)
		m := admissionManager(oneSandbox(), func(_ context.Context, _ Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
			release()
			close(cleaned)
			<-resume
			return nil, Evidence{}, jailer.ErrUnexpectedExit
		})
		spec := admissionSpec("reuse")
		go func() {
			_, _, err := m.Start(t.Context(), spec)
			complete <- err
		}()
		<-cleaned
		if _, _, err := m.Start(t.Context(), spec); !errors.Is(err, ErrSandboxExists) {
			t.Errorf("ID could be reused while startup still owns the socket path: %v", err)
		}
		requireDenial(t, m, admissionSpec("another"), "sandboxes")
		close(resume)
		if err := <-complete; !errors.Is(err, jailer.ErrUnexpectedExit) {
			t.Fatal(err)
		}
		if len(m.entries) != 0 {
			t.Fatal("completed rollback kept the reservation")
		}
	})
}

func TestAdmissionKeepsIDWhileGuestShutdownRequestUnwinds(t *testing.T) {
	var p *expiryProcess
	m := admissionManager(oneSandbox(), func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
		s, process := expiryHandle(spec, release)
		p = process
		return s, Evidence{}, nil
	})
	spec := admissionSpec("same-id")
	h, _, err := m.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	endRequest := h.holdGuestRequest()
	if endRequest == nil {
		t.Fatal("live sandbox could not hold its socket for shutdown")
	}
	p.completeCleanup()
	if _, _, err := m.Start(t.Context(), spec); !errors.Is(err, ErrSandboxExists) {
		t.Errorf("admission while previous guest request is active: %v", err)
	}
	endRequest()
	if h.holdGuestRequest() != nil {
		t.Fatal("released handle could open the instance socket")
	}
	if _, _, err := m.Start(t.Context(), spec); err != nil {
		t.Fatalf("ID is still reserved after the request and cleanup completed: %v", err)
	}
	p.completeCleanup()
}
