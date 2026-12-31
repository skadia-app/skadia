package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountSegmentRoutes registers the signed-in segment routes and the activity
// segment, lap, stop and lift candidate routes grouped with them. It expects
// the authenticated /api/v1 router. The segment reads that also work without
// a sign-in are registered in mountPublicRoutes.
func mountSegmentRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler) {
	r.Get("/segment-prs", h.GetSegmentPRs)
	r.Get("/segment-prs/global-top", h.GetGlobalTopSegmentEfforts)
	r.Post("/segments", h.CreateSegment)
	r.Delete("/segments", h.DeleteSegments)
	r.Post("/segments/lap-preview", h.PreviewLapCourse)
	r.Post("/segments/import", h.ImportSegment)
	r.Post("/segments/import-lifts", h.ImportLiftsFromOSM)
	r.With(middleware.RateLimitPerUser(authRL, "segment-enrichment:", 30.0/60, 5)).
		Post("/segments/enrichment-suggest", h.EnrichmentSuggest)
	r.With(middleware.RateLimitPerUserProblem(authRL, "segment-course-activities:", 30.0/60, 5)).
		Get("/segments/{id}/course-activities", h.SegmentCourseActivities)
	edit := r.With(middleware.RateLimitPerUserProblem(authRL, "segment-update:", 30.0/60, 10))
	edit.Put("/segments/{id}", h.UpdateSegment)
	edit.Put("/segments/{id}/course", h.UpdateSegmentCourse)
	edit.Patch("/segments/{id}/versions/{version}", h.PatchSegmentVersion)
	edit.Delete("/segments/{id}/versions/{version}", h.DeleteSegmentVersion)
	r.Delete("/segments/{id}", h.DeleteSegment)
	r.Post("/segments/{id}/recompute", h.RecomputeSegment)
	r.Post("/segments/{id}/publish", h.PublishSegment)
	r.Get("/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	r.Get("/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)
	r.With(middleware.RateLimitPerUser(authRL, "segment-reverse:", 10.0/60, 3)).
		Post("/segments/{id}/reverse", h.ReverseSegment)
	r.Get("/segments/{id}/favorite", h.GetSegmentFavoriteStatus)
	r.Post("/segments/{id}/favorite", h.AddSegmentFavorite)
	r.Delete("/segments/{id}/favorite", h.RemoveSegmentFavorite)
	r.Get("/segments/{id}/performances", h.GetSegmentPerformances)
	r.Get("/activities/{id}/segments", h.GetActivitySegmentEfforts)
	r.Get("/activities/{id}/segments/comparison", h.GetActivitySegmentComparison)
	r.Get("/activities/{id}/detected-laps", h.GetActivityDetectedLaps)
	r.Get("/activities/{id}/stops", h.GetActivityStops)
	r.Get("/activities/{id}/lifts/candidates", h.GetLiftCandidates)
	r.Get("/activities/{id}/lift-candidates", h.GetLiftCandidates)
	r.Post("/activities/{id}/lift-candidates/{cid}/confirm", h.ConfirmLiftCandidate)
	r.Patch("/activities/{id}/lift-candidates/{cid}/unconfirm", h.UnconfirmLiftCandidate)
	r.Delete("/activities/{id}/lift-candidates/{cid}", h.RejectLiftCandidate)
	r.Post("/activities/{id}/lifts/confirm-all", h.ConfirmAllLiftCandidates)
	r.Post("/activities/{id}/lifts/reject-all", h.RejectAllLiftCandidates)
	r.Post("/activities/{id}/lifts/acknowledge", h.AcknowledgeLifts)
	r.Post("/activities/{id}/lifts/recalculate-all", h.RecalculateActivityLifts)
	r.Get("/activities/{id}/lifts/detection-config", h.GetLiftDetectionConfig)
	r.Put("/activities/{id}/lifts/detection-config", h.PutLiftDetectionConfig)
	r.Delete("/activities/{id}/lifts/detection-config", h.DeleteLiftDetectionConfig)
	r.Post("/lift-candidates/{id}/restore", h.RestoreLiftCandidate)
	r.Post("/lifts/recalculate-all", h.RecalculateLifts)
}
