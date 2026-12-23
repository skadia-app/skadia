package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// 500K: Ausgelegt für 100K User mit multiplen IPs + User-IDs als Keys.
const maxRateLimitEntries = 500_000

// rateLimitCapacityWarned fires once when capacity is exceeded; reset after each cleanup cycle.
var rateLimitCapacityWarned atomic.Bool

// RateLimiter manages per-key rate limiters with automatic cleanup.
type RateLimiter struct {
	limiters sync.Map // map[string]*limiterEntry
	size     atomic.Int64
	// clock returns the current time; nil means time.Now. Tests set it so that
	// no tokens are refilled while they use up a burst.
	clock func() time.Time
}

func (rl *RateLimiter) now() time.Time {
	if rl.clock != nil {
		return rl.clock()
	}
	return time.Now()
}

type limiterEntry struct {
	limiter *rate.Limiter
	// lastSeen is stored as Unix nanoseconds in an atomic int64 so concurrent
	// Allow() writers and the cleanup goroutine reader cannot tear or race.
	lastSeen atomic.Int64
}

// NewRateLimiter creates a rate limiter and starts a background cleanup goroutine.
// The cleanup goroutine stops when ctx is cancelled.
func NewRateLimiter(ctx context.Context) *RateLimiter {
	rl := &RateLimiter{}
	go rl.cleanup(ctx, 15*time.Minute)
	return rl
}

// Allow checks if a request from the given key is allowed.
func (rl *RateLimiter) Allow(key string, rps float64, burst int) bool {
	now := rl.now()
	// Fast path: key already exists.
	if entry, ok := rl.limiters.Load(key); ok {
		e := entry.(*limiterEntry)
		e.lastSeen.Store(now.UnixNano())
		return e.limiter.AllowN(now, 1)
	}

	// Cap map size to prevent memory exhaustion under attack.
	if rl.size.Load() >= maxRateLimitEntries {
		if rateLimitCapacityWarned.CompareAndSwap(false, true) {
			slog.Warn("rate limiter capacity exceeded, failing open", "size", rl.size.Load())
		}
		return true // fail open — DoS protection shouldn't become DoS
	}

	// Use LoadOrStore to avoid race between concurrent first-time callers.
	newEntry := &limiterEntry{
		limiter: rate.NewLimiter(rate.Limit(rps), burst),
	}
	newEntry.lastSeen.Store(now.UnixNano())
	actual, loaded := rl.limiters.LoadOrStore(key, newEntry)
	e := actual.(*limiterEntry)
	e.lastSeen.Store(now.UnixNano())
	if !loaded {
		rl.size.Add(1)
	}
	return e.limiter.AllowN(now, 1)
}

// IsLimited checks whether key currently has fewer than 1.0 tokens available
// without consuming a token or creating an entry. Returns false if key is absent.
func (rl *RateLimiter) IsLimited(key string) bool {
	if rl == nil {
		return false
	}
	entry, ok := rl.limiters.Load(key)
	if !ok {
		return false
	}
	e := entry.(*limiterEntry)
	return e.limiter.TokensAt(rl.now()) < 1.0
}

// Invalidate removes the rate limiter entry for key, forcing the next request
// from that key to start with a fresh limit/burst. Use this when an admin changes
// a rate-limit setting and wants the new value to take effect immediately for a
// specific key rather than waiting up to 15 min for the cleanup cycle.
//
// TODO(STATE.md): Wire this into the settings-store update path so that a change
// to library.user_map_layer_rate_limit_per_10min immediately evicts all
// "maplayer:user:" prefixed entries. Currently the cleanup goroutine handles this
// naturally for inactive users; active users see the old limit until their entry
// expires (acceptable for this administrative operation).
func (rl *RateLimiter) Invalidate(key string) {
	if _, loaded := rl.limiters.LoadAndDelete(key); loaded {
		rl.size.Add(-1)
	}
}

// removeIdle drops the entries that nobody used for longer than maxAge.
func (rl *RateLimiter) removeIdle(maxAge time.Duration) {
	now := rl.now()
	rl.limiters.Range(func(key, value any) bool {
		e := value.(*limiterEntry)
		if now.Sub(time.Unix(0, e.lastSeen.Load())) > maxAge {
			rl.limiters.Delete(key)
			rl.size.Add(-1)
		}
		return true
	})
}

func (rl *RateLimiter) cleanup(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			rl.removeIdle(interval)
			rateLimitCapacityWarned.Store(false)
		case <-ctx.Done():
			return
		}
	}
}

// normalizeIPForRateLimit normalizes IPs for rate limiting keys.
// IPv6 addresses are reduced to /64 prefix to prevent per-address rotation attacks.
func normalizeIPForRateLimit(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ip
	}
	// IPv4: use full address.
	if parsed.To4() != nil {
		return parsed.String()
	}
	// IPv6: use /64 prefix.
	mask := net.CIDRMask(64, 128)
	return parsed.Mask(mask).String()
}

// RateLimitLoginByIP rate-limits login attempts: 20 per 15 minutes per IP.
func RateLimitLoginByIP(rl *RateLimiter) func(http.Handler) http.Handler {
	return rateLimitByIP(rl, "login", 20.0/900, 20) // 20 per 900s
}

// RateLimitRegister rate-limits registration: 3 per hour per IP.
func RateLimitRegister(rl *RateLimiter) func(http.Handler) http.Handler {
	return rateLimitByIP(rl, "register", 3.0/3600, 3) // 3 per 3600s
}

// RateLimitForgotPW rate-limits forgot-password: 3 per hour per IP.
func RateLimitForgotPW(rl *RateLimiter) func(http.Handler) http.Handler {
	return rateLimitByIP(rl, "forgotpw", 3.0/3600, 3) // 3 per 3600s
}

// RateLimitWebSession keeps a separate, generous IP ceiling for each browser
// endpoint. It protects the database even for missing or unrecognised cookies.
// Refresh also has a tighter per-session limit before token rotation.
func RateLimitWebSession(rl *RateLimiter, endpoint string) func(http.Handler) http.Handler {
	return rateLimitByIP(rl, "session:"+endpoint, 20, 200)
}

// RateLimitGeneric rate-limits generic auth endpoints: 10 per 15 minutes per IP.
func RateLimitGeneric(rl *RateLimiter) func(http.Handler) http.Handler {
	return rateLimitByIP(rl, "generic", 10.0/900, 10) // 10 per 900s
}

// RateLimitChangePassword rate-limits change-password: 5 per 15 minutes per user_id.
func RateLimitChangePassword(rl *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := GetUserID(r.Context())
			if userID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !rl.Allow("changepw:"+userID, 5.0/900, 5) {
				http.Error(w, `{"error":"too_many_requests"}`, http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitPerUser is a generic per-user rate limiter reusable for multiple endpoints.
// prefix is prepended to the userID to form the rate limit key (e.g. "resend-verification:").
func RateLimitPerUser(rl *RateLimiter, prefix string, rps float64, burst int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := GetUserID(r.Context())
			if userID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !rl.Allow(prefix+userID, rps, burst) {
				http.Error(w, `{"error":"too_many_requests"}`, http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Problem code of a request refused by RateLimitPerUserProblem.
const rateLimitedCode = "rate_limited"

// RateLimitPerUserProblem is RateLimitPerUser for routes that answer with
// RFC 9457 problems: a refused request gets 429 application/problem+json
// with code rate_limited and a Retry-After header (the seconds until the
// bucket holds a request again).
//
// The limiter is process memory: with several API processes each process
// keeps its own bucket, so a user's effective limit grows with the number
// of processes.
func RateLimitPerUserProblem(rl *RateLimiter, prefix string, rps float64, burst int) func(http.Handler) http.Handler {
	seconds := max(1, int(math.Ceil(1/rps)))
	retryAfter := strconv.Itoa(seconds)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := GetUserID(r.Context())
			if userID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !rl.Allow(prefix+userID, rps, burst) {
				w.Header().Set("Retry-After", retryAfter)
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(model.ProblemDetail{
					Type:     "https://skadia.io/errors/" + rateLimitedCode,
					Title:    "Too Many Requests",
					Status:   http.StatusTooManyRequests,
					Detail:   "too many requests; retry after " + retryAfter + " s",
					Code:     rateLimitedCode,
					Instance: r.URL.Path,

					RetryAfter: seconds,
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func rateLimitByIP(rl *RateLimiter, prefix string, rps float64, burst int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := normalizeIPForRateLimit(ClientIP(r))
			key := prefix + ":" + ip
			if !rl.Allow(key, rps, burst) {
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(1/rps)))))
				writeJSONError(w, http.StatusTooManyRequests, "too many requests")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitMapLayerWrite throttles user CRUD on /users/me/map-layers/*.
// Key: "maplayer:user:<uuid>" — per-user, not per-IP.
//
// perTenMin is called fresh on every request so an admin who lowers the setting
// in the settings store takes effect immediately for new requests.
//
// Note: golang.org/x/time/rate.Limiter caches its limit/burst on first Allow
// because the RateLimiter stores one limiter per key. A settings change does NOT
// update existing limiters; the cleanup goroutine evicts unused keys after 15 min,
// so the new value takes effect naturally for inactive users. This is acceptable
// for this feature: limit changes are rare administrative operations.
func RateLimitMapLayerWrite(rl *RateLimiter, perTenMin func() int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uid := GetUserID(r.Context())
			if uid == "" {
				// Should not happen: this middleware sits inside the jwtAuth block.
				// Fail open so the handler can issue its own 401.
				next.ServeHTTP(w, r)
				return
			}
			n := perTenMin()
			rps := float64(n) / 600.0
			burst := max(n/4, 5)
			if !rl.Allow("maplayer:user:"+uid, rps, burst) {
				w.Header().Set("Retry-After", "60")
				writeJSONError(w, http.StatusTooManyRequests, "rate limit exceeded")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
