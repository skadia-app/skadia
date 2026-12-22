package outbound

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

func TestClassOf(t *testing.T) {
	want := map[string]Classes{
		"public v4":        Public,
		"public v4 mapped": Public,
		"public v6":        Public,

		"unspecified v4":  Unspecified,
		"this network v4": Unspecified,
		"unspecified v6":  Unspecified,

		"loopback v4":        Loopback,
		"loopback v4 last":   Loopback,
		"loopback v4 mapped": Loopback,
		"loopback v6":        Loopback,

		"link-local v4": LinkLocal,
		"link-local v6": LinkLocal,

		"metadata v4":           Metadata,
		"metadata v4 mapped":    Metadata,
		"metadata v4 container": Metadata,
		"metadata v4 shared":    Metadata,
		"metadata v6":           Metadata,

		"private 10":         Private,
		"private 10 mapped":  Private,
		"private 172 first":  Private,
		"private 172 last":   Private,
		"private 192":        Private,
		"unique local v6":    Private,
		"unique local v6 fc": Private,
		"site-local v6":      Private,

		"shared first": Shared,
		"shared last":  Shared,

		"documentation v4 1": Documentation,
		"documentation v4 2": Documentation,
		"documentation v4 3": Documentation,
		"documentation v6":   Documentation,
		"benchmark":          Benchmark,

		"multicast v4":           Multicast,
		"multicast v4 last":      Multicast,
		"multicast v6 interface": Multicast,
		"multicast v6 link":      Multicast,
		"multicast v6 global":    Multicast,
		"broadcast":              Multicast,

		"protocol assignments": ProtocolAssignments,
		"future use":           FutureUse,
		"discard-only":         Reserved,
		"reserved v6":          Reserved,

		"nat64 public":                   Transition,
		"nat64 loopback":                 Transition,
		"nat64 metadata":                 Transition,
		"nat64 private":                  Transition,
		"local nat64 public":             Transition,
		"local nat64 public with subnet": Transition,
		"local nat64 private":            Transition,
		"local nat64 private at /48":     Transition,
		"6to4 public":                    Transition,
		"6to4 private":                   Transition,
		"siit public":                    Transition,
		"siit private":                   Transition,
		"v4-compatible public":           Transition,
		"v4-compatible private":          Transition,
		"teredo public":                  Teredo,
		"teredo private":                 Teredo,
	}
	outboundtest.Check(t, want, func(t *testing.T, ip string) Classes {
		return ClassOf(netip.MustParseAddr(ip))
	})
}

func TestClassOf_Invalid(t *testing.T) {
	for _, addr := range []netip.Addr{
		{},
		netip.MustParseAddr("fe80::1%eth0"),
		netip.MustParseAddr("2a00:1450::1%eth0"),
		netip.MustParseAddr("::ffff:45.33.0.10%eth0"),
	} {
		if got := ClassOf(addr); got != Invalid {
			t.Errorf("ClassOf(%q) = %b, want Invalid", addr, got)
		}
	}
}

func TestEmbeddedIPv4(t *testing.T) {
	for ip, want := range map[string][]string{
		"64:ff9b::a00:5":         {"10.0.0.5"},
		"64:ff9b::2d21:a":        {"45.33.0.10"},
		"64:ff9b:1::2d21:a":      nil,
		"64:ff9b:1:fffe::2d21:a": nil,
		"64:ff9b:1::a00:5":       nil,
		"64:ff9b:1:fffe::a00:5":  nil,
		"::ffff:0:a00:5":         {"10.0.0.5"},
		"::a00:5":                {"10.0.0.5"},
		"2002:a00:5::1":          {"10.0.0.5"},
		// Server first, then the client, which is stored inverted.
		"2001:0:2d21:a::f5ff:fffa": {"45.33.0.10", "10.0.0.5"},
		// The gateway's prefix length decides where the address sits.
		"64:ff9b:1:a00:0:500::":     nil,
		"64:ff9b:1:a00:0:500:1:1":   nil,
		"::1":                       nil,
		"::":                        nil,
		"10.0.0.5":                  nil,
		"::ffff:10.0.0.5":           nil,
		"2a00:1450::a00:5":          nil,
		"64:ff9b::a00:5%eth0":       nil,
		"::ffff:0:0:7f00:1":         nil,
		"64:ff9b:2::a00:5":          nil,
		"2001:db8:2d21:a::f5ff:fff": nil,
	} {
		var got []string
		for _, addr := range EmbeddedIPv4(netip.MustParseAddr(ip)) {
			got = append(got, addr.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("EmbeddedIPv4(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestMayReach(t *testing.T) {
	blocked := Private
	for ip, want := range map[string]bool{
		"10.0.0.5":                 true,
		"45.33.0.10":               false,
		"64:ff9b::a00:5":           true,
		"64:ff9b::2d21:a":          false,
		"64:ff9b:1:a00:0:500::":    true,
		"2001:0:2d21:a::f5ff:fffa": true, // private client behind a public server
		"2001:0:a00:5::d2de:fff5":  true, // private server
	} {
		if got := blocked.MayReach(netip.MustParseAddr(ip)); got != want {
			t.Errorf("MayReach(%s) = %v, want %v", ip, got, want)
		}
	}
}

// Every range starts and ends where the list says: the addresses next to it
// belong to another class.
func TestClassOf_RangeEdges(t *testing.T) {
	for _, tc := range []struct {
		first, last string
		class       Classes
		before      Classes
		after       Classes
	}{
		{"0.0.0.0", "0.255.255.255", Unspecified, Invalid, Public},
		{"10.0.0.0", "10.255.255.255", Private, Public, Public},
		{"100.64.0.0", "100.100.100.199", Shared, Public, Metadata},
		{"100.100.100.200", "100.100.100.200", Metadata, Shared, Shared},
		{"100.100.100.201", "100.127.255.255", Shared, Metadata, Public},
		{"127.0.0.0", "127.255.255.255", Loopback, Public, Public},
		{"169.254.0.0", "169.254.169.253", LinkLocal, Public, Metadata},
		{"169.254.169.255", "169.254.170.1", LinkLocal, Metadata, Metadata},
		{"169.254.170.3", "169.254.255.255", LinkLocal, Metadata, Public},
		{"172.16.0.0", "172.31.255.255", Private, Public, Public},
		{"192.0.0.0", "192.0.0.255", ProtocolAssignments, Public, Public},
		{"192.0.2.0", "192.0.2.255", Documentation, Public, Public},
		{"192.168.0.0", "192.168.255.255", Private, Public, Public},
		{"198.18.0.0", "198.19.255.255", Benchmark, Public, Public},
		{"198.51.100.0", "198.51.100.255", Documentation, Public, Public},
		{"203.0.113.0", "203.0.113.255", Documentation, Public, Public},
		{"224.0.0.0", "239.255.255.255", Multicast, Public, FutureUse},
		{"240.0.0.0", "255.255.255.254", FutureUse, Multicast, Multicast},
		{"255.255.255.255", "255.255.255.255", Multicast, FutureUse, Invalid},

		{"::", "::", Unspecified, Invalid, Loopback},
		{"::1", "::1", Loopback, Unspecified, Transition},
		{"::2", "::ffff:ffff", Transition, Loopback, Reserved},
		{"::ffff:0:0:0", "::ffff:0:ffff:ffff", Transition, Reserved, Reserved},
		{"64:ff9b::", "64:ff9b::ffff:ffff", Transition, Reserved, Reserved},
		{"64:ff9b:1::", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff", Transition, Reserved, Reserved},
		{"64:ff9b:2::", "ff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", Reserved, Transition, Reserved},
		{"100::", "100::ffff:ffff:ffff:ffff", Reserved, Reserved, Public},
		{"2001::", "2001:0:ffff:ffff:ffff:ffff:ffff:ffff", Teredo, Public, Public},
		{"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", Documentation, Public, Public},
		{"2002::", "2002:ffff:ffff:ffff:ffff:ffff:ffff:ffff", Transition, Public, Public},
		{"fc00::", "fd00:ec2::253", Private, Public, Metadata},
		{"fd00:ec2::255", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", Private, Metadata, Public},
		{"fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", LinkLocal, Public, Private},
		{"fec0::", "feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", Private, LinkLocal, Multicast},
		{"ff00::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", Multicast, Private, Invalid},
	} {
		first, last := netip.MustParseAddr(tc.first), netip.MustParseAddr(tc.last)
		for _, edge := range []struct {
			addr netip.Addr
			want Classes
		}{{first.Prev(), tc.before}, {first, tc.class}, {last, tc.class}, {last.Next(), tc.after}} {
			if got := ClassOf(edge.addr); got != edge.want {
				t.Errorf("%s-%s: ClassOf(%s) = %b, want %b", tc.first, tc.last, edge.addr, got, edge.want)
			}
		}
	}
}

// A local-use NAT64 address cannot identify its network's translation prefix.
// A public-looking suffix therefore cannot prove that a refused range is safe.
func TestMayReach_LocalNAT64RequiresTranslationPrefix(t *testing.T) {
	for _, ip := range []string{
		"64:ff9b:1::2d21:a",
		"64:ff9b:1:fffe::2d21:a",
		"64:ff9b:1:a00:0:500::",
	} {
		addr := netip.MustParseAddr(ip)
		for _, refused := range []Classes{Loopback, Private, Metadata, LinkLocal} {
			if !refused.MayReach(addr) {
				t.Errorf("%s: MayReach(%b) = false without a translation prefix", ip, refused)
			}
		}
	}
}
