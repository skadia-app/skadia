package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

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
