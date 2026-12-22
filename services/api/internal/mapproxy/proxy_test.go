package mapproxy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

type reach string

const (
	open   reach = "open"   // public: a layer of the instance needs no entry
	listed reach = "listed" // only with an allowlist entry
	closed reach = "closed" // never
)

func TestCheckAddr_Ranges(t *testing.T) {
	want := map[string]reach{
		"public v4": open, "public v4 mapped": open, "public v6": open,
		"unspecified v4": closed, "this network v4": closed, "unspecified v6": closed,
		"loopback v4": closed, "loopback v4 last": closed, "loopback v4 mapped": closed, "loopback v6": closed,
		"link-local v4": closed, "link-local v6": closed,
		"metadata v4": closed, "metadata v4 mapped": closed, "metadata v4 container": closed, "metadata v4 shared": closed, "metadata v6": closed,
		"private 10": listed, "private 10 mapped": listed, "private 172 first": listed, "private 172 last": listed, "private 192": listed,
		"unique local v6": listed, "unique local v6 fc": listed, "site-local v6": listed,
		"shared first": listed, "shared last": listed,
		"documentation v4 1": listed, "documentation v4 2": listed, "documentation v4 3": listed, "documentation v6": listed, "benchmark": listed,
		"multicast v4": closed, "multicast v4 last": closed, "multicast v6 interface": closed, "multicast v6 link": closed, "multicast v6 global": closed, "broadcast": closed,
		"protocol assignments": listed, "future use": listed, "discard-only": listed, "reserved v6": listed,
		"nat64 public": open, "nat64 loopback": closed, "nat64 metadata": closed, "nat64 private": listed,
		"local nat64 public": closed, "local nat64 public with subnet": closed, "local nat64 private": closed, "local nat64 private at /48": closed,
		"6to4 public": open, "6to4 private": listed, "siit public": open, "siit private": listed,
		"v4-compatible public": open, "v4-compatible private": listed, "teredo public": open, "teredo private": listed,
	}
	allowlist, err := ParseAllowedEndpoints("tiles.example.org:443")
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{Allowlist: allowlist})
	outboundtest.Check(t, want, func(_ *testing.T, ip string) reach {
		addr := netip.MustParseAddr(ip)
		switch {
		case p.checkAddr("other.example.org", 443, addr, true) == nil:
			return open
		case p.checkAddr("tiles.example.org", 443, addr, false) == nil:
			return listed
		}
		return closed
	})
}

func TestServerPool(t *testing.T) {
	p := newServerPool()
	server := model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}
	acquire := func(ctx context.Context) func(outcome) {
		t.Helper()
		release, err := p.acquire(ctx, server, "layer")
		if err != nil {
			t.Fatal(err)
		}
		return release
	}

	// An answer in between ends the row of failures.
	for _, result := range []outcome{noConnection, noConnection, answered, noConnection, noConnection, unknown, noAnswer, noAnswer} {
		acquire(t.Context())(result)
	}
	acquire(t.Context())(answered)
	if len(p.unreachable.failing) != 0 || len(p.unanswered.failing) != 0 || len(p.gate.entries) != 0 {
		t.Error("server without news is remembered")
	}

	releases := make([]func(outcome), maxConnsPerServer)
	for i := range releases {
		releases[i] = acquire(t.Context())
	}
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := p.acquire(short, server, "layer"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one request too many: got %v", err)
	}
	other := server
	other.Port = 8080
	if release, err := p.acquire(t.Context(), other, "layer"); err != nil {
		t.Errorf("another server: %v", err)
	} else {
		release(answered)
	}
	for _, release := range releases {
		release(unknown)
	}
	if len(p.gate.entries) != 0 {
		t.Errorf("%d servers remembered", len(p.gate.entries))
	}
}

func TestCheckTarget_FailedLookup(t *testing.T) {
	p := New(Config{Lookup: func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", Server: "192.0.2.53:53"}
	}})
	err := p.CheckTarget(t.Context(), model.InstanceMapLayer, model.TileServer{Scheme: "https", Host: "gone.example.org", Port: 443})
	if !errors.Is(err, model.ErrHostResolutionFailed) || strings.Contains(err.Error(), "192.0.2.53") {
		t.Errorf("got %v", err)
	}
}

// Without an entry that can match, the answer needs no lookup.
func TestCheckTarget_UnlistedNameIsNotLookedUp(t *testing.T) {
	allowlist, err := ParseAllowedEndpoints("nas.example.org:80,192.168.1.0/24:8080")
	if err != nil {
		t.Fatal(err)
	}
	looked := false
	p := New(Config{Allowlist: allowlist, Lookup: func(context.Context, string) ([]string, error) {
		looked = true
		return nil, &net.DNSError{Err: "no such host"}
	}})
	for _, tc := range []struct {
		scope  model.MapLayerScope
		server model.TileServer
		lookup bool
	}{
		{model.OwnMapLayer, model.TileServer{Scheme: "https", Host: "tiles.example.org", Port: 443}, false},
		{model.InstanceMapLayer, model.TileServer{Scheme: "http", Host: "tiles.example.org", Port: 80}, false},
		{model.InstanceMapLayer, model.TileServer{Scheme: "https", Host: "tiles.example.org", Port: 443}, true},
		{model.OwnMapLayer, model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}, true},
		{model.OwnMapLayer, model.TileServer{Scheme: "http", Host: "other.example.org", Port: 8080}, true},
	} {
		looked = false
		want := model.ErrProxyTargetNotAllowed
		if tc.lookup {
			want = model.ErrHostResolutionFailed
		}
		if err := p.CheckTarget(t.Context(), tc.scope, tc.server); !errors.Is(err, want) || looked != tc.lookup {
			t.Errorf("%s layer from %s: got %v, looked up %t", tc.scope, tc.server, err, looked)
		}
	}
}

// A server that is switched off closes no connections. Requests on those kept
// from before must not end the pause that new ones have started.
func TestServerPool_NoAnswerKeepsThePause(t *testing.T) {
	p := newServerPool()
	server := model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}
	releases := make([]func(outcome), pauseAfter+1)
	for i := range releases {
		var err error
		if releases[i], err = p.acquire(t.Context(), server, "layer"); err != nil {
			t.Fatal(err)
		}
	}
	for _, release := range releases[:pauseAfter] {
		release(noConnection)
	}
	releases[pauseAfter](noAnswer)
	if _, err := p.acquire(t.Context(), server, "layer"); err == nil {
		t.Error("the pause has ended")
	}
}

func TestPauses_ForgetsOldFailures(t *testing.T) {
	p := newPauses[string]()
	now := time.Now()
	p.now = func() time.Time { return now }
	for range pauseAfter - 1 {
		p.failed("old")
	}
	now = now.Add(forgetTime)
	p.failed("new")
	if len(p.failing) != 1 {
		t.Errorf("%d remembered, want 1", len(p.failing))
	}
	p.failed("old")
	if rest := p.rest("old"); rest != 0 {
		t.Errorf("paused for %s after failures long ago", rest)
	}
}

func TestParseAllowedEndpoints(t *testing.T) {
	for _, raw := range []string{"", "nas.lan:8080, 192.168.1.50:8080,10.0.0.0/24:80,[fd12::5]:443"} {
		if _, err := ParseAllowedEndpoints(raw); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"nas.lan", "localhost:80", "postgres:5432", "martin:3000", "127.0.0.1:80", "169.254.169.254:80",
		"169.254.0.0/16:80", "[::1]:80", "[fe80::1]:80", "[64:ff9b::a00:1]:80", "0.0.0.0/0:80", "*.lan:80",
	} {
		if _, err := ParseAllowedEndpoints(raw); err == nil || !strings.Contains(err.Error(), AllowedEndpointsVariable) {
			t.Errorf("%q: got %v", raw, err)
		}
	}
}
