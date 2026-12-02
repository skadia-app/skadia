package middleware

import (
	"net/http"
	"net/http/httptest"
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
	}{
		{
			name:         "no trusted proxies ignores XFF",
			trustedCIDRs: "",
			remoteAddr:   "198.51.100.10:12345",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "198.51.100.10",
		},
		{
			name:         "direct untrusted client cannot spoof XFF",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "198.51.100.10:12345",
			xffHeaders:   []string{"203.0.113.5"},
			wantClientIP: "198.51.100.10",
		},
		{
			name:           "single trusted proxy takes rightmost untrusted IP and ignores spoofed leftmost",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, 203.0.113.5"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
		},
		{
			name:           "chained trusted proxies walk right to left past trusted hops",
			trustedCIDRs:   "10.0.0.0/8, 172.16.0.0/12",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, 203.0.113.5, 172.16.1.2, 10.0.0.2"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
		},
		{
			name:           "multiple XFF headers walk right to left across headers",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4", "203.0.113.5, 10.0.0.2"},
			wantClientIP:   "203.0.113.5",
			wantRemoteAddr: "203.0.113.5:0",
		},
		{
			name:           "all hops trusted resolves to leftmost valid trusted hop",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"10.0.0.5, 10.0.0.2"},
			wantClientIP:   "10.0.0.5",
			wantRemoteAddr: "10.0.0.5:0",
		},
		{
			name:           "malformed hop stops traversal and does not trust spoofed entry to its left",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"1.2.3.4, not-an-ip, 10.0.0.2"},
			wantClientIP:   "10.0.0.2",
			wantRemoteAddr: "10.0.0.2:0",
		},
		{
			name:         "malformed rightmost hop keeps direct peer address",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "10.0.0.1:54321",
			xffHeaders:   []string{"1.2.3.4, not-an-ip"},
			wantClientIP: "10.0.0.1",
		},
		{
			name:           "IPv6 client behind trusted IPv4 proxy formats RemoteAddr with brackets",
			trustedCIDRs:   "10.0.0.0/8",
			remoteAddr:     "10.0.0.1:54321",
			xffHeaders:     []string{"2001:db8::99, 2001:db8::1"},
			wantClientIP:   "2001:db8::1",
			wantRemoteAddr: "[2001:db8::1]:0",
		},
		{
			name:           "bare single IPv4 and IPv6 trusted proxy entries are accepted",
			trustedCIDRs:   "127.0.0.1, ::1, invalid-cidr",
			remoteAddr:     "[::1]:54321",
			xffHeaders:     []string{"203.0.113.9, 127.0.0.1"},
			wantClientIP:   "203.0.113.9",
			wantRemoteAddr: "203.0.113.9:0",
		},
		{
			name:         "empty XFF keeps direct peer address",
			trustedCIDRs: "10.0.0.0/8",
			remoteAddr:   "10.0.0.1:54321",
			xffHeaders:   nil,
			wantClientIP: "10.0.0.1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotClientIP string
			var gotRemoteAddr string

			handler := TrustedProxyRealIP(tc.trustedCIDRs)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotClientIP = ClientIP(r)
				gotRemoteAddr = r.RemoteAddr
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
		})
	}
}
