package httputil

import (
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// WriteJSON writes a JSON response with the given status code.
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

// WriteJSONNoCache writes a JSON response with Cache-Control: no-store.
// Use this for all auth endpoints to prevent caching of tokens, credentials,
// and other security-sensitive data.
func WriteJSONNoCache(w http.ResponseWriter, status int, v any) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	WriteJSON(w, status, v)
}

// WriteError writes an RFC 7807 problem detail response.
func WriteError(w http.ResponseWriter, status int, title, detail, instance string) {
	WriteProblem(w, status, title, detail, "", instance)
}

// WriteProblem writes an RFC 7807 problem+json response with an optional
// machine-readable code field. When code is non-empty, the type URI uses
// the code instead of the status-text slug — this lets the frontend switch
// on code without parsing the URI. Existing WriteError callers (no code)
// keep their original status-text URI for backwards compatibility.
func WriteProblem(w http.ResponseWriter, status int, title, detail, code, instance string) {
	writeProblem(w, model.ProblemDetail{Title: title, Status: status, Detail: detail, Code: code, Instance: instance})
}

// WriteProblemWithJob is WriteProblem with a job_id extension member. Used for
// 409 responses where the caller needs the job ID to track progress (e.g. a
// re-detect endpoint that found a running job for the same resource).
func WriteProblemWithJob(w http.ResponseWriter, status int, title, detail, code, jobID, instance string) {
	writeProblem(w, model.ProblemDetail{Title: title, Status: status, Detail: detail, Code: code, Instance: instance, JobID: jobID})
}

// WriteProblemRetryAfter is WriteProblem for a request that may succeed after
// the given time, which the response names in the header Retry-After and in the
// extension member retry_after, in whole seconds.
func WriteProblemRetryAfter(w http.ResponseWriter, status int, title, detail, code, instance string, retryAfter time.Duration) {
	seconds := max(1, int(math.Ceil(retryAfter.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeProblem(w, model.ProblemDetail{Title: title, Status: status, Detail: detail, Code: code, Instance: instance, RetryAfter: seconds})
}

// WriteUpstreamProblem writes a 502 problem for an unusable answer of another
// server, with the status of that answer in the extension member
// upstream_status.
func WriteUpstreamProblem(w http.ResponseWriter, detail, code string, upstreamStatus int, instance string) {
	const status = http.StatusBadGateway
	writeProblem(w, model.ProblemDetail{Title: http.StatusText(status), Status: status, Detail: detail, Code: code, Instance: instance, UpstreamStatus: upstreamStatus})
}

func writeProblem(w http.ResponseWriter, problem model.ProblemDetail) {
	slug := problem.Code
	if slug == "" {
		slug = strings.ReplaceAll(http.StatusText(problem.Status), " ", "-")
	}
	problem.Type = "https://skadia.io/errors/" + slug
	WriteProblemBody(w, problem.Status, problem)
}

// WriteProblemBody writes a problem+json response whose body carries members
// beyond model.ProblemDetail.
func WriteProblemBody(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

// RequireUserID extracts the user ID from the request context.
// Returns ("", false) and writes 401 if not present.
func RequireUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		WriteError(w, http.StatusUnauthorized, "Unauthorized", "no user ID in context", r.URL.Path)
		return "", false
	}
	return userID, true
}

// DecodeJSON decodes the request body into T.
// Returns (zero, false) and writes 400 if decoding fails.
func DecodeJSON[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return v, false
	}
	return v, true
}

// HandleDBErr writes appropriate HTTP error for database errors.
// Returns true if an error was handled (caller should return).
// Returns false if err is nil (no error).
func HandleDBErr(w http.ResponseWriter, r *http.Request, err error, notFoundMsg string, logAttrs ...any) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pgx.ErrNoRows) {
		WriteError(w, http.StatusNotFound, "Not Found", notFoundMsg, r.URL.Path)
		return true
	}
	slog.Error("database error", append([]any{"error", err, "path", middleware.LoggedPath(r)}, logAttrs...)...)
	WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	return true
}

// MachineError is the machine-readable error response shape for API consumers
// (LLM tool calls, automation clients) that need stable error codes.
type MachineError struct {
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// WriteMachineError writes a machine-readable JSON error (not RFC 7807).
// Use for gear/schema validation endpoints where callers process the error code.
func WriteMachineError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(MachineError{
		Error:   code,
		Message: message,
		Details: details,
	}); err != nil {
		slog.Error("failed to encode machine error response", "error", err)
	}
}

// ParsePagination reads limit/offset from query params with defaults and bounds.
func ParsePagination(r *http.Request, defaultLimit, maxLimit int) (limit, offset int) {
	limit = defaultLimit
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = min(parsed, maxLimit)
		}
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
			offset = parsed
		}
	}
	return limit, offset
}

// IsDatabaseUUID reports whether id can be read by the database as a UUID
// record ID. Its codec accepts canonical 36-character and undashed 32-character
// UUIDs, not the other forms uuid.Parse allows.
func IsDatabaseUUID(id string) bool {
	return (len(id) == 32 || len(id) == 36) && uuid.Validate(id) == nil
}

// ParseUUIDs reads a comma-separated list of ids, without its empty entries. If one
// is invalid, it returns an error together with the valid ones.
func ParseUUIDs(list string) (ids []uuid.UUID, err error) {
	for entry := range strings.SplitSeq(list, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		id, invalid := uuid.Parse(entry)
		if invalid != nil {
			err = invalid
			continue
		}
		ids = append(ids, id)
	}
	return ids, err
}

// HandleImportDBErr excludes request paths, job identifiers and driver text.
func HandleImportDBErr(w http.ResponseWriter, _ *http.Request, err error, notFoundMsg string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pgx.ErrNoRows) {
		WriteError(w, http.StatusNotFound, "Not Found", notFoundMsg, "")
		return true
	}
	slog.Error("import database operation failed", "reason", "database error")
	WriteProblem(w, 500, "Internal Error", "database error", "import_failed", "")
	return true
}
