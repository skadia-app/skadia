// Package outboundtest holds one list of example addresses for every rule
// about outgoing requests. A caller states for each of them whether it is
// reachable, so a changed address class shows up at every caller.
package outboundtest

import "testing"

// Address is one example address.
type Address struct {
	Name string
	IP   string
}

// Addresses returns examples of every address class.
func Addresses() []Address {
	return []Address{
		{"public v4", "45.33.0.10"},
		{"public v4 mapped", "::ffff:45.33.0.10"},
		{"public v6", "2a00:1450::1"},

		{"unspecified v4", "0.0.0.0"},
		{"this network v4", "0.1.2.3"},
		{"unspecified v6", "::"},

		{"loopback v4", "127.0.0.1"},
		{"loopback v4 last", "127.255.255.255"},
		{"loopback v4 mapped", "::ffff:127.0.0.1"},
		{"loopback v6", "::1"},

		{"link-local v4", "169.254.1.2"},
		{"link-local v6", "fe80::1"},

		{"metadata v4", "169.254.169.254"},
		{"metadata v4 mapped", "::ffff:a9fe:a9fe"},
		{"metadata v4 container", "169.254.170.2"},
		{"metadata v4 shared", "100.100.100.200"},
		{"metadata v6", "fd00:ec2::254"},

		{"private 10", "10.0.0.5"},
		{"private 10 mapped", "::ffff:10.0.0.5"},
		{"private 172 first", "172.16.0.0"},
		{"private 172 last", "172.31.255.255"},
		{"private 192", "192.168.1.50"},
		{"unique local v6", "fd12::5"},
		{"unique local v6 fc", "fc00::1"},
		{"site-local v6", "fec0::1"},

		{"shared first", "100.64.0.0"},
		{"shared last", "100.127.255.255"},

		{"documentation v4 1", "192.0.2.1"},
		{"documentation v4 2", "198.51.100.1"},
		{"documentation v4 3", "203.0.113.1"},
		{"documentation v6", "2001:db8::1"},
		{"benchmark", "198.18.0.1"},

		{"multicast v4", "224.0.0.1"},
		{"multicast v4 last", "239.255.255.255"},
		{"multicast v6 interface", "ff01::1"},
		{"multicast v6 link", "ff02::1"},
		{"multicast v6 global", "ff0e::1"},
		{"broadcast", "255.255.255.255"},

		{"protocol assignments", "192.0.0.8"},
		{"future use", "240.0.0.1"},
		{"discard-only", "100::1"},
		{"reserved v6", "::ffff:0:0:7f00:1"},

		{"nat64 public", "64:ff9b::2d21:a"},
		{"nat64 loopback", "64:ff9b::7f00:1"},
		{"nat64 metadata", "64:ff9b::a9fe:a9fe"},
		{"nat64 private", "64:ff9b::a00:5"},
		{"local nat64 public", "64:ff9b:1::2d21:a"},
		{"local nat64 public with subnet", "64:ff9b:1:fffe::2d21:a"},
		{"local nat64 private", "64:ff9b:1::a00:5"},
		{"local nat64 private at /48", "64:ff9b:1:a00:0:500::"},
		{"6to4 public", "2002:2d21:a::1"},
		{"6to4 private", "2002:a00:5::1"},
		{"siit public", "::ffff:0:2d21:a"},
		{"siit private", "::ffff:0:a00:5"},
		{"v4-compatible public", "::2d21:a"},
		{"v4-compatible private", "::a00:5"},
		// Server 45.33.0.10; the client address is stored inverted.
		{"teredo public", "2001:0:2d21:a::d2de:fff5"},
		{"teredo private", "2001:0:2d21:a::f5ff:fffa"},
	}
}

// Check compares the outcome of probe for every example address with want.
// An address without an expectation fails, as does an expectation without an
// address.
func Check[T comparable](t *testing.T, want map[string]T, probe func(t *testing.T, ip string) T) {
	t.Helper()
	known := make(map[string]bool, len(want))
	for _, a := range Addresses() {
		known[a.Name] = true
		expected, ok := want[a.Name]
		if !ok {
			t.Errorf("no expectation for %q (%s)", a.Name, a.IP)
			continue
		}
		if got := probe(t, a.IP); got != expected {
			t.Errorf("%s (%s) = %v, want %v", a.Name, a.IP, got, expected)
		}
	}
	for name := range want {
		if !known[name] {
			t.Errorf("expectation for unknown address %q", name)
		}
	}
}
