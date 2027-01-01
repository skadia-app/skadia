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
)

// AdminBackfillActivityCountries starts the global activity country backfill:
// missing start/end/location country names and ISO codes are filled from
// local boundary data (never the external geocoding fallback) and visited
// countries are recomputed. The admin middleware performs the role check;
// this handler only requires the authenticated admin ID for job ownership.
// While map data is being loaded the started job waits
// (startActivityBackfill).
//
// POST /api/v1/admin/backfill-activity-countries?dry_run=true&force=true
func (h *Handler) AdminBackfillActivityCountries(w http.ResponseWriter, r *http.Request) {
	adminID, force, ok := h.activityBackfillRequest(w, r)
	if !ok {
		return
	}
	if err := backfill.CheckActivityCountriesBackfillMutex(r.Context(), h.DB, ""); err != nil {
		h.writeActivityCountriesBackfillError(w, r, err)
		return
	}
	candidates, err := h.DB.CountActivityCountryBackfillCandidates(dbaccount.System(r.Context(), dbaccount.Upkeep), force)
	if err != nil {
		slog.Error("activity countries backfill: count candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count candidates", r.URL.Path)
		return
	}
	h.startActivityBackfill(w, r, adminID, backfill.ActivityCountriesJobType, "Aktivitätsländer", candidates, force)
}

func (h *Handler) runActivityCountriesBackfill(ctx context.Context, jobID string, force bool) error {
	res, err := backfill.RunActivityCountriesBackfill(ctx, h.DB, backfill.ActivityCountriesOptions{
		Force: force, OwnedJobID: jobID, Ready: h.activityBackfillReady(backfill.ActivityCountriesJobType, force),
	})
	if err == nil {
		slog.Info("activity countries backfill finished", "job_id", jobID,
			"processed", res.Processed, "changed", res.Changed, "failed", res.Failed)
	}
	return err
}

func (h *Handler) writeActivityCountriesBackfillError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backfill.ErrActivityCountriesBackfillRunning):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
	default:
		slog.Error("activity countries backfill preflight failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
	}
}
