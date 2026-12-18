package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// handlerWithAppURL returns a handler whose effective app.url is appURL.
func handlerWithAppURL(appURL string) *Handler {
	return &Handler{Settings: settings.NewStoreForTest(map[string]string{"app.url": appURL})}
}

// written runs set against a recorder and parses the Set-Cookie header back.
func written(t *testing.T, set func(http.ResponseWriter)) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	set(w)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one Set-Cookie header, got %d", len(cookies))
	}
	return cookies[0]
}

// TestAuthCookieAttributes pins the attributes each auth cookie is emitted
// with, using the same expressions as the handlers.
func TestAuthCookieAttributes(t *testing.T) {
	h := handlerWithAppURL("http://app.example.test")
	plainReq := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	expires := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name        string
		set         func(http.ResponseWriter)
		wantName    string
		wantValue   string
		wantPath    string
		wantSite    http.SameSite
		wantMaxAge  int // as parsed back: a cleared cookie reads as -1
		wantExpires time.Time
	}{
		{"refresh", func(w http.ResponseWriter) { h.setAppURLCookie(w, refreshCookie("tok")) },
			"skadia_refresh", "tok", "/api/v1/auth", http.SameSiteStrictMode, 604800, time.Time{}},
		{"refresh cleared", func(w http.ResponseWriter) { h.setAppURLCookie(w, refreshCookie("").cleared()) },
			"skadia_refresh", "", "/api/v1/auth", http.SameSiteStrictMode, -1, time.Time{}},
		{"oauth state", func(w http.ResponseWriter) { h.setAppURLCookie(w, oauthStateCookie("state")) },
			"oauth_state", "state", "/api/v1/auth/social", http.SameSiteLaxMode, 300, time.Time{}},
		{"oauth state cleared", func(w http.ResponseWriter) { h.setAppURLCookie(w, oauthStateCookie("").cleared()) },
			"oauth_state", "", "/api/v1/auth/social", http.SameSiteLaxMode, -1, time.Time{}},
		{"social locale", func(w http.ResponseWriter) { h.setAppURLCookie(w, socialLocaleCookie("it")) },
			"oauth_locale", "it", "/api/v1/auth/social", http.SameSiteLaxMode, 300, time.Time{}},
		{"social locale cleared", func(w http.ResponseWriter) { h.setAppURLCookie(w, socialLocaleCookie("").cleared()) },
			"oauth_locale", "", "/api/v1/auth/social", http.SameSiteLaxMode, -1, time.Time{}},
		{"export download", func(w http.ResponseWriter) {
			h.setRequestSchemeCookie(w, plainReq, dataExportDownloadCookie("secret", expires))
		}, "skadia_gdpr_download", "secret", "/api/v1/downloads/gdpr/data-export/", http.SameSiteLaxMode, 60, expires},
		{"export download cleared", func(w http.ResponseWriter) {
			h.setRequestSchemeCookie(w, plainReq, clearedDataExportDownloadCookie())
		}, "skadia_gdpr_download", "", "/api/v1/downloads/gdpr/data-export/", http.SameSiteLaxMode, -1, time.Unix(0, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := written(t, tc.set)
			if c.Name != tc.wantName || c.Value != tc.wantValue || c.Path != tc.wantPath {
				t.Errorf("got name=%q value=%q path=%q, want %q %q %q", c.Name, c.Value, c.Path, tc.wantName, tc.wantValue, tc.wantPath)
			}
			if c.SameSite != tc.wantSite || c.MaxAge != tc.wantMaxAge {
				t.Errorf("got samesite=%v maxage=%d, want %v %d", c.SameSite, c.MaxAge, tc.wantSite, tc.wantMaxAge)
			}
			if tc.wantExpires.IsZero() {
				if c.RawExpires != "" {
					t.Errorf("unexpected Expires attribute %q", c.RawExpires)
				}
			} else if !c.Expires.Equal(tc.wantExpires) {
				t.Errorf("Expires = %v, want %v", c.Expires, tc.wantExpires)
			}
			if !c.HttpOnly {
				t.Error("expected HttpOnly")
			}
			if c.Secure {
				t.Error("expected no Secure attribute for an HTTP app URL and a plain HTTP request")
			}
		})
	}
}

func TestAuthCookieSecure(t *testing.T) {
	plainReq := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	tlsReq := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	proxyReq := httptest.NewRequest(http.MethodGet, "http://internal/", nil)
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq = proxyReq.WithContext(middleware.WithTrustedProxyContext(proxyReq.Context(), true))
	spoofedReq := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	spoofedReq.Header.Set("X-Forwarded-Proto", "https")

	httpsApp := handlerWithAppURL("https://app.example.test")
	httpApp := handlerWithAppURL("http://app.example.test")
	download := dataExportDownloadCookie("s", time.Time{})

	cases := []struct {
		name string
		set  func(http.ResponseWriter)
		want bool
	}{
		// The app-URL setter takes no request on purpose: the refresh and
		// OAuth cookies follow the app.url setting only.
		{"app URL setter, HTTPS app URL", func(w http.ResponseWriter) { httpsApp.setAppURLCookie(w, refreshCookie("t")) }, true},
		{"app URL setter, HTTP app URL", func(w http.ResponseWriter) { httpApp.setAppURLCookie(w, oauthStateCookie("s")) }, false},
		{"request setter, HTTPS app URL", func(w http.ResponseWriter) { httpsApp.setRequestSchemeCookie(w, plainReq, download) }, true},
		{"request setter, direct TLS", func(w http.ResponseWriter) { httpApp.setRequestSchemeCookie(w, tlsReq, download) }, true},
		{"request setter, trusted proxy", func(w http.ResponseWriter) { httpApp.setRequestSchemeCookie(w, proxyReq, download) }, true},
		{"request setter, spoofed proto", func(w http.ResponseWriter) { httpApp.setRequestSchemeCookie(w, spoofedReq, download) }, false},
		{"request setter, plain HTTP", func(w http.ResponseWriter) { httpApp.setRequestSchemeCookie(w, plainReq, download) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := written(t, tc.set).Secure; got != tc.want {
				t.Errorf("Secure = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsRequestHTTPS_TrustedProxyGating(t *testing.T) {
	t.Run("ignores spoofed X-Forwarded-Proto from untrusted peer", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://example.test/download", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		if isRequestHTTPS(req) {
			t.Fatal("isRequestHTTPS returned true for untrusted peer with X-Forwarded-Proto: https")
		}
	})

	t.Run("returns true for direct TLS without trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://example.test/download", nil)
		req.TLS = &tls.ConnectionState{}
		if !isRequestHTTPS(req) {
			t.Fatal("isRequestHTTPS returned false for direct TLS request")
		}
	})

	t.Run("honors rightmost X-Forwarded-Proto from trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://internal/download", nil)
		req.Header.Set("X-Forwarded-Proto", "http, https")
		req = req.WithContext(middleware.WithTrustedProxyContext(req.Context(), true))
		if !isRequestHTTPS(req) {
			t.Fatal("isRequestHTTPS returned false for trusted proxy with X-Forwarded-Proto: https")
		}

		reqHTTP := httptest.NewRequest(http.MethodGet, "http://internal/download", nil)
		reqHTTP.Header.Set("X-Forwarded-Proto", "https, http")
		reqHTTP = reqHTTP.WithContext(middleware.WithTrustedProxyContext(reqHTTP.Context(), true))
		if isRequestHTTPS(reqHTTP) {
			t.Fatal("isRequestHTTPS returned true when rightmost trusted proto was http")
		}
	})
}
