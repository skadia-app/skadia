package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/backfill"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// AdminBackfillActivityEnrichments starts the global activity track enrichment backfill.
// The admin middleware performs the role check; this handler only requires the
// authenticated admin ID for background job ownership. While map data is
// being loaded the started job waits (startActivityBackfill).
//
// POST /api/v1/admin/backfill-activity-enrichments?dry_run=true&force=true
func (h *Handler) AdminBackfillActivityEnrichments(w http.ResponseWriter, r *http.Request) {
	adminID, force, ok := h.activityBackfillRequest(w, r)
	if !ok {
		return
	}
	opts := backfill.BackfillOptions{Force: force}

	candidates, err := backfill.DryRunActivityEnrichmentsBackfill(r.Context(), h.DB, opts)
	if err != nil {
		h.writeActivityEnrichmentsBackfillError(w, r, err)
		return
	}
	h.startActivityBackfill(w, r, adminID, backfill.ActivityEnrichmentsJobType, "Track-Anreicherungen", candidates, force)
}

func (h *Handler) runActivityEnrichmentsBackfill(ctx context.Context, jobID string, force bool) error {
	return backfill.RunActivityEnrichmentsBackfill(ctx, h.DB, h.TrackSources, backfill.BackfillOptions{
		Force: force, OwnedJobID: jobID, Ready: h.activityBackfillReady(backfill.ActivityEnrichmentsJobType, force),
	})
}

func (h *Handler) activityBackfillRequest(w http.ResponseWriter, r *http.Request) (adminID string, force, ok bool) {
	adminID, ok = httputil.RequireUserID(w, r)
	if !ok || !h.requireAdminWork(w, r) {
		return "", false, false
	}
	return adminID, r.URL.Query().Get("force") == "true", true
}

// startActivityBackfill registers the job of a backfill and starts it. The
// row carries the options of the run (backfill.JobState): when this process
// ends before the run does, another one takes the row over
// (legacyResumeCatalog). waiting_for_map_data in the reply says that the run
// begins by waiting for a job that writes map data.
func (h *Handler) startActivityBackfill(w http.ResponseWriter, r *http.Request, adminID, kind, name string, candidates int, force bool) {
	jobs := dbaccount.System(r.Context(), dbaccount.Jobs)
	waiting, err := database.GeodataSlotBusy(jobs, h.DB.Pool)
	if err != nil {
		slog.Error("activity backfill: looking for running map data jobs failed", "job_type", kind, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
		return
	}
	reply := map[string]any{"status": "dry_run", "candidates": candidates, "force": force, "waiting_for_map_data": waiting}
	if r.URL.Query().Get("dry_run") == "true" {
		httputil.WriteJSON(w, http.StatusOK, reply)
		return
	}
	if err := h.checkActivityBackfillStart(r.Context(), kind, force, waiting); err != nil {
		writeActivityBackfillNotReady(w, r, kind, err)
		return
	}
	jobID, created, err := h.registerJobGuarded(jobs, adminID, kind, nil, &name, int64(candidates))
	if !jobRegistered(w, r, created, err) {
		return
	}
	metaCtx, cancel := jobInsertContext(jobs)
	defer cancel()
	state, err := json.Marshal(backfill.JobState{Force: &force})
	if err == nil {
		err = h.DB.UpdateBackgroundJobMetadata(metaCtx, jobID, state)
	}
	if err != nil {
		// The run itself does not need the row's options, only a takeover.
		slog.Warn("activity backfill: storing the options failed", "job_type", kind, "job_id", jobID, "error", err)
	}
	h.goActivityBackfill(jobID, kind, force)
	reply["status"] = "started"
	reply["job_id"] = jobID
	httputil.WriteJSON(w, http.StatusAccepted, reply)
}

// errNoMapData: computing results from the map would replace stored ones with
// empty ones.
var errNoMapData = errors.New("this server has no map data")

// activityBackfillReady returns the check a backfill makes before each
// activity (backfill.ReadyFunc). Track enrichments need map data and, where the
// installation has routing tiles, a process that reads them. Countries need map
// data only with force, which replaces stored ones; without it they also come
// from the stored country codes.
func (h *Handler) activityBackfillReady(kind string, force bool) backfill.ReadyFunc {
	if kind == backfill.ActivityCountriesJobType && !force {
		return nil
	}
	return func(ctx context.Context) error {
		mapData, err := h.hasMapData(ctx)
		if err != nil {
			return err
		}
		areas, err := h.areasWithMapData(ctx)
		if err != nil {
			return err
		}
		if !mapData || len(areas) == 0 {
			return errNoMapData
		}
		if kind == backfill.ActivityCountriesJobType {
			return nil
		}
		return h.checkRoutingTiles(ctx, nil)
	}
}

// checkActivityBackfillStart refuses a start that cannot succeed on this
// process. While map data is being loaded (waiting) only the routing tiles
// count: the missing map data may be what the run waits for.
func (h *Handler) checkActivityBackfillStart(ctx context.Context, kind string, force, waiting bool) error {
	if ready := h.activityBackfillReady(kind, force); ready != nil && !waiting {
		return ready(ctx)
	}
	if kind == backfill.ActivityEnrichmentsJobType {
		return h.checkRoutingTiles(ctx, nil)
	}
	return nil
}

func writeActivityBackfillNotReady(w http.ResponseWriter, r *http.Request, kind string, err error) {
	detail := ""
	switch {
	case errors.Is(err, tasks.ErrNotThisWorker):
		detail = "this API process does not read the installed routing tiles; start the backfill on one that does"
	case errors.Is(err, errNoMapData):
		detail = errNoMapData.Error()
	default:
		slog.Error("activity backfill: checking the map data failed", "job_type", kind, "error", err)
		writeRecomputePlanError(w, r, err)
		return
	}
	httputil.WriteProblem(w, http.StatusServiceUnavailable, "Feature Unavailable", detail, "feature_unavailable", r.URL.Path)
}

// goActivityBackfill runs the backfill of a registered or taken-over row.
func (h *Handler) goActivityBackfill(jobID, kind string, force bool) {
	run := h.runActivityEnrichmentsBackfill
	if kind == backfill.ActivityCountriesJobType {
		run = h.runActivityCountriesBackfill
	}
	h.goLegacyJob(context.Background(), jobID, kind, "", func(ctx context.Context) {
		err := run(ctx, jobID, force)
		if err != nil && ctx.Err() == nil {
			slog.Error("activity backfill failed", "job_type", kind, "job_id", jobID, "error", err)
		}
		h.finishResumedJob(ctx, jobID, err)
	})
}

// resumeActivityBackfill restarts a taken-over backfill. Without force it goes
// on with the activities still missing, with force it starts its list again.
func (h *Handler) resumeActivityBackfill(job database.BackgroundJob) {
	state, err := backfill.ReadJobState(job.Metadata)
	if err != nil || state.Force == nil {
		slog.Warn("resume: activity backfill without its options", "job_id", job.ID, "job_type", job.JobType, "error", err)
		h.failUnresumableJob(job.ID)
		return
	}
	slog.Info("resume: restarting activity backfill", "job_id", job.ID, "job_type", job.JobType, "force", *state.Force)
	h.goActivityBackfill(job.ID, job.JobType, *state.Force)
}

// activityBackfillAge is the age of a backfill for maxResumableJobAge: the
// time since its work began. The wait for map data does not count, since an
// import can take longer than that limit. ok is false for a row without its
// options, which cannot be resumed.
func activityBackfillAge(j tasks.LegacyJob) (age time.Duration, ok bool) {
	state, err := backfill.ReadJobState(j.Metadata)
	switch {
	case err != nil || state.Force == nil:
		return 0, false
	case state.WaitingForMapData:
		return 0, true
	case state.WorkStartedAt != nil:
		return time.Since(*state.WorkStartedAt), true
	}
	return time.Since(j.StartedAt), true
}

func (h *Handler) writeActivityEnrichmentsBackfillError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backfill.ErrBackfillRunning):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
	default:
		slog.Error("activity enrichments backfill preflight failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
	}
}
