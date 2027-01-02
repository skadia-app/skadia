package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// GetGeoTags returns geo tags for an activity.
func (h *Handler) GetGeoTags(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	tags, err := h.DB.GetOwnedGeoTags(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get geo tags") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, tags)
}

// BackfillWeather fetches weather data for all activities missing it (background job).
func (h *Handler) BackfillWeather(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	jobID, err := h.registerJob(r.Context(), userID, "weather_backfill", nil, nil, 0)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID, "status": "started"})

	h.goBackfill(r.Context(), jobID, "weather_backfill", userID, func(ctx context.Context) error {
		return h.runWeatherBackfill(ctx, userID, jobID)
	})
}

func (h *Handler) goBackfill(parent context.Context, id, kind, owner string, run func(context.Context) error) {
	h.goDetachedJob(parent, id, kind, owner, func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		if err := run(ctx); err != nil {
			slog.Warn("backfill failed", "kind", kind, "job_id", id, "error", err)
			_ = h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), id, true, publicerr.Text(err))
		}
	})
}

func (h *Handler) runWeatherBackfill(ctx context.Context, userID, jobID string) error {
	ids, err := h.DB.WeatherBackfillIDs(ctx, userID)
	if err != nil {
		return fmt.Errorf("get weather candidates: %w", err)
	}
	_ = h.DB.ResetBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(len(ids)))
	var failed int
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.backfillWeatherActivity(ctx, userID, id); err != nil {
			slog.Warn("weather backfill failed", "activity_id", id, "error", err)
			failed++
		}
		_ = h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(i+1))
	}
	if failed != 0 {
		return fmt.Errorf("weather backfill failed for %d activities", failed)
	}
	return h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, false, "")
}

func (h *Handler) backfillWeatherActivity(ctx context.Context, userID, id string) error {
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	data, err := h.DB.WeatherBackfillInput(ctx, userID, id)
	if err != nil || data == nil {
		return err
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, "weather"); err != nil {
		return err
	}
	if err := enrichment.RefreshBackfillWeather(ctx, h.DB, userID, id, data, h.Stage1Deps); err != nil {
		return err
	}
	return h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather")
}

// BackfillEnrichment re-runs stage1 enrichment for all activities.
func (h *Handler) BackfillEnrichment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activities, err := h.DB.ListActivityIDsForUser(r.Context(), userID)
	if err != nil {
		slog.Error("list activities for backfill failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	jobID, started, err := h.reserveEnrichmentBackfill(r.Context(), userID, int64(len(activities)))
	if err != nil {
		slog.Error("reserve enrichment backfill failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start enrichment backfill", r.URL.Path)
		return
	}
	if !started {
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{"error": "enrichment backfill already running", "job_id": jobID})
		return
	}

	h.goLegacyJob(r.Context(), jobID, "enrichment_backfill", userID, func(ctx context.Context) {
		h.runEnrichmentBackfill(ctx, userID, jobID, activities)
	})
	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"status": "enrichment backfill started", "job_id": jobID})
}

// A conflicting job can finish between the insert and lookup. Retry once
// so a conflict always identifies a job the caller can follow.
func (h *Handler) reserveEnrichmentBackfill(ctx context.Context, userID string, total int64) (string, bool, error) {
	const jobType = "enrichment_backfill"
	for range 2 {
		id, started, err := h.registerJobGuarded(ctx, userID, jobType, nil, nil, total)
		if err != nil || started {
			return id, started, err
		}
		id, err = h.DB.GetRunningBackgroundJobID(ctx, userID, jobType)
		if err != nil || id != "" {
			return id, false, err
		}
	}
	return "", false, errors.New("enrichment backfill neither started nor running")
}

func (h *Handler) runEnrichmentBackfill(ctx context.Context, userID, jobID string, activities []string) {
	err := h.backfillActivities(ctx, userID, jobID, activities)
	if err != nil && ctx.Err() == nil {
		slog.Warn("enrichment backfill failed", "job_id", jobID, "error", err)
	}
	message := legacyJobErrorText(ctx, err)
	if err := h.endJob(jobID, message != "", message, database.CompleteJobOptions{}); err != nil {
		slog.Error("finish enrichment backfill failed", "job_id", jobID, "error", err)
	}
}

func (h *Handler) backfillActivities(ctx context.Context, userID, jobID string, activities []string) error {
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return fmt.Errorf("load rules for enrichment backfill: %w", err)
	}
	var segments database.SegmentCollector
	defer func() {
		if err := segments.Refresh(ctx, h.DB); err != nil {
			slog.Warn("enrichment backfill: refresh of the segments failed", "user_id", userID, "error", err)
		}
	}()
	var failed int
	for i, id := range activities {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.backfillActivity(ctx, userID, id, allRules, &segments); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed++
			slog.Warn("enrichment backfill failed", "activity_id", id, "error", err)
		}
		if err := h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(i+1)); err != nil {
			return fmt.Errorf("update enrichment backfill progress: %w", err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("enrichment backfill failed for %d of %d activities", failed, len(activities))
	}
	return nil
}

// Reload the stored inputs under the same lock as replacements. There is
// no original file in a backfill, so preserve parser metrics and intensity.
func (h *Handler) backfillActivity(ctx context.Context, userID, id string, allRules []model.AutomationRule, segments *database.SegmentCollector) error {
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	info, err := h.DB.GetActivityReprocessInfo(ctx, id)
	if err != nil {
		return err
	}
	if info == nil || info.UserID != userID {
		return database.ErrNotFound
	}
	if info.ImportPending {
		return activityedit.ErrImportPending
	}
	mapData, err := h.hasMapData(ctx)
	if err != nil {
		return err
	}
	if err := h.discardOutdatedMapResults(ctx, userID, id, !mapData); err != nil {
		return err
	}
	var data model.ActivityData
	if err := h.DB.Pool.QueryRow(ctx, `
        SELECT has_gps, is_virtual, sport_type, started_at, COALESCE(ended_at, started_at),
               COALESCE(ST_Y(start_location),0), COALESCE(ST_X(start_location),0),
               COALESCE(ST_Y(end_location),0), COALESCE(ST_X(end_location),0),
               COALESCE(elapsed_time_s,0), COALESCE(min_elevation_m,0), COALESCE(max_elevation_m,0)
        FROM activities WHERE user_id=$1 AND id=$2`, userID, id).Scan(
		&data.HasGPS, &data.IsVirtual, &data.SportType, &data.StartedAt, &data.EndedAt,
		&data.StartLat, &data.StartLng, &data.EndLat, &data.EndLng, &data.ElapsedTimeS,
		&data.MinElevationM, &data.MaxElevationM); err != nil {
		return err
	}

	parent, err := h.DB.IsMultisportParent(ctx, id)
	if err != nil {
		return err
	}
	settings, settingsErr := h.DB.GetEnrichmentSettings(ctx, userID)
	var stream enrichment.StreamEnrichmentSettings
	if settingsErr == nil {
		stream = enrichment.StreamSettingsFromModel(settings)
		stream.EnableStopDetection = stream.EnableStopDetection && mapData
	}
	runStream := !info.TotalsUnavailable && settingsErr == nil
	var pending []string
	switch {
	case data.HasGPS:
		pending = []string{"light", "geo", "weather", "ascents", "intervals", "lift"}
		if mapData {
			pending = append(pending, "summits", "borders", "surfaces", "stops")
		}
	case !parent:
		// What does not run here must not block a source for good.
		pending = []string{"summits", "borders", "surfaces", "stops"}
		if runStream {
			pending = append(append(pending, "lift"), stream.PointSources(data.SportType)...)
		}
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, pending...); err != nil {
		return err
	}
	var failures error
	publish := func(source string, err error) {
		if err == nil {
			err = h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, source)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", source, err))
		}
	}
	// Light, place names and weather of an activity without GPS can come from
	// its location tag.
	if data.HasGPS {
		publish("light", enrichment.RefreshImportLight(ctx, h.DB, id, &data))
		if !data.IsVirtual && (data.StartLat != 0 || data.StartLng != 0) {
			if zone := enrichment.DetermineTimezone(data.StartLat, data.StartLng); zone != "" {
				failures = errors.Join(failures, h.DB.SetActivityTimezone(ctx, userID, id, zone))
			}
		}
		publish("geo", enrichment.RefreshImportLocations(ctx, h.DB, userID, id, &data, h.Stage1Deps))
	}
	if runStream {
		stream.PublishRuleSources = true
		stream.FailOnModuleError = true
		stream.Bulk = true
		stream.Segments = segments
		stream.ForceDisableOSMSnap = !mapData
		failures = errors.Join(failures, enrichment.RunStreamEnrichment(ctx, h.DB, userID, id, stream))
	} else {
		if !info.TotalsUnavailable {
			failures = errors.Join(failures, settingsErr)
		}
		// Lifts stay: the totals follow from them.
		_, err := enrichment.SettleWithoutPositions(ctx, h.DB, userID, id, "stops", "laps", "segments")
		failures = errors.Join(failures, err)
	}
	failures = errors.Join(failures, h.refreshPlaces(ctx, userID, id, data.SportType, data.IsVirtual, mapData))
	if data.HasGPS {
		publish("weather", enrichment.RefreshImportWeather(ctx, h.DB, userID, id, &data, h.Stage1Deps))
	}
	failures = errors.Join(failures, enrichment.RunAutoTitle(ctx, h.DB, userID, id))
	// A module failure leaves its own source blocked. Independent rules
	// can still run, but the activity is counted as a failed backfill.
	return errors.Join(failures, h.ApplyRulesToActivityBatch(ctx, id, userID, allRules, automation.Backfill))
}

// BackfillSunriseSunset calculates sunrise/sunset times for all activities.
// For events that occur during an activity, it queries the closest GPS stream
// point to refine the calculation based on the track position at that time.
func (h *Handler) BackfillSunriseSunset(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activities, err := h.DB.ListActivitiesForBackfill(r.Context(), userID)
	if err != nil {
		slog.Error("list activities for backfill failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	var updated int
	for _, a := range activities {
		if a.Lat == 0 || a.Lng == 0 || a.StartedAt.IsZero() || a.EndedAt.IsZero() {
			continue
		}

		// Compute preliminary sun times at start point
		sun := enrichment.CalculateSunTimes(
			a.Lat, a.Lng, a.EndLat, a.EndLng,
			a.StartedAt, a.EndedAt,
			nil, // no in-memory streams — use DB lookups below
		)

		// Refine: if sunrise/sunset is during the activity, query the closest
		// GPS stream point from the DB instead of loading all streams into memory
		if sun.SunriseAt != nil && sun.SunriseAt.After(a.StartedAt) && sun.SunriseAt.Before(a.EndedAt) {
			if sp, err := h.DB.GetStreamPointNearTime(r.Context(), a.ID, *sun.SunriseAt); err == nil && sp != nil && sp.Lat != nil {
				refined := enrichment.CalculateSunTimes(
					*sp.Lat, *sp.Lng, a.EndLat, a.EndLng,
					a.StartedAt, a.EndedAt, nil,
				)
				if refined.SunriseAt != nil {
					sun.SunriseAt = refined.SunriseAt
				}
			}
		}
		if sun.SunsetAt != nil && sun.SunsetAt.After(a.StartedAt) && sun.SunsetAt.Before(a.EndedAt) {
			if sp, err := h.DB.GetStreamPointNearTime(r.Context(), a.ID, *sun.SunsetAt); err == nil && sp != nil && sp.Lat != nil {
				refined := enrichment.CalculateSunTimes(
					a.Lat, a.Lng, *sp.Lat, *sp.Lng,
					a.StartedAt, a.EndedAt, nil,
				)
				if refined.SunsetAt != nil {
					sun.SunsetAt = refined.SunsetAt
				}
			}
		}

		fields := map[string]any{}
		if sun.SunriseAt != nil {
			fields["sunrise_at"] = *sun.SunriseAt
		}
		if sun.SunsetAt != nil {
			fields["sunset_at"] = *sun.SunsetAt
		}
		if len(fields) == 0 {
			continue
		}

		if err := h.DB.UpdateEnrichmentFields(r.Context(), a.ID, fields); err != nil {
			slog.Warn("sunrise/sunset update failed", "activity_id", a.ID, "error", err)
			continue
		}
		updated++
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"total":   len(activities),
		"updated": updated,
	})
}

// BackfillTimezones sets the IANA timezone for all GPS activities that don't have one yet,
// and upgrades fixed-offset timezones (e.g. "+01:00") to proper IANA names where GPS is available.
func (h *Handler) BackfillTimezones(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// GPS activities by their start, indoor activities by their location tag.
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT id::text, ST_Y(start_location::geometry), ST_X(start_location::geometry)
		FROM activities
		WHERE user_id = $1
		  AND has_gps = TRUE
		  AND start_location IS NOT NULL
		  AND (timezone IS NULL OR timezone ~ '^[+-][0-9]{2}:[0-9]{2}')
		UNION ALL
		SELECT id::text, location_lat, location_lng
		FROM activities
		WHERE user_id = $1
		  AND has_gps = FALSE AND is_virtual = FALSE
		  AND (timezone IS NULL OR timezone ~ '^[+-][0-9]{2}:[0-9]{2}')
		  AND location_lat IS NOT NULL AND location_lng IS NOT NULL`,
		userID)
	zones := map[string]string{}
	if err == nil {
		var id string
		var lat, lng float64
		_, err = pgx.ForEachRow(rows, []any{&id, &lat, &lng}, func() error {
			if tz := enrichment.DetermineTimezone(lat, lng); tz != "" {
				zones[id] = tz
			}
			return nil
		})
	}
	if err != nil {
		slog.Error("backfill timezones: query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activities", r.URL.Path)
		return
	}
	updated, err := h.DB.SetActivityTimezones(ctx, userID, zones)
	if errors.Is(err, database.ErrUnknownTimeZone) {
		slog.Warn("backfill timezones: some zones are unknown to the database", "user_id", userID, "error", err)
	} else if err != nil {
		slog.Error("backfill timezones: update failed", "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to set time zones", r.URL.Path)
		return
	}

	slog.Info("timezone backfill complete", "user_id", userID, "updated", updated)
	httputil.WriteJSON(w, http.StatusOK, map[string]int{"updated": updated})
}

// GetActivityClimbs returns detected climbs for an activity.
func (h *Handler) GetActivityClimbs(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	climbs, err := h.DB.GetOwnedActivityClimbs(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get activity climbs") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, climbs)
}

// GetActivityStops returns detected stops for an activity.
func (h *Handler) GetActivityStops(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	stops, err := h.DB.GetOwnedActivityStops(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get stops") {
		return
	}
	if stops == nil {
		stops = []model.ActivityStop{}
	}
	httputil.WriteJSON(w, http.StatusOK, stops)
}

// GetEnrichmentStatus returns per-module enrichment status for an activity.
func (h *Handler) GetEnrichmentStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	status, modules, err := h.DB.GetOwnedEnrichmentStatus(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get enrichment status") {
		return
	}

	// If enrichment_status is pending/processing, mark no_data as pending only for ML-only modules
	if status == "pending" || status == "processing" {
		for i := range modules {
			if modules[i].Status == "no_data" && !enrichment.GoNativeModules[modules[i].Name] {
				modules[i].Status = "pending"
			}
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"enrichment_status": status,
		"modules":           modules,
	})
}

// GeocodingGap reports how many activities currently have no start_city and
// could benefit from a reverse-geocoding backfill.
//
// GET /api/v1/enrichment/geocoding-gap
func (h *Handler) GeocodingGap(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	count, err := h.DB.CountActivitiesWithoutStartCity(r.Context(), userID)
	if err != nil {
		slog.Error("geocoding gap count failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count geocoding gap", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]int{"count": count})
}

// GeocodingBackfill runs reverse geocoding for all activities that have a
// start_location but no start_city yet. Requires the user to have enabled an
// external fallback provider (PostGIS-only instances will already have been
// resolved at import time, so the gap can only be filled by the fallback).
//
// POST /api/v1/enrichment/geocoding-backfill
func (h *Handler) GeocodingBackfill(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Pre-flight: the backfill only has a realistic chance of filling cities
	// when the external fallback is enabled. Letting it run with the provider
	// set to "off" would produce a job that processes 0 of N activities — the
	// classic "it did nothing" confusion the UI tries to avoid. Reject the
	// request with a user-visible message instead.
	settings, err := h.DB.GetEnrichmentSettings(r.Context(), userID)
	if err != nil {
		slog.Error("geocoding backfill: load settings failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load settings", r.URL.Path)
		return
	}
	if settings == nil || settings.GeocodeFallbackProvider == "" || settings.GeocodeFallbackProvider == "off" {
		// Structured error envelope: error_code + message so the frontend can
		// differentiate user-recoverable cases from genuine failures without
		// parsing the raw German message string (brittle across i18n changes).
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error_code": "provider_disabled",
			"message":    "Bitte erst externen Geocoding-Dienst aktivieren",
		})
		return
	}

	candidates, err := h.DB.ListActivitiesWithoutStartCity(r.Context(), userID)
	if err != nil {
		slog.Error("geocoding backfill: list candidates failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list candidates", r.URL.Path)
		return
	}

	total := len(candidates)
	// Idempotency guard (#30): InsertBackgroundJobGuarded fails with (jobID="", ok=false)
	// when a geocoding_backfill job is already running for this user. Returning 409
	// prevents double-click from spawning a second goroutine that would race over the
	// same candidates list.
	jobID, inserted, err := h.registerJobGuarded(r.Context(), userID, "geocoding_backfill", nil, nil, int64(total))
	if err != nil {
		slog.Error("geocoding backfill: insert job failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
		return
	}
	if !inserted {
		// Already running — look up the existing job ID so the client can poll it.
		var existingJobID string
		_ = h.DB.Pool.QueryRow(r.Context(),
			`SELECT id FROM background_jobs
			 WHERE user_id = $1 AND job_type = 'geocoding_backfill' AND status = 'running'
			 ORDER BY started_at DESC LIMIT 1`,
			userID).Scan(&existingJobID)
		httputil.WriteJSON(w, http.StatusConflict, map[string]any{
			"error_code": "already_running",
			"job_id":     existingJobID,
			"message":    "Backfill läuft bereits",
		})
		return
	}

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"total":  total,
	})

	h.goBackfill(r.Context(), jobID, "geocoding_backfill", userID, func(ctx context.Context) error {
		return h.runGeocodingBackfill(ctx, userID, jobID, candidates)
	})
}

// geocodingBackfillSettingsCheckEvery controls how often the goroutine re-reads
// enrichment settings to detect a mid-run provider deactivation (#32).
const geocodingBackfillSettingsCheckEvery = 25

// runGeocodingBackfill iterates the pre-fetched candidate list and reverse-
// geocodes each one. Rate-limiting and caching live inside enrichment.ReverseGeocode
// (Nominatim enforces 1 req/s globally); we therefore don't throttle here.
//
// Every geocodingBackfillSettingsCheckEvery iterations the handler re-reads
// the user's enrichment settings. If the external provider has been disabled
// mid-run, further reverse-geocodes would only return nil (no-op, slow). We
// abort the loop and mark the job as failed with an explanatory reason so the
// UI can surface "Abgebrochen: Provider deaktiviert" instead of "Completed:
// 0 of N filled" (#32).
//
// Performance (finding #72): the refreshed settings snapshot is also threaded
// into enrichment.ReverseGeocodeWithSettings so the fallback path does not
// re-query user_enrichment_settings on every candidate. On a 419-activity
// backfill that used to add 419 redundant DB round-trips; now we do one read
// per geocodingBackfillSettingsCheckEvery-sized chunk plus the initial load.
func (h *Handler) runGeocodingBackfill(ctx context.Context, userID, jobID string, candidates []database.GeocodingGapCandidate) error {
	var filled, skipped, failed int

	// Preload settings — the initial POST handler already verified the provider
	// is enabled, but we still refresh every N iterations below to detect a
	// mid-run deactivation (#32). If this initial load fails, we fall through
	// with settings=nil; ReverseGeocodeWithSettings then re-reads per call as
	// a safety net until the next refresh tick succeeds.
	settings, sErr := h.DB.GetEnrichmentSettings(ctx, userID)
	if sErr != nil {
		slog.Warn("geocoding backfill: initial settings load failed (continuing without preload)",
			"job_id", jobID, "error", sErr)
		settings = nil
	}

	for i, c := range candidates {
		if ctx.Err() != nil {
			break
		}

		// Detect provider deactivation mid-run (#32). Re-read settings every
		// N iterations to amortize the DB hit, and always on the first item
		// so an immediate deactivation is caught before any API call fires.
		// The refreshed snapshot is also handed to ReverseGeocodeWithSettings
		// below to suppress per-call re-reads (#72).
		if i == 0 || i%geocodingBackfillSettingsCheckEvery == 0 {
			cur, sErr := h.DB.GetEnrichmentSettings(ctx, userID)
			if sErr != nil {
				slog.Warn("geocoding backfill: settings reload failed (continuing)",
					"job_id", jobID, "error", sErr)
			} else if cur == nil || cur.GeocodeFallbackProvider == "" || cur.GeocodeFallbackProvider == "off" {
				slog.Info("geocoding backfill: aborted — provider disabled",
					"job_id", jobID, "user_id", userID,
					"processed", i, "filled", filled, "skipped", skipped, "failed", failed)
				// Structured prefix "[provider_disabled] …" is consumed by the
				// frontend to surface a user-recoverable warning toast instead
				// of a generic error. Keep the human-readable suffix for logs
				// and direct DB inspection.
				return h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, true,
					"[provider_disabled] Abgebrochen: Provider deaktiviert")
			} else {
				settings = cur
			}
		}

		result, err := enrichment.ReverseGeocodeWithSettings(ctx, h.DB, userID, settings,
			enrichment.Spot{Lat: c.Lat, Lng: c.Lng, ActivityID: c.ID})
		switch {
		case err != nil:
			slog.Warn("geocoding backfill: reverse-geocode failed",
				"activity_id", c.ID, "lat", c.Lat, "lng", c.Lng, "error", err)
			failed++
		case result == nil || result.City == "":
			// Neither PostGIS nor fallback produced a city — skip but count.
			skipped++
		default:
			if upErr := h.DB.UpdateActivityStartCityFields(ctx, c.ID,
				result.City, result.State, result.Country, result.CountryCode,
			); upErr != nil {
				slog.Warn("geocoding backfill: update failed",
					"activity_id", c.ID, "error", upErr)
				failed++
			} else {
				h.refreshActivityFilePathBestEffort(ctx, userID, c.ID, "")
				filled++
			}
		}

		// Progress every 10 iterations + at the very end so small jobs
		// (< 10 items) also reach 100% in the UI.
		if (i+1)%10 == 0 || i+1 == len(candidates) {
			_ = h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(i+1))
		}
	}

	slog.Info("geocoding backfill complete",
		"job_id", jobID, "user_id", userID,
		"total", len(candidates), "filled", filled, "skipped", skipped, "failed", failed)
	return h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, false, "")
}

// GetEnrichmentSettings returns the user's enrichment settings.
func (h *Handler) GetEnrichmentSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	settings, err := h.DB.GetEnrichmentSettings(r.Context(), userID)
	if err != nil {
		slog.Error("get enrichment settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get settings", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, h.enrichmentSettingsResponse(settings))
}

// enrichmentSettingsResponse adds what the instance offers to the user's
// enrichment settings.
type enrichmentSettingsResponse struct {
	*model.EnrichmentSettings
	// GeosearchOnlineAvailable: the instance allows online place search
	// (SKADIA_GEOSEARCH_ONLINE_URL is not off).
	GeosearchOnlineAvailable bool `json:"geosearch_online_available"`
	// GeosearchOnlineHost is the host the online search sends queries to.
	GeosearchOnlineHost string `json:"geosearch_online_host,omitempty"`
}

func (h *Handler) enrichmentSettingsResponse(s *model.EnrichmentSettings) enrichmentSettingsResponse {
	if !imageutil.IsPreviewSize(s.PhotoPreviewSize) {
		s.PhotoPreviewSize = imageutil.PreviewSizeWQHD // as it is used
	}
	out := enrichmentSettingsResponse{EnrichmentSettings: s}
	if raw := h.geoSearchOnlineURL(); raw != "" {
		out.GeosearchOnlineAvailable = true
		if u, err := url.Parse(raw); err == nil {
			out.GeosearchOnlineHost = u.Hostname()
		}
	}
	return out
}

// UpdateEnrichmentSettings updates the user's enrichment settings.
func (h *Handler) UpdateEnrichmentSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Decode the incoming JSON into a raw map so we can distinguish an
	// explicit false from a missing field (Go bool zero-value problem).
	rawPatch, ok := httputil.DecodeJSON[map[string]json.RawMessage](w, r)
	if !ok {
		return
	}

	// Load existing settings from DB (upserts defaults if not yet present).
	existing, err := h.DB.GetEnrichmentSettings(r.Context(), userID)
	if err != nil {
		slog.Error("update enrichment settings: load existing failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load settings", r.URL.Path)
		return
	}

	// Re-encode existing settings to JSON, then merge the patch on top so
	// only the keys present in the request body overwrite existing values.
	// This prevents a partial send from zeroing out unmentioned bool fields.
	existingJSON, err := json.Marshal(existing)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "marshal failed", r.URL.Path)
		return
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(existingJSON, &merged); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "unmarshal failed", r.URL.Path)
		return
	}
	maps.Copy(merged, rawPatch)
	mergedJSON, err := json.Marshal(merged)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "merge failed", r.URL.Path)
		return
	}

	var settings model.EnrichmentSettings
	if err := json.Unmarshal(mergedJSON, &settings); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid merged JSON", r.URL.Path)
		return
	}
	settings.UserID = userID
	dropGeocodeURLOfLeftService(&settings, existing, rawPatch)

	// Guard constrained fields against zero-values from partial updates.
	if settings.VideoClipFrames < 1 {
		settings.VideoClipFrames = 4
	}
	// A size that is sent must be a known one or empty for the default. An
	// unknown stored one counts as the default and must not block other changes.
	if !imageutil.IsPreviewSize(settings.PhotoPreviewSize) {
		if _, sent := rawPatch["photo_preview_size"]; sent && settings.PhotoPreviewSize != "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid photo_preview_size", r.URL.Path)
			return
		}
		settings.PhotoPreviewSize = imageutil.PreviewSizeWQHD
	}
	if settings.AutoTitleDisplayPolicy == "" {
		settings.AutoTitleDisplayPolicy = "source_unless_generic"
	}
	if !isValidAutoTitleDisplayPolicy(settings.AutoTitleDisplayPolicy) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid auto_title_display_policy", r.URL.Path)
		return
	}
	if settings.PhashThresholdBits < 1 || settings.PhashThresholdBits > 10 {
		settings.PhashThresholdBits = 3
	}
	settings.SummitDetectionRadiusM = clampSummitDetectionRadius(settings.SummitDetectionRadiusM)

	if err := h.DB.UpdateEnrichmentSettings(r.Context(), userID, &settings); err != nil {
		slog.Error("update enrichment settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update settings", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, h.enrichmentSettingsResponse(&settings))
}

// dropGeocodeURLOfLeftService removes the own server address when a request
// switches away from a geocoding service without bringing an address, so that
// the next service is not asked at the old server. Leaving "off" keeps it: an
// older version could keep an address while off, and dropping that one would
// send requests to the public server unasked.
func dropGeocodeURLOfLeftService(settings, existing *model.EnrichmentSettings, patch map[string]json.RawMessage) {
	if _, sent := patch["geocode_fallback_url"]; sent {
		return
	}
	left := existing.GeocodeFallbackProvider
	if left != geocoding.ProviderOff && settings.GeocodeFallbackProvider != left {
		settings.GeocodeFallbackURL = nil
	}
}

// clampSummitDetectionRadius enforces the DB CHECK constraint bounds [10, 150]
// and normalizes NaN/Inf to the default (80). Exposed at package level so tests
// can exercise the exact same clamp path the handler uses.
func clampSummitDetectionRadius(val float64) float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 80
	}
	if val < 10 {
		return 10
	}
	if val > 150 {
		return 150
	}
	return val
}

func isValidAutoTitleDisplayPolicy(policy string) bool {
	switch policy {
	case "source_unless_generic", "source_first", "auto_first":
		return true
	default:
		return false
	}
}
