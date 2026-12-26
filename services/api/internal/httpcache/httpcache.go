// Package httpcache is the one place that words Cache-Control response
// headers. Handlers pick a named policy. A Policy cannot be built outside
// this package, and TestCacheControlIsSetThroughHTTPCache reads the API
// sources for the ways around it.
// The API defaults to NoStore and the guard lists explicit policy writers in policyWriters.
//
// Which policy fits:
//
//   - An answer that belongs to an account, or that an account can lose access
//     to, uses NoStore. Where reuse is needed it uses PrivateRevalidate
//     together with a validator, and the handler checks access before it
//     compares the validator, so that a 304 never precedes the access check.
//   - Policies with a lifetime (PrivateMaxAge, PrivateImmutable,
//     PublicImmutable) are for content that is the same for every account.
//     The places that may use them are listed in that test.
package httpcache

import (
	"net/http"
	"strconv"
	"time"
)

// Policy is the value of a Cache-Control response header. The zero value is
// no policy; Set writes NoStore for it.
type Policy struct{ value string }

// String returns the header value.
func (p Policy) String() string { return p.value }

var (
	// NoStore keeps the answer out of every cache.
	NoStore = Policy{"no-store"}
	// PrivateNoStore has the effect of NoStore. It is the wording some
	// answers have always sent; new code uses NoStore.
	PrivateNoStore = Policy{"private, no-store"}
	// NoCache lets a cache keep the answer but ask the server before each
	// reuse. For the application shell and for event streams.
	NoCache = Policy{"no-cache"}
	// PrivateRevalidate lets only the browser keep the answer, and only for
	// reuse after the server confirmed it. Needs a validator.
	PrivateRevalidate = Policy{"private, no-cache"}
	// PrivateMustRevalidate has the effect of PrivateRevalidate, which already
	// forbids reuse without a confirmation. It is the wording some answers
	// have always sent; new code uses PrivateRevalidate.
	PrivateMustRevalidate = Policy{"private, no-cache, must-revalidate"}
	// PrivateImmutable lets the browser reuse the answer for a year without
	// asking.
	PrivateImmutable = Policy{"private, max-age=31536000, immutable"}
	// PublicImmutable lets every cache reuse the answer for a year without
	// asking. Only for static files with a versioned address.
	PublicImmutable = Policy{"public, max-age=31536000, immutable"}
)

// PrivateMaxAge lets the browser reuse the answer for d without asking.
// Negative durations count as zero.
func PrivateMaxAge(d time.Duration) Policy {
	return Policy{"private, max-age=" + strconv.Itoa(int(max(d, 0).Seconds()))}
}

// Set writes p as the Cache-Control header, replacing an earlier value. An
// answer without a policy would leave the lifetime to the browser, so the
// zero Policy is written as NoStore.
func Set(h http.Header, p Policy) {
	if p.value == "" {
		p = NoStore
	}
	h.Set(headerName, p.value)
}

// IsSet reports whether h already carries a Cache-Control header.
func IsSet(h http.Header) bool {
	return h.Get(headerName) != ""
}

const headerName = "Cache-Control"
