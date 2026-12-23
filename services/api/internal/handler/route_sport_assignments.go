package handler

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const maxRouteSportAssignments = 500

type routeSportAssignmentRequest struct {
	RouteID   string  `json:"route_id"`
	SportType string  `json:"sport_type"`
	SubType   *string `json:"sub_type"`
}

type AssignRouteSportsRequest struct {
	Assignments []routeSportAssignmentRequest `json:"assignments"`
}

type AssignRouteSportsResponse struct {
	AssignedRouteIDs []string `json:"assigned_route_ids"`
}

// AssignRouteSports gives imported routes without a sport their sport.
// POST /api/v1/routes/sport-assignments
//
// Routes that already have a sport are never changed.
func (h *Handler) AssignRouteSports(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[AssignRouteSportsRequest](w, r)
	if !ok {
		return
	}
	if len(req.Assignments) == 0 || len(req.Assignments) > maxRouteSportAssignments {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "between 1 and 500 assignments are required", r.URL.Path)
		return
	}
	assignments := make([]database.RouteSportAssignment, len(req.Assignments))
	seen := make(map[string]struct{}, len(req.Assignments))
	for i, assignment := range req.Assignments {
		id := strings.ToLower(assignment.RouteID)
		if _, duplicate := seen[id]; duplicate || assignment.RouteID == "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "every assignment needs its own route_id", r.URL.Path)
			return
		}
		seen[id] = struct{}{}
		subType := ""
		if assignment.SubType != nil {
			subType = *assignment.SubType
		}
		if _, _, err := sport.NormalizeSelectableSportTuple(assignment.SportType, subType); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		assignments[i] = database.RouteSportAssignment(assignment)
	}
	assigned, err := h.DB.AssignRouteSports(r.Context(), userID, assignments)
	if err != nil {
		slog.Error("assign route sports failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to assign route sports", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, AssignRouteSportsResponse{AssignedRouteIDs: assigned})
}
