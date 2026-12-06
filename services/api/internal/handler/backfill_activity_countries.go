package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/backfill"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// AdminBackfillActivityCountries starts the global activity country backfill:
// missing start/end/location country names and ISO codes are filled from
// local boundary data (never the external geocoding fallback) and visited
// countries are recomputed. The admin middleware performs the role check;
// this handler only requires the authenticated admin ID for job ownership.
//
// POST /api/v1/admin/backfill-activity-countries?dry_run=true&force=true
func (h *Handler) AdminBackfillActivityCountries(w http.ResponseWriter, r *http.Request) {
	adminID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	force := r.URL.Query().Get("force") == "true"
	dryRun := r.URL.Query().Get("dry_run") == "true"

	if err := backfill.CheckActivityCountriesBackfillMutex(r.Context(), h.DB, ""); err != nil {
		h.writeActivityCountriesBackfillError(w, r, err)
		return
	}
	candidates, err := h.DB.CountActivityCountryBackfillCandidates(r.Context(), force)
	if err != nil {
		slog.Error("activity countries backfill: count candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count candidates", r.URL.Path)
		return
	}
	if dryRun {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":     "dry_run",
			"candidates": candidates,
			"force":      force,
		})
		return
	}

	entityName := "Aktivitätsländer"
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(
		r.Context(), adminID, backfill.ActivityCountriesJobType, nil, &entityName, int64(candidates),
	)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Job creation failed", err.Error(), r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	shutdown.Go(jobID, func(ctx context.Context) {
		res, runErr := backfill.RunActivityCountriesBackfill(ctx, h.DB, backfill.ActivityCountriesOptions{
			Force:      force,
			OwnedJobID: jobID,
		})
		if runErr != nil {
			slog.Error("activity countries backfill failed", "job_id", jobID, "error", runErr)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, true, runErr.Error())
			return
		}
		slog.Info("activity countries backfill finished", "job_id", jobID,
			"processed", res.Processed, "changed", res.Changed, "failed", res.Failed)
		_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, false, "")
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status":     "started",
		"job_id":     jobID,
		"candidates": candidates,
		"force":      force,
	})
}

func (h *Handler) writeActivityCountriesBackfillError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backfill.ErrActivityCountriesBackfillRunning):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
	case errors.Is(err, backfill.ErrOSMImportRunning):
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{
			"status": "blocked",
			"reason": "osm_import_running",
		})
	default:
		slog.Error("activity countries backfill preflight failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
	}
}
