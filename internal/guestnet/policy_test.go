package guestnet

import (
	"net/netip"
	"strings"
	"testing"
)

func TestNetworkPolicyAndLease(t *testing.T) {
	host := HostConfig{Pool: netip.MustParsePrefix("10.22.8.0/23"), Uplink: "eth0"}
	policy := Policy{DNS: netip.MustParseAddr("1.1.1.1"), Allow: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}
	lease := Lease{Host: host, Policy: policy, Block: host.Block(33)}
	if err := lease.validate(); err != nil {
		t.Fatal(err)
	}
	if host.Blocks() != 64 || lease.Block.String() != "10.22.9.8/29" {
		t.Fatalf("lease allocator returned %s from %d blocks", lease.Block, host.Blocks())
	}
	if args := lease.BootArgs(); !strings.Contains(args, " ip=10.22.9.10::10.22.9.9:255.255.255.252::eth0:off:1.1.1.1 ipv6.disable=1") {
		t.Fatalf("unexpected boot parameters %q", args)
	}
	for _, addr := range []string{"169.254.169.254", "168.63.129.16", "::1", "192.168.1.1", "100.100.100.200"} {
		policy.DNS = netip.MustParseAddr(addr)
		if err := policy.Validate(host); err == nil {
			t.Errorf("accepted protected resolver %s", addr)
		}
	}
	policy.DNS = netip.MustParseAddr("1.1.1.1")
	policy.Allow = nil
	if err := policy.Validate(host); err == nil {
		t.Fatal("accepted implicit network access")
	}
}
