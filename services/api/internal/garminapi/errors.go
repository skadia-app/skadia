package garminapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// What can go wrong with a request. The errors contain neither the path and
// query of a request nor its key or token nor anything of an answer, so callers
// can log them. They can name the host. When the caller's context
// ends, its own error is returned instead.
var (
	// ErrInvalidRequest is returned without asking Garmin, for example for a
	// longer period than an operation allows.
	ErrInvalidRequest = errors.New("garmin: invalid request")
	// ErrRejected means that Garmin does not accept the key or the token.
	ErrRejected = errors.New("garmin: key or token rejected")
	// ErrForbidden means that Garmin denies this request to the key or token.
	ErrForbidden = errors.New("garmin: access denied")
	// ErrThrottled comes as a *ThrottledError.
	ErrThrottled   = errors.New("garmin: throttled")
	ErrBadRequest  = errors.New("garmin: request refused as invalid")
	ErrNotFound    = errors.New("garmin: not found")
	ErrUnreachable = errors.New("garmin: not reachable")
	ErrTimeout     = errors.New("garmin: no answer in time")
	ErrServer      = errors.New("garmin: server error")
	// ErrUnexpected is an answer that is not what the operation returns.
	ErrUnexpected = errors.New("garmin: unexpected answer")
	// ErrInterrupted means that the transfer of an answer broke off.
	ErrInterrupted = errors.New("garmin: transfer interrupted")
	ErrTooLarge    = errors.New("garmin: answer too large")

	ErrDamagedArchive    = errors.New("garmin: damaged archive")
	ErrNoRecording       = errors.New("garmin: no recording")
	ErrSeveralRecordings = errors.New("garmin: several recordings in the archive")
)

// IsUnavailable reports whether Garmin did not give a usable answer to a request
// that it neither refused to this key nor throttled.
func IsUnavailable(err error) bool {
	for _, kind := range []error{ErrBadRequest, ErrNotFound, ErrUnreachable, ErrTimeout, ErrServer, ErrUnexpected, ErrInterrupted, ErrTooLarge} {
		if errors.Is(err, kind) {
			return true
		}
	}
	return false
}

// ThrottledError means that Garmin wants fewer requests.
type ThrottledError struct {
	// Wait is how long Garmin asks to wait, 0 if it does not say.
	Wait time.Duration
}

func (e *ThrottledError) Error() string {
	if e.Wait == 0 {
		return ErrThrottled.Error()
	}
	return fmt.Sprintf("%v, asked to wait %v", ErrThrottled, e.Wait)
}

func (e *ThrottledError) Unwrap() error { return ErrThrottled }

// statusError returns the error for an answer without a result. Garmin
// throttles with other codes than 429 too and then names a time to wait.
func statusError(resp *http.Response) error {
	wait, ok := outbound.RetryAfter(resp.Header.Get("Retry-After"), time.Now())
	kind := ErrUnexpected
	switch code := resp.StatusCode; {
	case ok || code == http.StatusTooManyRequests:
		return &ThrottledError{Wait: wait}
	case code == http.StatusBadRequest:
		kind = ErrBadRequest
	case code == http.StatusUnauthorized:
		kind = ErrRejected
	case code == http.StatusForbidden:
		kind = ErrForbidden
	case code == http.StatusNotFound:
		kind = ErrNotFound
	case code >= http.StatusInternalServerError:
		kind = ErrServer
	}
	return fmt.Errorf("%w (HTTP %d)", kind, resp.StatusCode)
}

// requestError returns the error for a request that ended without a complete
// answer. caller is the context without the time limit of the request.
func requestError(caller, request context.Context, kind, err error) error {
	if caller.Err() != nil {
		return caller.Err()
	}
	if network, ok := errors.AsType[net.Error](err); request.Err() != nil || ok && network.Timeout() {
		return ErrTimeout
	}
	return fmt.Errorf("%w: %w", kind, outbound.WithoutURL(err))
}
