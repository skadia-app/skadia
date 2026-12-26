package handler

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func parseWorkshopQuery(raw string) (database.WorkshopQuery, error) {
	var q database.WorkshopQuery
	invalid := &database.WorkshopInvalidError{Condition: database.WorkshopInvalidQuery}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return q, invalid
	}
	fields := map[string]*string{
		"maintenance": &q.Maintenance, "category": &q.Category, "detail": &q.Detail, "kind": &q.Kind, "order": &q.Order, "typeGroup": &q.TypeGroup,
		"view": &q.View, "gear": &q.Gear, "part": &q.Part, "activity": &q.Activity,
		"from": &q.From, "through": &q.Through, "asOf": &q.AsOf,
		"secondFrom": &q.SecondFrom, "secondThrough": &q.SecondThrough,
		"mount": &q.Mount, "position": &q.Position, "status": &q.Status, "search": &q.Search,
		"interval": &q.Interval, "section": &q.Section, "cursor": &q.Cursor,
	}
	for key, values := range params {
		if len(values) != 1 {
			return q, invalid
		}
		if key == "limit" {
			q.Limit, err = strconv.Atoi(values[0])
			if err != nil || q.Limit < 1 {
				return q, invalid
			}
			continue
		}
		dst, known := fields[key]
		if !known {
			return q, invalid
		}
		*dst = values[0]
	}
	return q, nil
}

func (h *Handler) GetWorkshop(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	q, err := parseWorkshopQuery(r.URL.RawQuery)
	if err != nil {
		workshopResponse(w, r, nil, err)
		return
	}
	view, err := h.DB.WorkshopView(r.Context(), userID, q)
	if t := view.Takeover; err == nil && t != nil {
		switch {
		case !h.workshopAutoTakeover():
			// Nothing evaluates or retries the account while switched off.
			if slices.Contains([]string{database.WorkshopTakeoverStateChecking,
				database.WorkshopTakeoverStateRetrying, database.WorkshopTakeoverStateFailed}, t.State) {
				view.Takeover = &database.WorkshopTakeoverState{State: database.WorkshopTakeoverStateDisabled}
			}
		case t.State == database.WorkshopTakeoverStateChecking:
			started, startErr := h.DB.StartNewWorkshop(r.Context(), userID, database.WorkshopTakeoverOptions{Enabled: h.workshopAutoTakeover})
			if startErr != nil {
				// The background job repeats the attempt; the page works without it.
				slog.Warn("workshop: starting a new account failed", "user_id", userID, "error", startErr)
			}
			if started {
				view, err = h.DB.WorkshopView(r.Context(), userID, q)
			}
		}
	}
	workshopResponse(w, r, view, err)
}

// maxWorkshopBody bounds the JSON of one preview or commit.
const maxWorkshopBody = 4 << 20

// workshopChange reads the changes of a client and answers with what run
// makes of them; preview and commit accept the same requests.
func workshopChange[T any](h *Handler, w http.ResponseWriter, r *http.Request, run func(context.Context, string, database.WorkshopRequest) (T, error)) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req database.WorkshopRequest
	if !decodeJSONObjectBody(w, r, &req, maxWorkshopBody, false) {
		return
	}
	if err := req.ValidateClient(); err != nil {
		workshopResponse(w, r, nil, err)
		return
	}
	result, err := run(r.Context(), userID, req)
	workshopResponse(w, r, result, err, h.runningImport(r, userID))
}

func (h *Handler) PreviewWorkshop(w http.ResponseWriter, r *http.Request) {
	workshopChange(h, w, r, h.DB.PreviewWorkshop)
}

func (h *Handler) CommitWorkshop(w http.ResponseWriter, r *http.Request) {
	workshopChange(h, w, r, h.DB.CommitWorkshop)
}

// DismissWorkshopRestoreNotice closes a restore notice of the workshop
// review (POST /gear/workshop/restore-notices/{id}/dismiss).
func (h *Handler) DismissWorkshopRestoreNotice(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !httputil.IsDatabaseUUID(id) {
		workshopResponse(w, r, nil, database.ErrWorkshopTarget)
		return
	}
	err := h.DB.DismissWorkshopRestoreNotice(r.Context(), userID, id)
	workshopResponse(w, r, map[string]string{"id": id}, err)
}

// workshopResponse writes the result or the refusal of a workshop route.
// details add to a conflict what the caller knows about its cause.
func workshopResponse(w http.ResponseWriter, r *http.Request, result any, err error, details ...func() map[string]any) {
	httpcache.Set(w.Header(), httpcache.PrivateNoStore)
	if err == nil {
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}
	if middleware.ClientGone(r, err) {
		return
	}
	answer, known := workshopAnswerFor(err)
	if !known {
		slog.Error("workshop request failed", "error", err, "method", r.Method, "path", r.URL.Path)
		httputil.WriteMachineError(w, http.StatusInternalServerError, "workshop_failed", "workshop request failed", nil)
		return
	}
	body := map[string]any{}
	maps.Copy(body, answer.details)
	if answer.reason != "" {
		body["reason"] = answer.reason
	}
	if len(answer.issues) > 0 {
		body["issues"] = answer.issues
	}
	if answer.status == http.StatusConflict {
		for _, add := range details {
			maps.Copy(body, add())
		}
	}
	if len(body) == 0 {
		body = nil
	}
	retryAfter(w, answer)
	httputil.WriteMachineError(w, answer.status, answer.code, answer.detail, body)
}

// runningImport names an import or restore of the account that is recorded
// as running while a change met a conflict. Without one the cause is
// unknown and nothing is named.
func (h *Handler) runningImport(r *http.Request, userID string) func() map[string]any {
	return func() map[string]any {
		running, err := h.DB.ImportRunning(r.Context(), userID)
		if err != nil {
			slog.Warn("workshop conflict: look up running import", "error", err)
		}
		if err != nil || !running {
			return nil
		}
		return map[string]any{"running": "import"}
	}
}
