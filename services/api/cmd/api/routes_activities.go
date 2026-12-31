package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountActivityRoutes registers the activity routes with their value checks,
// jobs and track edits. It expects the authenticated /api/v1 router.
func mountActivityRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler) {
	r.Post("/activities/upload", h.Upload)
	r.Post("/activities/manual", h.CreateManualActivity)
	r.Post("/activities/group", h.GroupActivities)
	r.Post("/activities/re-enrich", h.ReEnrichActivities)
	r.Get("/jobs/active", h.ListActiveJobs)
	r.Get("/jobs/stream", h.StreamJobProgress)
	r.Get("/value-jobs/{id}", h.GetValueJob)
	r.With(middleware.RateLimitPerUserProblem(authRL, "value-job-cancel:", 20.0/60, 5)).
		Post("/value-jobs/{id}/cancel", h.CancelValueJob)
	r.Get("/activities/sport-type-stats", h.GetSportTypeStats)
	r.Get("/activities", h.ListActivities)
	r.Get("/activities/latest-tour", h.GetLatestTour)
	r.Post("/activities/track-previews", h.GetTrackPreviews)
	r.Post("/activities/map-search", h.SearchMap)
	r.Post("/activities/export-zip", h.ExportActivitiesZip)
	r.With(middleware.RateLimitPerUserProblem(authRL, "value-bulk:", 10.0/60, 3)).
		Post("/activities/value-decisions/bulk", h.BulkValueDecisions)
	r.With(middleware.RateLimitPerUserProblem(authRL, "value-check-start:", 10.0/60, 3)).
		Post("/activities/value-check", h.StartValueCheckRun)
	r.Get("/activities/{id}", h.GetActivity)
	r.Patch("/activities/{id}", h.UpdateActivity)
	r.Delete("/activities/{id}", h.DeleteActivity)
	r.Post("/activities/{id}/gear-assignments", h.AddActivityGearAssignment)
	r.Delete("/activities/{id}/gear-assignments/{assignmentID}", h.RemoveActivityGearAssignment)
	r.Delete("/activities", h.DeleteActivities)
	r.Post("/activities/{id}/recompute", h.RecomputeActivity)
	// Bulk recompute of the caller's activities (a scheduled job).
	r.Post("/activities/recompute-all", h.RecomputeAllActivities)
	r.Get("/activities/recompute-status", h.RecomputeStatus)
	r.Patch("/activities/{id}/resolve-sport-conflict", h.ResolveSportConflict)
	r.Post("/activities/{id}/correct-elevation", h.CorrectActivityElevation)
	r.Post("/activities/{id}/reset-elevation", h.ResetActivityElevation)
	r.Post("/activities/{id}/correct-distance", h.CorrectActivityDistance)
	r.Post("/activities/{id}/reset-distance", h.ResetActivityDistance)
	r.Put("/activities/{id}/value-decisions/{metric}", h.PutActivityValueDecision)
	r.Delete("/activities/{id}/value-decisions/{metric}", h.DeleteActivityValueDecision)
	r.Post("/activities/{id}/value-decisions/{metric}/acknowledge", h.AcknowledgeActivityValueDecision)
	r.Post("/activities/{id}/value-decisions/{metric}/revert", h.RevertActivityValueDecision)
	r.Delete("/activities/{id}/value-decisions/{metric}/transition", h.DismissActivityValueTransition)
	r.Get("/activities/{id}/value-check", h.GetActivityValueCheck)
	r.Get("/activities/{id}/value-check/status", h.GetActivityValueCheckStatus)
	r.Get("/activities/{id}/value-check/open-parts", h.GetActivityValueCheckOpenParts)
	r.Get("/activities/{id}/streams", h.GetStreams)
	r.Get("/activities/{id}/track", h.GetActivityTrack)
	r.Get("/activities/{id}/developer-fields", h.GetActivityDeveloperFields)
	r.Get("/activities/{id}/sensors", h.GetSensors)
	r.Get("/activities/{id}/laps", h.GetLaps)
	r.Get("/activities/{id}/splits", h.GetSplits)
	r.Patch("/activities/{id}/splits/{splitId}", h.PatchSplit)
	r.Get("/activities/{id}/lengths", h.GetLengths)
	r.Get("/activities/{id}/climbs", h.GetActivityClimbs)
	r.Get("/activities/{id}/climb-pro", h.GetClimbProEvents)
	r.Get("/activities/{id}/intervals", h.GetActivityIntervals)
	r.Get("/activities/{id}/export", h.ExportActivity)
	r.Get("/activities/{id}/fusion-candidates", h.GetFusionCandidates)
	r.Get("/activities/{id}/zone-distribution", h.GetZoneDistribution)
	r.Get("/activities/{id}/children", h.GetChildActivities)
	r.Get("/activities/{id}/combined-track", h.GetCombinedTrack)
	r.Delete("/activities/{id}/group", h.UngroupActivities)
	r.Get("/activities/{id}/events", h.HandleGetActivityEvents)
	r.Get("/activities/{id}/sets", h.HandleGetActivitySets)
	r.Get("/activities/{id}/jumps", h.HandleGetActivityJumps)
	r.Get("/activities/{id}/hr-data", h.HandleGetActivityHrData)
	r.Get("/activities/{id}/segment-laps", h.HandleGetActivitySegmentLaps)
	r.Get("/activities/{id}/dive", h.GetActivityDiveInfo)
	r.Get("/activities/{id}/health-context", h.GetActivityHealthContext)
	r.Get("/activities/{id}/best-efforts", h.GetActivityBestEfforts)

	r.Get("/activities/{id}/geo-tags", h.GetGeoTags)
	r.Get("/activities/{id}/track-summary", h.ActivityTrackSummary)
	r.Get("/activities/{id}/enrichment-status", h.GetEnrichmentStatus)

	// Track Editor
	r.Get("/activities/{id}/edits", h.GetActivityEdits)
	r.Put("/activities/{id}/edits", h.PutActivityEdits)
	r.Delete("/activities/{id}/edits", h.DeleteActivityEdits)
	r.Post("/activities/{id}/edits/detect-hr-spikes", h.DetectHRSpikesHandler)
	r.Post("/activities/{id}/edits/detect-gps-outliers", h.DetectGPSOutliersHandler)
	r.Post("/activities/{id}/edits/apply", h.ApplyActivityEdits)

	// Non-destructive edit operations (Trim / Split / Merge)
	r.Post("/activities/{id}/trim", h.TrimActivity)
	r.Post("/activities/{id}/split", h.SplitActivity)
	r.Post("/fusion-merge", h.FusionMerge) // unified timeline, no target
	r.Post("/activities/{id}/revert-fusion", h.RevertFusion)
}
