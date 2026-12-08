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

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// GetGeoTags returns geo tags for an activity.
func (h *Handler) GetGeoTags(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	tags, err := h.DB.GetGeoTags(r.Context(), activityID)
	if err != nil {
		slog.Error("get geo tags failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get geo tags", r.URL.Path)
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

	jobID, err := h.DB.InsertBackgroundJob(r.Context(), userID, "weather_backfill", nil, nil, 0)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID, "status": "started"})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := h.runWeatherBackfill(ctx, userID, jobID); err != nil {
			slog.Warn("weather backfill failed", "job_id", jobID, "error", err)
			_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()
}

func (h *Handler) runWeatherBackfill(ctx context.Context, userID, jobID string) error {
	prefs, err := h.DB.GetWeatherPrefs(ctx, userID)
	if err != nil {
		prefs = model.DefaultWeatherPrefs()
	}

	gpsCandidates, err := h.DB.GetActivitiesForWeatherBackfill(ctx, userID)
	if err != nil {
		return fmt.Errorf("get GPS candidates: %w", err)
	}

	indoorCandidates, err := h.DB.GetIndoorActivitiesWithLocationTags(ctx, userID)
	if err != nil {
		slog.Warn("weather backfill: get indoor candidates failed, skipping", "error", err)
		indoorCandidates = nil
	}

	total := len(gpsCandidates) + len(indoorCandidates)
	_ = h.DB.ResetBackgroundJobProgress(ctx, jobID, int64(total))
	var succeeded, failed, idx int

	// Phase 1: Activities with GPS track
	for _, a := range gpsCandidates {
		if ctx.Err() != nil {
			break
		}
		reqs := h.buildWeatherRequestsForCandidate(ctx, a, prefs)
		idx++
		if len(reqs) == 0 {
			_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(idx))
			continue
		}
		readings, fetchErr := enrichment.FetchWeatherReadings(ctx, reqs)
		if fetchErr != nil {
			slog.Warn("weather backfill fetch failed", "activity_id", a.ID, "error", fetchErr)
			failed++
		} else if insertErr := h.DB.InsertWeatherReadings(ctx, a.ID, readings); insertErr != nil {
			slog.Warn("weather backfill insert failed", "activity_id", a.ID, "error", insertErr)
			failed++
		} else {
			if prefs.AutoTags {
				var allWeatherTags []string
				for _, r := range readings {
					allWeatherTags = append(allWeatherTags, r.Tags...)
				}
				if syncErr := h.DB.SyncWeatherTagsToActivityTags(ctx, a.ID, userID, allWeatherTags); syncErr != nil {
					slog.Warn("weather backfill: sync weather tags failed", "activity_id", a.ID, "error", syncErr)
				}
			}
			succeeded++
		}
		_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(idx))
	}

	// Phase 2: Indoor activities with location tags (no GPS track, but coordinates via tag)
	for _, a := range indoorCandidates {
		if ctx.Err() != nil {
			break
		}
		// Always "single": no GPS track means no summit or midpoint to split on.
		// User prefs (always_two, mountain) are intentionally ignored here.
		req := enrichment.WeatherRequest{
			ReadingType: "single",
			Lat:         a.Lat,
			Lng:         a.Lng,
			At:          a.StartedAt,
		}
		idx++
		readings, fetchErr := enrichment.FetchWeatherReadings(ctx, []enrichment.WeatherRequest{req})
		if fetchErr != nil {
			slog.Warn("weather backfill (indoor) fetch failed", "activity_id", a.ID, "error", fetchErr)
			failed++
		} else if insertErr := h.DB.InsertWeatherReadings(ctx, a.ID, readings); insertErr != nil {
			slog.Warn("weather backfill (indoor) insert failed", "activity_id", a.ID, "error", insertErr)
			failed++
		} else {
			if prefs.AutoTags {
				var allWeatherTags []string
				for _, r := range readings {
					allWeatherTags = append(allWeatherTags, r.Tags...)
				}
				if syncErr := h.DB.SyncWeatherTagsToActivityTags(ctx, a.ID, userID, allWeatherTags); syncErr != nil {
					slog.Warn("weather backfill (indoor) sync tags failed", "activity_id", a.ID, "error", syncErr)
				}
			}
			succeeded++
		}
		_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(idx))
	}

	slog.Info("weather backfill complete", "job_id", jobID, "succeeded", succeeded, "failed", failed)
	return h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

func (h *Handler) buildWeatherRequestsForCandidate(
	ctx context.Context,
	a database.ActivityWeatherCandidate,
	prefs model.WeatherPrefs,
) []enrichment.WeatherRequest {
	if !a.HasGPS {
		return nil
	}

	var elapsed int
	if a.ElapsedTimeS != nil {
		elapsed = *a.ElapsedTimeS
	}

	var minAlt, maxAlt float64
	if a.MinElevationM != nil {
		minAlt = *a.MinElevationM
	}
	if a.MaxElevationM != nil {
		maxAlt = *a.MaxElevationM
	}

	c := enrichment.DetermineWeatherCase(elapsed, minAlt, maxAlt, prefs)

	var summitLat, summitLng *float64
	var summitAlt float64
	var summitAt *time.Time
	var midLat, midLng, midMeanAlt float64
	var midAt *time.Time

	if c == enrichment.CaseMountain {
		if slat, slng, salt, sat, ok := enrichment.SummitPoint(ctx, h.DB.Pool, a.ID); ok {
			summitLat, summitLng = &slat, &slng
			summitAlt = salt
			summitAt = &sat
		}
	}
	if c == enrichment.CaseMountain || c == enrichment.CaseLong {
		if mlat, mlng, malt, mat, ok := enrichment.MidpointGPS(ctx, h.DB.Pool, a.ID); ok {
			midLat, midLng, midMeanAlt = mlat, mlng, malt
			midAt = &mat
		}
	}

	return enrichment.BuildWeatherRequests(
		a.StartLat, a.StartLng, a.StartedAt,
		elapsed,
		a.MinElevationM, a.MaxElevationM,
		summitLat, summitLng, summitAlt,
		midLat, midLng, midMeanAlt,
		summitAt, midAt,
		prefs,
	)
}

// BackfillEnrichment re-runs stage1 enrichment for all activities.
func (h *Handler) BackfillEnrichment(w http.ResponseWriter, r *http.Request) {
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

	// Fetch rules once for all activities in this backfill.
	allRules, _ := h.DB.ListRules(r.Context(), userID)

	var processed int
	for _, a := range activities {
		// Stage 1 enrichment only for GPS activities
		if a.Lat != 0 && a.Lng != 0 {
			data := &model.ActivityData{
				StartLat:     a.Lat,
				StartLng:     a.Lng,
				EndLat:       a.EndLat,
				EndLng:       a.EndLng,
				StartedAt:    a.StartedAt,
				EndedAt:      a.EndedAt,
				SportType:    a.SportType,
				AvgHeartRate: a.AvgHR,
				MaxHeartRate: a.MaxHR,
				HasGPS:       true,
			}
			var gr routing.GraphReader
			if h.GraphManager != nil {
				gr = h.GraphManager.Reader()
			}
			enrichment.RunStage1(r.Context(), h.DB, userID, a.ID, data, h.Stage2ReadyPublisher, false, false, gr, false, h.Stage1Deps)
			if err := enrichment.RunAutoTitle(r.Context(), h.DB, userID, a.ID); err != nil {
				slog.Warn("backfill: auto title failed", "activity_id", a.ID, "error", err)
			}
		} else {
			if err := enrichment.RunAutoTitle(r.Context(), h.DB, userID, a.ID); err != nil {
				slog.Warn("backfill: auto title failed", "activity_id", a.ID, "error", err)
			}
		}

		// Apply automation rules for all activities — Frost/Nacht don't need GPS
		if err := h.ApplyRulesToActivity(r.Context(), a.ID, userID, allRules, ""); err != nil {
			if errors.Is(err, automation.ErrRulesEnginePaused) {
				slog.Warn("enrichment backfill rules skipped because rules engine is paused", "activity_id", a.ID, "error", err)
			} else {
				slog.Warn("enrichment backfill rules failed", "activity_id", a.ID, "error", err)
			}
		}
		processed++
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"processed": processed,
		"errors":    0,
	})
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

	rows, err := h.DB.Pool.Query(ctx,
		`SELECT id, ST_Y(start_location::geometry), ST_X(start_location::geometry)
         FROM activities
         WHERE user_id = $1
           AND has_gps = TRUE
           AND start_location IS NOT NULL
           AND (timezone IS NULL OR timezone ~ '^[+-][0-9]{2}:[0-9]{2}')`,
		userID)
	if err != nil {
		slog.Error("backfill timezones: query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	defer rows.Close()

	var updated int
	for rows.Next() {
		var id string
		var lat, lng float64
		if err := rows.Scan(&id, &lat, &lng); err != nil {
			continue
		}
		tz := enrichment.DetermineTimezone(lat, lng)
		if tz == "" {
			continue
		}
		if err := h.DB.SetActivityTimezone(ctx, id, tz); err != nil {
			slog.Warn("backfill timezones: set failed", "activity_id", id, "error", err)
			continue
		}
		updated++
	}

	// Pass 2: Indoor activities with location tags — no timezone or only fixed offset
	rows2, err := h.DB.Pool.Query(ctx,
		`SELECT a.id, a.location_lat, a.location_lng
		 FROM activities a
		 WHERE a.user_id = $1
		   AND a.has_gps = FALSE AND a.is_virtual = FALSE
		   AND (a.timezone IS NULL OR a.timezone ~ '^[+-][0-9]{2}:[0-9]{2}')
		   AND a.location_lat IS NOT NULL AND a.location_lng IS NOT NULL`,
		userID)
	if err == nil {
		defer rows2.Close()
		for rows2.Next() {
			var id string
			var lat, lng float64
			if err := rows2.Scan(&id, &lat, &lng); err != nil {
				continue
			}
			tz := enrichment.DetermineTimezone(lat, lng)
			if tz != "" {
				h.DB.SetActivityTimezone(ctx, id, tz)
				updated++
			}
		}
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
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	climbs, err := h.DB.GetActivityClimbs(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity climbs failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get activity climbs", r.URL.Path)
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
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	stops, err := h.DB.GetActivityStops(r.Context(), activityID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get stops", r.URL.Path)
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
	activity, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	modules, err := h.DB.GetEnrichmentModuleStatus(r.Context(), activityID)
	if err != nil {
		slog.Error("get enrichment status failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get enrichment status", r.URL.Path)
		return
	}

	// If enrichment_status is pending/processing, mark no_data as pending only for ML-only modules
	if activity.EnrichmentStatus == "pending" || activity.EnrichmentStatus == "processing" {
		for i := range modules {
			if modules[i].Status == "no_data" && !enrichment.GoNativeModules[modules[i].Name] {
				modules[i].Status = "pending"
			}
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"enrichment_status": activity.EnrichmentStatus,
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
	jobID, inserted, err := h.DB.InsertBackgroundJobGuarded(r.Context(), userID, "geocoding_backfill", nil, nil, int64(total))
	if err != nil {
		slog.Error("geocoding backfill: insert job failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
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

	// TODO(shutdown-ctx): The Handler struct has no central shutdownCtx today
	// (every other backfill in this package uses context.Background() the same
	// way — see weather_backfill, sport_conflict, recompute, training_zones).
	// Introducing a shared shutdownCtx is a cross-cutting change that belongs
	// into a separate refactor touching Handler/health.go plus all backfills.
	// For now we continue with context.Background() + 30 min hard timeout,
	// matching existing peers. Settings-change-driven early termination (#32)
	// is handled explicitly in runGeocodingBackfill below.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := h.runGeocodingBackfill(ctx, userID, jobID, candidates); err != nil {
			slog.Warn("geocoding backfill failed", "job_id", jobID, "error", err)
			_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		}
	}()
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
				return h.DB.CompleteBackgroundJob(ctx, jobID, true,
					"[provider_disabled] Abgebrochen: Provider deaktiviert")
			} else {
				settings = cur
			}
		}

		result, err := enrichment.ReverseGeocodeWithSettings(ctx, h.DB, userID, settings, c.Lat, c.Lng)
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
			_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i+1))
		}
	}

	slog.Info("geocoding backfill complete",
		"job_id", jobID, "user_id", userID,
		"total", len(candidates), "filled", filled, "skipped", skipped, "failed", failed)
	return h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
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

	// Guard constrained fields against zero-values from partial updates.
	if settings.VideoClipFrames < 1 {
		settings.VideoClipFrames = 4
	}
	if settings.PhotoPreviewSize == "" {
		settings.PhotoPreviewSize = "wqhd"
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
