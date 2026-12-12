package middleware

import (
	"log/slog"
	"net/http"
	"time"
)

type wrappedWriter struct {
	http.ResponseWriter
	statusCode int
}

func (w *wrappedWriter) WriteHeader(code int) {
	w.statusCode = code
	w.ResponseWriter.WriteHeader(code)
}

// Allow streaming handlers to set route-specific deadlines, and propagate
// write failures through ResponseController even when logging is enabled.
func (w *wrappedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *wrappedWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *wrappedWriter) Flush() { _ = w.FlushError() }

func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &wrappedWriter{ResponseWriter: w, statusCode: http.StatusOK}

		next.ServeHTTP(wrapped, r)

		duration := time.Since(start)
		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", wrapped.statusCode),
			slog.Duration("duration", duration),
			slog.String("remote", r.RemoteAddr),
		}

		if wrapped.statusCode >= 500 {
			slog.LogAttrs(r.Context(), slog.LevelError, "request", attrs...)
		} else {
			slog.LogAttrs(r.Context(), slog.LevelInfo, "request", attrs...)
		}
	})
}
