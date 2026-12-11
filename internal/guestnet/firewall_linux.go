package guestnet

import (
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	mdnetlink "github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// MAC is the only Ethernet source accepted from the corresponding Firecracker NIC.
const MAC = "02:4a:55:00:00:02"

func nftConnection(opts ...nftables.ConnOption) (*nftables.Conn, error) {
	opts = append(opts, nftables.WithSockOptions(func(c *mdnetlink.Conn) error {
		return c.SetDeadline(time.Now().Add(netlinkTimeout))
	}))
	return nftables.New(opts...)
}

func installFirewall(name string, veth, uplink int, l Lease, local []netip.Prefix) error {
	c, err := nftConnection()
	if err != nil {
		return err
	}
	table := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: name})
	input := addChain(c, table, "input", nftables.ChainHookInput)
	output := addChain(c, table, "output", nftables.ChainHookOutput)
	forward := addChain(c, table, "forward", nftables.ChainHookForward)
	addRule(c, input, interfaceIndex(expr.MetaKeyIIF, veth), expr.VerdictDrop)
	addRule(c, output, interfaceIndex(expr.MetaKeyOIF, veth), expr.VerdictDrop)

	allowed := []expr.Any{}
	allowed = append(allowed, interfaceIndex(expr.MetaKeyIIF, veth)...)
	allowed = append(allowed, interfaceIndex(expr.MetaKeyOIF, uplink)...)
	allowed = append(allowed, ipv4()...)
	allowed = append(allowed, matchIPv4(true, netip.PrefixFrom(l.address(2), 32))...)
	addOutbound(c, forward, l, veth, allowed, local)
	addInbound(c, forward, l, veth, uplink)
	addNAT(c, table, allowed)
	return c.Flush()
}

func addOutbound(c *nftables.Conn, forward *nftables.Chain, l Lease, veth int, allowed []expr.Any, local []netip.Prefix) {
	for _, group := range [3][]netip.Prefix{protected[:], l.Host.Deny, local} {
		for _, denied := range group {
			addRule(c, forward, combine(allowed, matchIPv4(false, denied)), expr.VerdictDrop)
		}
	}
	dns := combine(allowed, matchIPv4(false, netip.PrefixFrom(l.Policy.DNS, 32)))
	for _, proto := range []byte{unix.IPPROTO_TCP, unix.IPPROTO_UDP} {
		match := combine(dns, []expr.Any{
			&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{0, 53}},
		})
		addRule(c, forward, match, expr.VerdictAccept)
	}
	for _, prefix := range l.Policy.Allow {
		addRule(c, forward, combine(allowed, matchIPv4(false, prefix)), expr.VerdictAccept)
	}
	addRule(c, forward, interfaceIndex(expr.MetaKeyIIF, veth), expr.VerdictDrop)
}

func addInbound(c *nftables.Conn, forward *nftables.Chain, l Lease, veth, uplink int) {
	inbound := combine(interfaceIndex(expr.MetaKeyIIF, uplink), interfaceIndex(expr.MetaKeyOIF, veth))
	inbound = append(inbound, ipv4()...)
	inbound = append(inbound, matchIPv4(false, netip.PrefixFrom(l.address(2), 32))...)
	// Conntrack marks some unsolicited TCP packets established in loose
	// mode. Only the reply direction of a guest-originated flow is ingress.
	inbound = append(inbound,
		&expr.Ct{Key: expr.CtKeyDIRECTION, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{1}}, // IP_CT_DIR_REPLY
		&expr.Ct{Key: expr.CtKeySRC, Direction: 0, Register: 1},   // IP_CT_DIR_ORIGINAL
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: l.address(2).AsSlice()},
	)
	addRule(c, forward, combine(inbound, connectionState(expr.CtStateBitESTABLISHED)), expr.VerdictAccept)
	// Keep related ICMP errors (including path MTU discovery) without
	// opening separate inbound TCP or UDP flows via conntrack helpers.
	relatedICMP := combine(connectionState(expr.CtStateBitRELATED), []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_ICMP}},
	})
	addRule(c, forward, combine(inbound, relatedICMP), expr.VerdictAccept)
	addRule(c, forward, interfaceIndex(expr.MetaKeyOIF, veth), expr.VerdictDrop)
}

func connectionState(state uint32) []expr.Any {
	return []expr.Any{
		&expr.Ct{Key: expr.CtKeySTATE, Register: 1},
		&expr.Bitwise{
			SourceRegister: 1, DestRegister: 1, Len: 4,
			Mask: binaryutil.NativeEndian.PutUint32(state), Xor: make([]byte, 4),
		},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)},
	}
}

func addNAT(c *nftables.Conn, table *nftables.Table, allowed []expr.Any) {
	nat := c.AddChain(&nftables.Chain{
		Name: "nat", Table: table, Hooknum: nftables.ChainHookPostrouting, Type: nftables.ChainTypeNAT,
		Priority: nftables.ChainPriorityNATSource,
	})
	c.AddRule(&nftables.Rule{Table: table, Chain: nat, Exprs: combine(allowed, []expr.Any{&expr.Masq{}})})
}

func installNamespaceFirewall(l Lease) error {
	n, err := nftConnection()
	if err != nil {
		return err
	}
	local := n.AddTable(&nftables.Table{Name: "ju_jail", Family: nftables.TableFamilyINet})
	input := addChain(n, local, "input", nftables.ChainHookInput)
	forward := addChain(n, local, "forward", nftables.ChainHookForward)
	addRule(n, input, nil, expr.VerdictDrop)
	out := combine(iface(expr.MetaKeyIIFNAME, TAPName), iface(expr.MetaKeyOIFNAME, "jj-uplink"))
	out = append(out, ipv4()...)
	out = append(out, matchIPv4(true, netip.PrefixFrom(l.address(2), 32))...)
	addRule(n, forward, out, expr.VerdictAccept)
	in := combine(iface(expr.MetaKeyIIFNAME, "jj-uplink"), iface(expr.MetaKeyOIFNAME, TAPName))
	in = append(in, ipv4()...)
	in = append(in, matchIPv4(false, netip.PrefixFrom(l.address(2), 32))...)
	addRule(n, forward, in, expr.VerdictAccept)
	addRule(n, forward, nil, expr.VerdictDrop)
	if err := addMACCheck(n); err != nil {
		return err
	}
	return n.Flush()
}

func addMACCheck(n *nftables.Conn) error {
	mac, err := net.ParseMAC(MAC)
	if err != nil {
		return err
	}
	table := n.AddTable(&nftables.Table{Name: "ju_jail_tap", Family: nftables.TableFamilyNetdev})
	chain := n.AddChain(&nftables.Chain{
		Name: "ingress", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookIngress, Priority: nftables.ChainPriorityFilter, Device: TAPName,
	})
	addRule(n, chain, []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseLLHeader, Offset: 6, Len: 6},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: mac},
	}, expr.VerdictDrop)
	return nil
}

func removeFirewall(name string) error {
	c, err := nftConnection()
	if err != nil {
		return err
	}
	tables, err := c.ListTablesOfFamily(nftables.TableFamilyINet)
	if err != nil {
		return fmt.Errorf("list firewall tables: %w", err)
	}
	for _, t := range tables {
		if t.Name == name {
			c.DelTable(t)
			return c.Flush()
		}
	}
	return nil
}

func addChain(c *nftables.Conn, table *nftables.Table, name string, hook *nftables.ChainHook) *nftables.Chain {
	return c.AddChain(&nftables.Chain{
		Name: name, Table: table, Type: nftables.ChainTypeFilter, Hooknum: hook, Priority: nftables.ChainPriorityFilter,
	})
}

func addRule(c *nftables.Conn, chain *nftables.Chain, match []expr.Any, verdict expr.VerdictKind) {
	c.AddRule(&nftables.Rule{Table: chain.Table, Chain: chain, Exprs: combine(match, []expr.Any{&expr.Verdict{Kind: verdict}})})
}

func interfaceIndex(key expr.MetaKey, index int) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(uint32(index))}, // #nosec G115 -- Linux RTM_NEWLINK reports a positive signed 32-bit ifindex.
	}
}

func iface(key expr.MetaKey, name string) []expr.Any {
	buf := make([]byte, unix.IFNAMSIZ)
	copy(buf, name)
	return []expr.Any{&expr.Meta{Key: key, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: buf}}
}

func ipv4() []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.NFPROTO_IPV4}},
	}
}

func matchIPv4(source bool, prefix netip.Prefix) []expr.Any {
	offset := uint32(16)
	if source {
		offset = 12
	}
	return []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: offset, Len: 4},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: net.CIDRMask(prefix.Bits(), 32), Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: prefix.Addr().AsSlice()},
	}
}

func combine(left, right []expr.Any) []expr.Any {
	return append(left[:len(left):len(left)], right...)
}
