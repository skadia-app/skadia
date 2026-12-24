package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountHealthRoutes registers the health data routes. It expects the
// authenticated /api/v1 router.
func mountHealthRoutes(r chi.Router, h *handler.Handler) {
	r.Route("/health", func(r chi.Router) {
		r.Get("/daily-summary", h.GetHealthDailySummaries)
		r.Get("/sleep", h.GetHealthSleep)
		r.Get("/hrv", h.GetHealthHRV)
		r.Get("/weight", h.GetHealthWeight)
		r.Post("/weight", h.CreateHealthWeightEntry)
		r.Get("/readiness", h.GetHealthReadiness)
		r.Get("/training-load", h.GetHealthTrainingLoad)
		r.Get("/stress", h.GetHealthStress)
		r.Get("/spo2", h.GetHealthSpO2)
		r.Get("/blood-pressure", h.GetHealthBloodPressure)
		r.Post("/blood-pressure", h.CreateHealthBloodPressure)
		r.Post("/resting-heart-rate", h.CreateHealthRestingHeartRate)
		r.Get("/fitness-age", h.GetHealthFitnessAge)
		r.Get("/overview", h.GetHealthOverview)
		r.Get("/monitoring", h.GetHealthMonitoring)
		r.Get("/monitoring/daily", h.GetHealthMonitoringDaily)
	})

	// Mobile: Health Data Ingest
	r.Post("/import/health-data", h.IngestHealthData)
}
