package middleware

import "time"

// NewStoppedRateLimiter returns a rate limiter whose clock stands still, so a
// used-up burst stays used up however long a test takes.
func NewStoppedRateLimiter() *RateLimiter {
	now := time.Now()
	return &RateLimiter{clock: func() time.Time { return now }}
}
