package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// writeAnalyticsReadError centralizes the HTTP error decision for storage and
// permission failures of analytics reads: stored analytics, readiness,
// activity features and statistics. The answer never carries the error text.
func writeAnalyticsReadError(w http.ResponseWriter, r *http.Request, title, detail string, err error, logAttrs ...any) {
	attrs := append([]any{"error", err}, logAttrs...)
	slog.Error(detail, attrs...)
	httputil.WriteError(w, http.StatusInternalServerError, title, detail, r.URL.Path)
}

// GetChangepoints reads changepoint data from analytics_cache.
// Query params: metric (default: hrv_rmssd), days (default: 180).
// Returns empty list if ML has not yet computed the data.
func (h *Handler) GetChangepoints(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	validMetrics := map[string]bool{"hrv_rmssd": true, "resting_hr": true, "ctl": true}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "hrv_rmssd"
	}
	if !validMetrics[metric] {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "metric must be one of: hrv_rmssd, resting_hr, ctl", r.URL.Path)
		return
	}

	cacheKey := "changepoints." + metric
	data, err := h.DB.GetAnalyticsCache(r.Context(), userID, cacheKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"metric":       metric,
				"changepoints": []any{},
				"computed":     false,
			})
			return
		}
		writeAnalyticsReadError(w, r, "Internal Error", "cache read failed", err, "user_id", userID, "cache_key", cacheKey)
		return
	}

	var changepoints []json.RawMessage
	if err := json.Unmarshal(data, &changepoints); err != nil {
		changepoints = []json.RawMessage{}
	}
	if changepoints == nil {
		changepoints = []json.RawMessage{}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"metric":       metric,
		"changepoints": changepoints,
		"computed":     true,
	})
}

// GetHRVExtended reads curated HRV metrics from user_daily_features for a given activity.
// Query param: activity_id (required).
func (h *Handler) GetHRVExtended(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activityID := r.URL.Query().Get("activity_id")
	if activityID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Missing Parameter",
			"activity_id query parameter is required", r.URL.Path)
		return
	}
	if !httputil.IsDatabaseUUID(activityID) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	result, err := h.DB.GetOwnedActivityHRVExtended(r.Context(), userID, activityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		writeAnalyticsReadError(w, r, "Query Failed", "feature query failed", err, "user_id", userID, "activity_id", activityID)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"activity_id": activityID,
		"features":    result.Features,
		"full_blob":   result.FullBlob,
	})
}

// GetActivityFeatures reads TSFEL features from user_daily_features for a given activity.
// Query param: activity_id (required).
func (h *Handler) GetActivityFeatures(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activityID := r.URL.Query().Get("activity_id")
	if activityID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Missing Parameter",
			"activity_id query parameter is required", r.URL.Path)
		return
	}
	if !httputil.IsDatabaseUUID(activityID) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	blob, found, err := h.DB.GetOwnedActivityFeatures(r.Context(), userID, activityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		writeAnalyticsReadError(w, r, "Query Failed", "feature query failed", err, "user_id", userID, "activity_id", activityID)
		return
	}
	if !found {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"activity_id": activityID,
			"features":    map[string]any{},
			"computed":    false,
		})
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"activity_id": activityID,
		"features":    blob,
		"computed":    true,
	})
}

// GetAnomaliesV2 reads anomalies_v2 from analytics_cache.
// Returns 204 No Content when not yet computed.
func (h *Handler) GetAnomaliesV2(w http.ResponseWriter, r *http.Request) {
	h.serveInsightsCache(w, r, "anomalies_v2")
}

// GetCorrelationsV2 reads correlations_v2 from analytics_cache.
// Returns 204 No Content when not yet computed.
func (h *Handler) GetCorrelationsV2(w http.ResponseWriter, r *http.Request) {
	h.serveInsightsCache(w, r, "correlations_v2")
}

// GetMLStatus proxies the ML service health endpoint and reports availability and latency.
func (h *Handler) GetMLStatus(w http.ResponseWriter, r *http.Request) {
	type response struct {
		Available bool    `json:"available"`
		LatencyMs int64   `json:"latency_ms"`
		Error     *string `json:"error,omitempty"`
	}

	if h.ML == nil {
		msg := "ML client not configured"
		httputil.WriteJSON(w, http.StatusOK, response{Available: false, LatencyMs: 0, Error: &msg})
		return
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	ok, err := h.ML.Health(ctx)
	latency := time.Since(start).Milliseconds()

	if err != nil {
		msg := err.Error()
		httputil.WriteJSON(w, http.StatusOK, response{Available: false, LatencyMs: latency, Error: &msg})
		return
	}

	httputil.WriteJSON(w, http.StatusOK, response{Available: ok, LatencyMs: latency})
}
