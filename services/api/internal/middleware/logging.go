package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"
)

// statusClientClosed is logged for a request whose client left before it got
// an answer. It has no name in net/http. Only the account check sends it, so
// that a request without a checked account never looks successful.
const statusClientClosed = 499

// ClientGone reports a request that failed because its client closed it.
// Nobody reads an answer and nothing went wrong. A timeout or a cancellation
// from elsewhere is not one and stays an error.
func ClientGone(r *http.Request, err error) bool {
	return errors.Is(err, context.Canceled) && errors.Is(r.Context().Err(), context.Canceled)
}

type wrappedWriter struct {
	http.ResponseWriter
	statusCode int
	answered   bool
}

func (w *wrappedWriter) WriteHeader(code int) {
	w.statusCode, w.answered = code, true
	w.ResponseWriter.WriteHeader(code)
}

func (w *wrappedWriter) Write(b []byte) (int, error) {
	w.answered = true
	return w.ResponseWriter.Write(b)
}

// status is the outcome to log. A handler that knows from ClientGone that its
// failure is the client's leaving sends no server error. Any it did send,
// even after the client left, may have another cause and stays in the log.
func (w *wrappedWriter) status(r *http.Request) int {
	if !w.answered && errors.Is(r.Context().Err(), context.Canceled) {
		return statusClientClosed
	}
	return w.statusCode
}

// Allow streaming handlers to set route-specific deadlines, and propagate
// write failures through ResponseController even when logging is enabled.
func (w *wrappedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *wrappedWriter) FlushError() error {
	w.answered = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *wrappedWriter) Flush() { _ = w.FlushError() }

// tilePath splits the path of a map tile into the source or layer and what
// follows, whatever form the client gives the position.
var tilePath = regexp.MustCompile(`(?s)^(/api/v1/(?:(?:coverage/)?tiles/[^/]*|map-layers/(?:user/)?[^/]*/tiles|geo-notices/(?:(?:avalanche|weather)/)?tiles|shared-map/tiles))/.*$`)

// LoggedPath returns the path of a request for the log, without the position of
// a map tile: next to the address of the client it would show which area
// somebody looks at.
func LoggedPath(r *http.Request) string {
	return tilePath.ReplaceAllString(r.URL.Path, "$1/{z}/{x}/{y}")
}

func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &wrappedWriter{ResponseWriter: w, statusCode: http.StatusOK}

		next.ServeHTTP(wrapped, r)

		duration := time.Since(start)
		status := wrapped.status(r)
		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", LoggedPath(r)),
			slog.Int("status", status),
			slog.Duration("duration", duration),
			slog.String("remote", r.RemoteAddr),
		}

		if status >= 500 {
			slog.LogAttrs(r.Context(), slog.LevelError, "request", attrs...)
		} else {
			slog.LogAttrs(r.Context(), slog.LevelInfo, "request", attrs...)
		}
	})
}
