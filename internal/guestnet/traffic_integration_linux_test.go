//go:build network_integration

package guestnet

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

func requireNetworkFixture(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func closeNetworkFixture(t *testing.T, closeResource func() error) {
	t.Helper()
	t.Cleanup(func() {
		if err := closeResource(); err != nil {
			t.Error(err)
		}
	})
}

func inFixtureNamespace(t *testing.T, ns netns.NsHandle, f func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		host, err := netns.Get()
		if err != nil {
			runtime.UnlockOSThread()
			done <- err
			return
		}
		err = netns.Set(ns)
		if err == nil {
			err = f()
		}
		restore := netns.Set(host)
		if restore == nil {
			runtime.UnlockOSThread()
		}
		done <- errors.Join(err, restore, host.Close())
	}()
	requireNetworkFixture(t, <-done)
}

func createFixtureNamespace(t *testing.T) netns.NsHandle {
	t.Helper()
	type result struct {
		ns  netns.NsHandle
		err error
	}
	created := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		host, err := netns.Get()
		if err != nil {
			runtime.UnlockOSThread()
			created <- result{netns.None(), err}
			return
		}
		ns, err := netns.New()
		restore := netns.Set(host)
		if restore == nil {
			runtime.UnlockOSThread()
		}
		created <- result{ns, errors.Join(err, restore, host.Close())}
	}()
	r := <-created
	if r.ns.IsOpen() {
		closeNetworkFixture(t, r.ns.Close)
	}
	requireNetworkFixture(t, r.err)
	return r.ns
}

func TestIsolatedNetworkTraffic(t *testing.T) {
	if os.Getenv("JU_JAIL_NETWORK_TEST") != "1" {
		t.Skip("requires an isolated network namespace")
	}
	links, err := netlink.LinkList()
	requireNetworkFixture(t, err)
	if len(links) != 1 || links[0].Attrs().Name != "lo" {
		t.Fatalf("expected only lo before starting traffic fixture: %v", links)
	}
	requireNetworkFixture(t, os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o600))
	uplink := createFixtureUplink(t)
	checkFixtureTraffic(t, uplink)
}

const (
	allowedIP = "198.51.100.44"
	deniedIP  = "198.51.100.45"
	dnsIP     = "198.51.100.46"
)

type fixtureUplink struct {
	name, hostIP                    string
	allowed, denied, dns, dnsDenied *net.UDPConn
}

func createFixtureUplink(t *testing.T) fixtureUplink {
	t.Helper()
	outside := createFixtureNamespace(t)
	const hostWAN, peerWAN = "wanfixture", "outsidefixture"
	const hostIP, peerIP = "203.0.113.1", "203.0.113.2"

	uplink := fixtureUplink{name: hostWAN, hostIP: hostIP}
	out := &netlink.Veth{
		LinkAttrs:     netlink.LinkAttrs{Name: hostWAN},
		PeerName:      peerWAN,
		PeerNamespace: netlink.NsFd(outside),
	}
	requireNetworkFixture(t, netlink.LinkAdd(out))
	closeNetworkFixture(t, func() error { return netlink.LinkDel(out) })
	wan, err := netlink.LinkByName(hostWAN)
	requireNetworkFixture(t, err)
	requireNetworkFixture(t, netlink.AddrAdd(wan, prefixAddress(netip.MustParseAddr(hostIP), 30)))
	requireNetworkFixture(t, netlink.LinkSetUp(wan))
	inFixtureNamespace(t, outside, func() error {
		l, err := netlink.LinkByName(peerWAN)
		if err != nil {
			return err
		}
		for _, a := range []struct {
			ip   string
			bits int
		}{{peerIP, 30}, {allowedIP, 32}, {deniedIP, 32}, {dnsIP, 32}} {
			if err := netlink.AddrAdd(l, prefixAddress(netip.MustParseAddr(a.ip), a.bits)); err != nil {
				return err
			}
		}
		if err := netlink.LinkSetUp(l); err != nil {
			return err
		}
		if err := netlink.RouteAdd(&netlink.Route{Gw: net.ParseIP(hostIP), LinkIndex: l.Attrs().Index}); err != nil {
			return err
		}
		return bindFixtureListeners(t, &uplink)
	})
	for _, target := range []string{allowedIP, deniedIP, dnsIP} {
		requireNetworkFixture(t, netlink.RouteAdd(&netlink.Route{
			Dst: prefixAddress(netip.MustParseAddr(target), 32).IPNet,
			Gw:  net.ParseIP(peerIP), LinkIndex: wan.Attrs().Index,
		}))
	}
	return uplink
}

func bindFixtureListeners(t *testing.T, uplink *fixtureUplink) error {
	t.Helper()
	for _, l := range []struct {
		recv **net.UDPConn
		ip   string
		port int
	}{
		{&uplink.allowed, allowedIP, 5300},
		{&uplink.denied, deniedIP, 5300},
		{&uplink.dns, dnsIP, 53},
		{&uplink.dnsDenied, dnsIP, 5300},
	} {
		listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(l.ip), Port: l.port})
		if err != nil {
			return err
		}
		*l.recv = listener
		closeNetworkFixture(t, listener.Close)
	}
	return nil
}

func checkFixtureTraffic(t *testing.T, uplink fixtureUplink) {
	t.Helper()
	h := HostConfig{
		Pool: netip.MustParsePrefix("10.55.0.0/28"), Uplink: uplink.name,
		Deny: []netip.Prefix{netip.MustParsePrefix(deniedIP + "/32")},
	}
	lease := Lease{
		Block: h.Block(0), Host: h,
		Policy: Policy{Allow: []netip.Prefix{netip.MustParsePrefix(allowedIP + "/31")}, DNS: netip.MustParseAddr(dnsIP)},
	}
	instance, err := Prepare(t.Context(), lease, 65534, 65534, networkFixtureWorkspace(t))
	if instance != nil {
		closeNetworkFixture(t, instance.Release)
	}
	requireNetworkFixture(t, err)
	guest := lease.address(2)
	inFixtureNamespace(t, instance.ns, func() error {
		loop, err := netlink.LinkByName("lo")
		if err != nil {
			return err
		}
		// Synthesize an outgoing packet after TAP routing to exercise the
		// host's nftables enforcement without booting a microVM.
		return errors.Join(netlink.LinkSetUp(loop), netlink.AddrAdd(loop, prefixAddress(guest, 32)))
	})
	checkFixtureIngress(t, instance.ns, guest, uplink.allowed)
	for _, listener := range []*net.UDPConn{uplink.allowed, uplink.dns} {
		sendFixturePacket(t, instance.ns, listener, guest)
		requireNetworkFixture(t, listener.SetReadDeadline(time.Now().Add(time.Second)))
		payload := make([]byte, 32)
		sz, sender, err := listener.ReadFromUDP(payload)
		requireNetworkFixture(t, err)
		if string(payload[:sz]) != "private-fixture" || sender.IP.String() != uplink.hostIP {
			t.Fatalf("unexpected allowed datagram payload/source %q %v", payload[:sz], sender)
		}
	}
	veth, err := netlink.LinkByName(instance.link)
	requireNetworkFixture(t, err)
	requireNetworkFixture(t, netlink.LinkSetDown(veth))
	requireNetworkFixture(t, netlink.LinkSetName(veth, "jj-renamed"))
	requireNetworkFixture(t, netlink.LinkSetUp(veth))
	sendFixturePacket(t, instance.ns, uplink.denied, guest)
	sendFixturePacket(t, instance.ns, uplink.dnsDenied, guest)
	sendFixturePacket(t, instance.ns, uplink.allowed, lease.address(6))
	for _, listener := range []*net.UDPConn{uplink.allowed, uplink.denied, uplink.dnsDenied} {
		requireNetworkFixture(t, listener.SetReadDeadline(time.Now().Add(200*time.Millisecond)))
		_, sender, err := listener.ReadFromUDP(make([]byte, 32))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal(fmt.Errorf("unexpected denied/spoofed datagram: %v %w", sender, err))
		}
	}
	t.Log("allowed egress and DNS port traffic NATed, unmatched DNS port, denied destination, and spoofed IP blocked after veth rename")
}

func checkFixtureIngress(t *testing.T, ns netns.NsHandle, guest netip.Addr, external *net.UDPConn) {
	t.Helper()
	var client, unopened *net.UDPConn
	inFixtureNamespace(t, ns, func() error {
		// The test originates UDP inside the private namespace, after the
		// TAP. Admit fixture UDP locally so it can observe host forwarding.
		if err := allowFixtureReplies(guest); err != nil {
			return err
		}
		addr := &net.UDPAddr{IP: ipAddr(guest)}
		var err error
		client, err = net.ListenUDP("udp4", addr)
		if err != nil {
			return err
		}
		closeNetworkFixture(t, client.Close)
		unopened, err = net.ListenUDP("udp4", addr)
		if err == nil {
			closeNetworkFixture(t, unopened.Close)
		}
		return err
	})
	remote, err := net.ResolveUDPAddr("udp4", external.LocalAddr().String())
	requireNetworkFixture(t, err)
	if _, err := client.WriteToUDP([]byte("request"), remote); err != nil {
		t.Fatal(err)
	}
	requireNetworkFixture(t, external.SetReadDeadline(time.Now().Add(time.Second)))
	var data [32]byte
	n, translated, err := external.ReadFromUDP(data[:])
	requireNetworkFixture(t, err)
	if string(data[:n]) != "request" {
		t.Fatalf("unexpected payload at uplink: %q", data[:n])
	}
	if _, err := external.WriteToUDP([]byte("reply"), translated); err != nil {
		t.Fatal(err)
	}
	requireNetworkFixture(t, client.SetReadDeadline(time.Now().Add(time.Second)))
	n, _, err = client.ReadFromUDP(data[:])
	requireNetworkFixture(t, err)
	if string(data[:n]) != "reply" {
		t.Fatalf("incorrect reply after reverse NAT: %q", data[:n])
	}
	dest, err := net.ResolveUDPAddr("udp4", unopened.LocalAddr().String())
	requireNetworkFixture(t, err)
	if _, err := external.WriteToUDP([]byte("new ingress"), dest); err != nil {
		t.Fatal(err)
	}
	requireNetworkFixture(t, unopened.SetReadDeadline(time.Now().Add(200*time.Millisecond)))
	if _, _, err := unopened.ReadFromUDP(data[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unsolicited ingress reached the guest network: %v", err)
	}
	t.Log("reply passed through reverse NAT; unsolicited ingress was blocked")
}

func allowFixtureReplies(guest netip.Addr) error {
	c, err := nftConnection()
	if err != nil {
		return err
	}
	table, err := c.ListTableOfFamily("ju_jail", nftables.TableFamilyINet)
	if err != nil {
		return err
	}
	chain, err := c.ListChain(table, "input")
	if err != nil {
		return err
	}
	match := combine(ipv4(), matchIPv4(true, netip.PrefixFrom(netip.MustParseAddr(allowedIP), 32)))
	match = append(match, matchIPv4(false, netip.PrefixFrom(guest, 32))...)
	match = append(match,
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_UDP}},
		&expr.Verdict{Kind: expr.VerdictAccept},
	)
	c.InsertRule(&nftables.Rule{Table: table, Chain: chain, Exprs: match})
	return c.Flush()
}

func sendFixturePacket(t *testing.T, ns netns.NsHandle, dest *net.UDPConn, src netip.Addr) {
	t.Helper()
	address, err := net.ResolveUDPAddr("udp4", dest.LocalAddr().String())
	requireNetworkFixture(t, err)
	inFixtureNamespace(t, ns, func() error {
		s, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IP(src.AsSlice())}, address)
		if err != nil {
			return err
		}
		_, err = s.Write([]byte("private-fixture"))
		return errors.Join(err, s.Close())
	})
}
