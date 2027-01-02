package middleware

import (
	"net/http"
	"strings"
)

// SecurityHeaders returns middleware that sets CSP, HSTS, and other security headers.
// appIsHTTPS reports whether the app is served over HTTPS, which enables HSTS.
// It is called for every response, so it may follow a setting that changes at
// runtime.
func SecurityHeaders(appIsHTTPS func() bool) func(http.Handler) http.Handler {
	// Build CSP once at init
	csp := strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'", // needed for MapLibre + inline styles
		// Map layers (system, admin and per-user) may use any https tile or
		// style host; the browser fetches their styles and tiles directly.
		// Plain http hosts stay blocked.
		// blob: lets <img> show authenticated downloads (photo thumbnails).
		"img-src 'self' data: blob: https:",
		"connect-src 'self' https:",
		// Videos play from blob: URLs of authenticated downloads.
		"media-src 'self' blob:",
		"font-src 'self'",
		"worker-src 'self' blob:",
		"object-src 'none'",
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"form-action 'self'",
	}, "; ")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", csp)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			// strict-origin-when-cross-origin sends only the origin (never the
			// path or query) on cross-origin requests and nothing on HTTPS→HTTP
			// downgrades. Public raster tile servers reject browser requests
			// without a Referer, so a stricter policy breaks the default base
			// layers. Sensitive responses override this per handler.
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			w.Header().Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=(), payment=(), usb=()")
			w.Header().Set("X-XSS-Protection", "0")

			if appIsHTTPS() {
				w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}

			next.ServeHTTP(w, r)
		})
	}
}
