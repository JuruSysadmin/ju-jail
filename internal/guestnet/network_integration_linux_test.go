//go:build network_integration

package guestnet

import (
	"errors"
	"net/netip"
	"os"
	"testing"

	"github.com/google/nftables"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

func TestIsolatedNetworkResources(t *testing.T) {
	if os.Getenv("JU_JAIL_NETWORK_TEST") != "1" {
		t.Skip("requires an externally isolated network namespace with CAP_NET_ADMIN")
	}
	links, err := netlink.LinkList()
	if err != nil || len(links) != 1 || links[0].Attrs().Name != "lo" {
		t.Fatalf("requires a fresh namespace with only lo: %v, %v", links, err)
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	uplink := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "jj-fixture"}}
	if err := netlink.LinkAdd(uplink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := netlink.LinkDel(uplink); err != nil {
			t.Error(err)
		}
	})
	if err := netlink.LinkSetUp(uplink); err != nil {
		t.Fatal(err)
	}
	host := HostConfig{Pool: netip.MustParsePrefix("10.21.0.0/28"), Uplink: uplink.Name}
	lease := Lease{
		Host: host, Block: host.Block(0),
		Policy: Policy{Allow: []netip.Prefix{netip.MustParsePrefix("203.0.113.11/32")}, DNS: netip.MustParseAddr("203.0.113.10")},
	}
	for range 2 {
		checkNetworkResources(t, lease)
	}
	checkPartialLinkRollback(t, lease)
	checkNetworkResources(t, lease)
}

func checkNetworkResources(t *testing.T, lease Lease) {
	t.Helper()
	instance, err := Prepare(t.Context(), lease, 65534, 65534)
	if instance != nil {
		t.Cleanup(func() {
			if err := instance.Release(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		if instance != nil {
			link, lookupErr := netlink.LinkByName(instance.link)
			if lookupErr == nil {
				t.Logf("link kind=%s alias=%q expected=%q index=%d", link.Type(), link.Attrs().Alias, instance.owner, link.Attrs().Index)
			}
		}
		t.Fatal(err)
	}
	path := instance.NamespacePath()
	ns, err := netns.GetFromPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyNamespace(ns); err != nil {
		t.Error(err)
	}
	if err := ns.Close(); err != nil {
		t.Error(err)
	}
	if err := instance.Release(); err != nil {
		t.Fatal(err)
	}
	var notFound netlink.LinkNotFoundError
	if _, err := netlink.LinkByName(instance.link); !errors.As(err, &notFound) {
		t.Errorf("owned veth survived: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("namespace file descriptor survived: %v", err)
	}
	nft, err := nftConnection()
	if err != nil {
		t.Fatal(err)
	}
	tables, err := nft.ListTables()
	if err != nil || len(tables) != 0 {
		t.Fatalf("owned rules survived: %v, %v", tables, err)
	}
}

func verifyNamespace(ns netns.NsHandle) error {
	nft, err := nftConnection(nftables.WithNetNSFd(int(ns)))
	if err != nil {
		return err
	}
	tables, err := nft.ListTables()
	if err != nil {
		return err
	}
	if len(tables) != 2 {
		return errors.New("expected namespace ingress and forwarding tables")
	}
	return nil
}

// A peer created before ownership was marked models the state after a
// lost response from LinkAdd. The namespace is the fallback owner.
func checkPartialLinkRollback(t *testing.T, lease Lease) {
	t.Helper()
	h, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	requireNetworkFixture(t, err)
	instance := &Instance{ns: netns.None(), host: h, link: "jj-partial", owner: "jj_partial"}
	closeNetworkFixture(t, instance.Release)
	requireNetworkFixture(t, instance.reserveRoute(lease.Block))

	other := &Instance{ns: netns.None(), host: h, owner: "jj_competitor"}
	if err := other.reserveRoute(lease.Block); !errors.Is(err, unix.EEXIST) || other.reservation != nil {
		t.Fatalf("second owner raced the address block: %v", err)
	}

	instance.ns, err = newGuestNamespace(lease, 65534, 65534)
	requireNetworkFixture(t, err)
	link := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{Name: instance.link},
		PeerName:  "jj-uplink", PeerNamespace: netlink.NsFd(instance.ns),
	}
	requireNetworkFixture(t, h.LinkAdd(link))
	requireNetworkFixture(t, instance.Release())
	var missing netlink.LinkNotFoundError
	if _, err := netlink.LinkByName(link.Name); !errors.As(err, &missing) {
		t.Fatalf("partially created link survived rollback: %v", err)
	}
}
