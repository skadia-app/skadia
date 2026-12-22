// Package outbound provides the building blocks for outgoing requests whose
// target comes from a setting or a user: named address classes, an allowlist
// and a dialer that connects only to an address it has checked.
//
// The package deliberately has no common list of forbidden targets. What a
// caller may reach differs (an instance's own model server is a valid target
// for one feature and forbidden for another), so every caller states its own
// rule in terms of the classes.
//
// The classes cover the special ranges that networks and gateways use, not the
// complete IANA registries. An IPv6 prefix that a network translates to IPv4 on
// its own cannot be told from other public addresses.
package outbound

import (
	"net/netip"
	"slices"
)

// Classes is a set of address classes. Every address belongs to exactly one.
type Classes uint32

const (
	// Public is every address no other class claims.
	Public Classes = 1 << iota
	// Invalid is the zero address and every address with an IPv6 zone.
	Invalid
	// Unspecified is "this network", 0.0.0.0/8 and ::.
	Unspecified
	// Loopback is 127.0.0.0/8 and ::1.
	Loopback
	// LinkLocal is 169.254.0.0/16 and fe80::/10 without the metadata
	// services.
	LinkLocal
	// Metadata is the common addresses of cloud metadata services. They lie inside
	// the link-local, shared and private ranges but belong only to this
	// class, so a rule about those ranges has to name it as well.
	Metadata
	// Private is RFC 1918, unique local and the deprecated site-local range.
	Private
	// Shared is carrier-grade NAT, 100.64.0.0/10.
	Shared
	// Documentation is the ranges for examples.
	Documentation
	// Benchmark is 198.18.0.0/15, for network benchmarks.
	Benchmark
	// Multicast is multicast and the limited broadcast address.
	Multicast
	// ProtocolAssignments is 192.0.0.0/24.
	ProtocolAssignments
	// FutureUse is 240.0.0.0/4 without the limited broadcast address.
	FutureUse
	// Reserved is the IPv6 ranges 100::/64 (discard-only) and ::/8.
	Reserved
	// Transition is IPv6 forms with an IPv4 address inside that a gateway
	// may forward to: NAT64, 6to4, SIIT and IPv4-compatible addresses.
	Transition
	// Teredo is also a transition form, but reaches its IPv4 address only
	// through a relay outside the network.
	Teredo
)

type classRange struct {
	prefix netip.Prefix
	class  Classes
}

var (
	prefixNAT64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	prefix6to4       = netip.MustParsePrefix("2002::/16")
)

// classRanges may overlap; the longest matching prefix decides.
var classRanges = func() []classRange {
	var ranges []classRange
	add := func(class Classes, prefixes ...string) {
		for _, p := range prefixes {
			ranges = append(ranges, classRange{prefix: netip.MustParsePrefix(p), class: class})
		}
	}
	add(Unspecified, "0.0.0.0/8", "::/128")
	add(Loopback, "127.0.0.0/8", "::1/128")
	add(LinkLocal, "169.254.0.0/16", "fe80::/10")
	add(Metadata, "169.254.169.254/32", "169.254.170.2/32", "100.100.100.200/32", "fd00:ec2::254/128")
	add(Private, "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "fec0::/10")
	add(Shared, "100.64.0.0/10")
	add(Documentation, "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "2001:db8::/32")
	add(Benchmark, "198.18.0.0/15")
	add(Multicast, "224.0.0.0/4", "ff00::/8", "255.255.255.255/32")
	add(ProtocolAssignments, "192.0.0.0/24")
	add(FutureUse, "240.0.0.0/4")
	add(Reserved, "100::/64", "::/8")
	add(Transition, "64:ff9b::/96", prefixNAT64Local.String(), prefix6to4.String(), "::ffff:0:0:0/96", "::/96")
	add(Teredo, "2001::/32")
	return ranges
}()

// ClassOf returns the one class of addr. An IPv4-mapped address has the class
// of its IPv4 address.
func ClassOf(addr netip.Addr) Classes {
	if !addr.IsValid() || addr.Zone() != "" {
		return Invalid
	}
	addr = addr.Unmap()
	class, bits := Public, -1
	for _, r := range classRanges {
		if r.prefix.Bits() > bits && r.prefix.Contains(addr) {
			class, bits = r.class, r.prefix.Bits()
		}
	}
	return class
}

// Contain reports whether addr belongs to one of the classes.
func (c Classes) Contain(addr netip.Addr) bool {
	return c&ClassOf(addr) != 0
}

// MayReach reports whether a connection to addr may end at an address of the
// classes. It is for the classes a caller refuses, not for those it accepts: a
// transition address counts as the IPv4 addresses inside it, one of which is
// enough, and one whose IPv4 address is not known could reach anything. The
// classes Transition and Teredo themselves make no difference.
func (c Classes) MayReach(addr netip.Addr) bool {
	if ClassOf(addr)&(Transition|Teredo) == 0 {
		return c.Contain(addr)
	}
	embedded := EmbeddedIPv4(addr)
	return len(embedded) == 0 || slices.ContainsFunc(embedded, c.Contain)
}

// Overlap returns the first range of the classes that shares addresses with
// prefix. Public and Invalid have no ranges and never overlap. A range of
// another class inside the returned one is not subtracted.
func (c Classes) Overlap(prefix netip.Prefix) (netip.Prefix, bool) {
	for _, r := range classRanges {
		if c&r.class != 0 && prefix.Overlaps(r.prefix) {
			return r.prefix, true
		}
	}
	return netip.Prefix{}, false
}

// EmbeddedIPv4 returns the IPv4 addresses inside a transition address: one
// for NAT64, 6to4, SIIT and IPv4-compatible addresses, server and client for
// Teredo. It returns none for other addresses.
//
// Where the IPv4 address sits in a local-use NAT64 address depends on the
// prefix length of the gateway (RFC 6052 §2.2), which the address does not
// tell. It is read as a /96 prefix if the 32 bits before the last ones are
// zero; the other lengths could then only mean an address like 10.5.0.0,
// which is rarely a host.
// Otherwise it returns none.
func EmbeddedIPv4(addr netip.Addr) []netip.Addr {
	class := ClassOf(addr)
	if class != Transition && class != Teredo {
		return nil
	}
	b := addr.As16()
	switch {
	case class == Teredo:
		client := netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return []netip.Addr{netip.AddrFrom4([4]byte(b[4:8])), client}
	case prefix6to4.Contains(addr):
		return []netip.Addr{netip.AddrFrom4([4]byte(b[2:6]))}
	case prefixNAT64Local.Contains(addr) && [4]byte(b[8:12]) != [4]byte{}:
		return nil
	default:
		return []netip.Addr{netip.AddrFrom4([4]byte(b[12:16]))}
	}
}
