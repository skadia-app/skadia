package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// GetSportTypeStats returns activity counts grouped by sport_type for the authenticated user.
// GET /api/v1/activities/sport-type-stats[?from=YYYY-MM-DD&to=YYYY-MM-DD]
func (h *Handler) GetSportTypeStats(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	from, to, err := parseSportStatsRange(r.URL.Query())
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	stats, err := h.DB.GetSportTypeStats(r.Context(), userID, from, to)
	if err != nil {
		slog.Error("get sport type stats failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get sport type stats", r.URL.Path)
		return
	}
	if stats == nil {
		stats = []database.SportTypeStatRow{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"sport_types": stats})
}

// parseSportStatsRange parses optional from/to query params. Accepted formats:
// YYYY-MM-DD (interpreted as UTC midnight) or RFC 3339 timestamp. `to` is
// expanded to end-of-day when given as a date so the inclusive upper bound
// covers the full day.
func parseSportStatsRange(q url.Values) (*time.Time, *time.Time, error) {
	parse := func(s string, endOfDay bool) (*time.Time, error) {
		if s == "" {
			return nil, nil
		}
		if t, err := time.Parse("2006-01-02", s); err == nil {
			if endOfDay {
				t = t.Add(24*time.Hour - time.Second)
			}
			return &t, nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return &t, nil
		}
		return nil, fmt.Errorf("invalid date %q (want YYYY-MM-DD or RFC3339)", s)
	}
	from, err := parse(q.Get("from"), false)
	if err != nil {
		return nil, nil, err
	}
	to, err := parse(q.Get("to"), true)
	if err != nil {
		return nil, nil, err
	}
	if from != nil && to != nil && to.Before(*from) {
		return nil, nil, fmt.Errorf("to is before from")
	}
	return from, to, nil
}

func (h *Handler) ListActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	cursor := r.URL.Query().Get("cursor")
	limit := 20
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 2000 {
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

	// Populate fusion membership fields.
	if memberships, fusionErr := h.DB.GetFusionMembershipsForMerged(r.Context(), id); fusionErr == nil {
		for _, m := range memberships {
			activity.FusionMemberships = append(activity.FusionMemberships,
				model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
		}
	} else {
		slog.Warn("get activity: get fusion memberships failed", "id", id, "error", fusionErr)
	}
	if count, fusionErr := h.DB.CountFusionMembershipsAsSource(r.Context(), id); fusionErr == nil {
		activity.FusionSourceCount = count
	} else {
		slog.Warn("get activity: count fusion source memberships failed", "id", id, "error", fusionErr)
	}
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

// GetChildActivities returns all child activities for a multisport parent.
// GET /api/v1/activities/{id}/children
func (h *Handler) GetChildActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership
	parent, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("get child activities: get parent failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load parent activity", r.URL.Path)
		return
	}
	if parent == nil || parent.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	children, err := h.DB.GetChildActivities(r.Context(), id)
	if err != nil {
		slog.Error("get child activities failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get child activities", r.URL.Path)
		return
	}
	if children == nil {
		children = []model.Activity{}
	}

	// Populate fusion membership fields — one roundtrip for all children.
	if len(children) > 0 {
		childIDs := make([]string, len(children))
		for i := range children {
			childIDs[i] = children[i].ID
		}
		membsByMerged, countsBySource, fusionErr := h.DB.GetFusionMembershipsForActivities(r.Context(), childIDs)
		if fusionErr != nil {
			slog.Error("fusion_memberships batch fetch failed — child-activities endpoint returning partial data",
				"action", "fusion_memberships_batch_error",
				"parent_id", id,
				"activity_count", len(childIDs),
				"error", fusionErr)
		} else {
			for i := range children {
				cid := children[i].ID
				for _, m := range membsByMerged[cid] {
					children[i].FusionMemberships = append(children[i].FusionMemberships,
						model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
				}
				if c, ok := countsBySource[cid]; ok {
					children[i].FusionSourceCount = c
				}
			}
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"children": children})
}

func (h *Handler) UpdateActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before mutating.
	existing, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("update activity: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if existing == nil || existing.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	update, ok := httputil.DecodeJSON[model.ActivityUpdate](w, r)
	if !ok {
		return
	}

	activity, err := h.DB.UpdateActivity(r.Context(), id, userID, &update)
	if err != nil {
		if errors.Is(err, database.ErrVirtualHeatmapRequired) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		if errors.Is(err, sport.ErrNonSelectableTuple) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		slog.Error("update activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update activity", r.URL.Path)
		return
	}
	if activity == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if valueCheckInputChanged(update, *existing) {
		ch, reErr := h.DB.ApplyActivityTotals(r.Context(), id, database.TotalsOptions{})
		if reErr != nil {
			slog.Warn("update activity: re-check totals failed", "id", id, "error", reErr)
		} else if ch.EffectiveChanged {
			if refreshed, getErr := h.DB.GetActivity(r.Context(), id); getErr == nil && refreshed != nil {
				activity = refreshed
			}
		}
	}
	locationChanged := update.LocationLat != nil || update.LocationLng != nil
	if locationChanged {
		if err := h.DB.UpdateActivityLocationCountryFields(r.Context(), id, "", ""); err != nil {
			slog.Warn("update activity: clear manual location country failed", "id", id, "error", err)
		}
		if activity.LocationLat != nil && activity.LocationLng != nil {
			geo, err := h.reverseManualLocationCountry(r.Context(), userID, *activity.LocationLat, *activity.LocationLng)
			if err != nil {
				slog.Warn("update activity: reverse geocode manual location failed", "id", id, "error", err)
			} else if geo != nil {
				if err := h.DB.UpdateActivityLocationCountryFields(r.Context(), id, geo.Country, geo.CountryCode); err != nil {
					slog.Warn("update activity: persist manual location country failed", "id", id, "error", err)
				}
			}
		}
	}
	if locationChanged {
		if err := h.DB.RefreshActivityVisitedCountries(r.Context(), id); err != nil {
			slog.Warn("update activity: refresh visited countries failed", "id", id, "error", err)
		}
		if refreshed, err := h.DB.GetActivity(r.Context(), id); err == nil && refreshed != nil {
			activity = refreshed
		}
	}

	// Refresh .meta companion with updated user fields.
	freshAct, _ := h.DB.GetActivity(r.Context(), id)
	if h.ShadowFS != nil && freshAct != nil && freshAct.FileID != nil && *freshAct.FileID != "" {
		sidecar.WriteMetaCompanion(r.Context(), h.ShadowFS, h.DB, userID, id, *freshAct.FileID, nil, freshAct)
	}
	if activityUpdateAffectsFileSchema(&update) {
		h.refreshActivityFilePathBestEffort(r.Context(), userID, id, "")
	}

	// Side-effect: toggle heatmap data when the effective exclusion changes.
	if existing.ExcludeFromHeatmap != activity.ExcludeFromHeatmap {
		if activity.ExcludeFromHeatmap {
			_ = h.DB.DeleteHeatmapData(r.Context(), id)
		} else {
			interval, _ := h.DB.GetUserHeatmapInterval(r.Context(), userID)
			var subTypePtr *string
			if activity.SubType != nil && *activity.SubType != "" {
				subTypePtr = activity.SubType
			}
			_ = h.DB.InsertHeatmapData(r.Context(), userID, id, activity.SportType, subTypePtr, activity.StartedAt, interval)
		}
		h.DB.InvalidateTerraIncognitaCache(r.Context(), userID)
	}

	// Side-effect: recalc best efforts when Records grouping inputs change.
	if bestEffortGroupingInputChanged(update, *existing) && h.BestEfforts != nil {
		actID := id
		svc := h.BestEfforts
		// Cancel any in-flight job for this activity before re-dispatching.
		shutdown.Cancel("best-efforts-sport-edit:" + actID)
		shutdown.Go("best-efforts-sport-edit:"+actID, func(ctx context.Context) {
			// Compute-then-replace: upsert new sport_group first, then remove stale entries.
			// This avoids a window where no best efforts exist (crash-safe: upsert is idempotent).
			info, err := h.DB.GetBestEffortActivityInfo(ctx, actID)
			if err != nil {
				slog.Warn("update activity: get best effort activity info failed", "id", actID, "error", err)
				return
			}
			if info == nil {
				if err := h.DB.DeleteBestEffortsForActivity(ctx, userID, actID); err != nil {
					slog.Warn("update activity: delete ineligible best efforts failed", "id", actID, "error", err)
				}
				return
			}
			stream, _, err := h.DB.GetEffectiveStreamPoints(ctx, actID)
			if err != nil {
				slog.Warn("update activity: get stream points for best efforts failed", "id", actID, "error", err)
				return
			}
			if _, err := svc.ComputeForActivity(ctx, *info, stream); err != nil {
				slog.Warn("update activity: compute best efforts failed", "id", actID, "error", err)
				return
			}
			// Delete stale entries from the old sport_group (different from the new one).
			newGroup := bestefforts.DetermineSportGroup(info.SportType, info.SubType, info.IsIndoor, info.IsVirtual, info.IsElectric)
			if _, err := h.DB.Pool.Exec(ctx,
				`DELETE FROM best_efforts WHERE user_id = $1 AND activity_id = $2 AND sport_group != $3`,
				userID, actID, newGroup,
			); err != nil {
				slog.Warn("update activity: delete stale sport_group best efforts failed", "id", actID, "error", err)
			}
		})
	}

	// Populate fusion membership fields.
	if memberships, fusionErr := h.DB.GetFusionMembershipsForMerged(r.Context(), id); fusionErr == nil {
		for _, m := range memberships {
			activity.FusionMemberships = append(activity.FusionMemberships,
				model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
		}
	} else {
		slog.Warn("update activity: get fusion memberships failed", "id", id, "error", fusionErr)
	}
	if count, fusionErr := h.DB.CountFusionMembershipsAsSource(r.Context(), id); fusionErr == nil {
		activity.FusionSourceCount = count
	} else {
		slog.Warn("update activity: count fusion source memberships failed", "id", id, "error", fusionErr)
	}

	httputil.WriteJSON(w, http.StatusOK, activity)
}

func (h *Handler) reverseManualLocationCountry(ctx context.Context, userID string, lat, lng float64) (*enrichment.GeoResult, error) {
	if h.Stage1Deps != nil && h.Stage1Deps.Geocoder != nil {
		return h.Stage1Deps.Geocoder.Reverse(ctx, h.DB, userID, lat, lng)
	}
	return enrichment.ReverseGeocode(ctx, h.DB, userID, lat, lng)
}

// valueCheckInputChanged reports whether the update changes an input of the
// value plausibility check (sport and indoor/virtual context).
func valueCheckInputChanged(update model.ActivityUpdate, existing model.Activity) bool {
	if update.SportType != nil && *update.SportType != existing.SportType {
		return true
	}
	if update.SubType != nil {
		existingSubType := ""
		if existing.SubType != nil {
			existingSubType = *existing.SubType
		}
		if *update.SubType != existingSubType {
			return true
		}
	}
	if update.IsIndoor != nil && *update.IsIndoor != existing.IsIndoor {
		return true
	}
	return update.IsVirtual != nil && *update.IsVirtual != existing.IsVirtual
}

func bestEffortGroupingInputChanged(update model.ActivityUpdate, existing model.Activity) bool {
	if update.SportType != nil && *update.SportType != existing.SportType {
		return true
	}
	if update.SubType != nil {
		existingSubType := ""
		if existing.SubType != nil {
			existingSubType = *existing.SubType
		}
		if *update.SubType != existingSubType {
			return true
		}
	}
	if update.IsIndoor != nil && *update.IsIndoor != existing.IsIndoor {
		return true
	}
	if update.IsVirtual != nil && *update.IsVirtual != existing.IsVirtual {
		return true
	}
	if update.IsElectric != nil && *update.IsElectric != existing.IsElectric {
		return true
	}
	if update.ExcludeFromStats != nil && *update.ExcludeFromStats != existing.ExcludeFromStats {
		return true
	}
	return false
}

func (h *Handler) DeleteActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before deleting.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("delete activity: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Activities whose value decisions use the deleted ones as group source;
	// read before the delete clears the reference.
	dependents, depErr := h.DB.ValueDecisionDependents(r.Context(), userID, []string{id})
	if depErr != nil {
		slog.Warn("delete activity: load value decision dependents failed", "id", id, "error", depErr)
	}

	// Quellen-Handling für Fusion-Ergebnis und Multisport-Parent.
	sourcesMode := r.URL.Query().Get("sources")
	var childIDs []string
	if sourcesMode == "delete" {
		rows, qErr := h.DB.Pool.Query(r.Context(),
			`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID)
		if qErr != nil {
			slog.Error("delete activity: query child activities failed", "error", qErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list child activities", r.URL.Path)
			return
		}
		for rows.Next() {
			var cid string
			if err := rows.Scan(&cid); err != nil {
				slog.Error("delete activity: scan child id failed", "error", err)
				rows.Close()
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to scan child activity", r.URL.Path)
				return
			}
			childIDs = append(childIDs, cid)
		}
		if err := rows.Err(); err != nil {
			slog.Error("delete activity: rows iteration error", "error", err)
			rows.Close()
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list child activities", r.URL.Path)
			return
		}
		rows.Close()
	}

	lockIDs := make([]string, 0, 1+len(childIDs))
	lockIDs = append(lockIDs, id)
	lockIDs = append(lockIDs, childIDs...)
	for _, lockID := range lockIDs {
		shutdown.Cancel("post-commit-fusion-cleanup:" + lockID)
	}
	unlockLocks, lockErr := h.acquireActivityPostProcessLocksSorted(r.Context(), lockIDs)
	if lockErr != nil {
		slog.Error("delete activity: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlockLocks()

	// Switch to a bounded non-cancellable context before destructive mutations
	// so a client disconnect mid-delete cannot leave deleted files with a live
	// DB row or half-deleted children.
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer deleteCancel()

	if sourcesMode == "restore" {
		// Alle Kinder/Quellen wieder sichtbar machen.
		if _, err := h.DB.Pool.Exec(deleteCtx,
			`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
			id, userID,
		); err != nil {
			slog.Warn("delete activity: restore sources failed", "error", err)
		}
	} else if sourcesMode == "delete" {
		if len(childIDs) > 0 {
			childDeps, childDepErr := h.DB.ValueDecisionDependents(deleteCtx, userID, append([]string{id}, childIDs...))
			if childDepErr != nil {
				slog.Warn("delete activity: load child value decision dependents failed", "id", id, "error", childDepErr)
			}
			dependents = append(dependents, childDeps...)
		}
		for _, cid := range childIDs {
			h.cleanupActivityFiles(deleteCtx, userID, cid)
			if err := h.DB.DeleteActivity(deleteCtx, userID, cid); err != nil && !errors.Is(err, database.ErrActivityNotFound) {
				slog.Warn("delete activity: delete child failed", "child_id", cid, "error", err)
			}
		}
	}

	// Clean up ShadowFS files before deleting the activity row.
	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Explicitly remove best efforts before hard-delete (belt-and-suspenders: ON DELETE CASCADE
	// handles this, but an explicit call makes the intent clear and simplifies future soft-delete migrations).
	if err := h.DB.DeleteBestEffortsForActivity(deleteCtx, userID, id); err != nil {
		slog.Warn("delete activity: clean up best efforts failed", "id", id, "error", err)
	}

	if err := h.DB.DeleteActivity(deleteCtx, userID, id); err != nil {
		if errors.Is(err, database.ErrActivityNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("delete activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activity", r.URL.Path)
		return
	}
	unlockLocks()

	h.DB.ScheduleActivityTotalsReapply(dependents)
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}

// acquireActivityPostProcessLocksSorted acquires per-activity postprocess locks
// for the deduplicated activity IDs in ascending lexical order to prevent
// multi-activity lock-ordering inversions. If acquiring any lock fails, all
// previously acquired locks are released before returning the error.
func (h *Handler) acquireActivityPostProcessLocksSorted(ctx context.Context, ids []string) (func(), error) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	slices.Sort(unique)

	unlocks := make([]func(), 0, len(unique))
	releaseAll := func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
	for _, id := range unique {
		unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
		if err != nil {
			releaseAll()
			return nil, err
		}
		unlocks = append(unlocks, unlock)
	}
	var once sync.Once
	return func() {
		once.Do(releaseAll)
	}, nil
}

// DeleteActivities bulk-deletes multiple activities owned by the authenticated user.
//
// DELETE /api/v1/activities
// Body: {"ids": ["uuid1", "uuid2", ...]}
func (h *Handler) DeleteActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if len(body.IDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "ids array required", r.URL.Path)
		return
	}
	if len(body.IDs) > 500 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 500 ids per request", r.URL.Path)
		return
	}

	// Query child activity IDs of multisport parents so their files are cleaned up too.
	childRows, _ := h.DB.Pool.Query(r.Context(),
		`SELECT id FROM activities WHERE parent_id = ANY($1::uuid[]) AND user_id = $2`,
		body.IDs, userID,
	)
	var childIDs []string
	if childRows != nil {
		for childRows.Next() {
			var cid string
			if err := childRows.Scan(&cid); err == nil {
				childIDs = append(childIDs, cid)
			}
		}
		childRows.Close()
	}

	allDeleteIDs := body.IDs
	if len(childIDs) > 0 {
		allDeleteIDs = append(allDeleteIDs, childIDs...)
	}
	dependents, depErr := h.DB.ValueDecisionDependents(r.Context(), userID, allDeleteIDs)
	if depErr != nil {
		slog.Warn("bulk delete activities: load value decision dependents failed", "error", depErr)
	}
	for _, actID := range allDeleteIDs {
		shutdown.Cancel("post-commit-fusion-cleanup:" + actID)
	}

	// Clean up ShadowFS files for each activity (including children) before bulk-deleting the DB rows.
	for _, actID := range allDeleteIDs {
		h.cleanupActivityFiles(r.Context(), userID, actID)
	}
	deleted, err := h.DB.DeleteActivities(r.Context(), userID, allDeleteIDs)
	if err != nil {
		slog.Error("bulk delete activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activities", r.URL.Path)
		return
	}

	h.DB.ScheduleActivityTotalsReapply(dependents)
	h.DB.InvalidateTerraIncognitaCache(r.Context(), userID)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// cleanupActivityFiles deletes all ShadowFS and legacy S3 files associated with an activity:
// the activity file, edit sidecar, photo originals, and photo sidecars.
// Errors are logged as warnings (best-effort). Must be called before the DB row is deleted.
// NOTE: Cleanup issues multiple sequential DB queries (one per file type). For large bulk
// deletes this could be batched into a single query per type; acceptable for current scale.
func (h *Handler) cleanupActivityFiles(ctx context.Context, userID, activityID string) {
	if h.ShadowFS == nil {
		return
	}

	// Activity original file (ShadowFS) + legacy S3 fallback.
	var actFileID, fileHash, origFormat string
	_ = h.DB.Pool.QueryRow(ctx,
		`SELECT COALESCE(file_id::text, ''), COALESCE(file_hash, ''), COALESCE(original_file_format, 'fit')
		 FROM activities WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	).Scan(&actFileID, &fileHash, &origFormat)
	if actFileID != "" && h.ShadowFS != nil {
		if err := h.ShadowFS.Delete(ctx, userID, actFileID); err != nil {
			slog.Warn("cleanup activity files: shadowfs delete failed", "file_id", actFileID, "error", err)
		}
	}
	// Delete edit sidecars (activity editor .edits.json files, NOT .meta companions).
	// .meta companions are deleted automatically by Delete() via deleteInlineCompanions().
	// Edit sidecar file(s): an activity can accumulate multiple edit sidecar versions;
	// delete all of them. Using Query (not QueryRow) to handle the multi-row case.
	if h.ShadowFS != nil {
		editRows, editErr := h.DB.Pool.Query(ctx,
			`SELECT id::text FROM user_files
			 WHERE file_type = 'edit' AND parent_type = 'activity' AND parent_id = $1 AND user_id = $2`,
			activityID, userID,
		)
		if editErr == nil {
			for editRows.Next() {
				var editFileID string
				if scanErr := editRows.Scan(&editFileID); scanErr == nil && editFileID != "" {
					if err := h.ShadowFS.Delete(ctx, userID, editFileID); err != nil {
						slog.Warn("cleanup activity files: shadowfs delete edit sidecar failed", "file_id", editFileID, "error", err)
					}
				}
			}
			editRows.Close()
		}
	}
	// Photo originals + all derivatives (thumb, preview) via parent_type/parent_id.
	// Query photo IDs and their ShadowFS file_id in one pass, then delete all
	// user_files entries with parent_type='photo' and parent_id=photoID.
	if h.ShadowFS != nil {
		photoRows, photoErr := h.DB.Pool.Query(ctx,
			`SELECT id::text, COALESCE(file_id::text, '')
			 FROM activity_photos WHERE activity_id = $1 AND user_id = $2`,
			activityID, userID,
		)
		if photoErr == nil {
			for photoRows.Next() {
				var photoID, photoFileID string
				if scanErr := photoRows.Scan(&photoID, &photoFileID); scanErr != nil {
					continue
				}
				// Delete original file.
				if photoFileID != "" {
					if err := h.ShadowFS.Delete(ctx, userID, photoFileID); err != nil {
						slog.Warn("cleanup activity files: shadowfs delete photo failed", "file_id", photoFileID, "error", err)
					}
				}
				// Delete all derivatives (thumb, preview) registered under parent_type='photo'.
				derivRows, derivErr := h.DB.Pool.Query(ctx,
					`SELECT id::text FROM user_files
					 WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2`,
					userID, photoID,
				)
				if derivErr == nil {
					for derivRows.Next() {
						var derivID string
						if scanErr := derivRows.Scan(&derivID); scanErr == nil && derivID != "" {
							if err := h.ShadowFS.Delete(ctx, userID, derivID); err != nil {
								slog.Warn("cleanup activity files: shadowfs delete photo derivative failed", "deriv_id", derivID, "error", err)
							}
						}
					}
					derivRows.Close()
				}
			}
			photoRows.Close()
		}
	}
}

// ExportActivity exports an activity in the requested format.
func (h *Handler) ExportActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "original"
	}

	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("export activity: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	switch format {
	case "zip":
		if activity.SportType != "multisport" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "zip export only available for multisport activities", r.URL.Path)
			return
		}
		exportMultisportZip(h, w, r, activity)
		return
	case "original":
		exportOriginal(h, w, r, activity)
	case "gpx":
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportGPX(w, activity, streams)
	case "tcx":
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportTCX(w, activity, streams)
	case "fit":
		if activity.SportType == "multisport" {
			children, err := h.DB.GetChildActivities(r.Context(), id)
			if err == nil && len(children) > 0 {
				exportMultiSessionFIT(r.Context(), w, activity, children, h.DB)
				return
			}
		}
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportFIT(w, activity, streams)
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unsupported format: "+format, r.URL.Path)
	}
}

func exportOriginal(h *Handler, w http.ResponseWriter, r *http.Request, activity *model.Activity) {
	ext := "fit"
	// Use stored file format from DB if available (fix for .gz/.zip extraction from compressed filenames)
	if activity.OriginalFileFormat != nil && *activity.OriginalFileFormat != "" {
		ext = *activity.OriginalFileFormat
	} else if activity.OriginalFilename != nil {
		// Fallback: extract from filename for backward compatibility
		parts := strings.Split(*activity.OriginalFilename, ".")
		if len(parts) > 1 {
			ext = strings.ToLower(parts[len(parts)-1])
		}
	}
	filename := fmt.Sprintf("activity-%s.%s", activity.StartedAt.Format("2006-01-02"), ext)

	if activity.FileHash == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file not available", r.URL.Path)
		return
	}

	// Check if this is a fallback hash (file reading failed during import)
	if strings.HasSuffix(*activity.FileHash, "-missing") {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file could not be read during import", r.URL.Path)
		return
	}

	// ShadowFS path (preferred): resolve via file_id when available.
	var data []byte
	if h.ShadowFS != nil && activity.FileID != nil && *activity.FileID != "" {
		rc, getErr := h.ShadowFS.Get(r.Context(), activity.UserID, *activity.FileID)
		if getErr == nil {
			var readErr error
			data, readErr = io.ReadAll(rc)
			rc.Close()
			if readErr != nil {
				slog.Warn("export original: ShadowFS read failed, falling back to S3",
					"activity_id", activity.ID, "file_id", *activity.FileID, "error", readErr)
				data = nil
			}
		} else {
			slog.Warn("export original: ShadowFS.Get failed, falling back to S3",
				"activity_id", activity.ID, "file_id", *activity.FileID, "error", getErr)
		}
	}

	if data == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file not available", r.URL.Path)
		return
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(data)
}

// --- GPX Export ---

type gpxRoot struct {
	XMLName     xml.Name `xml:"gpx"`
	Version     string   `xml:"version,attr"`
	Creator     string   `xml:"creator,attr"`
	Xmlns       string   `xml:"xmlns,attr"`
	XmlnsGpxTpx string   `xml:"xmlns:gpxtpx,attr"`
	Metadata    gpxMeta  `xml:"metadata"`
	Trk         gpxTrack `xml:"trk"`
}
type gpxMeta struct {
	Time string `xml:"time"`
}
type gpxTrack struct {
	Name string `xml:"name"`
	Seg  gpxSeg `xml:"trkseg"`
}
type gpxSeg struct {
	Points []gpxPoint `xml:"trkpt"`
}
type gpxPoint struct {
	Lat  string  `xml:"lat,attr"`
	Lon  string  `xml:"lon,attr"`
	Ele  *string `xml:"ele,omitempty"`
	Time string  `xml:"time"`
	Ext  *gpxExt `xml:"extensions,omitempty"`
}
type gpxExt struct {
	TrackPointExt *gpxTpExt `xml:"gpxtpx:TrackPointExtension,omitempty"`
}
type gpxTpExt struct {
	HR       *int16       `xml:"gpxtpx:hr,omitempty"`
	Cad      *int16       `xml:"gpxtpx:cad,omitempty"`
	Atemp    *int16       `xml:"gpxtpx:atemp,omitempty"`
	PowerExt *gpxPowerExt `xml:"gpxtpx:Extensions,omitempty"`
}
type gpxPowerExt struct {
	Power *int16 `xml:"power,omitempty"`
}

// GPX carries no per-point distance or speed; the effective layer changes it
// only through the window for derived activities.
func exportGPX(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	name := "Activity"
	if activity.Title != nil && *activity.Title != "" {
		name = *activity.Title
	}

	gpx := gpxRoot{
		Version:     "1.1",
		Creator:     "Skadia",
		Xmlns:       "http://www.topografix.com/GPX/1/1",
		XmlnsGpxTpx: "http://www.garmin.com/xmlschemas/TrackPointExtension/v1",
		Metadata:    gpxMeta{Time: activity.StartedAt.Format(time.RFC3339)},
		Trk: gpxTrack{
			Name: name,
		},
	}

	var points []gpxPoint
	for _, s := range streams {
		if s.Lat == nil || s.Lng == nil {
			continue
		}
		pt := gpxPoint{
			Lat:  strconv.FormatFloat(*s.Lat, 'f', 7, 64),
			Lon:  strconv.FormatFloat(*s.Lng, 'f', 7, 64),
			Time: s.Time.Format(time.RFC3339),
		}
		if s.AltitudeM != nil {
			ele := strconv.FormatFloat(*s.AltitudeM, 'f', 1, 64)
			pt.Ele = &ele
		}
		if s.HeartRate != nil || s.Cadence != nil || s.TemperatureC != nil || s.PowerW != nil {
			tpExt := &gpxTpExt{
				HR:    s.HeartRate,
				Cad:   s.Cadence,
				Atemp: s.TemperatureC,
			}
			if s.PowerW != nil {
				tpExt.PowerExt = &gpxPowerExt{Power: s.PowerW}
			}
			pt.Ext = &gpxExt{TrackPointExt: tpExt}
		}
		points = append(points, pt)
	}
	gpx.Trk.Seg.Points = points

	filename := fmt.Sprintf("activity-%s.gpx", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/gpx+xml")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>`))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	enc.Encode(gpx)
}

// --- TCX Export ---

type tcxDatabase struct {
	XMLName    xml.Name      `xml:"TrainingCenterDatabase"`
	Xmlns      string        `xml:"xmlns,attr"`
	XmlnsAE2   string        `xml:"xmlns:ae2,attr"`
	Activities tcxActivities `xml:"Activities"`
}
type tcxActivities struct {
	Activity tcxActivity `xml:"Activity"`
}
type tcxActivity struct {
	Sport string `xml:"Sport,attr"`
	Id    string `xml:"Id"`
	Lap   tcxLap `xml:"Lap"`
}
type tcxLap struct {
	StartTime        string     `xml:"StartTime,attr"`
	TotalTimeSeconds float64    `xml:"TotalTimeSeconds,omitempty"`
	DistanceMeters   float64    `xml:"DistanceMeters,omitempty"`
	Track            tcxTrack   `xml:"Track"`
	Extensions       *tcxLapExt `xml:"Extensions,omitempty"`
}
type tcxLapExt struct {
	LX *tcxLX `xml:"ae2:LX,omitempty"`
}
type tcxLX struct {
	AvgWatts *int `xml:"ae2:AvgWatts,omitempty"`
}
type tcxTrack struct {
	Points []tcxTrackpoint `xml:"Trackpoint"`
}
type tcxTrackpoint struct {
	Time           string          `xml:"Time"`
	Position       *tcxPosition    `xml:"Position,omitempty"`
	AltitudeMeters *float64        `xml:"AltitudeMeters,omitempty"`
	DistanceMeters *float64        `xml:"DistanceMeters,omitempty"`
	HeartRateBpm   *tcxHeartRate   `xml:"HeartRateBpm,omitempty"`
	Cadence        *int16          `xml:"Cadence,omitempty"`
	Extensions     *tcxTpExtension `xml:"Extensions,omitempty"`
}
type tcxPosition struct {
	LatitudeDegrees  float64 `xml:"LatitudeDegrees"`
	LongitudeDegrees float64 `xml:"LongitudeDegrees"`
}
type tcxHeartRate struct {
	Value int16 `xml:"Value"`
}
type tcxTpExtension struct {
	TPX *tcxTPX `xml:"ae2:TPX,omitempty"`
}
type tcxTPX struct {
	Watts *int16   `xml:"ae2:Watts,omitempty"`
	Speed *float64 `xml:"ae2:Speed,omitempty"`
}

func tcxSportFromActivity(activity *model.Activity) string {
	switch activity.SportType {
	case "cycling":
		return "Biking"
	case "running":
		return "Running"
	default:
		return "Other"
	}
}

func exportTCX(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	var points []tcxTrackpoint
	for _, s := range streams {
		tp := tcxTrackpoint{
			Time: s.Time.Format(time.RFC3339),
		}
		if s.Lat != nil && s.Lng != nil {
			tp.Position = &tcxPosition{LatitudeDegrees: *s.Lat, LongitudeDegrees: *s.Lng}
		}
		if s.AltitudeM != nil {
			tp.AltitudeMeters = s.AltitudeM
		}
		if s.DistanceM != nil {
			tp.DistanceMeters = s.DistanceM
		}
		if s.HeartRate != nil {
			tp.HeartRateBpm = &tcxHeartRate{Value: *s.HeartRate}
		}
		if s.Cadence != nil {
			tp.Cadence = s.Cadence
		}
		if s.PowerW != nil || s.SpeedMS != nil {
			tpx := &tcxTPX{}
			if s.PowerW != nil {
				tpx.Watts = s.PowerW
			}
			if s.SpeedMS != nil {
				tpx.Speed = s.SpeedMS
			}
			tp.Extensions = &tcxTpExtension{TPX: tpx}
		}
		points = append(points, tp)
	}

	lap := tcxLap{
		StartTime: activity.StartedAt.Format(time.RFC3339),
		Track:     tcxTrack{Points: points},
	}
	if activity.ElapsedTimeS != nil {
		lap.TotalTimeSeconds = float64(*activity.ElapsedTimeS)
	}
	if activity.DistanceM != nil {
		lap.DistanceMeters = *activity.DistanceM
	}
	if activity.AvgPowerW != nil {
		avgPwr := int(*activity.AvgPowerW)
		lap.Extensions = &tcxLapExt{LX: &tcxLX{AvgWatts: &avgPwr}}
	}

	db := tcxDatabase{
		Xmlns:    "http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2",
		XmlnsAE2: "http://www.garmin.com/xmlschemas/ActivityExtension/v2",
		Activities: tcxActivities{
			Activity: tcxActivity{
				Sport: tcxSportFromActivity(activity),
				Id:    activity.StartedAt.Format(time.RFC3339),
				Lap:   lap,
			},
		},
	}

	filename := fmt.Sprintf("activity-%s.tcx", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/vnd.garmin.tcx+xml")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>`))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	enc.Encode(db)
}

// --- FIT Export ---

func degToSemicircles(deg float64) int32 {
	return int32(deg * (math.Pow(2, 31) / 180.0))
}

// buildFITFileId builds a FileId message for the given activity.
func buildFITFileId(act *model.Activity) proto.Message {
	fileId := mesgdef.NewFileId(nil)
	fileId.Type = typedef.FileActivity
	fileId.Manufacturer = typedef.ManufacturerDevelopment
	fileId.TimeCreated = act.StartedAt
	return fileId.ToMesg(nil)
}

// buildFITRecord builds a Record message from a StreamPoint.
func buildFITRecord(s model.StreamPoint) proto.Message {
	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = s.Time
	if s.Lat != nil && s.Lng != nil {
		rec.PositionLat = degToSemicircles(*s.Lat)
		rec.PositionLong = degToSemicircles(*s.Lng)
	}
	if s.AltitudeM != nil {
		rec.EnhancedAltitude = uint32((*s.AltitudeM + 500) * 5)
		rec.Altitude = uint16((*s.AltitudeM + 500) * 5)
	}
	if s.HeartRate != nil {
		rec.HeartRate = uint8(*s.HeartRate)
	}
	if s.PowerW != nil {
		rec.Power = uint16(*s.PowerW)
	}
	if s.Cadence != nil {
		rec.Cadence = uint8(*s.Cadence)
	}
	if s.SpeedMS != nil {
		rec.EnhancedSpeed = uint32(*s.SpeedMS * 1000)
		rec.Speed = uint16(*s.SpeedMS * 1000)
	}
	if s.DistanceM != nil {
		rec.Distance = uint32(*s.DistanceM * 100)
	}
	if s.TemperatureC != nil {
		rec.Temperature = int8(*s.TemperatureC)
	}
	return rec.ToMesg(nil)
}

// buildFITSession builds a Session message from an activity's metadata.
func buildFITSession(act *model.Activity) proto.Message {
	sess := mesgdef.NewSession(nil)
	sess.StartTime = act.StartedAt
	if act.ElapsedTimeS != nil {
		sess.TotalElapsedTime = uint32(*act.ElapsedTimeS * 1000)
		sess.TotalTimerTime = uint32(*act.ElapsedTimeS * 1000)
		if act.MovingTimeS != nil {
			sess.TotalTimerTime = uint32(*act.MovingTimeS * 1000)
		}
	}
	if act.DistanceM != nil {
		sess.TotalDistance = uint32(*act.DistanceM * 100)
	}
	if act.ElevationGainM != nil {
		sess.TotalAscent = uint16(*act.ElevationGainM)
	}
	if act.AvgHeartRate != nil {
		sess.AvgHeartRate = uint8(*act.AvgHeartRate)
	}
	if act.MaxHeartRate != nil {
		sess.MaxHeartRate = uint8(*act.MaxHeartRate)
	}
	if act.AvgPowerW != nil {
		sess.AvgPower = uint16(*act.AvgPowerW)
	}
	if act.MaxPowerW != nil {
		sess.MaxPower = uint16(*act.MaxPowerW)
	}
	if act.NormalizedPowerW != nil {
		sess.NormalizedPower = uint16(*act.NormalizedPowerW)
	}
	if act.AvgCadence != nil {
		sess.AvgCadence = uint8(*act.AvgCadence)
	}
	if act.AvgSpeedMS != nil {
		sess.AvgSpeed = uint16(*act.AvgSpeedMS * 1000)
		sess.EnhancedAvgSpeed = uint32(*act.AvgSpeedMS * 1000)
	}
	switch act.SportType {
	case "cycling":
		sess.Sport = typedef.SportCycling
	case "running":
		sess.Sport = typedef.SportRunning
	case "hiking":
		sess.Sport = typedef.SportHiking
	case "swimming":
		sess.Sport = typedef.SportSwimming
	case "skiing":
		sess.Sport = typedef.SportAlpineSkiing
	default:
		sess.Sport = typedef.SportGeneric
	}
	return sess.ToMesg(nil)
}

// buildFITActivity builds the Activity wrapper message.
func buildFITActivity(act *model.Activity, numSessions int) proto.Message {
	a := mesgdef.NewActivity(nil)
	a.Timestamp = act.StartedAt
	a.NumSessions = uint16(numSessions)
	a.Type = typedef.ActivityManual
	return a.ToMesg(nil)
}

func exportFIT(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	filename := fmt.Sprintf("activity-%s.fit", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	var messages []proto.Message
	messages = append(messages, buildFITFileId(activity))
	for _, s := range streams {
		messages = append(messages, buildFITRecord(s))
	}
	messages = append(messages, buildFITSession(activity))
	messages = append(messages, buildFITActivity(activity, 1))

	fit := &proto.FIT{Messages: messages}
	enc := encoder.New(w)
	if err := enc.Encode(fit); err != nil {
		slog.Warn("FIT export encode failed", "activity_id", activity.ID, "error", err)
	}
}

// exportMultisportZip packages the original files of all child activities into a single ZIP.
func exportMultisportZip(h *Handler, w http.ResponseWriter, r *http.Request, parent *model.Activity) {
	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original files not available", r.URL.Path)
		return
	}
	children, err := h.DB.GetChildActivities(r.Context(), parent.ID)
	if err != nil || len(children) == 0 {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no child activities found", r.URL.Path)
		return
	}

	// Limit in-memory ZIP to 500 MB to prevent OOM on large multisport sessions.
	const maxZipSize = 500 << 20
	var buf bytes.Buffer
	buf.Grow(1 << 20) // pre-allocate 1 MB to reduce early reallocations
	zw := zip.NewWriter(&buf)

	for i, child := range children {
		if child.FileHash == nil || strings.HasSuffix(*child.FileHash, "-missing") {
			continue
		}
		ext := "fit"
		if child.OriginalFileFormat != nil && *child.OriginalFileFormat != "" {
			ext = *child.OriginalFileFormat
		} else if child.OriginalFilename != nil {
			parts := strings.Split(*child.OriginalFilename, ".")
			if len(parts) > 1 {
				ext = strings.ToLower(parts[len(parts)-1])
			}
		}

		// ShadowFS path (preferred): read via file_id when available.
		var data []byte
		if h.ShadowFS != nil && child.FileID != nil && *child.FileID != "" {
			rc, getErr := h.ShadowFS.Get(r.Context(), child.UserID, *child.FileID)
			if getErr == nil {
				var readErr error
				data, readErr = io.ReadAll(rc)
				rc.Close()
				if readErr != nil {
					slog.Warn("multisport zip: ShadowFS read failed, falling back to S3",
						"child_id", child.ID, "file_id", *child.FileID, "error", readErr)
					data = nil
				}
			} else {
				slog.Warn("multisport zip: ShadowFS.Get failed, falling back to S3",
					"child_id", child.ID, "file_id", *child.FileID, "error", getErr)
			}
		}
		if data == nil {
			continue
		}
		entryName := fmt.Sprintf("%02d_%s_%s.%s", i+1, child.StartedAt.Format("2006-01-02"), child.SportType, ext)
		fw, err := zw.Create(entryName)
		if err != nil {
			slog.Error("multisport zip: create entry failed", "name", entryName, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create zip entry", r.URL.Path)
			return
		}
		if _, err := fw.Write(data); err != nil {
			slog.Error("multisport zip: write entry failed", "name", entryName, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to write zip entry", r.URL.Path)
			return
		}
		if buf.Len() > maxZipSize {
			slog.Warn("multisport zip: size limit exceeded, truncating",
				"parent_id", parent.ID, "limit_bytes", maxZipSize, "buf_bytes", buf.Len())
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Too Large", "multisport ZIP exceeds 500 MB limit", r.URL.Path)
			return
		}
	}

	if err := zw.Close(); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to finalize zip", r.URL.Path)
		return
	}

	filename := fmt.Sprintf("multisport-%s.zip", parent.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Write(buf.Bytes())
}

// exportMultiSessionFIT writes a multi-session FIT file for a multisport parent activity.
// Each child activity contributes its own block of records followed by a session message,
// producing a valid multi-sport FIT file that consumer fitness tools can parse.
func exportMultiSessionFIT(
	ctx context.Context, w http.ResponseWriter, parent *model.Activity,
	children []model.Activity, db *database.DB,
) {
	var messages []proto.Message
	messages = append(messages, buildFITFileId(parent))

	actualSessions := 0
	for _, child := range children {
		streams, _, err := db.GetEffectiveStreamPoints(ctx, child.ID)
		if err != nil {
			slog.Warn("multi-session FIT: child streams not found", "child_id", child.ID, "error", err)
			continue
		}
		for _, s := range streams {
			messages = append(messages, buildFITRecord(s))
		}
		c := child // avoid loop variable capture
		messages = append(messages, buildFITSession(&c))
		actualSessions++
	}

	if actualSessions == 0 {
		// No child streams available — emit a single session from the parent metadata
		actualSessions = 1
		messages = append(messages, buildFITSession(parent))
	}

	messages = append(messages, buildFITActivity(parent, actualSessions))

	buf := new(bytes.Buffer)
	enc := encoder.New(buf)
	if err := enc.Encode(&proto.FIT{Messages: messages}); err != nil {
		slog.Error("multi-session FIT encode failed", "parent_id", parent.ID, "error", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("%s_multisport.fit", parent.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Write(buf.Bytes())
}

// --- Zone Distribution ---

// GetZoneDistribution returns the HR and power zone distribution for an activity.
func (h *Handler) GetZoneDistribution(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Verify ownership.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("get zone distribution: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Try pre-computed zones first
	zones, err := h.DB.GetTimeInZones(r.Context(), id, nil, nil)
	if err != nil {
		slog.Warn("get time in zones failed", "activity_id", id, "error", err)
	}

	var hrZones, powerZones []model.TimeInZone
	hasFitZones := false
	for _, z := range zones {
		if z.ZoneType == "hr" {
			hrZones = append(hrZones, z)
		} else if z.ZoneType == "power" {
			powerZones = append(powerZones, z)
		}
		hasFitZones = true
	}

	// Fallback: compute HR zones from streams
	if len(hrZones) == 0 {
		profile, _ := h.DB.GetUserProfile(r.Context(), userID)
		if profile != nil {
			streams, err := h.DB.GetActivityStreams(r.Context(), id)
			if err == nil && len(streams) > 0 {
				hrZones = computeHRZones(streams, profile.EffectiveMaxHR())
			}
		}
	}

	resp := model.ZoneDistributionResponse{
		HRZones:     hrZones,
		PowerZones:  powerZones,
		HasFitZones: hasFitZones,
	}
	if resp.HRZones == nil {
		resp.HRZones = []model.TimeInZone{}
	}
	if resp.PowerZones == nil {
		resp.PowerZones = []model.TimeInZone{}
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// computeHRZones calculates 5-zone HR distribution from stream data.
func computeHRZones(streams []model.StreamPoint, maxHR int) []model.TimeInZone {
	if maxHR <= 0 {
		return nil
	}
	zones := [5]int{} // seconds per zone
	boundaries := [5]float64{0.60, 0.70, 0.80, 0.90, 1.01}
	for _, s := range streams {
		if s.HeartRate == nil || *s.HeartRate <= 0 {
			continue
		}
		ratio := float64(*s.HeartRate) / float64(maxHR)
		for i, b := range boundaries {
			if ratio < b {
				zones[i]++
				break
			}
		}
	}
	var result []model.TimeInZone
	for i, secs := range zones {
		if secs > 0 {
			high := float64(maxHR) * boundaries[i]
			result = append(result, model.TimeInZone{
				ZoneType:  "hr",
				ZoneIndex: i,
				ZoneHigh:  &high,
				Seconds:   secs,
			})
		}
	}
	return result
}

// GetCombinedTrack returns a GeoJSON FeatureCollection with one Feature per child activity track.
// GET /api/v1/activities/{id}/combined-track
func (h *Handler) GetCombinedTrack(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	ctx := r.Context()

	activity, err := h.DB.GetActivity(ctx, activityID)
	if err != nil || activity == nil || activity.UserID != userID || activity.SportType != "multisport" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "multisport activity not found", r.URL.Path)
		return
	}

	children, err := h.DB.GetChildActivities(ctx, activityID)
	if err != nil {
		slog.Error("get combined track: failed to load child activities", "activity_id", activityID, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load child activities", r.URL.Path)
		return
	}

	type Feature struct {
		Type       string          `json:"type"`
		Geometry   json.RawMessage `json:"geometry"`
		Properties map[string]any  `json:"properties"`
	}

	var features []Feature
	for i, child := range children {
		var geojson json.RawMessage
		err := h.DB.Pool.QueryRow(ctx,
			`SELECT ST_AsGeoJSON(track_full) FROM activity_tracks WHERE activity_id = $1`,
			child.ID).Scan(&geojson)
		if err != nil || len(geojson) == 0 {
			continue
		}
		title := ""
		if child.Title != nil {
			title = *child.Title
		}
		features = append(features, Feature{
			Type:     "Feature",
			Geometry: geojson,
			Properties: map[string]any{
				"activity_id": child.ID,
				"sport_type":  child.SportType,
				"title":       title,
				"child_index": i,
			},
		})
	}

	if features == nil {
		features = []Feature{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"type":     "FeatureCollection",
		"features": features,
	})
}

// GroupActivities creates a multisport parent activity and links the given activities to it.
// POST /api/v1/activities/group
// Body: { "activity_ids": ["uuid1", "uuid2", ...], "title": "Mein Triathlon" }
func (h *Handler) GroupActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	var req struct {
		ActivityIDs []string `json:"activity_ids"`
		Title       string   `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least 2 activities required", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) > 20 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 20 activities", r.URL.Path)
		return
	}

	// Load all activities and verify ownership.
	activities, err := h.DB.GetActivitiesByIDs(ctx, userID, req.ActivityIDs)
	if err != nil || len(activities) != len(req.ActivityIDs) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "one or more activities not found", r.URL.Path)
		return
	}

	// Use the earliest started_at as the parent timestamp.
	earliest := activities[0].StartedAt
	for _, a := range activities[1:] {
		if a.StartedAt.Before(earliest) {
			earliest = a.StartedAt
		}
	}

	title := req.Title
	if title == "" {
		title = "Multisport"
	}

	parent := &model.Activity{
		ID:        uuid.New().String(),
		UserID:    userID,
		SportType: "multisport",
		Title:     &title,
		StartedAt: earliest,
	}
	if err := h.DB.InsertMultisportParent(ctx, parent); err != nil {
		slog.Error("group activities: insert parent failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create multisport group", r.URL.Path)
		return
	}

	if err := h.DB.SetActivitiesParent(ctx, userID, req.ActivityIDs, parent.ID); err != nil {
		slog.Error("group activities: set parent failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to link activities to group", r.URL.Path)
		return
	}

	if err := h.DB.AggregateParentMetrics(ctx, parent.ID); err != nil {
		slog.Warn("GroupActivities: aggregate metrics failed", "parent_id", parent.ID, "error", err)
	}

	httputil.WriteJSON(w, http.StatusCreated, parent)
}

// UngroupActivities dissolves a multisport group: clears parent_id on all children, then deletes the parent.
// DELETE /api/v1/activities/{id}/group
func (h *Handler) UngroupActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	parentID := chi.URLParam(r, "id")
	ctx := r.Context()

	parent, err := h.DB.GetActivity(ctx, parentID)
	if err != nil || parent == nil || parent.UserID != userID || parent.SportType != "multisport" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "multisport activity not found", r.URL.Path)
		return
	}

	shutdown.Cancel("post-commit-fusion-cleanup:" + parentID)
	unlockParent, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, parentID)
	if lockErr != nil {
		slog.Error("ungroup activities: acquire postprocess lock failed", "parent_id", parentID, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock multisport group", r.URL.Path)
		return
	}
	defer unlockParent()

	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	// Release children.
	if _, err := h.DB.Pool.Exec(deleteCtx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
		parentID, userID); err != nil {
		slog.Error("ungroup activities: release children failed", "parent_id", parentID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to ungroup activities", r.URL.Path)
		return
	}

	// Clean up ShadowFS files before deleting the parent.
	h.cleanupActivityFiles(deleteCtx, userID, parentID)

	// Delete the parent.
	if err := h.DB.DeleteMultisportParent(deleteCtx, userID, parentID); err != nil {
		slog.Error("ungroup activities: delete parent failed", "parent_id", parentID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete multisport group", r.URL.Path)
		return
	}
	unlockParent()

	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}
