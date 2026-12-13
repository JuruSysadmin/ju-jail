package sandbox

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"testing/synctest"

	"runner/internal/jailer"
)

func TestAdmissionUnderConcurrentLoad(t *testing.T) {
	const slots = 6
	for _, tc := range []struct {
		resource string
		capacity Capacity
	}{
		{"sandboxes", Capacity{MaxSandboxes: slots, CPUMillicores: 2 * slots * 1000, HostMemoryBytes: 2 * slots * sandboxHostMemory}},
		{"CPU", Capacity{MaxSandboxes: 2 * slots, CPUMillicores: slots * 1000, HostMemoryBytes: 2 * slots * sandboxHostMemory}},
		{"host memory", Capacity{MaxSandboxes: 2 * slots, CPUMillicores: 2 * slots * 1000, HostMemoryBytes: slots * sandboxHostMemory}},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fail := make(chan error)
				m := admissionManager(tc.capacity, func(ctx context.Context, _ Spec, _ jailer.ResourcePolicy, _ func()) (*Sandbox, Evidence, error) {
					select {
					case err := <-fail:
						return nil, Evidence{}, err
					case <-ctx.Done():
						return nil, Evidence{}, ctx.Err()
					}
				})
				runAdmissionLoadWave(t, m, tc.resource, slots, context.Canceled, func(cancel context.CancelFunc) { cancel() })
				failure := errors.New("controlled provisioning failure")
				runAdmissionLoadWave(t, m, tc.resource, slots, failure, func(context.CancelFunc) {
					for range slots {
						fail <- failure
					}
				})
			})
		})
	}
}

func runAdmissionLoadWave(t *testing.T, m *Manager, resource string, slots int, want error, release func(context.CancelFunc)) {
	t.Helper()
	const callers = 48
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := make(chan error, callers)
	for i := range callers {
		go func() {
			_, _, err := m.Start(ctx, admissionSpec("vm-"+strconv.Itoa(i)))
			results <- err
		}()
	}
	// Hold every admitted start until all excess callers have received a denial.
	synctest.Wait()
	if got := len(results); got != callers-slots {
		t.Fatalf("expected %d denied callers while provisioning was blocked, got %d", callers-slots, got)
	}
	release(cancel)
	denied, admitted := 0, 0
	for range callers {
		err := <-results
		var capacity *CapacityError
		switch {
		case errors.As(err, &capacity) && capacity.Resource == resource:
			denied++
		case errors.Is(err, want):
			admitted++
		default:
			t.Errorf("unexpected provisioning result: %v", err)
		}
	}
	if admitted != slots || denied != callers-slots || len(m.entries) != 0 || m.used != (resourceCharge{}) {
		t.Fatalf("admitted=%d denied=%d remaining=%d charged=%+v", admitted, denied, len(m.entries), m.used)
	}
}
