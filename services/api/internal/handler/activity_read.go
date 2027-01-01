package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// parseActivityListFilters reads the filters of the activity list from the query.
func parseActivityListFilters(query url.Values) (model.ActivityFilters, error) {
	filters := model.ActivityFilters{
		DateFrom: query.Get("date_from"),
		DateTo:   query.Get("date_to"),
		Search:   query.Get("search"),
	}
	if sports := query.Get("sport_type"); strings.Contains(sports, ":") {
		predicates, err := sport.PredicatesFromFilterTokens(sports)
		if err != nil {
			return filters, err
		}
		filters.SportPredicates = predicates
	} else if sports != "" {
		filters.SportTypes = strings.Split(sports, ",")
	}
	for name, flag := range map[string]**bool{
		"is_indoor": &filters.IsIndoor, "is_electric": &filters.IsElectric, "is_virtual": &filters.IsVirtual,
		"is_commute": &filters.IsCommute, "has_gps": &filters.HasGPS, "has_location": &filters.HasLocation,
	} {
		if value := query.Get(name); value != "" {
			*flag = new(value == "true")
		}
	}
	for name, list := range map[string]*[]string{
		"sub_type": &filters.SubTypes, "country_codes": &filters.CountryCodes,
	} {
		if value := query.Get(name); value != "" {
			*list = strings.Split(value, ",")
		}
	}
	for _, list := range []struct {
		name string
		ids  *[]uuid.UUID
	}{
		{"include_tags", &filters.IncludeTags}, {"exclude_tags", &filters.ExcludeTags},
		{"include_gear", &filters.IncludeGear}, {"exclude_gear", &filters.ExcludeGear},
		{"include_devices", &filters.IncludeDevices}, {"exclude_devices", &filters.ExcludeDevices},
	} {
		ids, err := httputil.ParseUUIDs(query.Get(list.name))
		if err != nil {
			return filters, fmt.Errorf("invalid %s filter", list.name)
		}
		*list.ids = ids
	}
	if value := query.Get("gear_id"); value != "" {
		id, err := uuid.Parse(value)
		if err != nil {
			return filters, errors.New("invalid gear_id filter")
		}
		filters.GearID = &id
	}
	for _, review := range []struct {
		name, state string
		value       *string
	}{{"lift_review", "pending", &filters.LiftReview}, {"value_review", "open", &filters.ValueReview}} {
		*review.value = query.Get(review.name)
		if *review.value != "" && *review.value != review.state {
			return filters, fmt.Errorf("invalid %s filter", review.name)
		}
	}
	return filters, nil
}

func (h *Handler) ListActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	cursor := r.URL.Query().Get("cursor")
	limit := 20
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= database.MaxActivityListLimit {
			limit = parsed
		}
	}

	sortBy := r.URL.Query().Get("sort_by")
	if sortBy == "" {
		sortBy = "started_at"
	}
	sortDir := r.URL.Query().Get("sort_dir")
	if sortDir == "" {
		sortDir = "desc"
	}

	filters, err := parseActivityListFilters(r.URL.Query())
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	list, err := h.DB.ListActivities(r.Context(), userID, cursor, limit, sortBy, sortDir, filters)
	if err != nil {
		slog.Error("list activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	// Populate fusion membership fields — one roundtrip for the whole page.
	if len(list.Activities) > 0 {
		ids := make([]string, len(list.Activities))
		for i := range list.Activities {
			ids[i] = list.Activities[i].ID
		}
		membsByMerged, countsBySource, fusionErr := h.DB.GetFusionMembershipsForActivities(r.Context(), ids)
		if fusionErr != nil {
			slog.Error("fusion_memberships batch fetch failed — list endpoint returning partial data",
				"action", "fusion_memberships_batch_error",
				"activity_count", len(ids),
				"error", fusionErr)
		} else {
			for i := range list.Activities {
				id := list.Activities[i].ID
				for _, m := range membsByMerged[id] {
					list.Activities[i].FusionMemberships = append(list.Activities[i].FusionMemberships,
						model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
				}
				if c, ok := countsBySource[id]; ok {
					list.Activities[i].FusionSourceCount = c
				}
			}
		}
	}

	httputil.WriteJSON(w, http.StatusOK, list)
}

func (h *Handler) GetActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	activity, err := h.DB.GetActivityWithWeather(r.Context(), id)
	if err != nil {
		slog.Error("get activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	h.completeActivityDetail(r.Context(), activity)
	if assignments, gearErr := h.DB.ListActivityGearAssignments(r.Context(), userID, id); gearErr == nil {
		activity.GearAssignments = assignments
	} else {
		slog.Warn("get activity: get gear assignments failed", "id", id, "error", gearErr)
	}

	// Value check: read only, the totals and decisions stay
	// as stored; stale says a re-check would change them.
	resp := activityDetailResponse{Activity: activity}
	// A multisport parent has none (nil).
	if vc, vcErr := h.activityValueCheck(r.Context(), id); vcErr != nil {
		slog.Warn("get activity: value check failed", "id", id, "error", vcErr)
	} else if vc != nil {
		resp.ValueCheck = vc
		if slices.Contains(vc.DerivedFields, "grade_pct") {
			h.overlayEffectiveGradeStats(r.Context(), activity)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// completeActivityDetail adds what the answers with a single activity say beyond
// its row: merges and the tags of its other recordings, and the moving time in
// lifts. If a read fails, the answer lacks that part.
func (h *Handler) completeActivityDetail(ctx context.Context, activity *model.Activity) {
	if memberships, err := h.DB.GetFusionMembershipsForMerged(ctx, activity.ID); err == nil {
		for _, m := range memberships {
			activity.FusionMemberships = append(activity.FusionMemberships,
				model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
		}
	} else {
		slog.Warn("activity detail: get fusion memberships failed", "id", activity.ID, "error", err)
	}
	if count, err := h.DB.CountFusionMembershipsAsSource(ctx, activity.ID); err == nil {
		activity.FusionSourceCount = count
	} else {
		slog.Warn("activity detail: count fusion source memberships failed", "id", activity.ID, "error", err)
	}
	if tags, err := h.DB.GroupTags(ctx, activity.UserID, activity.ID); err == nil {
		activity.GroupTags = tags
	} else {
		slog.Warn("activity detail: get tags of the other recordings failed", "id", activity.ID, "error", err)
	}
	if activity.LiftCount != nil && *activity.LiftCount > 0 {
		if seconds, err := h.DB.GetLiftMovingTime(ctx, activity); err == nil {
			activity.LiftMovingTimeS = &seconds
		} else {
			slog.Warn("activity detail: get moving time of the lifts failed", "id", activity.ID, "error", err)
		}
	}
}

// overlayEffectiveGradeStats replaces the session grade statistics of the
// read copy with those of the effective grade; the stored columns stay.
func (h *Handler) overlayEffectiveGradeStats(ctx context.Context, activity *model.Activity) {
	srcs, err := database.LoadEffectiveStreamSources(ctx, h.DB.Pool, []string{activity.ID})
	if err != nil {
		slog.Warn("get activity: load stream sources for grade statistics failed", "id", activity.ID, "error", err)
		return
	}
	stats, err := h.DB.EffectiveSessionGradeStats(ctx, srcs[activity.ID])
	if err != nil {
		slog.Warn("get activity: effective grade statistics failed", "id", activity.ID, "error", err)
		return
	}
	stats.ApplyTo(activity)
}
