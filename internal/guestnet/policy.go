// Package guestnet owns the host network resources of an opted-in guest.
package guestnet

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

const blockBits = 29

// Policy grants IPv4 egress to explicit destination prefixes and one DNS resolver.
type Policy struct {
	Allow []netip.Prefix
	DNS   netip.Addr
}

// HostConfig is operator-owned. Pool is a dedicated private address range,
// and Uplink is the sole interface through which guests may reach destinations.
type HostConfig struct {
	Pool   netip.Prefix
	Uplink string
	Deny   []netip.Prefix
}

// Lease contains the parameters of one admitted guest network.
type Lease struct {
	Block  netip.Prefix
	Host   HostConfig
	Policy Policy
}

var protected = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/3"),
	netip.MustParsePrefix("168.63.129.16/32"),
}

func (c HostConfig) Validate() error {
	if len(c.Uplink) == 0 || len(c.Uplink) >= 16 || strings.ContainsAny(c.Uplink, "/\x00: \t\n") || c.Uplink == "lo" {
		return errors.New("guest networking requires one explicit uplink")
	}
	private := false
	for _, p := range []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
	} {
		private = private || (p.Contains(c.Pool.Addr()) && c.Pool.Bits() >= p.Bits())
	}
	if !private || c.Pool != c.Pool.Masked() || c.Pool.Bits() < 16 || c.Pool.Bits() > blockBits {
		return errors.New("guest network pool must be a canonical private IPv4 prefix between /16 and /29")
	}
	return validatePrefixes(c.Deny)
}

func (p Policy) Validate(c HostConfig) error {
	if len(p.Allow) == 0 {
		return errors.New("guest egress requires an explicit allowlist")
	}
	if err := validatePrefixes(p.Allow); err != nil {
		return err
	}
	if !p.DNS.Is4() {
		return errors.New("guest networking requires an IPv4 DNS resolver")
	}
	for _, denied := range [2][]netip.Prefix{protected[:], c.Deny} {
		for _, prefix := range denied {
			if prefix.Contains(p.DNS) {
				return errors.New("guest DNS resolver is in a protected range")
			}
		}
	}
	return nil
}

func validatePrefixes(prefixes []netip.Prefix) error {
	if len(prefixes) > 32 {
		return errors.New("guest network policy has too many prefixes")
	}
	for _, p := range prefixes {
		if !p.Addr().Is4() || p != p.Masked() {
			return fmt.Errorf("guest network policy requires canonical IPv4 prefixes: %v", p)
		}
	}
	return nil
}

// Blocks returns the number of per-instance leases in the configured pool.
func (c HostConfig) Blocks() int { return 1 << (blockBits - c.Pool.Bits()) }

// Block returns the indexed lease within a validated pool.
func (c HostConfig) Block(index int) netip.Prefix {
	addr := c.Pool.Addr().As4()
	addr[2] += byte((index >> 5) & 255)
	addr[3] += byte((index & 31) << 3)
	return netip.PrefixFrom(netip.AddrFrom4(addr), blockBits)
}

func (l Lease) validate() error {
	if err := l.Host.Validate(); err != nil {
		return err
	}
	if !l.Block.IsValid() || l.Block.Bits() != blockBits || l.Block != l.Block.Masked() ||
		!l.Host.Pool.Contains(l.Block.Addr()) {
		return errors.New("guest network lease is outside the operator pool")
	}
	return l.Policy.Validate(l.Host)
}

func (l Lease) address(offset byte) netip.Addr {
	a := l.Block.Addr().As4()
	a[3] += offset
	return netip.AddrFrom4(a)
}

// BootArgs configures the in-guest virtio interface through Linux IP autoconfiguration.
func (l Lease) BootArgs() string {
	return " ip=" + l.address(2).String() + "::" + l.address(1).String() + ":255.255.255.252::eth0:off:" +
		l.Policy.DNS.String() + " ipv6.disable=1"
}
