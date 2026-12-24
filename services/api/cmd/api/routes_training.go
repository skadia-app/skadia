package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
)

// mountTrainingRoutes registers the training zone, best effort, workout,
// analytics and running form routes. It expects the authenticated /api/v1
// router.
func mountTrainingRoutes(r chi.Router, h *handler.Handler, analyticsHandler *analyticshandler.Handler) {
	// Training Zones
	r.Get("/training-zones", h.GetTrainingZonesAll)
	r.Put("/training-zones", h.UpdateTrainingZones)

	// Best Efforts
	r.Get("/personal-records", h.GetBestEffortRecords)
	r.Get("/personal-records/history", h.GetPRHistory)
	r.Get("/best-effort-exclusions", h.GetBestEffortExclusions)
	r.Post("/best-effort-exclusions", h.AddBestEffortExclusion)
	r.Delete("/best-effort-exclusions/{activityID}/{category}", h.RemoveBestEffortExclusion)
	r.Post("/best-efforts/recalc", h.RecalcBestEfforts)

	r.Get("/workouts", h.HandleListWorkouts)
	r.Get("/workouts/{id}", h.HandleGetWorkout)
	r.Get("/stats/pmc", h.GetPMC)
	r.Get("/stats/power-curve", h.GetPowerCurve)

	// Analytics
	r.Mount("/analytics", analyticsHandler.Routes())

	// ML Status
	r.Get("/ml/status", analyticsHandler.GetMLStatus)

	// Running Form
	r.Get("/running-form/baseline", h.GetRunningFormBaseline)
	r.Get("/running-form/trend", h.GetRunningFormTrend)
}
