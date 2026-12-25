package handler

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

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

	// Parse filter parameters
	var filters model.ActivityFilters
	if st := r.URL.Query().Get("sport_type"); st != "" {
		if strings.Contains(st, ":") {
			preds, err := sport.PredicatesFromFilterTokens(st)
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
				return
			}
			filters.SportPredicates = preds
		} else {
			filters.SportTypes = strings.Split(st, ",")
		}
	}
	if sub := r.URL.Query().Get("sub_type"); sub != "" {
		filters.SubTypes = strings.Split(sub, ",")
	}
	filters.DateFrom = r.URL.Query().Get("date_from")
	filters.DateTo = r.URL.Query().Get("date_to")
	if v := r.URL.Query().Get("is_indoor"); v != "" {
		b := v == "true"
		filters.IsIndoor = &b
	}
	if v := r.URL.Query().Get("is_electric"); v != "" {
		b := v == "true"
		filters.IsElectric = &b
	}
	if v := r.URL.Query().Get("is_virtual"); v != "" {
		b := v == "true"
		filters.IsVirtual = &b
	}
	if v := r.URL.Query().Get("is_commute"); v != "" {
		b := v == "true"
		filters.IsCommute = &b
	}
	if v := r.URL.Query().Get("has_gps"); v != "" {
		b := v == "true"
		filters.HasGPS = &b
	}
	if v := r.URL.Query().Get("has_location"); v != "" {
		b := v == "true"
		filters.HasLocation = &b
	}
	filters.GearID = r.URL.Query().Get("gear_id")
	filters.Search = r.URL.Query().Get("search")
	if v := r.URL.Query().Get("lift_review"); v != "" {
		if v != "pending" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid lift_review filter", r.URL.Path)
			return
		}
		filters.LiftReview = v
	}
	if v := r.URL.Query().Get("value_review"); v != "" {
		if v != "open" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid value_review filter", r.URL.Path)
			return
		}
		filters.ValueReview = v
	}
	if v := r.URL.Query().Get("include_tags"); v != "" {
		filters.IncludeTags = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("exclude_tags"); v != "" {
		filters.ExcludeTags = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("include_gear"); v != "" {
		filters.IncludeGear = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("exclude_gear"); v != "" {
		filters.ExcludeGear = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("include_devices"); v != "" {
		filters.IncludeDevices = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("exclude_devices"); v != "" {
		filters.ExcludeDevices = strings.Split(v, ",")
	}
	if v := r.URL.Query().Get("country_codes"); v != "" {
		filters.CountryCodes = strings.Split(v, ",")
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

	h.addRelatedRecordings(r.Context(), activity)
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

// addRelatedRecordings adds what the answers with a single activity say about its
// other recordings: merges and the tags of the group. If a read fails, the answer
// lacks that part.
func (h *Handler) addRelatedRecordings(ctx context.Context, activity *model.Activity) {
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
