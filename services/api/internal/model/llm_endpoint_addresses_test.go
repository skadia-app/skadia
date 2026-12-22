package model

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

func TestLLMReachableAddresses(t *testing.T) {
	const (
		anywhere  = "any name, allowed name, allowed address, container host"
		local     = "allowed name, allowed address, container host"
		container = "container host"
		never     = ""
	)
	want := map[string]string{
		"public v4":        anywhere,
		"public v4 mapped": anywhere,
		"public v6":        anywhere,

		"unspecified v4":  never,
		"this network v4": never,
		"unspecified v6":  never,

		"loopback v4":        never,
		"loopback v4 last":   never,
		"loopback v4 mapped": never,
		"loopback v6":        never,

		"link-local v4": container,
		"link-local v6": container,

		"metadata v4":           never,
		"metadata v4 mapped":    never,
		"metadata v4 container": never,
		"metadata v4 shared":    never,
		"metadata v6":           never,

		"private 10":         local,
		"private 10 mapped":  local,
		"private 172 first":  local,
		"private 172 last":   local,
		"private 192":        local,
		"unique local v6":    local,
		"unique local v6 fc": local,
		"site-local v6":      local,

		"shared first": local,
		"shared last":  local,

		"documentation v4 1": anywhere,
		"documentation v4 2": anywhere,
		"documentation v4 3": anywhere,
		"documentation v6":   anywhere,
		"benchmark":          local,

		"multicast v4":           never,
		"multicast v4 last":      never,
		"multicast v6 interface": never,
		"multicast v6 link":      never,
		"multicast v6 global":    never,
		"broadcast":              never,

		"protocol assignments": local,
		"future use":           never,
		"discard-only":         anywhere,
		"reserved v6":          anywhere,

		"nat64 public":                   local,
		"nat64 loopback":                 never,
		"nat64 metadata":                 never,
		"nat64 private":                  local,
		"local nat64 public":             local,
		"local nat64 public with subnet": local,
		"local nat64 private":            local,
		"local nat64 private at /48":     never,
		"6to4 public":                    local,
		"6to4 private":                   local,
		"siit public":                    local,
		"siit private":                   local,
		"v4-compatible public":           local,
		"v4-compatible private":          local,
		"teredo public":                  local,
		"teredo private":                 local,
	}
	outboundtest.Check(t, want, llmReach)
}

var errTestDialed = errors.New("test: dial reached")

// llmReach lists the ways an LLM endpoint may lead to ip.
func llmReach(t *testing.T, ip string) string {
	t.Helper()
	reaches := func(host, allowed string) bool {
		policy, err := ParseLLMEndpointAllowlist(allowed)
		if err != nil {
			return false
		}
		policy.ownIPs = map[netip.Addr]struct{}{}
		lookup := func(context.Context, string) ([]string, error) { return []string{ip}, nil }
		_, saveErr := policy.EvaluateDial(t.Context(), host, "8000", lookup)

		dialer := policy.WithLookupHost(lookup).Dialer()
		dialer.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errTestDialed }
		_, dialErr := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort(host, "8000"))
		connects := errors.Is(dialErr, errTestDialed)
		if connects != (saveErr == nil) {
			t.Errorf("%s with %q: saving gives %v, connecting %v", host, allowed, saveErr, dialErr)
		}
		return connects
	}
	var ways string
	for _, way := range []struct {
		name, host, allowed string
	}{
		{"any name", "llm.example", ""},
		{"allowed name", "llm.example", "llm.example:8000"},
		{"allowed address", "llm.example", net.JoinHostPort(ip, "8000")},
		{"container host", "host.containers.internal", ""},
	} {
		if reaches(way.host, way.allowed) {
			if ways != "" {
				ways += ", "
			}
			ways += way.name
		}
	}
	return ways
}

// The name is public for the first connection and private for the next one.
func TestLLMDialer_NameThatTurnsPrivate(t *testing.T) {
	answer := "45.33.0.10"
	var dialed []string
	dialer := new(LLMEndpointPolicy).Dialer()
	dialer.Lookup = func(context.Context, string) ([]string, error) { return []string{answer}, nil }
	dialer.Dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		return nil, errTestDialed
	}
	if _, err := dialer.DialContext(t.Context(), "tcp", "llm.example:443"); !errors.Is(err, errTestDialed) {
		t.Fatal(err)
	}
	answer = "10.0.0.5"
	if _, err := dialer.DialContext(t.Context(), "tcp", "llm.example:443"); !errors.Is(err, ErrLLMEndpointBlocked) {
		t.Errorf("err = %v, want ErrLLMEndpointBlocked", err)
	}
	if want := []string{"45.33.0.10:443"}; !slices.Equal(dialed, want) {
		t.Errorf("dialed %v, want %v", dialed, want)
	}
}

// The port of a built-in local host is checked before the name is resolved.
func TestLLMDialer_LocalHosts(t *testing.T) {
	lookups := 0
	dialer := (&LLMEndpointPolicy{ownIPs: map[netip.Addr]struct{}{}}).Dialer()
	dialer.Lookup = func(_ context.Context, host string) ([]string, error) {
		lookups++
		if host == "ollama" {
			return []string{"10.89.0.7"}, nil
		}
		return []string{"169.254.1.2"}, nil
	}
	dialer.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errTestDialed }
	for _, address := range []string{"ollama:11434", "host.containers.internal:11434"} {
		if _, err := dialer.DialContext(t.Context(), "tcp", address); !errors.Is(err, errTestDialed) {
			t.Errorf("%s: %v", address, err)
		}
	}
	lookups = 0
	for _, address := range []string{"ollama:80", "host.containers.internal:5432", "postgres:5432", "localhost:8000"} {
		if _, err := dialer.DialContext(t.Context(), "tcp", address); !errors.Is(err, ErrLLMEndpointBlocked) {
			t.Errorf("%s: err = %v, want ErrLLMEndpointBlocked", address, err)
		}
	}
	if lookups != 0 {
		t.Errorf("%d lookups for hosts that are rejected by name", lookups)
	}
}

// Where the IPv4 address sits in a local-use NAT64 address outside the /96 form
// depends on the gateway, so it could be any address.
func TestLLMDialer_UnknownEmbeddedAddress(t *testing.T) {
	if got := llmReach(t, "64:ff9b:1:1:2:3:2d21:a"); got != "" {
		t.Errorf("reachable as %s", got)
	}
}

func TestParseLLMEndpointAllowlist_ForbiddenRanges(t *testing.T) {
	for entry, accepted := range map[string]bool{
		"[fd00:ec2::254]:8000":             false,
		"[fd00:ec2::/32]:8000":             false,
		"[fd00::/8]:8000":                  false,
		"llm.example=[fd00:ec2::/32]:8000": false,
		"[fd12:3456::/32]:8000":            true,
		"100.100.100.200/32:8000":          false,
		"100.100.100.0/24:8000":            true,
	} {
		if _, err := ParseLLMEndpointAllowlist(entry); (err == nil) != accepted {
			t.Errorf("%s: err = %v, want accepted = %v", entry, err, accepted)
		}
	}
}

func TestLLMPolicy_PinnedRange(t *testing.T) {
	policy, err := ParseLLMEndpointAllowlist("llm.example=10.1.0.0/16:9000,host.containers.internal=10.1.0.0/16:9000")
	if err != nil {
		t.Fatal(err)
	}
	policy.ownIPs = map[netip.Addr]struct{}{}
	for _, tc := range []struct {
		host, addr string
		allowed    bool
	}{
		{"llm.example", "10.1.0.5", true},
		{"llm.example", "::ffff:10.1.0.5", true},
		{"llm.example", "10.2.0.5", false},
		// The built-in local hosts are not restricted by the range.
		{"host.containers.internal", "10.2.0.5", true},
	} {
		if err := policy.CheckAddr(tc.host, 9000, netip.MustParseAddr(tc.addr)); (err == nil) != tc.allowed {
			t.Errorf("%s at %s: err = %v, want allowed = %v", tc.host, tc.addr, err, tc.allowed)
		}
	}
}
