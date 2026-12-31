package outbound

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter caps what a server can ask for.
const maxRetryAfter = 24 * time.Hour

// RetryAfter reads a Retry-After header, in seconds or as a date, as the time
// to wait from now on, at most a day. ok is false without a usable value and
// for a time that is over.
func RetryAfter(header string, now time.Time) (wait time.Duration, ok bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}
	if strings.Trim(header, "0123456789") == "" {
		seconds, err := strconv.ParseUint(header, 10, 64)
		if err != nil || seconds > uint64(maxRetryAfter/time.Second) {
			// A long wait must never wrap around into a short one.
			return maxRetryAfter, true
		}
		return time.Duration(seconds) * time.Second, seconds > 0
	}
	at, err := http.ParseTime(header)
	if err != nil || !at.After(now) {
		return 0, false
	}
	wait = min(at.Sub(now), maxRetryAfter)
	return (wait + time.Second - 1) / time.Second * time.Second, true
}
