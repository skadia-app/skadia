package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

const (
	routeActivitiesUpload       = "POST /api/v1/activities/upload"
	routeActivitiesManual       = "POST /api/v1/activities/manual"
	routeImportHealthData       = "POST /api/v1/import/health-data"
	routeHealthWeight           = "POST /api/v1/health/weight"
	routeHealthBloodPressure    = "POST /api/v1/health/blood-pressure"
	routeHealthRestingHeartRate = "POST /api/v1/health/resting-heart-rate"

	maxIdempotencyJSONBodyBytes = 1 << 20 // 1 MiB
	maxCachedResponseBytes      = 2 << 20 // 2 MiB
	idempotencyExecTimeout      = 9 * time.Minute
	idempotencyFinalizeTimeout  = 3 * time.Second

	truncatedReplaySentinel = `{"status":"completed","idempotency_replay_truncated":true}`
)

// parseIdempotencyKeyHeader extracts and validates the optional Idempotency-Key header.
// Returns (key, present, errMsg):
//   - present=false, errMsg="": header absent or single empty value (opt-out)
//   - errMsg!="": header invalid or duplicated (caller must respond 400)
func parseIdempotencyKeyHeader(r *http.Request) (string, bool, string) {
	vals := r.Header.Values("Idempotency-Key")
	if len(vals) == 0 {
		return "", false, ""
	}
	if len(vals) > 1 {
		return "", true, "duplicate Idempotency-Key header"
	}
	raw := vals[0]
	if raw == "" {
		return "", false, ""
	}
	if len(raw) > 128 {
		return "", true, "invalid Idempotency-Key header"
	}
	for i := range len(raw) {
		b := raw[i]
		if b < 0x21 || b > 0x7E {
			return "", true, "invalid Idempotency-Key header"
		}
	}
	return raw, true, ""
}

// computeUploadRequestHash computes an unambiguous length-prefixed SHA-256
// digest over the uploaded filename and raw file bytes, independent of
// multipart MIME boundaries.
func computeUploadRequestHash(filename string, fileBytes []byte) string {
	h := sha256.New()
	h.Write([]byte("v1:"))
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(filename)))
	h.Write(lenBuf[:])
	h.Write([]byte(filename))
	h.Write(fileBytes)
	return hex.EncodeToString(h.Sum(nil))
}

// idempotencyResponseRecorder buffers response headers, status code, and raw
// body bytes so they can be persisted in api_idempotency_keys before flushing
// to the real client ResponseWriter.
type idempotencyResponseRecorder struct {
	orig        http.ResponseWriter
	headers     http.Header
	statusCode  int
	wroteHeader bool
	body        bytes.Buffer
}

func newIdempotencyResponseRecorder(orig http.ResponseWriter) *idempotencyResponseRecorder {
	return &idempotencyResponseRecorder{
		orig:       orig,
		headers:    make(http.Header),
		statusCode: http.StatusOK,
	}
}

func (rec *idempotencyResponseRecorder) Header() http.Header {
	return rec.headers
}

func (rec *idempotencyResponseRecorder) WriteHeader(code int) {
	if rec.wroteHeader {
		return
	}
	rec.statusCode = code
	rec.wroteHeader = true
}

func (rec *idempotencyResponseRecorder) Write(p []byte) (int, error) {
	if !rec.wroteHeader {
		rec.WriteHeader(http.StatusOK)
	}
	return rec.body.Write(p)
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController
// and http.MaxBytesReader compatibility.
func (rec *idempotencyResponseRecorder) Unwrap() http.ResponseWriter {
	return rec.orig
}

func (rec *idempotencyResponseRecorder) flush() {
	dst := rec.orig.Header()
	for k, vals := range rec.headers {
		cp := make([]string, len(vals))
		copy(cp, vals)
		dst[k] = cp
	}
	rec.orig.WriteHeader(rec.statusCode)
	_, _ = rec.orig.Write(rec.body.Bytes())
}

// withJSONIdempotency wraps a JSON ingest endpoint with Idempotency-Key support.
// When Idempotency-Key is absent, fn runs directly with zero DB overhead.
func (h *Handler) withJSONIdempotency(
	w http.ResponseWriter,
	r *http.Request,
	userID string,
	route string,
	fn func(http.ResponseWriter, *http.Request),
) {
	key, present, errMsg := parseIdempotencyKeyHeader(r)
	if errMsg != "" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	if !present {
		fn(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxIdempotencyJSONBodyBytes)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge {
			httputil.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request_body_too_large"})
			return
		}
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "failed_to_read_request_body"})
		return
	}

	sum := sha256.Sum256(bodyBytes)
	requestHash := hex.EncodeToString(sum[:])
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

	h.executeWithIdempotency(w, r, userID, route, key, requestHash, fn)
}

func isDeterministicIdempotent4xx(code int) bool {
	if code < 400 || code >= 500 {
		return false
	}
	switch code {
	case http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusRequestTimeout,
		http.StatusTooManyRequests:
		return false
	default:
		return true
	}
}

func (h *Handler) executeWithIdempotency(
	w http.ResponseWriter,
	r *http.Request,
	userID, route, key, requestHash string,
	fn func(http.ResponseWriter, *http.Request),
) {
	if h.DB == nil || h.DB.Pool == nil {
		fn(w, r)
		return
	}

	claim, err := h.DB.ClaimAPIIdempotencyKey(r.Context(), userID, route, key, requestHash)
	if err != nil {
		slog.Error("idempotency claim failed", "route", route, "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "idempotency state unavailable", r.URL.Path)
		return
	}

	if !claim.Claimed {
		if claim.RequestHash != requestHash {
			httputil.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "idempotency_key_payload_mismatch"})
			return
		}
		if claim.Status == "in_progress" {
			w.Header().Set("Retry-After", "2")
			httputil.WriteJSON(w, http.StatusConflict, map[string]string{"error": "idempotency_in_progress"})
			return
		}
		// status == "completed"
		if claim.ResponseContentType != "" {
			w.Header().Set("Content-Type", claim.ResponseContentType)
		}
		w.Header().Set("Idempotency-Replayed", "true")
		w.WriteHeader(claim.ResponseStatusCode)
		_, _ = w.Write(claim.ResponseBody)
		return
	}

	finalized := false
	defer func() {
		if !finalized {
			cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(r.Context()), idempotencyFinalizeTimeout)
			defer cleanCancel()
			if delErr := h.DB.DeleteAPIIdempotencyKey(cleanCtx, userID, route, key, claim.ClaimToken); delErr != nil {
				slog.Warn("idempotency defer cleanup failed", "route", route, "user_id", userID, "error", delErr)
			}
		}
	}()

	// Detach from client disconnect once the lock is claimed so a mid-flight
	// drop cannot tear down a half-committed DB + ShadowFS mutation.
	execCtx, execCancel := context.WithTimeout(context.WithoutCancel(r.Context()), idempotencyExecTimeout)
	defer execCancel()

	rec := newIdempotencyResponseRecorder(w)
	fn(rec, r.WithContext(execCtx))

	code := rec.statusCode
	contentType := rec.headers.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	rawBody := rec.body.Bytes()

	finCtx, finCancel := context.WithTimeout(context.WithoutCancel(r.Context()), idempotencyFinalizeTimeout)
	defer finCancel()

	switch {
	case code >= 200 && code < 300:
		// Never release the lock after a 2xx mutation commit.
		storeCT := contentType
		storeBody := rawBody
		if len(storeBody) > maxCachedResponseBytes {
			storeCT = "application/json"
			storeBody = []byte(truncatedReplaySentinel)
		}
		if _, err := h.DB.CompleteAPIIdempotencyKey(finCtx, userID, route, key, claim.ClaimToken, code, storeCT, storeBody); err != nil {
			slog.Error("idempotency finalize 2xx failed", "route", route, "user_id", userID, "error", err)
		}
		finalized = true

	case isDeterministicIdempotent4xx(code):
		if len(rawBody) <= maxCachedResponseBytes {
			if _, err := h.DB.CompleteAPIIdempotencyKey(finCtx, userID, route, key, claim.ClaimToken, code, contentType, rawBody); err != nil {
				slog.Warn("idempotency finalize 4xx failed, releasing lock", "route", route, "user_id", userID, "error", err)
			} else {
				finalized = true
			}
		} else {
			if delErr := h.DB.DeleteAPIIdempotencyKey(finCtx, userID, route, key, claim.ClaimToken); delErr != nil {
				slog.Warn("idempotency release oversized 4xx lock failed", "route", route, "user_id", userID, "error", delErr)
			}
			finalized = true
		}

	default:
		// Transient 5xx, 401, 403, 408, 429: release lock immediately so client can retry.
		if delErr := h.DB.DeleteAPIIdempotencyKey(finCtx, userID, route, key, claim.ClaimToken); delErr != nil {
			slog.Warn("idempotency release transient lock failed", "route", route, "user_id", userID, "error", delErr)
		}
		finalized = true
	}

	rec.flush()
}
