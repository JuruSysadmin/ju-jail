package sandbox

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"runner/internal/guestnet"
	"runner/internal/jailer"
)

func TestNetworkLeaseRetainedUntilReleased(t *testing.T) {
	synctest.Test(t, checkNetworkLeaseOwnership)
}

func checkNetworkLeaseOwnership(t *testing.T) {
	t.Helper()
	capacity := Capacity{
		MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory,
		Network: &NetworkConfig{Pool: netip.MustParsePrefix("10.211.0.0/29"), Uplink: "test-uplink"},
	}
	first := admissionSpec("network-first")
	first.Profile.agentNetwork = true
	first.Egress = &EgressPolicy{
		Allow: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")},
		DNS:   netip.MustParseAddr("1.1.1.1"),
	}
	first.TTL = time.Second
	second := first
	second.ID = "network-second"
	var process *expiryProcess
	m := admissionManager(capacity, func(_ context.Context, spec Spec, _ jailer.ResourcePolicy, release func()) (*Sandbox, Evidence, error) {
		if spec.network == nil || spec.network.Block != capacity.Network.Pool {
			t.Errorf("incorrect network reservation: %+v", spec.network)
		}
		s, p := expiryHandle(spec, release)
		process = p
		return s, Evidence{}, nil
	})
	s, _, err := m.Start(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	p := process
	<-p.stopStarted // TTL initiates a stop and reaps, but cleanup is blocked.
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if exit, err := s.Stop(ctx); exit.Released || !exit.Reaped || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out Stop returned %+v, %v", exit, err)
	}
	requireDenial(t, m, second, "network addresses")
	assertOwned(t, m, first.ID, s)
	close(p.allowRelease)
	if exit, err := s.Stop(t.Context()); err != nil || !exit.Released {
		t.Fatalf("network cleanup retry: %+v, %v", exit, err)
	}
	reused, _, err := m.Start(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	close(process.allowRelease)
	if exit, err := reused.Stop(t.Context()); err != nil || !exit.Released {
		t.Fatalf("reused ID and network lease: %+v, %v", exit, err)
	}
}

func TestNetworkAttachIsExplicitAndPrecedesBoot(t *testing.T) {
	spec := admissionSpec("network-profile")
	spec.Profile.agent = true
	api := &scriptedAPI{}
	if err := configureInstance(t.Context(), api, spec, "v0000001"); err != nil || !slices.Equal(api.calls, []string{"machine", "kernel", "disk", "vsock"}) {
		t.Fatalf("offline configuration: %v, %v", api.calls, err)
	}
	spec.network = &guestnet.Lease{
		Block:  netip.MustParsePrefix("10.211.0.0/29"),
		Policy: EgressPolicy{DNS: netip.MustParseAddr("1.1.1.1")},
	}
	api = &scriptedAPI{}
	if err := configureInstance(t.Context(), api, spec, "v0000001"); err != nil ||
		!slices.Equal(api.calls, []string{"machine", "network", "kernel", "disk", "vsock"}) {
		t.Fatalf("network configuration: %v, %v", api.calls, err)
	}
}
