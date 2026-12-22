package model_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

// The browser loads map layers itself, so shared addresses stay allowed: a map
// server in a VPN is reached that way.
func TestMapLayerBlockedAddresses(t *testing.T) {
	const (
		open    = false
		blocked = true
	)
	want := map[string]bool{
		"public v4":        open,
		"public v4 mapped": open,
		"public v6":        open,

		"unspecified v4":  blocked,
		"this network v4": blocked,
		"unspecified v6":  blocked,

		"loopback v4":        blocked,
		"loopback v4 last":   blocked,
		"loopback v4 mapped": blocked,
		"loopback v6":        blocked,

		"link-local v4": blocked,
		"link-local v6": blocked,

		"metadata v4":           blocked,
		"metadata v4 mapped":    blocked,
		"metadata v4 container": blocked,
		"metadata v4 shared":    blocked,
		"metadata v6":           blocked,

		"private 10":         blocked,
		"private 10 mapped":  blocked,
		"private 172 first":  blocked,
		"private 172 last":   blocked,
		"private 192":        blocked,
		"unique local v6":    blocked,
		"unique local v6 fc": blocked,
		"site-local v6":      blocked,

		"shared first": open,
		"shared last":  open,

		"documentation v4 1": open,
		"documentation v4 2": open,
		"documentation v4 3": open,
		"documentation v6":   open,
		"benchmark":          open,

		"multicast v4":           blocked,
		"multicast v4 last":      blocked,
		"multicast v6 interface": blocked,
		"multicast v6 link":      blocked,
		"multicast v6 global":    blocked,
		"broadcast":              blocked,

		"protocol assignments": open,
		"future use":           open,
		"discard-only":         open,
		"reserved v6":          open,

		"nat64 public":                   open,
		"nat64 loopback":                 open,
		"nat64 metadata":                 open,
		"nat64 private":                  open,
		"local nat64 public":             open,
		"local nat64 public with subnet": open,
		"local nat64 private":            open,
		"local nat64 private at /48":     open,
		"6to4 public":                    open,
		"6to4 private":                   open,
		"siit public":                    open,
		"siit private":                   open,
		"v4-compatible public":           open,
		"v4-compatible private":          open,
		"teredo public":                  open,
		"teredo private":                 open,
	}
	outboundtest.Check(t, want, func(t *testing.T, ip string) bool {
		host := ip
		if netip.MustParseAddr(ip).Is6() {
			host = "[" + ip + "]"
		}
		return model.ValidateURLTemplate(t.Context(), "https://"+host+"/{z}/{x}/{y}.png", true) != nil
	})
}

func TestMapLayerUnreadableAddress(t *testing.T) {
	checker := model.NewLayerAddressChecker(t.Context(), func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{}}, nil
	})
	if err := checker.URLTemplate("https://tiles.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrPrivateIPBlocked) {
		t.Errorf("err = %v, want ErrPrivateIPBlocked", err)
	}
}
