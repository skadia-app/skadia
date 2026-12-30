package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountRecordingGroupRoutes registers the fusion queue and recording group
// routes. It expects the authenticated /api/v1 router.
func mountRecordingGroupRoutes(r chi.Router, h *handler.Handler) {
	// Fusion Queue (Tier-2 GPS-Similarity)
	r.Get("/fusion-queue", h.GetFusionQueue)
	r.Get("/fusion-queue/cases", h.GetFusionCases)
	r.Post("/fusion-queue/rescan", h.RescanFusionQueue)
	r.Post("/fusion-candidates/dismiss", h.DismissFusionCandidate)
	r.Post("/fusion-candidates/restore", h.RestoreFusionCandidate)

	// Recording Groups
	r.Get("/recording-groups", h.GetRecordingGroups)
	r.Get("/recording-groups/overview", h.GetRecordingGroupOverview)
	r.Post("/recording-groups", h.CreateRecordingGroup)
	r.Get("/recording-groups/{id}", h.GetRecordingGroup)
	r.Get("/recording-groups/{id}/members", h.GetRecordingGroupMembers)
	r.Post("/recording-groups/{id}/members", h.AddGroupMember)
	r.Post("/recording-groups/{id}/merge", h.MergeRecordingGroups)
	r.Post("/recording-groups/{id}/release", h.ReleaseRecordings)
	r.Post("/recording-groups/{id}/dissolve", h.DissolveRecordingGroup)
	r.Post("/recording-groups/{id}/keep-sports", h.KeepRecordingSports)
	r.Patch("/recording-groups/{id}/primary", h.SetRecordingGroupPrimary)
	r.Patch("/recording-groups/{id}/sport-type", h.SetRecordingGroupSportType)
}
