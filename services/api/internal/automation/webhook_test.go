package automation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIsBlockedIP(t *testing.T) {
	cases := []struct {
		ip      string
		blocked bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"10.1.2.3", true},
		{"172.16.0.1", true},
		{"192.168.1.1", true},
		{"169.254.169.254", true},
		{"fe80::1", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:a9fe:a9fe", true},
		{"64:ff9b::127.0.0.1%eth0", true},
		{"fe80::1%eth0", true},
		{"100.64.0.1", true},
		{"64:ff9b::127.0.0.1", true},
		{"64:ff9b:1::1", true},
		{"2002:7f00:0001::1", true},
		{"2001::1", true},
		{"::ffff:0:127.0.0.1", true},   // SIIT
		{"::ffff:0:0:127.0.0.1", true}, // reserved ::/8 form
		{"::127.0.0.1", true},          // IPv4-compatible
		{"fec0::1", true},
		{"fc00::1", true},
		{"fd12::1", true},
		{"198.18.0.1", true},
		{"192.0.2.1", true},
		{"198.51.100.1", true},
		{"203.0.113.1", true},
		{"224.0.0.1", true},
		{"ff02::1", true},
		{"255.255.255.255", true},
		{"240.0.0.1", true},
		{"0.0.0.0", true},
		{"0.1.2.3", true},
		{"::", true},
		{"100::1", true},
		{"2001:db8::1", true},
		{"not-an-ip", true},
		{"", true},
		// Public addresses.
		{"45.33.0.10", false},
		{"::ffff:45.33.0.10", false},
		{"2a00:1450::1", false},
	}
	for _, tc := range cases {
		if got := isBlockedIP(tc.ip); got != tc.blocked {
			t.Errorf("isBlockedIP(%q) = %v, want %v", tc.ip, got, tc.blocked)
		}
	}
}

func TestIsHardBlockedIP(t *testing.T) {
	hard := []string{
		"127.0.0.1", "127.9.9.9", "::1", "::ffff:127.0.0.1", "0.0.0.0", "::",
		"169.254.169.254", "169.254.170.2", "100.100.100.200", "fd00:ec2::254",
		"fe80::1", "224.0.0.1", "ff02::1", "255.255.255.255",
		// IPv6 forms embedding an IPv4 address.
		"::7f00:1", "::a00:5", "::ffff:0:7f00:1", "64:ff9b::7f00:1", "64:ff9b::a00:5",
		"64:ff9b:1::a00:5", "2002:7f00:1::1", "2002:a00:5::1",
	}
	for _, s := range hard {
		if !isHardBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("isHardBlockedIP(%s) = false, want true", s)
		}
	}
	if !isHardBlockedIP(netip.MustParseAddr("fd12::1%eth0")) {
		t.Error("address with zone must be hard-blocked")
	}
	if !isHardBlockedIP(netip.Addr{}) {
		t.Error("invalid address must be hard-blocked")
	}
	for _, s := range []string{"10.0.0.5", "192.168.1.50", "fd12::5", "100.64.0.1", "45.33.0.10"} {
		if isHardBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("isHardBlockedIP(%s) = true, want false (allowlist-overridable)", s)
		}
	}
}

func TestParseWebhookEndpointPolicy_Rejects(t *testing.T) {
	bad := []string{
		"hub.lan",                  // portless host
		"192.168.1.50",             // portless IP
		"10.0.0.0/24",              // portless CIDR
		"[fd12::5]",                // portless IPv6
		"hub.lan:",                 // empty port
		"hub.lan:0",                // port 0
		"hub.lan:65536",            // port out of range
		"hub.lan:80a",              // non-numeric port
		"0.0.0.0/0:80",             // /0
		"[::/0]:80",                // /0
		"*:80",                     // wildcard
		"*.lan:80",                 // wildcard
		"[fe80::1%eth0]:80",        // zone
		"[fd12::5%25eth0]:80",      // zone (escaped)
		"169.254.169.254:80",       // metadata
		"169.254.170.2:80",         // metadata
		"100.100.100.200:80",       // metadata
		"[fd00:ec2::254]:80",       // metadata
		"169.254.0.0/16:80",        // link-local range
		"[fe80::/10]:80",           // link-local range
		"127.0.0.1:8080",           // loopback
		"127.0.0.0/8:8080",         // loopback range
		"0.0.0.0/1:80",             // overlaps loopback
		"[::1]:8080",               // loopback
		"[::ffff:127.0.0.1]:80",    // mapped loopback
		"localhost:8080",           // loopback name
		"LocalHost.:8080",          // canonicalized loopback name
		"app.localhost:8080",       // loopback name
		"postgres:5432",            // internal service
		"API:8080",                 // internal service, canonicalized
		"litellm.:4000",            // internal service, trailing dot
		"fd12::5:80",               // unbracketed IPv6
		"[10.0.0.1]:80",            // bracketed IPv4
		"[fd12::5:80",              // missing bracket
		"[fd12::5]80",              // missing colon
		"bad_host!:80",             // invalid hostname
		"10.0.0:80",                // numeric pseudo-hostname
		":80",                      // empty host
		"hub.lan:8123,localhost:1", // one bad entry invalidates all
		"[::a00:5]:80",             // IPv4-compatible
		"[::ffff:0:a00:5]:80",      // SIIT
		"[64:ff9b::a00:5]:80",      // NAT64
		"[64:ff9b::/96]:80",        // NAT64 range
		"[64:ff9b:1::5]:80",        // local-use NAT64
		"[64:ff9b::/16]:80",        // overlaps NAT64
		"[2002:a00:5::1]:80",       // 6to4
		"[2002::/16]:80",           // 6to4 range
		"[2000::/3]:80",            // overlaps 6to4
	}
	for _, raw := range bad {
		if p, err := ParseWebhookEndpointPolicy(raw); err == nil {
			t.Errorf("ParseWebhookEndpointPolicy(%q) = %+v, want error", raw, p)
		}
	}
}

func TestParseWebhookEndpointPolicy_Accepts(t *testing.T) {
	p, err := ParseWebhookEndpointPolicy(" Hub.LAN.:8123 , 192.168.1.50:8123,10.0.0.0/24:8080,[fd12::5]:443,[fd34::/64]:9000,")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	checks := []struct {
		host string
		port uint16
		addr string
		want bool
	}{
		{"hub.lan", 8123, "", true},
		{"hub.lan", 8124, "", false},
		{"other.lan", 8123, "", false},
		{"x", 8123, "192.168.1.50", true},
		{"x", 8123, "::ffff:192.168.1.50", true},
		{"x", 8123, "192.168.1.51", false},
		{"x", 8080, "10.0.0.200", true},
		{"x", 8080, "10.0.1.1", false},
		{"x", 8081, "10.0.0.200", false},
		{"x", 443, "fd12::5", true},
		{"x", 9000, "fd34::abcd", true},
		{"x", 9000, "fd35::1", false},
		{"x", 8080, "fd34::1%eth0", false},
	}
	for _, c := range checks {
		var addr netip.Addr
		if c.addr != "" {
			addr = netip.MustParseAddr(c.addr)
		}
		if got := p.Allows(c.host, c.port, addr); got != c.want {
			t.Errorf("Allows(%q, %d, %s) = %v, want %v", c.host, c.port, c.addr, got, c.want)
		}
	}
}

func TestParseWebhookEndpointPolicy_Empty(t *testing.T) {
	for _, raw := range []string{"", "   ", ","} {
		p, err := ParseWebhookEndpointPolicy(raw)
		if err != nil {
			t.Fatalf("ParseWebhookEndpointPolicy(%q): %v", raw, err)
		}
		if !p.Empty() || p.Allows("hub.lan", 80, netip.MustParseAddr("10.0.0.1")) {
			t.Errorf("policy from %q must allow nothing", raw)
		}
	}
	var nilPolicy *WebhookEndpointPolicy
	if nilPolicy.Allows("hub.lan", 80, netip.MustParseAddr("10.0.0.1")) {
		t.Error("nil policy must allow nothing")
	}
}

// errTestDialReached signals that all dial-time checks passed.
var errTestDialReached = errors.New("test: dial reached")

// testSender builds a sender whose resolver returns ips for every hostname
// and whose dialer records the pinned address. When target is non-empty the
// dialer connects there (a local test server) instead of the pinned address;
// otherwise it returns errTestDialReached. All address checks run unchanged.
func testSender(t *testing.T, policy *WebhookEndpointPolicy, ips []string, target string) (*webhookSender, *atomic.Value) {
	t.Helper()
	var pinned atomic.Value
	s := newWebhookSender(policy,
		func(_ context.Context, _ string) ([]string, error) { return ips, nil },
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			pinned.Store(addr)
			if target == "" {
				return nil, errTestDialReached
			}
			var d net.Dialer
			return d.DialContext(ctx, network, target)
		})
	t.Cleanup(s.transport.CloseIdleConnections)
	return s, &pinned
}

func mustPolicy(t *testing.T, raw string) *WebhookEndpointPolicy {
	t.Helper()
	p, err := ParseWebhookEndpointPolicy(raw)
	if err != nil {
		t.Fatalf("ParseWebhookEndpointPolicy(%q): %v", raw, err)
	}
	return p
}

func countingServer(t *testing.T, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestWebhookSender_SchemeAndPolicy(t *testing.T) {
	ctx := context.Background()
	payload := []byte(`{}`)

	t.Run("plain http to public address rejected", func(t *testing.T) {
		s, pinned := testSender(t, nil, []string{"45.33.0.10"}, "")
		err := s.send(ctx, "http://hook.example:80/x", payload)
		if !errors.Is(err, errPlainHTTPNotAllowlisted) {
			t.Fatalf("err = %v, want errPlainHTTPNotAllowlisted", err)
		}
		if pinned.Load() != nil {
			t.Fatal("dial must not be attempted")
		}
	})

	t.Run("allowlisted hostname resolving to IPv4-embedding IPv6 rejected", func(t *testing.T) {
		for _, ip := range []string{"64:ff9b::7f00:1", "64:ff9b:1::a00:5", "2002:7f00:1::1", "::7f00:1"} {
			s, pinned := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{ip}, "")
			err := s.send(ctx, "https://hub.lan:8123/x", payload)
			if err == nil || !strings.Contains(err.Error(), "forbidden address") {
				t.Fatalf("%s: err = %v, want hard block", ip, err)
			}
			if pinned.Load() != nil {
				t.Fatalf("%s: dial must not be attempted", ip)
			}
		}
	})

	t.Run("https to public address passes checks and pins first IP", func(t *testing.T) {
		s, pinned := testSender(t, nil, []string{"45.33.0.10", "45.33.0.11"}, "")
		err := s.send(ctx, "https://hook.example/x", payload)
		if !errors.Is(err, errTestDialReached) {
			t.Fatalf("err = %v, want dial reached", err)
		}
		if got := pinned.Load(); got != "45.33.0.10:443" {
			t.Fatalf("pinned = %v, want 45.33.0.10:443", got)
		}
	})

	t.Run("https to private address without allowlist rejected", func(t *testing.T) {
		s, pinned := testSender(t, nil, []string{"192.168.1.50"}, "")
		err := s.send(ctx, "https://hub.lan:8123/x", payload)
		if err == nil || !strings.Contains(err.Error(), "SSRF blocked") {
			t.Fatalf("err = %v, want SSRF block", err)
		}
		if pinned.Load() != nil {
			t.Fatal("dial must not be attempted")
		}
	})

	t.Run("mixed public and private resolution rejected", func(t *testing.T) {
		s, _ := testSender(t, nil, []string{"45.33.0.10", "10.0.0.1"}, "")
		if err := s.send(ctx, "https://hook.example/x", payload); err == nil || !strings.Contains(err.Error(), "SSRF blocked") {
			t.Fatalf("err = %v, want SSRF block", err)
		}
	})

	t.Run("plain http with hostname allowlist delivered", func(t *testing.T) {
		srv, hits := countingServer(t, http.StatusOK)
		s, pinned := testSender(t, mustPolicy(t, "HUB.lan.:8123"), []string{"192.168.1.50"}, srv.Listener.Addr().String())
		if err := s.send(ctx, "http://hub.lan:8123/hook", payload); err != nil {
			t.Fatalf("send: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1", hits.Load())
		}
		if got := pinned.Load(); got != "192.168.1.50:8123" {
			t.Fatalf("pinned = %v", got)
		}
	})

	t.Run("plain http with CIDR allowlist delivered after DNS", func(t *testing.T) {
		srv, hits := countingServer(t, http.StatusNoContent)
		s, _ := testSender(t, mustPolicy(t, "192.168.1.0/24:8123"), []string{"192.168.1.50"}, srv.Listener.Addr().String())
		if err := s.send(ctx, "http://hub.lan:8123/hook", payload); err != nil {
			t.Fatalf("send: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1", hits.Load())
		}
	})

	t.Run("plain http to public IP covered by allowlist delivered", func(t *testing.T) {
		srv, _ := countingServer(t, http.StatusOK)
		s, _ := testSender(t, mustPolicy(t, "45.33.0.10:80"), []string{"45.33.0.10"}, srv.Listener.Addr().String())
		if err := s.send(ctx, "http://hook.example/hook", payload); err != nil {
			t.Fatalf("send: %v", err)
		}
	})

	t.Run("CIDR allowlist with wrong port rejected", func(t *testing.T) {
		s, pinned := testSender(t, mustPolicy(t, "192.168.1.0/24:8123"), []string{"192.168.1.50"}, "")
		if err := s.send(ctx, "http://hub.lan:9000/hook", payload); err == nil {
			t.Fatal("want error")
		}
		if pinned.Load() != nil {
			t.Fatal("dial must not be attempted")
		}
	})

	t.Run("allowlisted host resolving partly outside allowlist rejected for plain http", func(t *testing.T) {
		s, _ := testSender(t, mustPolicy(t, "192.168.1.50:80"), []string{"192.168.1.50", "45.33.0.10"}, "")
		if err := s.send(ctx, "http://hub.lan/hook", payload); !errors.Is(err, errPlainHTTPNotAllowlisted) {
			t.Fatalf("err = %v, want errPlainHTTPNotAllowlisted", err)
		}
	})

	t.Run("hard-blocked address never overridable", func(t *testing.T) {
		for _, ip := range []string{"127.0.0.1", "169.254.169.254", "::1", "::ffff:127.0.0.1", "0.0.0.0"} {
			s, pinned := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{ip}, "")
			if err := s.send(ctx, "http://hub.lan:8123/hook", payload); err == nil || !strings.Contains(err.Error(), "forbidden address") {
				t.Fatalf("%s: err = %v, want hard block", ip, err)
			}
			if pinned.Load() != nil {
				t.Fatalf("%s: dial must not be attempted", ip)
			}
		}
	})

	t.Run("pre-dial rejections", func(t *testing.T) {
		s, pinned := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{"45.33.0.10"}, "")
		for _, u := range []string{
			"ftp://hook.example/x",
			"file:///etc/passwd",
			"gopher://hook.example/x",
			"https://localhost/x",
			"https://LOCALHOST./x",
			"https://foo.localhost/x",
			"http://postgres:5432/x",
			"https://Garage./x",
			"https://user:pw" + "@" + "hook.example/x", // userinfo; split so it is not read as an address
			"https:///x",
			"://bad",
		} {
			if err := s.send(ctx, u, payload); err == nil {
				t.Errorf("%s: want error", u)
			}
		}
		if pinned.Load() != nil {
			t.Fatal("dial must not be attempted")
		}
	})

	t.Run("IP literal with zone rejected", func(t *testing.T) {
		s, pinned := testSender(t, nil, nil, "")
		if err := s.send(ctx, "https://[fe80::1%25eth0]/x", payload); err == nil {
			t.Fatal("want error")
		}
		if pinned.Load() != nil {
			t.Fatal("dial must not be attempted")
		}
	})

	t.Run("IP literal skips DNS and is checked", func(t *testing.T) {
		s, pinned := testSender(t, nil, nil, "")
		if err := s.send(ctx, "https://10.0.0.1/x", payload); err == nil || !strings.Contains(err.Error(), "SSRF blocked") {
			t.Fatalf("err = %v, want SSRF block", err)
		}
		if err := s.send(ctx, "https://45.33.0.10/x", payload); !errors.Is(err, errTestDialReached) {
			t.Fatalf("err = %v, want dial reached", err)
		}
		if got := pinned.Load(); got != "45.33.0.10:443" {
			t.Fatalf("pinned = %v", got)
		}
	})

	t.Run("empty DNS result rejected", func(t *testing.T) {
		s, _ := testSender(t, nil, []string{}, "")
		if err := s.send(ctx, "https://hook.example/x", payload); err == nil {
			t.Fatal("want error")
		}
	})

	t.Run("error does not leak URL path or query", func(t *testing.T) {
		s, _ := testSender(t, nil, []string{"45.33.0.10"}, "")
		err := s.send(ctx, "https://hook.example/secret-token?key=topsecret", payload)
		if err == nil {
			t.Fatal("want error")
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("error leaks URL secret: %v", err)
		}
	})

	t.Run("HTTP error status reported", func(t *testing.T) {
		srv, _ := countingServer(t, http.StatusInternalServerError)
		s, _ := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{"192.168.1.50"}, srv.Listener.Addr().String())
		if err := s.send(ctx, "http://hub.lan:8123/hook", payload); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("err = %v, want HTTP 500", err)
		}
	})
}

func TestWebhookSender_RedirectNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/hook", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	s, _ := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{"192.168.1.50"}, srv.Listener.Addr().String())
	err := s.send(context.Background(), "http://hub.lan:8123/hook", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "webhook redirects are disabled") {
		t.Fatalf("err = %v, want redirect error", err)
	}
	if targetHits.Load() != 0 {
		t.Fatal("redirect target must not be requested")
	}
}

func TestWebhookSender_ContextCancel(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })

	s, _ := testSender(t, mustPolicy(t, "hub.lan:8123"), []string{"192.168.1.50"}, srv.Listener.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var err error
	wg.Go(func() { err = s.send(ctx, "http://hub.lan:8123/hook", []byte(`{}`)) })
	cancel()
	wg.Wait()
	if err == nil {
		t.Fatal("want error after cancel")
	}
}

// TestSendWebhookContext_ProductionResolverBlocksLoopback exercises the
// production resolver and dialer: a local test server is unreachable even
// with an allowlist installed.
func TestSendWebhookContext_ProductionResolverBlocksLoopback(t *testing.T) {
	srv, hits := countingServer(t, http.StatusOK)
	t.Cleanup(func() { SetDefaultWebhookPolicy(nil) })

	SetDefaultWebhookPolicy(mustPolicy(t, "hub.lan:8123,10.0.0.0/8:80"))
	if err := SendWebhookContext(context.Background(), srv.URL, []byte(`{}`)); err == nil {
		t.Fatal("loopback webhook must fail")
	}
	if err := sendWebhookWithPolicy(context.Background(), srv.URL, []byte(`{}`), nil); err == nil {
		t.Fatal("loopback webhook must fail")
	}
	if hits.Load() != 0 {
		t.Fatalf("server hit %d times", hits.Load())
	}
}

func TestSetDefaultWebhookPolicy_SwapsSharedTransport(t *testing.T) {
	t.Cleanup(func() { SetDefaultWebhookPolicy(nil) })
	before := defaultWebhookSender.Load()
	p := mustPolicy(t, "hub.lan:8123")
	SetDefaultWebhookPolicy(p)
	after := defaultWebhookSender.Load()
	if after == before || after.transport == before.transport {
		t.Fatal("SetDefaultWebhookPolicy must install a new transport")
	}
	if after.policy != p {
		t.Fatal("policy not installed")
	}
	if defaultWebhookSender.Load() != after {
		t.Fatal("sender must be stable between policy changes")
	}
}
