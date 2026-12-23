package handler

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// --- Idempotency key helpers (DB-backed, 24h TTL via pg_cron) ---

// checkIdempotencyKey reads the Idempotency-Key header. If present:
//   - replayed=true, done=true  → key was seen before; response already written
//   - replayed=false, done=true → DB error; response written
//   - replayed=false, done=false → key inserted; caller must run mutation and call storeIdempotencyResponse
//
// If the header is absent, returns replayed=false, done=false (no-op).
func checkIdempotencyKey(w http.ResponseWriter, r *http.Request, h *Handler, userID, route string) (replayed, done bool) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return false, false
	}
	result, err := h.DB.TouchGearIdempotencyKey(r.Context(), userID, route, key)
	if err != nil {
		slog.Error("idempotency key touch failed", "error", err, "route", route)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "idempotency key error", r.URL.Path)
		return false, true
	}
	if !result.Inserted {
		// Replay: re-emit stored response.
		if string(result.ResponseJSON) == "null" || len(result.ResponseJSON) == 0 {
			// In-flight race: the first request hasn't stored its response yet.
			// Treat as a cache miss so this request runs the handler too, keeping
			// the two concurrent requests racing rather than returning nothing.
			return false, false
		}
		// Replay using the original HTTP status so 201 Created and 4xx errors
		// are preserved faithfully instead of always emitting 200 OK.
		replayStatus := result.StatusCode
		if replayStatus == 0 {
			// Pre-migration rows lack a stored status; default conservatively to 200.
			replayStatus = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(replayStatus)
		_, _ = w.Write(result.ResponseJSON)
		_, _ = w.Write([]byte("\n"))
		return true, true
	}
	return false, false
}

// storeIdempotencyResponse persists the response body and HTTP status for a
// completed mutation so future replays return an identical response.
// Best-effort: errors are only logged, never propagated to the caller.
//
// Only deterministic responses should be stored: successful mutations (2xx)
// and request-body-driven validation errors (4xx). Transient failures (5xx)
// must NOT be stored — the caller must not invoke this function for 5xx paths.
//
// Auth failures (401/403) are not request-body-driven and must NOT be stored —
// they depend on session state. Callers must not invoke this function for them.
func storeIdempotencyResponse(r *http.Request, h *Handler, userID, route string, statusCode int, body any) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return
	}
	data, err := json.Marshal(body)
	if err != nil {
		slog.Warn("idempotency: marshal response failed", "error", err)
		return
	}
	if err := h.DB.UpdateGearIdempotencyResponse(r.Context(), userID, route, key, statusCode, data); err != nil {
		slog.Warn("idempotency: store response failed", "error", err)
	}
}

// captureResponseWriter buffers a single error response (status + body) so it
// can be persisted as an idempotency replay before being written to the real
// response writer. Used for deterministic 4xx paths inside helpers that
// already write directly to a ResponseWriter (DecodeJSON, normalize…).
//
// Usage: pass a *captureResponseWriter to the helper, check captured.status
// after the helper returns. If status is in the deterministic-4xx range, call
// storeIdempotencyResponse with the captured raw body, then flush the same
// bytes to the real writer.
type captureResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func newCaptureResponseWriter() *captureResponseWriter {
	return &captureResponseWriter{header: http.Header{}}
}

func (c *captureResponseWriter) Header() http.Header { return c.header }

func (c *captureResponseWriter) Write(b []byte) (int, error) {
	return c.body.Write(b)
}

func (c *captureResponseWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

// flushTo copies the captured headers, status, and body to the real writer.
func (c *captureResponseWriter) flushTo(w http.ResponseWriter) {
	for k, vv := range c.header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	if c.status != 0 {
		w.WriteHeader(c.status)
	}
	_, _ = w.Write(c.body.Bytes())
}

// decodeJSONIdempotent wraps httputil.DecodeJSON with idempotency persistence.
// On decode failure it captures the 400 body, persists it as the idempotency
// response (so replays return the identical 400), and flushes the captured
// response to w. Caller behaves exactly like with the bare DecodeJSON: returns
// (zero, false) means "stop processing".
//
// Idempotency is opt-in via the Idempotency-Key request header; when absent
// this is a transparent pass-through to DecodeJSON (still emits the 400 to w).
func decodeJSONIdempotent[T any](w http.ResponseWriter, r *http.Request, h *Handler, userID, route string) (T, bool) {
	cap := newCaptureResponseWriter()
	v, ok := httputil.DecodeJSON[T](cap, r)
	if ok {
		// Successful decode: nothing buffered, fall through.
		return v, true
	}
	// Decode failed. Persist the captured 400 (deterministic given request body)
	// before flushing, so a replay returns the same body even if the second
	// request bytes differ.
	if cap.status >= 400 && cap.status < 500 {
		storeIdempotencyResponse(r, h, userID, route, cap.status, json.RawMessage(cap.body.Bytes()))
	}
	cap.flushTo(w)
	return v, false
}

// normalizeGearApplicablePredicatesIdempotent wraps the normalize helper with
// idempotency persistence. Same pattern as decodeJSONIdempotent: captures the
// 400 body, persists it, then flushes.
func (h *Handler) normalizeGearApplicablePredicatesIdempotent(
	w http.ResponseWriter, r *http.Request, userID, route string,
	values []gearpkg.GearDefaultPredicate,
) ([]gearpkg.GearDefaultPredicate, bool) {
	cap := newCaptureResponseWriter()
	predicates, ok := normalizeGearApplicablePredicatesForRequest(cap, r, values)
	if ok {
		return predicates, true
	}
	if cap.status >= 400 && cap.status < 500 {
		storeIdempotencyResponse(r, h, userID, route, cap.status, json.RawMessage(cap.body.Bytes()))
	}
	cap.flushTo(w)
	return nil, false
}

// writeErrorIdempotent emits a problem-detail 4xx response and persists it as
// the idempotency replay body. Used for SwapComponent early-validation paths
// that previously called httputil.WriteError directly.
func writeErrorIdempotent(
	w http.ResponseWriter, r *http.Request, h *Handler, userID, route string,
	status int, title, detail string,
) {
	cap := newCaptureResponseWriter()
	httputil.WriteError(cap, status, title, detail, r.URL.Path)
	if cap.status >= 400 && cap.status < 500 {
		storeIdempotencyResponse(r, h, userID, route, cap.status, json.RawMessage(cap.body.Bytes()))
	}
	cap.flushTo(w)
}
