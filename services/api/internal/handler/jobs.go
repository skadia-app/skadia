package handler

import (
	"cmp"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// sortActiveJobs pins running jobs ahead of completed/failed jobs regardless of
// which backend source produced them (background_jobs, Garmin, Strava, segment
// recalculation). Running jobs are ordered newest-started first; finished jobs
// are ordered newest-finished first.
func sortActiveJobs(jobs []database.BackgroundJob) {
	slices.SortStableFunc(jobs, func(a, b database.BackgroundJob) int {
		aRunning := a.Status == "running"
		bRunning := b.Status == "running"
		if aRunning != bRunning {
			if aRunning {
				return -1
			}
			return 1
		}
		var ta, tb time.Time
		if aRunning {
			ta = a.StartedAt
			tb = b.StartedAt
		} else {
			ta = a.StartedAt
			if a.FinishedAt != nil {
				ta = *a.FinishedAt
			}
			tb = b.StartedAt
			if b.FinishedAt != nil {
				tb = *b.FinishedAt
			}
		}
		if c := tb.Compare(ta); c != 0 {
			return c
		}
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

// ListActiveJobs gibt laufende Background-Jobs + Anzahl pending Enrichments zurück.
//
// GET /api/v1/jobs/active
func (h *Handler) ListActiveJobs(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	jobs, err := h.DB.ListActiveBackgroundJobs(r.Context(), userID, false, nil)
	if err != nil {
		slog.Error("list active jobs failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list jobs", r.URL.Path)
		return
	}

	// Include active Garmin + Strava import jobs
	if garminJobs, err := h.DB.ListActiveGarminImportJobs(r.Context(), userID); err == nil {
		jobs = append(jobs, garminJobs...)
	} else {
		slog.Warn("list active garmin import jobs failed", "error", err)
	}
	if stravaJobs, err := h.DB.ListActiveStravaImportJobs(r.Context(), userID); err == nil {
		jobs = append(jobs, stravaJobs...)
	} else {
		slog.Warn("list active strava import jobs failed", "error", err)
	}
	if segmentJobs, err := h.DB.ListActiveSegmentRecalculationJobs(r.Context(), userID); err == nil {
		jobs = append(jobs, segmentJobs...)
	} else {
		slog.Warn("list active segment recalculation jobs failed", "error", err)
	}
	sortActiveJobs(jobs)

	pending, err := h.DB.CountPendingEnrichments(r.Context(), userID)
	if err != nil {
		slog.Warn("count pending enrichments failed", "error", err)
		pending = 0
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"jobs":                jobs,
		"pending_enrichments": pending,
	})
}
