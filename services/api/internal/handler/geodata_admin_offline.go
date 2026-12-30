package handler

import (
	"errors"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// offlineUpdateRequest is the body of POST /offline/update.
type offlineUpdateRequest struct {
	// DryRun sizes the move without starting it.
	DryRun bool `json:"dry_run"`
}

// OfflineRunView is the answer of a requested offline map run.
type OfflineRunView struct {
	// Status is tasks.StatusRequested or tasks.StatusQueuedAfterCurrent.
	Status string `json:"status"`
}

// writeOfflineError maps the errors of the offline map actions.
func writeOfflineError(w http.ResponseWriter, r *http.Request, err error) {
	if ue, ok := errors.AsType[*geodata.OfflineUpstreamError](err); ok {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodata.CodeOfflineUpstreamUnavailable,
			"the upstream build host could not be read", map[string]any{"reason": ue.Reason})
		return
	}
	if mm, ok := errors.AsType[*offlinemap.SchemaMismatchError](err); ok {
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineSchemaMismatch,
			"the newest build has a tile schema this version does not render",
			map[string]any{"schema": mm.Version.Raw, "supported_major": mm.Supported})
		return
	}
	switch {
	case errors.Is(err, geodata.ErrOfflineNothingDesired):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineNothingDesired,
			"no area has the offline map", nil)
	case errors.Is(err, geodata.ErrOfflineNothingFailed):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineNothingFailed,
			"no cell of the offline map failed", nil)
	default:
		if _, ok := tasks.AsError(err); ok {
			writeTasksError(w, r, err)
			return
		}
		writeGeodataError(w, r, err)
	}
}

// OfflineUpdate moves the whole offline map to the newest build (the newest
// served Monday build while one is served), or with dry_run sizes that move
// without starting it.
// Without dry_run the move is requested only when it can start (the
// target build resolves, is served and has the supported tile schema); a
// move that cannot start answers as the dry run would and stores nothing.
// POST /api/v1/admin/geodata/offline/update {} → 202 {status};
// {"dry_run": true} → 200 {to_build, cells, bytes}; 409
// offline_nothing_desired; 503 offline_upstream_unavailable {reason}, 409
// offline_schema_mismatch {schema, supported_major}.
func (g *GeodataHandler) OfflineUpdate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req offlineUpdateRequest
	if !decodeGeodataBody(w, r, &req, true) {
		return
	}
	ctx := r.Context()
	if req.DryRun {
		est, err := geodata.EstimateOfflineMove(ctx, g.DB, g.Offline.Upstream)
		if err != nil {
			writeOfflineError(w, r, err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, est)
		return
	}
	if err := geodata.RequestOfflineMove(ctx, g.DB, g.Offline.Upstream); err != nil {
		writeOfflineError(w, r, err)
		return
	}
	res, err := g.requestOfflineRun(ctx, tasks.Manual)
	if err != nil {
		// The request is stored: the next scheduled run starts the move.
		writeOfflineError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, OfflineRunView{Status: res.Status})
}

// OfflineRetry retries the failed cells of the offline map ("Erneut
// versuchen"): it clears the errors of every cell no run holds
// (geodata.RetryOfflineCells) and requests a manual run.
// POST /api/v1/admin/geodata/offline/retry {} → 202 {status}; 409
// offline_nothing_failed.
func (g *GeodataHandler) OfflineRetry(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req struct{}
	if !decodeGeodataBody(w, r, &req, true) {
		return
	}
	ctx := r.Context()
	if err := geodata.RetryOfflineCells(ctx, g.DB); err != nil {
		writeOfflineError(w, r, err)
		return
	}
	res, err := g.requestOfflineRun(ctx, tasks.Manual)
	if err != nil {
		writeOfflineError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, OfflineRunView{Status: res.Status})
}
