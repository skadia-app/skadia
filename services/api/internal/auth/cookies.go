package auth

import (
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// authCookie describes one HttpOnly cookie set by the auth handlers. Each
// cookie has a descriptor next to its handler; the Secure attribute is chosen
// by the setter, not stored here. A zero expires is omitted.
type authCookie struct {
	name     string
	value    string
	path     string
	sameSite http.SameSite
	maxAge   int
	expires  time.Time
}

// cleared turns c into a deletion: empty value and Max-Age=0. A cookie that
// carries an Expires date is cleared with the Unix epoch as its date.
func (c authCookie) cleared() authCookie {
	c.value = ""
	c.maxAge = -1
	if !c.expires.IsZero() {
		c.expires = time.Unix(0, 0)
	}
	return c
}

func (c authCookie) httpCookie(secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     c.name,
		Value:    c.value,
		Path:     c.path,
		Expires:  c.expires,
		MaxAge:   c.maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: c.sameSite,
	}
}

// setAppURLCookie follows the effective app URL and requires Secure while
// its configuration is unavailable or invalid (see AppURLRequiresSecureCookies).
func (h *Handler) setAppURLCookie(w http.ResponseWriter, c authCookie) {
	http.SetCookie(w, c.httpCookie(h.Settings.AppURLRequiresSecureCookies()))
}

// setRequestSchemeCookie writes c with the Secure attribute set when the
// app URL requires Secure cookies or the request itself arrived over HTTPS. On an
// instance served over plain HTTP the cookie stays without Secure, because
// browsers drop Secure cookies there. Code scanning flags this call because
// Secure can be false; any cookie written here shares that one reviewed
// finding, so use it only for cookies read back on the origin of the request
// that set them.
func (h *Handler) setRequestSchemeCookie(w http.ResponseWriter, r *http.Request, c authCookie) {
	http.SetCookie(w, c.httpCookie(h.Settings.AppURLRequiresSecureCookies() || isRequestHTTPS(r)))
}

// isRequestHTTPS reports whether r arrived over TLS, directly or through a
// trusted reverse proxy that set X-Forwarded-Proto. The header is ignored
// from untrusted peers, and only its rightmost value counts.
func isRequestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !middleware.IsFromTrustedProxy(r.Context()) {
		return false
	}
	xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.LastIndexByte(xfp, ','); idx >= 0 {
		xfp = strings.TrimSpace(xfp[idx+1:])
	}
	return strings.EqualFold(xfp, "https")
}
