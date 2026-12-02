package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxyRealIP(t *testing.T) {
	tests := []struct {
		name           string
		trustedCIDRs   string
		remoteAddr     string
		xffHeaders     []string
		wantClientIP   string
		wantRemoteAddr string
		wantTrusted    bool
	}{
		{
			name:         "no trusted proxies ignores XFF",
			trustedCIDRs: "",
			remoteAddr:   "198.51.100.10:12345",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "198.51.100.10",
			wantTrusted:  false,
		},
		{
			name:         "direct untrusted client cannot spoof XFF",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "198.51.100.10:12345",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "198.51.100.10",
			wantTrusted:  false,
		},
		{
			name:           "single trusted proxy takes rightmost untrusted IP and ignores spoofed leftmost",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, 203.0.113.5"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
			wantTrusted:    true,
		},
		{
			name:           "chained trusted proxies walk right to left past trusted hops",
			trustedCIDRs:   "10.0.0.0/8, 172.16.0.0/12",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, 203.0.113.5, 172.16.1.2, 10.0.0.2"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
			wantTrusted:    true,
		},
		{
			name:           "multiple XFF headers walk right to left across headers",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4", "203.0.113.5, 10.0.0.2"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
			wantTrusted:    true,
		},
		{
			name:           "all hops trusted resolves to leftmost valid trusted hop",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"10.0.0.5, 10.0.0.2"},
			wantClientIP:   "10.0.0.5",
			wantRemoteAddr: "10.0.0.5:0",
			wantTrusted:    true,
		},
		{
			name:           "malformed hop stops traversal and does not trust spoofed entry to its left",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, not-an-ip, 10.0.0.2"},
			wantClientIP:   "10.0.0.2",
			wantRemoteAddr: "10.0.0.2:0",
			wantTrusted:    true,
		},
		{
			name:         "malformed rightmost hop keeps direct peer address",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "10.0.0.1:54321",
			xffHeaders:   []string{"1.2.3.4, not-an-ip"},
			wantClientIP: "10.0.0.1",
			wantTrusted:  true,
		},
		{
			name:           "port-qualified IPv4 hop in XFF is parsed cleanly",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4:1111, 203.0.113.5:54321, 10.0.0.2:443"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
			wantTrusted:    true,
		},
		{
			name:           "port-qualified and bracketed IPv6 hops in XFF are parsed cleanly",
			trustedCIDRs:   "10.0.0.0/8, fd00::/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"[2001:db8::99]:1234, [2001:db8::1]:54321, [fd00::2]"},
			wantClientIP:   "2001:db8::1",
			wantRemoteAddr: "[2001:db8::1]:0",
			wantTrusted:    true,
		},
		{
			name:           "IPv6 client behind trusted IPv4 proxy formats RemoteAddr with brackets",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"2001:db8::99, 2001:db8::1"},
			wantClientIP:   "2001:db8::1",
			wantRemoteAddr: "[2001:db8::1]:0",
			wantTrusted:    true,
		},
		{
			name:           "IPv4-mapped IPv6 peer and XFF hops match IPv4 trusted CIDR and unmap cleanly",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "[::ffff:10.0.0.1]:54321",
			xffHeaders:     []string{"1.2.3.4, ::ffff:203.0.113.7, ::ffff:10.0.0.2"},
			wantClientIP:   "203.0.113.7",
			wantRemoteAddr: "203.0.113.7:0",
			wantTrusted:    true,
		},
		{
			name:           "trailing comma and empty trailing XFF header do not collapse to proxy IP",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, 203.0.113.5, ", "   "},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
			wantTrusted:    true,
		},
		{
			name:           "bare single IPv4 and IPv6 trusted proxy entries are accepted",
			trustedCIDRs:   "127.0.0.1, ::1, invalid-cidr",
			remoteAddr:     "[::1]:54321",
			xffHeaders:     []string{"203.0.113.9, 127.0.0.1"},
			wantClientIP:   "203.0.113.9",
			wantRemoteAddr: "203.0.113.9:0",
			wantTrusted:    true,
		},
		{
			name:         "wildcard /0 CIDRs are ignored and cannot enable spoofing",
			trustedCIDRs: "0.0.0.0/0, ::/0",
			remoteAddr:   "198.51.100.10:12345",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "198.51.100.10",
			wantTrusted:  false,
		},
		{
			name:           "bare RemoteAddr without port and IPv6 zone IDs normalize cleanly",
			trustedCIDRs:   "fe80::/10",
			remoteAddr:     "[fe80::1%eth0]:54321",
			xffHeaders:     []string{"203.0.113.11"},
			wantClientIP:   "203.0.113.11",
			wantRemoteAddr: "203.0.113.11:0",
			wantTrusted:    true,
		},
		{
			name:         "all invalid trustedCIDRs leave request untouched",
			trustedCIDRs: "not-a-cidr, 999.999.999.999/24",
			remoteAddr:   "10.0.0.1",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "10.0.0.1",
			wantTrusted:  false,
		},
		{
			name:         "empty XFF keeps direct peer address but marks peer trusted",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "10.0.0.1:54321",
			xffHeaders:   nil,
			wantClientIP: "10.0.0.1",
			wantTrusted:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotClientIP string
			var gotRemoteAddr string
			var gotTrusted bool

			handler := TrustedProxyRealIP(tc.trustedCIDRs)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotClientIP = ClientIP(r)
				gotRemoteAddr = r.RemoteAddr
				gotTrusted = IsFromTrustedProxy(r.Context())
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			req.RemoteAddr = tc.remoteAddr
			for _, h := range tc.xffHeaders {
				req.Header.Add("X-Forwarded-For", h)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if gotClientIP != tc.wantClientIP {
				t.Errorf("ClientIP(r) = %q, want %q (RemoteAddr=%q)", gotClientIP, tc.wantClientIP, gotRemoteAddr)
			}
			if tc.wantRemoteAddr != "" && gotRemoteAddr != tc.wantRemoteAddr {
				t.Errorf("r.RemoteAddr = %q, want %q", gotRemoteAddr, tc.wantRemoteAddr)
			}
			if gotTrusted != tc.wantTrusted {
				t.Errorf("IsFromTrustedProxy(ctx) = %v, want %v", gotTrusted, tc.wantTrusted)
			}
		})
	}
}

func TestClientIPNormalization(t *testing.T) {
	tests := []struct {
		remoteAddr string
		want       string
	}{
		{"203.0.113.5:443", "203.0.113.5"},
		{"203.0.113.5", "203.0.113.5"},
		{"[2001:db8::1]:443", "2001:db8::1"},
		{"[2001:db8::1]", "2001:db8::1"},
		{"[fe80::1%eth0]:54321", "fe80::1"},
		{"[::ffff:192.0.2.1]:8080", "192.0.2.1"},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tc.remoteAddr
		if got := ClientIP(req); got != tc.want {
			t.Errorf("ClientIP(%q) = %q, want %q", tc.remoteAddr, got, tc.want)
		}
	}
}

func TestTrustedProxyRealIP_LargeSpoofedXFFZeroSliceDoS(t *testing.T) {
	// 512 KiB of commas followed by the real client IP appended by a trusted proxy.
	// Scanning right-to-left stops on the first hop without allocating a slice over the prefix.
	hugeXFF := strings.Repeat(",", 512*1024) + "203.0.113.42"

	var gotIP string
	handler := TrustedProxyRealIP("10.0.0.1")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIP = ClientIP(r)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.RemoteAddr = "10.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", hugeXFF)

	allocs := testing.AllocsPerRun(5, func() {
		rec := httptest.NewRecorder()
		reqCopy := req.Clone(context.Background())
		reqCopy.RemoteAddr = "10.0.0.1:12345"
		handler.ServeHTTP(rec, reqCopy)
	})
	if gotIP != "203.0.113.42" {
		t.Fatalf("ClientIP = %q, want 203.0.113.42", gotIP)
	}
	if allocs > 50 {
		t.Fatalf("unexpectedly high allocations (%v) for huge XFF header", allocs)
	}
}

func TestTrustedProxyRealIP_RateLimitSpoofPrevention(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rl := NewRateLimiter(ctx)
	chain := TrustedProxyRealIP("10.0.0.1")(
		RateLimitLoginByIP(rl)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
		),
	)

	// Attacker rotates the leftmost spoofed IP on every request while keeping real IP 203.0.113.99.
	// RateLimitLoginByIP allows burst 20; the 21st request must be throttled with 429.
	for i := range 21 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "10.0.0.1:44321"
		req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i%9))+", 203.0.113.99")
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)

		if i < 20 && rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i+1, rec.Code)
		}
		if i == 20 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("request 21: status = %d, want 429 (spoofed leftmost XFF bypassed rate limit)", rec.Code)
		}
	}
}
