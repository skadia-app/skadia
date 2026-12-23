package handler

import (
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/database"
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

// workshopResponse writes the result or the refusal of a workshop route.
func workshopResponse(w http.ResponseWriter, r *http.Request, result any, err error) {
	w.Header().Set("Cache-Control", "private, no-store")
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
	if len(body) == 0 {
		body = nil
	}
	retryAfter(w, answer)
	httputil.WriteMachineError(w, answer.status, answer.code, answer.detail, body)
}
