package outbound

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParseAllowlist_Rules(t *testing.T) {
	rules := AllowlistRules{
		Variable:      "EXAMPLE_ENDPOINTS",
		Never:         Loopback | Metadata,
		ForbiddenHost: func(host string) bool { return host == "db" },
	}
	for raw, wantErr := range map[string]string{
		"hub.lan:80,10.0.0.0/8:80": "",
		"169.254.0.9:80":           "", // link-local is not in Never
		"127.0.0.1:80":             "address 127.0.0.1 is hard-blocked",
		"[::ffff:127.0.0.1]:80":    "is hard-blocked",
		"100.64.0.0/10:80":         "overlaps hard-blocked range 100.100.100.200/32",
		"DB.:5432":                 `hostname "db" is hard-blocked`,
	} {
		_, err := ParseAllowlist(raw, rules)
		if wantErr == "" {
			if err != nil {
				t.Errorf("ParseAllowlist(%q): %v", raw, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), wantErr) || !strings.HasPrefix(err.Error(), "EXAMPLE_ENDPOINTS entry ") {
			t.Errorf("ParseAllowlist(%q) = %v, want %q", raw, err, wantErr)
		}
	}
}

func TestParseAllowlist_RulesAreRequired(t *testing.T) {
	forbidden := func(string) bool { return false }
	for _, rules := range []AllowlistRules{{ForbiddenHost: forbidden}, {Never: Loopback}} {
		if _, err := ParseAllowlist("", rules); err == nil {
			t.Errorf("rules %+v accepted", rules)
		}
	}
}

// IPv4 addresses written as IPv6 mean the same as the plain ones.
func TestAllowlist_MappedAddresses(t *testing.T) {
	rules := AllowlistRules{Never: Loopback, ForbiddenHost: func(string) bool { return false }}
	for _, raw := range []string{"10.1.0.0/16:80", "[::ffff:10.1.0.0/112]:80", "10.1.0.5:80", "[::ffff:10.1.0.5]:80"} {
		allowlist, err := ParseAllowlist(raw, rules)
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		for addr, want := range map[string]bool{"10.1.0.5": true, "::ffff:10.1.0.5": true, "10.2.0.5": false} {
			if got := allowlist.Allows("", 80, netip.MustParseAddr(addr)); got != want {
				t.Errorf("%s allows %s = %v, want %v", raw, addr, got, want)
			}
		}
	}
	for raw, wantErr := range map[string]string{
		"0.0.0.0/0:80":              "/0 prefixes",
		"[::ffff:0.0.0.0/96]:80":    "/0 prefixes",
		"[10.0.0.0/8]:80":           "must be bracketed",
		"[::ffff:127.0.0.0/104]:80": "overlaps hard-blocked range",
	} {
		if _, err := ParseAllowlist(raw, rules); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("ParseAllowlist(%q) = %v, want %q", raw, err, wantErr)
		}
	}
}
