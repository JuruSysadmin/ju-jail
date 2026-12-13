package guestnet

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// TAPName is the private TAP endpoint passed to Firecracker.
const TAPName = "jj-tap"

const netlinkTimeout = time.Second

// Instance owns a private namespace, the host side of its uplink and firewall.
type Instance struct {
	ns          netns.NsHandle
	host        *netlink.Handle
	link, owner string
	guestIP     netip.Addr
	linkIndex   int
	reservation *netlink.Route
	firewall    bool
	online      bool
	releaseErr  error
}

// Prepare acquires network resources with the host link down until all filters
// and routes are installed. A non-nil result always belongs to the caller,
// including on failure, so rollback can retain and retry cleanup.
func Prepare(ctx context.Context, lease Lease, uid, gid uint32, workspace *os.Root) (*Instance, error) {
	if err := lease.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkForwarding(); err != nil {
		return nil, err
	}
	token := strings.ToLower(rand.Text())
	if err := saveRecovery(workspace, token, lease.Block); err != nil {
		return nil, fmt.Errorf("record guest network ownership: %w", err)
	}
	host, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	instance := &Instance{ns: netns.None(), host: host, link: "jj" + token[:12], owner: "jj_" + token, guestIP: lease.address(2)}
	if err := host.SetSocketTimeout(netlinkTimeout); err != nil {
		return instance, err
	}
	return instance, instance.setup(ctx, lease, uid, gid)
}

func checkForwarding() error {
	value, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward")
	if err != nil {
		return fmt.Errorf("read IPv4 forwarding: %w", err)
	}
	if strings.TrimSpace(string(value)) != "1" {
		return errors.New("guest egress requires operator-enabled host IPv4 forwarding")
	}
	return nil
}

func (n *Instance) setup(ctx context.Context, l Lease, uid, gid uint32) error {
	uplink, err := n.host.LinkByName(l.Host.Uplink)
	if err != nil {
		return fmt.Errorf("resolve guest uplink: %w", err)
	}
	if uplink.Attrs().Flags&net.FlagUp == 0 || strings.HasPrefix(uplink.Attrs().Alias, "jj_") {
		return errors.New("guest uplink is down or belongs to a sandbox")
	}
	local, err := connectedIPv4(n.host, l)
	if err != nil {
		return err
	}
	if err := n.reserveRoute(l.Block); err != nil {
		return err
	}
	return n.activate(ctx, l, uid, gid, uplink.Attrs().Index, local)
}

func (n *Instance) activate(ctx context.Context, l Lease, uid, gid uint32, uplink int, local []netip.Prefix) error {
	var err error
	n.ns, err = newGuestNamespace(l, uid, gid)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	link, err := n.setupLinks(l)
	if err != nil {
		return err
	}
	// A lost netlink reply cannot certify that a ruleset is absent.
	n.firewall = true
	if err := installFirewall(n.owner, n.linkIndex, uplink, l, local); err != nil {
		return fmt.Errorf("install guest firewall: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := n.host.LinkSetUp(link); err != nil {
		return fmt.Errorf("activate guest veth: %w", err)
	}
	route := &netlink.Route{LinkIndex: link.Attrs().Index, Dst: prefixAddress(l.address(2), 32).IPNet, Gw: ipAddr(l.address(6))}
	if err := n.host.RouteAdd(route); err != nil {
		return fmt.Errorf("route to guest: %w", err)
	}
	n.online = true
	return nil
}

func connectedIPv4(h *netlink.Handle, l Lease) ([]netip.Prefix, error) {
	routes, err := h.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil, fmt.Errorf("inspect host IPv4 routes: %w", err)
	}
	var local []netip.Prefix
	for _, route := range routes {
		if route.Dst == nil {
			continue
		}
		prefix, err := netip.ParsePrefix(route.Dst.String())
		if err != nil {
			return nil, err
		}
		if prefix.Bits() > 0 && prefix.Overlaps(l.Block) {
			return nil, errors.New("guest network lease conflicts with a host route")
		}
		if (route.Scope == netlink.SCOPE_LINK || route.Type == unix.RTN_LOCAL) && prefix.Bits() > 0 {
			if prefix.Contains(l.Policy.DNS) {
				return nil, errors.New("guest DNS resolver is on a host-connected network")
			}
			local = append(local, prefix.Masked())
		}
	}
	return local, nil
}

func newGuestNamespace(l Lease, uid, gid uint32) (netns.NsHandle, error) {
	type result struct {
		ns  netns.NsHandle
		err error
	}
	ready := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		host, err := netns.Get()
		if err != nil {
			runtime.UnlockOSThread()
			ready <- result{netns.None(), err}
			return
		}
		ns, err := netns.New()
		if err == nil {
			err = configureNamespace(l, uid, gid)
		}
		restore := netns.Set(host)
		if restore == nil {
			runtime.UnlockOSThread()
		}
		// If setns fails the locked goroutine exits and Go retires the thread.
		ready <- result{ns, errors.Join(err, restore, host.Close())}
	}()
	r := <-ready
	return r.ns, r.err
}

func configureNamespace(l Lease, uid, gid uint32) error {
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o600); err != nil {
		return fmt.Errorf("enable forwarding inside guest network namespace: %w", err)
	}
	if err := disableNamespaceIPv6(); err != nil {
		return err
	}
	tap := &netlink.Tuntap{
		LinkAttrs: netlink.LinkAttrs{Name: TAPName},
		Mode:      netlink.TUNTAP_MODE_TAP,
		Flags:     netlink.TUNTAP_DEFAULTS | netlink.TUNTAP_NO_PI | netlink.TUNTAP_VNET_HDR,
		Owner:     uid, Group: gid,
	}
	if err := netlink.LinkAdd(tap); err != nil {
		return err
	}
	return installNamespaceFirewall(l)
}

// Open the socket on an isolated thread. If restoring the caller's namespace
// fails, exiting the locked goroutine retires the thread instead of reusing it.
func openPeerRouteHandle(ns netns.NsHandle) (*netlink.Handle, error) {
	type result struct {
		handle *netlink.Handle
		err    error
	}
	ready := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		host, err := netns.Get()
		if err != nil {
			runtime.UnlockOSThread()
			ready <- result{err: err}
			return
		}
		var peer *netlink.Handle
		if err = netns.Set(ns); err == nil {
			peer, err = netlink.NewHandle(unix.NETLINK_ROUTE)
		}
		restore := netns.Set(host)
		if restore == nil {
			runtime.UnlockOSThread()
		}
		if err := errors.Join(err, restore, host.Close()); err != nil {
			if peer != nil {
				peer.Close()
			}
			ready <- result{err: err}
			return
		}
		ready <- result{handle: peer}
	}()
	r := <-ready
	return r.handle, r.err
}

func disableNamespaceIPv6() error {
	for _, path := range []string{"/proc/sys/net/ipv6/conf/all/disable_ipv6", "/proc/sys/net/ipv6/conf/default/disable_ipv6"} {
		if err := os.WriteFile(path, []byte("1"), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("disable IPv6 inside guest network namespace: %w", err)
		}
	}
	return nil
}

func (n *Instance) setupLinks(l Lease) (netlink.Link, error) {
	link := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{Name: n.link},
		PeerName:  "jj-uplink", PeerNamespace: netlink.NsFd(n.ns),
	}
	// The peer is created inside the owned namespace in the same
	// transaction. Destroying that namespace rolls back an uncertain ACK.
	if err := n.host.LinkAdd(link); err != nil {
		return nil, fmt.Errorf("create guest veth: %w", err)
	}
	linkIndex, err := n.host.LinkByName(n.link)
	if err != nil {
		return nil, err
	}
	if err := n.host.LinkSetAlias(linkIndex, n.owner); err != nil {
		return nil, fmt.Errorf("mark guest veth ownership: %w", err)
	}
	n.linkIndex = linkIndex.Attrs().Index
	peer, err := openPeerRouteHandle(n.ns)
	if err != nil {
		return nil, err
	}
	defer peer.Close()
	if err := peer.SetSocketTimeout(netlinkTimeout); err != nil {
		return nil, err
	}
	if err := setupGuestRoutes(peer, l); err != nil {
		return nil, err
	}
	if err := n.host.AddrAdd(linkIndex, prefixAddress(l.address(5), 30)); err != nil {
		return nil, fmt.Errorf("address host veth: %w", err)
	}
	return linkIndex, nil
}

func setupGuestRoutes(peer *netlink.Handle, l Lease) error {
	for name, addr := range map[string]netip.Addr{TAPName: l.address(1), "jj-uplink": l.address(6)} {
		link, err := peer.LinkByName(name)
		if err != nil {
			return err
		}
		if err := peer.AddrAdd(link, prefixAddress(addr, 30)); err != nil {
			return err
		}
		if err := peer.LinkSetUp(link); err != nil {
			return err
		}
	}
	return peer.RouteAdd(&netlink.Route{Gw: ipAddr(l.address(5))})
}

func prefixAddress(addr netip.Addr, bits int) *netlink.Addr {
	return &netlink.Addr{IPNet: &net.IPNet{IP: ipAddr(addr), Mask: net.CIDRMask(bits, 32)}}
}

func ipAddr(addr netip.Addr) net.IP { return net.IP(addr.AsSlice()) }

// NamespacePath identifies the pinned namespace for the jailer's setns.
func (n *Instance) NamespacePath() string {
	return "/proc/" + strconv.Itoa(os.Getpid()) + "/fd/" + strconv.Itoa(int(n.ns))
}
