package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/backfill"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// AdminBackfillActivityEnrichments starts the global activity track enrichment backfill.
// The admin middleware performs the role check; this handler only requires the
// authenticated admin ID for background job ownership.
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
	var graphReader routing.GraphReader
	if h.GraphManager != nil {
		graphReader = h.GraphManager.Reader()
	}
	h.startActivityBackfill(w, r, adminID, backfill.ActivityEnrichmentsJobType, "Track-Anreicherungen", candidates, force, func(ctx context.Context, jobID string) error {
		opts.OwnedJobID = jobID
		return backfill.RunActivityEnrichmentsBackfill(ctx, h.DB, graphReader, opts)
	})
}

func (h *Handler) activityBackfillRequest(w http.ResponseWriter, r *http.Request) (adminID string, force, ok bool) {
	adminID, ok = httputil.RequireUserID(w, r)
	if !ok || !h.requireAdminWork(w, r) {
		return "", false, false
	}
	return adminID, r.URL.Query().Get("force") == "true", true
}

func (h *Handler) startActivityBackfill(w http.ResponseWriter, r *http.Request, adminID, kind, name string, candidates int, force bool, run func(context.Context, string) error) {
	reply := map[string]any{"status": "dry_run", "candidates": candidates, "force": force}
	if r.URL.Query().Get("dry_run") == "true" {
		httputil.WriteJSON(w, http.StatusOK, reply)
		return
	}
	jobID, created, err := h.registerJobGuarded(dbaccount.System(r.Context(), dbaccount.Jobs), adminID, kind, nil, &name, int64(candidates))
	if !jobRegistered(w, r, created, err) {
		return
	}
	h.goLocalJob(context.Background(), jobID, jobID, kind, "", func(ctx context.Context) {
		err := run(ctx, jobID)
		var message string
		if err != nil {
			slog.Error("activity backfill failed", "job_type", kind, "job_id", jobID, "error", err)
			message = publicerr.Text(err)
		}
		_ = h.DB.CompleteBackgroundJob(dbaccount.System(context.Background(), dbaccount.Jobs), jobID, err != nil, message)
	})
	reply["status"] = "started"
	reply["job_id"] = jobID
	httputil.WriteJSON(w, http.StatusAccepted, reply)
}

func (h *Handler) writeActivityEnrichmentsBackfillError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backfill.ErrBackfillRunning):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
	case errors.Is(err, backfill.ErrTileBuildRunning):
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{
			"status": "blocked",
			"reason": "tile_build_running",
		})
	default:
		slog.Error("activity enrichments backfill preflight failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
	}
}
