package httpcache

import "net/http"

// DefaultNoStore leaves the header unset until the handler commits the
// response. File handlers use IsSet to distinguish an explicit policy from
// the default, and ServeContent can clear caching headers on errors.
func DefaultNoStore(next http.Handler) http.Handler {
	return noStore(next, false)
}

// EnforceNoStore keeps sensitive responses out of caches even when an
// embedded handler selects a different policy before sending the headers.
func EnforceNoStore(next http.Handler) http.Handler {
	return noStore(next, true)
}

func noStore(next http.Handler, enforce bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := &defaultWriter{ResponseWriter: w, enforce: enforce}
		next.ServeHTTP(out, r)
		out.ensurePolicy() // An empty response can return without a write.
	})
}

type defaultWriter struct {
	http.ResponseWriter
	enforce   bool
	committed bool
}

func (w *defaultWriter) ensurePolicy() {
	if w.committed {
		return
	}
	w.committed = true
	if w.enforce || !IsSet(w.Header()) {
		Set(w.Header(), NoStore)
	}
}

func (w *defaultWriter) WriteHeader(status int) {
	if status >= 200 || status == http.StatusSwitchingProtocols {
		w.ensurePolicy()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *defaultWriter) Write(b []byte) (int, error) {
	w.ensurePolicy()
	return w.ResponseWriter.Write(b)
}

func (w *defaultWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *defaultWriter) FlushError() error {
	w.ensurePolicy()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *defaultWriter) Flush() { _ = w.FlushError() }
