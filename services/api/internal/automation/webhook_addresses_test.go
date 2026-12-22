package automation

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

// webhookReach is how far a webhook gets towards an address.
type webhookReach string

const (
	reachOpen      webhookReach = "open"           // HTTPS without an allowlist entry
	reachAllowlist webhookReach = "with allowlist" // only with an allowlist entry
	reachNever     webhookReach = "never"
)

func TestWebhookReachableAddresses(t *testing.T) {
	want := map[string]webhookReach{
		"public v4":        reachOpen,
		"public v4 mapped": reachOpen,
		"public v6":        reachOpen,

		"unspecified v4":  reachNever,
		"this network v4": reachNever,
		"unspecified v6":  reachNever,

		"loopback v4":        reachNever,
		"loopback v4 last":   reachNever,
		"loopback v4 mapped": reachNever,
		"loopback v6":        reachNever,

		"link-local v4": reachNever,
		"link-local v6": reachNever,

		"metadata v4":           reachNever,
		"metadata v4 mapped":    reachNever,
		"metadata v4 container": reachNever,
		"metadata v4 shared":    reachNever,
		"metadata v6":           reachNever,

		"private 10":         reachAllowlist,
		"private 10 mapped":  reachAllowlist,
		"private 172 first":  reachAllowlist,
		"private 172 last":   reachAllowlist,
		"private 192":        reachAllowlist,
		"unique local v6":    reachAllowlist,
		"unique local v6 fc": reachAllowlist,
		"site-local v6":      reachAllowlist,

		"shared first": reachAllowlist,
		"shared last":  reachAllowlist,

		"documentation v4 1": reachAllowlist,
		"documentation v4 2": reachAllowlist,
		"documentation v4 3": reachAllowlist,
		"documentation v6":   reachAllowlist,
		"benchmark":          reachAllowlist,

		"multicast v4":           reachNever,
		"multicast v4 last":      reachNever,
		"multicast v6 interface": reachNever,
		"multicast v6 link":      reachNever,
		"multicast v6 global":    reachNever,
		"broadcast":              reachNever,

		"protocol assignments": reachAllowlist,
		"future use":           reachAllowlist,
		"discard-only":         reachAllowlist,
		"reserved v6":          reachAllowlist,

		"nat64 public":                   reachNever,
		"nat64 loopback":                 reachNever,
		"nat64 metadata":                 reachNever,
		"nat64 private":                  reachNever,
		"local nat64 public":             reachNever,
		"local nat64 public with subnet": reachNever,
		"local nat64 private":            reachNever,
		"local nat64 private at /48":     reachNever,
		"6to4 public":                    reachNever,
		"6to4 private":                   reachNever,
		"siit public":                    reachNever,
		"siit private":                   reachNever,
		"v4-compatible public":           reachNever,
		"v4-compatible private":          reachNever,
		"teredo public":                  reachAllowlist,
		"teredo private":                 reachAllowlist,
	}
	outboundtest.Check(t, want, func(t *testing.T, ip string) webhookReach {
		reaches := func(policy *outbound.Allowlist) bool {
			s, _ := testSender(t, policy, []string{ip}, "")
			return errors.Is(s.send(context.Background(), "https://hub.example/x", nil), errTestDialReached)
		}
		switch {
		case reaches(nil):
			return reachOpen
		case reaches(mustPolicy(t, "hub.example:443")):
			return reachAllowlist
		default:
			return reachNever
		}
	})
}

// The name is public for the first connection and private for the next one.
func TestWebhookSender_NameThatTurnsPrivate(t *testing.T) {
	ips := []string{"45.33.0.10"}
	s, pinned := testSender(t, nil, ips, "")
	if err := s.send(t.Context(), "https://hook.example/x", nil); !errors.Is(err, errTestDialReached) {
		t.Fatalf("err = %v, want dial reached", err)
	}
	ips[0] = "10.0.0.5"
	if err := s.send(t.Context(), "https://hook.example/x", nil); err == nil || errors.Is(err, errTestDialReached) {
		t.Errorf("err = %v, want the private address refused", err)
	}
	if got := pinned.Load(); got != "45.33.0.10:443" {
		t.Errorf("dialed %v after the name turned private", got)
	}
}

// The transport turns full-width letters into plain ones, so the name must be
// checked in the form the dialer gets.
func TestWebhookSender_ServiceNameInFullWidthLetters(t *testing.T) {
	s, pinned := testSender(t, mustPolicy(t, "10.0.0.0/24:443"), []string{"10.0.0.5"}, "")
	err := s.send(t.Context(), "https://\uff50ostgres/x", nil)
	if err == nil || !strings.Contains(err.Error(), "is not allowed") {
		t.Errorf("err = %v, want the service name refused", err)
	}
	if got := pinned.Load(); got != nil {
		t.Errorf("dialed %v", got)
	}
}
