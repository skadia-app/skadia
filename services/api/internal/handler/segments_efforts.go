package handler

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

func (h *Handler) visibleSegmentForResults(w http.ResponseWriter, r *http.Request, id, userID string) *model.Segment {
	isAdmin := middleware.GetIsAdmin(r.Context())
	scopes := h.resolveVisibleAccessScopesForRequest(w, r, userID)
	if scopes == nil {
		return nil
	}

	// Verify segment is visible to the requesting user (prevents private segment data leak via UUID).
	seg, err := h.DB.GetSegmentWithOptions(r.Context(), id, userID, isAdmin, database.GetSegmentOptions{VisibleAccessScopeIDs: scopes})
	if err != nil {
		slog.Error("segment access check failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment", r.URL.Path)
		return nil
	}
	if seg == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return nil
	}
	return seg
}

// GetSegmentVersions lists the periods visible to a leaderboard viewer.
func (h *Handler) GetSegmentVersions(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID := middleware.GetUserID(r.Context())
	if h.visibleSegmentForResults(w, r, id, userID) == nil {
		return
	}
	includeGeometry := r.URL.Query().Get("include") == "geometry"
	versions, err := h.DB.GetSegmentVersions(r.Context(), id, userID, middleware.GetIsAdmin(r.Context()), includeGeometry)
	if errors.Is(err, database.ErrSegmentNotAuthorized) {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "only the owner or an administrator can view version geometry", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get segment versions failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment versions", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, versions)
}

// writeSegmentTimesError answers a request for the times on a segment that the
// database refused or failed.
func writeSegmentTimesError(w http.ResponseWriter, r *http.Request, err error, failed string) {
	switch {
	case errors.Is(err, database.ErrSegmentValidation):
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable Entity", publicerr.Text(err), r.URL.Path)
	case errors.Is(err, database.ErrSegmentNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "leaderboard group not found", r.URL.Path)
	default:
		slog.Error(failed, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", failed, r.URL.Path)
	}
}

// leaderboardLimit reads limit and refuses it, sort and order together with
// only_mine. The database checks the rest.
func leaderboardLimit(query url.Values) (int, error) {
	if query.Get("only_mine") == "true" && cmp.Or(query.Get("sort"), query.Get("order"), query.Get("limit")) != "" {
		return 0, errors.New("sort, order and limit do not apply to only_mine")
	}
	value := query.Get("limit")
	if value == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > model.MaxLeaderboardRows {
		return 0, fmt.Errorf("limit must be a number from 1 to %d", model.MaxLeaderboardRows)
	}
	return limit, nil
}

// GetSegmentLeaderboard returns ranked efforts for a segment.
// The is_reverse query parameter and response field are relative to the
// segment's reference version (current version, else last past, else first
// future; stored direction when all versions are retired). from and to are
// calendar days, compared with the day the activity began where it began.
// sub_type is the subtype of the activity, or "generic" for none. gear_id is its
// primary gear, or "none". sort (time or date), order (asc or desc) and limit
// need a sport and a direction; the places do not depend on them.
func (h *Handler) GetSegmentLeaderboard(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID := middleware.GetUserID(r.Context())
	seg := h.visibleSegmentForResults(w, r, id, userID)
	if seg == nil {
		return
	}

	sportType := r.URL.Query().Get("sport_type")
	gearID := r.URL.Query().Get("gear_id")
	scope := r.URL.Query().Get("scope")
	electricMode := r.URL.Query().Get("electric_mode")
	versionID := r.URL.Query().Get("version_id")
	leaderboardEquivalenceGroupID := r.URL.Query().Get("leaderboard_equivalence_group_id")

	var isReverse *bool
	if v := r.URL.Query().Get("is_reverse"); v != "" {
		b := v == "true"
		isReverse = &b
	}
	if seg.CourseKind == string(model.CourseKindCheckpointSequence) && isReverse != nil && *isReverse {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "checkpoint course leaderboards do not support reverse direction", r.URL.Path)
		return
	}

	days, err := calendar.Parse(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable Entity", err.Error(), r.URL.Path)
		return
	}

	limit, err := leaderboardLimit(r.URL.Query())
	if err != nil {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable Entity", err.Error(), r.URL.Path)
		return
	}

	efforts, err := h.DB.GetSegmentLeaderboardWithQuery(r.Context(), model.SegmentLeaderboardQuery{
		SegmentID:    id,
		SportType:    sportType,
		IsReverse:    isReverse,
		GearID:       gearID,
		ElectricMode: electricMode,
		SubType:      r.URL.Query().Get("sub_type"),
		Days:         days,
		ViewerID:     userID,
		// Includes efforts from private activities.
		OnlyOwn:                       userID != "" && r.URL.Query().Get("only_mine") == "true",
		Scope:                         scope,
		VersionID:                     versionID,
		LeaderboardEquivalenceGroupID: leaderboardEquivalenceGroupID,
		Sort:                          r.URL.Query().Get("sort"),
		Order:                         r.URL.Query().Get("order"),
		Limit:                         limit,
	})
	if err != nil {
		writeSegmentTimesError(w, r, err, "failed to get leaderboard")
		return
	}

	// Strip health-sensitive fields from other users' entries (DSGVO Art. 9:
	// avg_heart_rate and avg_power_w are personal health data).
	for i := range efforts {
		if efforts[i].UserID != userID {
			efforts[i].AvgPowerW = nil
			efforts[i].AvgHeartRate = nil
			efforts[i].AvgSpeedMs = nil
		}
	}

	httputil.WriteJSON(w, http.StatusOK, efforts)
}

// GetActivitySegmentEfforts returns the current segment efforts of an activity
// of the user with the ranks among the user's own efforts. Each effort's
// is_reverse is relative to its segment's reference version.
func (h *Handler) GetActivitySegmentEfforts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	efforts, err := h.DB.GetActivitySegmentEfforts(r.Context(), userID, chi.URLParam(r, "id"))
	if handleActivityDetailReadError(w, r, err, "failed to get segment efforts") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, efforts)
}

// GetActivitySegmentComparison compares the segment efforts of an activity of
// the user with the rankings they count in: the place of the user's entry, the
// number of people and the best time. Its rows belong to the efforts of
// GetActivitySegmentEfforts by effort_id. For everybody else the activity does
// not exist here, whatever their rights.
func (h *Handler) GetActivitySegmentComparison(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	comparisons, err := h.DB.GetActivitySegmentComparison(r.Context(), userID, chi.URLParam(r, "id"))
	if handleActivityDetailReadError(w, r, err, "failed to get segment comparison") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"efforts": comparisons})
}

func (h *Handler) GetActivityDetectedLaps(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	laps, err := h.DB.GetOwnedDetectedLaps(r.Context(), userID, id)
	if handleActivityDetailReadError(w, r, err, "failed to get detected laps") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, laps)
}

// GetSegmentPerformances retrieves all efforts on a segment from the user's activities.
// The is_reverse query parameter and response field are relative to the
// segment's reference version. Each row says whether its time compares with that
// version and has the rank among the user's own times. from, to, sub_type,
// electric_mode and gear_id filter as on the leaderboard; the ranks are those
// among the times that match. scope chooses another course to compare with:
// equivalence_group with leaderboard_equivalence_group_id, or sport_overall.
// filterable tells a client that the server applies all of these.
func (h *Handler) GetSegmentPerformances(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	segmentID := chi.URLParam(r, "id")
	if h.visibleSegmentForResults(w, r, segmentID, userID) == nil {
		return
	}

	query := r.URL.Query()
	var isReverse *bool
	if v := query.Get("is_reverse"); v != "" {
		b := v == "true"
		isReverse = &b
	}

	days, err := calendar.Parse(query.Get("from"), query.Get("to"))
	if err != nil {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable Entity", err.Error(), r.URL.Path)
		return
	}

	performances, err := h.DB.GetSegmentPerformances(r.Context(), model.SegmentPerformanceQuery{
		SegmentID:                     segmentID,
		UserID:                        userID,
		IsReverse:                     isReverse,
		GearID:                        query.Get("gear_id"),
		ElectricMode:                  query.Get("electric_mode"),
		SubType:                       query.Get("sub_type"),
		Days:                          days,
		Scope:                         query.Get("scope"),
		LeaderboardEquivalenceGroupID: query.Get("leaderboard_equivalence_group_id"),
	})
	if err != nil {
		writeSegmentTimesError(w, r, err, "failed to fetch performances")
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"performances": performances,
		"count":        len(performances),
		"filterable":   true,
	})
}

// GetSegmentPRs returns the three fastest efforts of the authenticated user in each ranking.
// Each effort's is_reverse is relative to its segment's reference version.
func (h *Handler) GetSegmentPRs(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	efforts, err := h.DB.GetUserSegmentPRs(r.Context(), userID)
	if err != nil {
		slog.Error("get segment prs failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment PRs", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"efforts": efforts,
		"count":   len(efforts),
	})
}

// GetGlobalTopSegmentEfforts returns the entries of the authenticated user among the
// first ten places of the rankings that other people are in as well.
// Each effort's is_reverse is relative to its segment's reference version.
func (h *Handler) GetGlobalTopSegmentEfforts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	efforts, err := h.DB.GetUserGlobalTopSegmentEfforts(r.Context(), userID)
	if err != nil {
		slog.Error("get global top segment efforts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get global top segment efforts", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"efforts": efforts,
		"count":   len(efforts),
	})
}
