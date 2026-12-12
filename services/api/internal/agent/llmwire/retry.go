package llmwire

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	defaultMaxRetries     = 3
	defaultInitialBackoff = 500 * time.Millisecond
	defaultMaxBackoff     = 15 * time.Second
	defaultMaxRetryAfter  = 30 * time.Second
)

type retryConfig struct {
	MaxRetries     int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	MaxRetryAfter  time.Duration
	JitterFn       func(time.Duration) time.Duration // optional test hook
}

func effectiveRetryConfig(maxRetries int, initialBackoff, defaultBackoff, maxBackoff, maxRetryAfter time.Duration, jitterFn func(time.Duration) time.Duration) retryConfig {
	cfg := retryConfig{
		MaxRetries:     maxRetries,
		InitialBackoff: initialBackoff,
		MaxBackoff:     maxBackoff,
		MaxRetryAfter:  maxRetryAfter,
		JitterFn:       jitterFn,
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if defaultBackoff > 0 {
		cfg.InitialBackoff = defaultBackoff
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if cfg.MaxRetryAfter <= 0 {
		cfg.MaxRetryAfter = defaultMaxRetryAfter
	}
	return cfg
}

func isRetryableHTTPStatus(status int) bool {
	return status == http.StatusRequestTimeout || status >= 500 && status <= 599
}

// isRetryableTransportError returns true only for transient pre-response
// transport errors. Context cancellation, deadline exceeded, and client/read
// timeouts are NOT retried to avoid multiplying long LLM timeouts and
// duplicating non-idempotent POST completions.
func isRetryableTransportError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, model.ErrLLMEndpointBlocked) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	return true
}

func parseRetryAfterHeader(header string) (time.Duration, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}
	if strings.Trim(header, "0123456789") == "" {
		seconds, err := strconv.ParseUint(header, 10, 64)
		if err != nil || seconds > 86400 {
			// A valid long delay must never wrap around into a short retry.
			return 24 * time.Hour, true
		}
		if seconds == 0 {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(header); err == nil {
		if delay := time.Until(at); delay > 0 {
			delay = min(delay, 24*time.Hour)
			return (delay + time.Second - 1) / time.Second * time.Second, true
		}
	}
	return 0, false
}

// computeRetryDelay returns (delay, shouldRetry). If Retry-After exceeds
// MaxRetryAfter, shouldRetry is false so callers abort immediately instead of
// firing a doomed premature retry or hanging past the budget.
func (c retryConfig) computeDelay(attempt int, retryAfterHeader string) (time.Duration, bool) {
	if headerDelay, ok := parseRetryAfterHeader(retryAfterHeader); ok {
		if headerDelay > min(c.MaxRetryAfter, defaultMaxRetryAfter) {
			return 0, false
		}
		return headerDelay, true
	}
	if attempt < 1 {
		attempt = 1
	}
	shift := attempt - 1
	if shift > 10 {
		shift = 10
	}
	delay := c.InitialBackoff << shift
	if delay <= 0 || delay > c.MaxBackoff {
		delay = c.MaxBackoff
	}
	if c.JitterFn != nil {
		return c.JitterFn(delay), true
	}
	// Uniform jitter in [0.5*delay, 1.0*delay]
	half := delay / 2
	if half <= 0 {
		return delay, true
	}
	jittered := half + time.Duration(rand.Int64N(int64(delay-half)+1))
	return jittered, true
}

// waitRetry sleeps for delay unless ctx is cancelled or the ctx deadline would
// expire before the retry sleep completes.
func waitRetry(ctx context.Context, delay time.Duration) bool {
	if ctx != nil {
		if ctx.Err() != nil {
			return false
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return false
		}
	}
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if ctx == nil {
		<-timer.C
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
