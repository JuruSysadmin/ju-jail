package guestnet

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Release is called by the process supervisor after reap, and can be retried.
// Removing the owned veth first cuts traffic before removing firewall state.
func (n *Instance) Release() error {
	if n.host == nil {
		return n.releaseErr
	}
	if n.linkIndex != 0 {
		if err := n.removeLink(); err != nil {
			return fmt.Errorf("remove guest veth: %w", err)
		}
		n.linkIndex = 0
	}
	if err := n.removePrivatePeer(); err != nil {
		return fmt.Errorf("remove private network peer: %w", err)
	}
	if n.online {
		if err := n.removeFlows(); err != nil {
			return fmt.Errorf("remove guest connection tracking entries: %w", err)
		}
		n.online = false
	}
	if n.firewall {
		if err := removeFirewall(n.owner); err != nil {
			return fmt.Errorf("remove guest firewall: %w", err)
		}
		n.firewall = false
	}
	if err := n.releaseRoute(); err != nil {
		return fmt.Errorf("remove guest address reservation: %w", err)
	}
	n.host.Close()
	n.host = nil
	if n.ns.IsOpen() {
		n.releaseErr = n.ns.Close()
	}
	return n.releaseErr
}

func (n *Instance) removeLink() error {
	link, err := n.host.LinkByIndex(n.linkIndex)
	if err != nil {
		var missing netlink.LinkNotFoundError
		if errors.As(err, &missing) {
			return nil
		}
		return err
	}
	if link.Type() != "veth" || link.Attrs().Alias != n.owner {
		return errors.New("guest veth identity changed")
	}
	err = n.host.LinkDel(link)
	if errors.Is(err, unix.ENODEV) {
		return nil
	}
	return err
}

// The private namespace is an independent ownership boundary. In particular,
// this removes a pair created before a lost LinkAdd or LinkSetAlias reply.
func (n *Instance) removePrivatePeer() error {
	if !n.ns.IsOpen() {
		return nil
	}
	peer, err := openPeerRouteHandle(n.ns)
	if err != nil {
		return err
	}
	defer peer.Close()
	if err := peer.SetSocketTimeout(netlinkTimeout); err != nil {
		return err
	}
	link, err := peer.LinkByName("jj-uplink")
	var notFound netlink.LinkNotFoundError
	if errors.As(err, &notFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return peer.LinkDel(link)
}

func (n *Instance) removeFlows() error {
	owned := &netlink.ConntrackFilter{}
	if err := owned.AddIP(netlink.ConntrackOrigSrcIP, ipAddr(n.guestIP)); err != nil {
		return err
	}
	conntrack, err := netlink.NewHandle(unix.NETLINK_NETFILTER)
	if err != nil {
		return err
	}
	defer conntrack.Close()
	if err := conntrack.SetSocketTimeout(netlinkTimeout); err != nil {
		return err
	}
	_, err = conntrack.ConntrackDeleteFilters(netlink.ConntrackTable, netlink.FAMILY_V4, owned)
	return err
}

// The blackhole route claims the /29 atomically in this host network namespace.
// More specific routes take precedence only while the owned veth is present.
func (n *Instance) reserveRoute(block netip.Prefix) error {
	reservation := reservationRoute(block, n.owner)
	n.reservation = reservation
	if err := n.host.RouteAdd(reservation); err != nil {
		if errors.Is(err, unix.EEXIST) {
			n.reservation = nil // A competing owner already holds the route.
		}
		return fmt.Errorf("reserve guest address block: %w", err)
	}
	return nil
}

func reservationRoute(block netip.Prefix, owner string) *netlink.Route {
	// A blackhole has no TCP traffic. Its RTT metrics carry more ownership
	// bits without changing the route key that makes admission exclusive.
	digest := sha256.Sum256([]byte(owner))
	return &netlink.Route{
		Dst:   prefixAddress(block.Addr(), block.Bits()).IPNet,
		Table: unix.RT_TABLE_MAIN, Type: unix.RTN_BLACKHOLE,
		Protocol: 242, Realm: int(crc32.ChecksumIEEE([]byte(owner))&0x7fffffff) + 1,
		Rtt: int(binary.BigEndian.Uint32(digest[:4])&0x7fffffff) + 1, RttVar: int(binary.BigEndian.Uint32(digest[4:8])&0x7fffffff) + 1,
	}
}

func (n *Instance) ownedRoutes() ([]netlink.Route, error) {
	routes, err := n.host.RouteListFiltered(netlink.FAMILY_V4, n.reservation,
		netlink.RT_FILTER_DST|netlink.RT_FILTER_TABLE|netlink.RT_FILTER_REALM|netlink.RT_FILTER_PROTOCOL|netlink.RT_FILTER_TYPE)
	return slices.DeleteFunc(routes, func(route netlink.Route) bool {
		return route.Rtt != n.reservation.Rtt || route.RttVar != n.reservation.RttVar
	}), err
}

func (n *Instance) releaseRoute() error {
	if n.reservation == nil {
		return nil
	}
	routes, err := n.ownedRoutes()
	if err != nil {
		return err
	}
	for _, route := range routes {
		if err := n.host.RouteDel(&route); err != nil && !errors.Is(err, unix.ESRCH) {
			return err
		}
	}
	n.reservation = nil
	return nil
}
