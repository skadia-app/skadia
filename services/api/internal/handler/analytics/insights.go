package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	goanalytics "github.com/skadia-app/skadia/services/api/internal/analytics"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// refreshSemaphores holds per-user mutexes to allow at most one concurrent
// RefreshInsights computation per user.
var (
	refreshMu   sync.Mutex
	refreshLock = map[string]struct{}{}
)

// apiWarning is the shape the frontend Warning type expects.
type apiWarning struct {
	Type              string         `json:"type"`
	Code              string         `json:"code"`
	Severity          string         `json:"severity"`
	Message           string         `json:"message"`
	MessageKey        string         `json:"message_key"`
	MessageParams     map[string]any `json:"message_params,omitempty"`
	Value             float64        `json:"value"`
	Threshold         float64        `json:"threshold"`
	Explanation       *string        `json:"explanation"`
	ExplanationKey    string         `json:"explanation_key,omitempty"`
	ExplanationParams map[string]any `json:"explanation_params,omitempty"`
}

// metricLabel maps internal metric names to human-readable German labels.
var metricLabel = map[string]string{
	"hrv_rmssd":   "HRV (RMSSD)",
	"resting_hr":  "Ruhepuls",
	"sleep_score": "Schlafqualität",
	"spo2":        "SpO₂",
}

type anomalyDetail struct {
	Metric       string  `json:"metric"`
	Value        float64 `json:"value"`
	ZScore       float64 `json:"zscore"`
	BaselineMean float64 `json:"baseline_mean"`
	BaselineStd  float64 `json:"baseline_std"`
}

type anomalyEntry struct {
	Date            string          `json:"date"`
	Severity        string          `json:"severity"`
	AffectedMetrics []string        `json:"affected_metrics"`
	Details         []anomalyDetail `json:"details"`
}

// GetInsightsWarnings reads the "anomalies" cache key written by the Go analytics
// package and transforms each AnomalyEntry into Warning[] entries for the frontend.
// Returns 204 No Content when no data has been computed yet.
func (h *Handler) GetInsightsWarnings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	raw, err := h.DB.GetAnalyticsCache(r.Context(), userID, "anomalies")
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeAnalyticsReadError(w, r, "Internal Error", "cache read failed", err, "user_id", userID, "cache_key", "anomalies")
		return
	}

	var anomalies []anomalyEntry
	if err := json.Unmarshal(raw, &anomalies); err != nil {
		httputil.WriteJSON(w, http.StatusOK, []apiWarning{})
		return
	}

	// One apiWarning per (day × metric) detail entry.
	warnings := make([]apiWarning, 0)
	for _, a := range anomalies {
		for _, d := range a.Details {
			warnings = append(warnings, buildAPIWarning(a, d))
		}
	}

	httputil.WriteJSON(w, http.StatusOK, warnings)
}

func buildAPIWarning(a anomalyEntry, d anomalyDetail) apiWarning {
	frontendSev := mapAnomalySeverity(a.Severity)
	label := metricLabel[d.Metric]
	if label == "" {
		label = d.Metric
	}
	explanation := fmt.Sprintf(
		"%s am %s: %.2f (Baseline %.2f ± %.2f, Z-Score %.2f)",
		label, a.Date, d.Value, d.BaselineMean, d.BaselineStd, d.ZScore,
	)
	threshold := d.BaselineMean - 2.0*d.BaselineStd
	direction := "low"
	if d.ZScore > 0 {
		threshold = d.BaselineMean + 2.0*d.BaselineStd
		direction = "high"
	}
	params := map[string]any{
		"metric":        d.Metric,
		"date":          a.Date,
		"value":         d.Value,
		"baseline_mean": d.BaselineMean,
		"baseline_std":  d.BaselineStd,
		"zscore":        d.ZScore,
		"direction":     direction,
	}
	return apiWarning{
		Type:              d.Metric + "_anomaly",
		Code:              "analytics.warning.anomaly",
		Severity:          frontendSev,
		Message:           fmt.Sprintf("Anomalie: %s am %s", label, a.Date),
		MessageKey:        "analytics.warning.anomaly.message",
		MessageParams:     params,
		Value:             d.Value,
		Threshold:         threshold,
		Explanation:       &explanation,
		ExplanationKey:    "analytics.warning.anomaly.explanation",
		ExplanationParams: params,
	}
}

func mapAnomalySeverity(severity string) string {
	switch severity {
	case "medium":
		return "warning"
	case "high":
		return "danger"
	default:
		return "info"
	}
}

// mlProjectionDict is the shape the ML service stores in the "projection" cache key.
type mlProjectionDict struct {
	Slope           *float64 `json:"slope"`
	CurrentCTL      *float64 `json:"current_ctl"`
	ProjectedCTL28d *float64 `json:"projected_ctl_28d"`
	Trend           *string  `json:"trend"`
	TrendKey        *string  `json:"trend_key"`
	DataPoints      int      `json:"data_points"`
}

// apiProjection is the shape the frontend Projection type expects.
type apiProjection struct {
	Metric            string         `json:"metric"`
	Code              string         `json:"code"`
	Target            float64        `json:"target"`
	Current           float64        `json:"current"`
	PredictedDate     *string        `json:"predicted_date"`
	OnTrack           bool           `json:"on_track"`
	WeeklyNeeded      float64        `json:"weekly_needed"`
	Explanation       *string        `json:"explanation"`
	ExplanationKey    string         `json:"explanation_key,omitempty"`
	ExplanationParams map[string]any `json:"explanation_params,omitempty"`
}

// GetInsightsProjection reads the "projection" cache key written by the ML service
// and transforms the CTL projection dict into the Projection[] array the frontend expects.
// Returns 204 No Content when the ML service has not yet computed the data.
func (h *Handler) GetInsightsProjection(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	raw, err := h.DB.GetAnalyticsCache(r.Context(), userID, "projection")
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeAnalyticsReadError(w, r, "Internal Error", "cache read failed", err, "user_id", userID, "cache_key", "projection")
		return
	}

	// Decode the projection dict from the ML service.
	var proj mlProjectionDict
	if err := json.Unmarshal(raw, &proj); err != nil {
		httputil.WriteJSON(w, http.StatusOK, []apiProjection{})
		return
	}

	// If there is no usable data, return an empty list so the frontend shows the empty-state.
	if proj.CurrentCTL == nil || proj.ProjectedCTL28d == nil || proj.DataPoints == 0 {
		httputil.WriteJSON(w, http.StatusOK, []apiProjection{})
		return
	}

	currentCTL := *proj.CurrentCTL
	projectedCTL := *proj.ProjectedCTL28d
	onTrack := projectedCTL >= currentCTL

	// Predicted date: 28 days from today.
	predictedDate := time.Now().AddDate(0, 0, 28).Format("2006-01-02")

	// Weekly needed CTL gain to reach the projected value.
	weeklyNeeded := (projectedCTL - currentCTL) / 4.0 // 28d ≈ 4 weeks

	projections := []apiProjection{
		buildAPIProjection(currentCTL, projectedCTL, predictedDate, proj.Trend, proj.TrendKey, proj.Slope, proj.DataPoints),
	}
	projections[0].OnTrack = onTrack
	projections[0].WeeklyNeeded = weeklyNeeded

	httputil.WriteJSON(w, http.StatusOK, projections)
}

func buildAPIProjection(currentCTL, projectedCTL float64, predictedDate string, trend, trendKey *string, slope *float64, dataPoints int) apiProjection {
	projection := apiProjection{
		Metric:        "ctl",
		Code:          "analytics.projection.ctl",
		Target:        projectedCTL,
		Current:       currentCTL,
		PredictedDate: &predictedDate,
		OnTrack:       projectedCTL >= currentCTL,
		WeeklyNeeded:  (projectedCTL - currentCTL) / 4.0,
	}
	if trend == nil || slope == nil {
		return projection
	}

	trendCode := normalizeProjectionTrend(*trend)
	if trendKey != nil && *trendKey != "" {
		trendCode = normalizeProjectionTrend(*trendKey)
	}
	explanationStr := fmt.Sprintf(
		"Trend: %s (%.3f CTL/Tag) auf Basis von %d Datenpunkten",
		legacyProjectionTrendLabel(trendCode), *slope, dataPoints,
	)
	projection.Explanation = &explanationStr
	projection.ExplanationKey = "analytics.projection.ctl_trend"
	projection.ExplanationParams = map[string]any{
		"trend":             trendCode,
		"slope_ctl_per_day": *slope,
		"data_points":       dataPoints,
	}
	return projection
}

func normalizeProjectionTrend(trend string) string {
	switch trend {
	case "aufbau", "building":
		return "building"
	case "abbau", "detraining":
		return "detraining"
	case "plateau":
		return "plateau"
	default:
		return trend
	}
}

func legacyProjectionTrendLabel(trend string) string {
	switch trend {
	case "building":
		return "aufbauend"
	case "detraining":
		return "abbauend"
	case "plateau":
		return "stabil (Plateau)"
	default:
		return trend
	}
}

// GetInsightsClusters returns ML-computed activity cluster analysis from the analytics cache.
// Returns 204 No Content when the ML service has not yet computed the data.
func (h *Handler) GetInsightsClusters(w http.ResponseWriter, r *http.Request) {
	h.serveInsightsCache(w, r, "clusters")
}

// GetInsightsCorrelations returns ML-computed metric correlations from the analytics cache.
// Returns 204 No Content when the ML service has not yet computed the data.
func (h *Handler) GetInsightsCorrelations(w http.ResponseWriter, r *http.Request) {
	h.serveInsightsCache(w, r, "correlations")
}

// serveInsightsCache is a shared helper: reads the given cache key and writes
// the raw JSONB payload to the response, or 204 when no cache entry exists yet.
func (h *Handler) serveInsightsCache(w http.ResponseWriter, r *http.Request, cacheKey string) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	data, err := h.DB.GetAnalyticsCache(r.Context(), userID, cacheKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// ML service has not yet computed this value — tell the client to retry later.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeAnalyticsReadError(w, r, "Internal Error", "cache read failed", err, "user_id", userID, "cache_key", cacheKey)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(data) //nolint:errcheck
}

// RefreshInsights triggers re-computation of all analytics insights for the current user.
// Readiness is now owned by the Python ML worker — we publish an analytics-invalidate
// event so the worker recomputes and writes the fresh row. The remaining Go analytics
// functions (anomalies, projection, correlations) still run directly in a background
// goroutine because they write different cache keys not yet migrated to the worker.
// Returns 202 Accepted immediately. At most one computation per user runs concurrently;
// additional requests are silently dropped (the in-flight computation will write fresh
// results).
func (h *Handler) RefreshInsights(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Trigger readiness recompute via the worker. Best-effort: log on failure.
	if h.Invalidator != nil {
		if err := h.Invalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("RefreshInsights: analytics invalidate failed", "user_id", userID, "err", err)
		}
	}

	// Acquire per-user lock — non-blocking. If a computation is already running, skip.
	refreshMu.Lock()
	_, alreadyRunning := refreshLock[userID]
	if !alreadyRunning {
		refreshLock[userID] = struct{}{}
	}
	refreshMu.Unlock()

	if !alreadyRunning {
		db := h.DB
		dbaccount.Go(r.Context(), func(ctx context.Context) {
			defer func() {
				refreshMu.Lock()
				delete(refreshLock, userID)
				refreshMu.Unlock()
			}()

			if err := goanalytics.DetectAnomalies(ctx, db, userID); err != nil {
				slog.Error("RefreshInsights: DetectAnomalies failed", "user_id", userID, "err", err)
			}
			if err := goanalytics.ComputeProjection(ctx, db, userID); err != nil {
				slog.Error("RefreshInsights: ComputeProjection failed", "user_id", userID, "err", err)
			}
			if err := goanalytics.ComputeCorrelations(ctx, db, userID); err != nil {
				slog.Error("RefreshInsights: ComputeCorrelations failed", "user_id", userID, "err", err)
			}
		})
	}

	w.WriteHeader(http.StatusAccepted)
}
