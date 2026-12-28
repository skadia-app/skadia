package handler

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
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

// activeJobLists holds a user's job lists by the source they were read from.
type activeJobLists map[database.JobSource][]database.BackgroundJob

// complete reports whether the background jobs were read. Without them there
// is no job list to show; any other source may be missing.
func (l activeJobLists) complete() bool {
	_, ok := l[database.JobSourceBackground]
	return ok
}

// sorted returns the jobs of all sources as one list.
func (l activeJobLists) sorted() []database.BackgroundJob {
	jobs := []database.BackgroundJob{}
	for _, source := range database.JobSources {
		jobs = append(jobs, l[source]...)
	}
	for i := range jobs {
		jobs[i].Error = publicerr.Stored(jobs[i].Error)
	}
	sortActiveJobs(jobs)
	return jobs
}

// loadActiveJobs reads the given sources into lists and returns those it
// could read. A source that cannot be read keeps the list it had.
func (h *Handler) loadActiveJobs(ctx context.Context, userID string, includeSystem bool, lists activeJobLists, sources []database.JobSource) []database.JobSource {
	read := make([]database.JobSource, 0, len(sources))
	for _, source := range sources {
		jobs, err := h.DB.ListActiveJobs(ctx, source, userID, includeSystem, hiddenTaskKeys())
		if err != nil {
			if ctx.Err() != nil {
				return read
			}
			slog.Warn("list active jobs failed", "source", source, "error", err)
			continue
		}
		lists[source] = jobs
		read = append(read, source)
	}
	return read
}

// hiddenTaskKeys returns the keys of the scheduler's hidden tasks, whose
// runs the jobs list shows only when they failed. nil without a scheduler.
func hiddenTaskKeys() []string {
	e := tasks.Default()
	if e == nil {
		return nil
	}
	var keys []string
	for _, def := range e.Catalog().All() {
		if def.Hidden {
			keys = append(keys, def.Key)
		}
	}
	return keys
}

// ListActiveJobs returns running and recently finished background jobs plus
// the number of pending enrichments. Admins also see the installation's
// system jobs.
//
// GET /api/v1/jobs/active
func (h *Handler) ListActiveJobs(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	lists := activeJobLists{}
	h.loadActiveJobs(r.Context(), userID, middleware.GetIsAdmin(r.Context()), lists, database.JobSources)
	if !lists.complete() {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list jobs", r.URL.Path)
		return
	}

	pending, err := h.DB.CountPendingEnrichments(r.Context(), userID)
	if err != nil {
		slog.Warn("count pending enrichments failed", "error", err)
		pending = 0
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"jobs":                lists.sorted(),
		"pending_enrichments": pending,
	})
}

func jobRegistered(w http.ResponseWriter, r *http.Request, created bool, err error) bool {
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Job creation failed", publicerr.Text(err), r.URL.Path)
		return false
	}
	if !created {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return false
	}
	return true
}
