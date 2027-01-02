package analytics

import (
	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/ml"
)

// Trigger-loop throttling for the analytics-invalidate publish path lives
// in event.Publisher.AnalyticsThrottle (R2-L5) — every caller is throttled
// centrally, so no handler-side throttle is needed here.
type Handler struct {
	DB          *database.DB
	Invalidator event.AnalyticsInvalidator // optional — nil when NATS is unavailable
	ML          *ml.Client                 // optional — nil when ML service is unconfigured
}

func NewHandler(db *database.DB, inv event.AnalyticsInvalidator) *Handler {
	return NewHandlerWithML(db, inv, nil)
}

// NewHandlerWithML creates a Handler with an ML client attached.
func NewHandlerWithML(db *database.DB, inv event.AnalyticsInvalidator, mlClient *ml.Client) *Handler {
	// A failed startup connection can leave a typed nil inside the interface.
	if pub, ok := inv.(*event.Publisher); ok && pub == nil {
		inv = nil
	}
	return &Handler{DB: db, Invalidator: inv, ML: mlClient}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()

	// Training Tab
	r.Get("/pmc", h.GetPMC)
	r.Get("/year-progression", h.GetYearProgression)
	r.Get("/year-progression-rolling", h.GetYearProgressionRolling)
	r.Get("/training-volume", h.GetTrainingVolume)
	r.Get("/recent-training", h.GetRecentTraining)
	r.Get("/year-ridge", h.GetYearRidge)
	r.Get("/zone-distribution", h.GetZoneDistribution)
	r.Get("/personal-records", h.GetPersonalRecords)

	// Health Tab
	r.Get("/hrv", h.GetHRV)
	r.Get("/hrv/correlation", h.GetHRVCorrelation)
	r.Get("/hrv/today", h.GetHRVToday)
	r.Get("/hrv/dfa-alpha1", h.GetHRVDFAAlpha1)
	r.Get("/sleep", h.GetSleep)
	r.Get("/weight", h.GetWeight)
	r.Get("/health-metrics", h.GetHealthMetrics)
	r.Get("/activity-glucose", h.GetActivityGlucose)

	// Stats Tab
	r.Get("/lifetime-stats", h.GetLifetimeStats)
	r.Get("/eddington", h.GetEddington)
	r.Get("/distributions", h.GetDistributions)
	r.Get("/yearly-overview", h.GetYearlyOverview)
	r.Get("/streaks", h.GetStreaks)

	// Insights Tab
	r.Get("/insights/warnings", h.GetInsightsWarnings)
	r.Get("/insights/projection", h.GetInsightsProjection)
	r.Get("/insights/clusters", h.GetInsightsClusters)
	r.Get("/insights/correlations", h.GetInsightsCorrelations)
	r.Post("/insights/refresh", h.RefreshInsights)

	// Route similarity
	r.Get("/similar-routes", h.GetSimilarRoutes)

	// Consolidated readiness endpoint (Phase 5).
	r.Get("/readiness", h.GetReadiness)

	// ML Features (WP3)
	r.Get("/changepoints", h.GetChangepoints)
	r.Get("/hrv-extended", h.GetHRVExtended)
	r.Get("/features", h.GetActivityFeatures)
	r.Get("/anomalies-v2", h.GetAnomaliesV2)
	r.Get("/correlations-v2", h.GetCorrelationsV2)

	return r
}
