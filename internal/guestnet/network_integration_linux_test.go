//go:build network_integration

package guestnet

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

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
	checkNetworkCrashRecovery(t, lease)
	checkNetworkResources(t, lease)
}

func networkFixtureWorkspace(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	requireNetworkFixture(t, err)
	closeNetworkFixture(t, root.Close)
	return root
}

func TestRecoverRecordedNetwork(t *testing.T) {
	if os.Getenv("JU_JAIL_NETWORK_TEST") != "1" {
		t.Skip("requires an externally isolated network namespace with CAP_NET_ADMIN")
	}
	links, err := netlink.LinkList()
	if err != nil || len(links) != 1 || links[0].Attrs().Name != "lo" {
		t.Fatalf("requires a fresh namespace with only lo: %v, %v", links, err)
	}
	host, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	requireNetworkFixture(t, err)
	t.Cleanup(host.Close)
	workspace := networkFixtureWorkspace(t)
	token := strings.Repeat("a", 26)
	owner := "jj_" + token
	block := netip.MustParsePrefix("10.22.0.0/29")
	requireNetworkFixture(t, saveRecovery(workspace, token, block))
	original := reservationRoute(block, owner)
	replacement := reservationRoute(block, "jj_replacement")
	replacement.Realm = original.Realm
	requireNetworkFixture(t, host.RouteAdd(original))
	if err := host.RouteAdd(replacement); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("different ownership metrics must still contend on the same route: %v", err)
	}
	pair := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: "jj-orphan"}, PeerName: "jj-peer"}
	requireNetworkFixture(t, host.LinkAdd(pair))
	requireNetworkFixture(t, host.LinkSetAlias(pair, owner))
	nft, err := nftConnection()
	requireNetworkFixture(t, err)
	nft.AddTable(&nftables.Table{Name: owner, Family: nftables.TableFamilyINet})
	requireNetworkFixture(t, nft.Flush())
	requireNetworkFixture(t, Recover(t.Context(), workspace))
	var missing netlink.LinkNotFoundError
	if _, err := host.LinkByName(pair.Name); !errors.As(err, &missing) {
		t.Fatalf("veth survived recovery: %v", err)
	}
	tables, err := nft.ListTables()
	if err != nil || len(tables) != 0 {
		t.Fatalf("firewall survived recovery: %v, %v", tables, err)
	}
	checkRecoveredAddressReuse(t, workspace, host, replacement)
}

func checkRecoveredAddressReuse(t *testing.T, workspace *os.Root, host *netlink.Handle, replacement *netlink.Route) {
	t.Helper()
	requireNetworkFixture(t, host.RouteAdd(replacement))
	requireNetworkFixture(t, Recover(t.Context(), workspace))
	instance := &Instance{host: host, reservation: replacement}
	routes, err := instance.ownedRoutes()
	if err != nil || len(routes) != 1 {
		t.Fatalf("recovery removed a replacement route: %v, %v", routes, err)
	}
	requireNetworkFixture(t, instance.releaseRoute())
}

func checkNetworkResources(t *testing.T, lease Lease) {
	t.Helper()
	instance, err := Prepare(t.Context(), lease, 65534, 65534, networkFixtureWorkspace(t))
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

func checkNetworkCrashRecovery(t *testing.T, lease Lease) {
	t.Helper()
	workspace := networkFixtureWorkspace(t)
	data, err := json.Marshal(lease)
	requireNetworkFixture(t, err)
	self, err := os.Executable()
	requireNetworkFixture(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestNetworkRecoveryChild$") // #nosec G204 -- reruns the current test binary with fixed arguments.
	cmd.Env = []string{"JU_JAIL_RECOVERY_LEASE=" + string(data), "JU_JAIL_RECOVERY_WORKSPACE=" + workspace.Name()}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	requireNetworkFixture(t, err)
	requireNetworkFixture(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("network child readiness: %q, %v", line, err)
	}
	requireNetworkFixture(t, cmd.Process.Kill())
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) {
		t.Fatalf("expected network child to crash: %v", err)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || status.Signal() != syscall.SIGKILL {
		t.Fatalf("unexpected network child exit: %v", exit)
	}
	record, err := readRecovery(workspace)
	requireNetworkFixture(t, err)
	nft, err := nftConnection()
	requireNetworkFixture(t, err)
	_, err = nft.ListTableOfFamily("jj_"+record.Token, nftables.TableFamilyINet)
	requireNetworkFixture(t, err)
	requireNetworkFixture(t, Recover(t.Context(), workspace))
	requireNetworkFixture(t, Recover(t.Context(), workspace))
	tables, err := nft.ListTables()
	if err != nil || len(tables) != 0 {
		t.Fatalf("host firewall state survived recovery: %v, %v", tables, err)
	}
	// The next checkNetworkResources call takes the same address block.
}

func TestNetworkRecoveryChild(t *testing.T) {
	if os.Getenv("JU_JAIL_RECOVERY_LEASE") == "" {
		t.Skip("network recovery child fixture")
	}
	var lease Lease
	requireNetworkFixture(t, json.Unmarshal([]byte(os.Getenv("JU_JAIL_RECOVERY_LEASE")), &lease))
	workspace, err := os.OpenRoot(os.Getenv("JU_JAIL_RECOVERY_WORKSPACE"))
	requireNetworkFixture(t, err)
	closeNetworkFixture(t, workspace.Close)
	instance, err := Prepare(t.Context(), lease, 65534, 65534, workspace)
	if instance != nil {
		closeNetworkFixture(t, instance.Release)
	}
	requireNetworkFixture(t, err)
	_, err = os.Stdout.WriteString("ready\n")
	requireNetworkFixture(t, err)
	<-t.Context().Done()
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
