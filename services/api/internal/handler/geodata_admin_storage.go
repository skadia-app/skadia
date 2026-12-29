package handler

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// GeodataStorageView is the body of GET /storage: the storage summary and
// whether the existing installation was adopted into areas (false: the
// routes that change areas answer 409 adoption_pending).
type GeodataStorageView struct {
	geodata.StorageSummary
	Adopted bool `json:"adopted"`
}

// GetStorage summarises where the geodata space goes.
// GET /api/v1/admin/geodata/storage
func (g *GeodataHandler) GetStorage(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	if g.InventoryPass != nil {
		// Files copied by hand or left by a killed run appear in the
		// listing; a failed pass leaves the rows as they are.
		if _, err := g.InventoryPass.RunIfDue(ctx); err != nil {
			slog.Warn("geodata: inventory pass failed", "error", err)
		}
	}
	s, err := geodata.Storage(ctx, g.DB, g.Volumes)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	if err := geodata.AnnotateIntermediateRequests(ctx, g.DB, s.Intermediate); err != nil {
		writeGeodataError(w, r, err)
		return
	}
	off, err := geodata.LoadOfflineStorage(ctx, g.DB, g.offlineStorageEnv())
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	s.Offline = &off
	adopted, err := g.adopted(ctx)
	if err != nil {
		writeGeodataError(w, r, fmt.Errorf("read geodata adoption: %w", err))
		return
	}
	httputil.WriteJSON(w, http.StatusOK, GeodataStorageView{StorageSummary: s, Adopted: adopted})
}

// ---------------------------------------------------------------------------
// Cleanup
// ---------------------------------------------------------------------------

// cleanupRequest is the body of POST /cleanup.
type cleanupRequest struct {
	Kind    string   `json:"kind"`
	Cells   []string `json:"cells"`
	Confirm bool     `json:"confirm"`
}

// cleanupRequested is the 202 body of POST /cleanup.
type cleanupRequested struct {
	Requested int `json:"requested"`
}

// Cleanup asks the next reconcile run to delete cells of one kind that no
// area needs. Every cell must be a valid id of the kind, have a row and be
// desired by no area; the run checks again before it deletes.
// POST /api/v1/admin/geodata/cleanup {kind, cells, confirm: true} → 202
// {requested}; 422 confirm_required, cells_required for an empty list, or
// invalid_cell, wrong_kind, no_row, desired with details.cell naming the
// first refused cell; 409 adoption pending.
func (g *GeodataHandler) Cleanup(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req cleanupRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if !req.Confirm {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrConfirmRequired,
			"deleting cells deletes their files; confirm with \"confirm\": true", nil)
		return
	}
	if len(req.Cells) == 0 {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupCellsRequired,
			"cells must name at least one cell", map[string]any{"kind": req.Kind})
		return
	}
	n, err := geodata.RequestCellCleanup(r.Context(), g.DB, geodata.CellKind(req.Kind), req.Cells)
	if ce, ok := errors.AsType[*geodata.CleanupError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ce.Code, ce.Error(),
			map[string]any{"cell": ce.Cell, "kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRun(r.Context())
	httputil.WriteJSON(w, http.StatusAccepted, cleanupRequested{Requested: n})
}

// withdrawCleanupRequest is the body of DELETE /cleanup.
type withdrawCleanupRequest struct {
	Kind  string   `json:"kind"`
	Cells []string `json:"cells"`
}

// cleanupWithdrawn is the 200 body of DELETE /cleanup.
type cleanupWithdrawn struct {
	Withdrawn int `json:"withdrawn"`
}

// WithdrawCleanup takes back cleanup requests of cells of one kind that
// the reconcile run has not carried out yet. Cells without a request are
// skipped.
// DELETE /api/v1/admin/geodata/cleanup {kind, cells} → 200 {withdrawn};
// 422 cells_required for an empty list, invalid_cell or wrong_kind with
// details.cell; 409 adoption pending.
func (g *GeodataHandler) WithdrawCleanup(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req withdrawCleanupRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if len(req.Cells) == 0 {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupCellsRequired,
			"cells must name at least one cell", map[string]any{"kind": req.Kind})
		return
	}
	n, err := geodata.WithdrawCellCleanup(r.Context(), g.DB, geodata.CellKind(req.Kind), req.Cells)
	if ce, ok := errors.AsType[*geodata.CleanupError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ce.Code, ce.Error(),
			map[string]any{"cell": ce.Cell, "kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, cleanupWithdrawn{Withdrawn: n})
}

// cleanupIntermediateRequest is the body of POST /cleanup-intermediate.
// Count and Bytes are what the storage view showed the admin; they go
// together.
type cleanupIntermediateRequest struct {
	Kind    string `json:"kind"`
	Confirm bool   `json:"confirm"`
	Count   *int64 `json:"count"`
	Bytes   *int64 `json:"bytes"`
}

// cleanupIntermediateRequested is the 202 body of POST
// /cleanup-intermediate: the listing the request recorded.
type cleanupIntermediateRequested struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
	Bytes int64  `json:"bytes"`
}

// CleanupIntermediate asks the next reconcile run to delete the
// intermediate files of one kind (source, filtered or dem_source) that are
// listed now. The run deletes only those of them still listed then and
// reports the difference. With count and bytes (what the admin confirmed)
// the current listing must match.
// POST /api/v1/admin/geodata/cleanup-intermediate {kind, confirm: true,
// count?, bytes?} → 202 {kind, count, bytes}; 422 confirm_required,
// wrong_kind with details.kind for a kind that cannot be deleted,
// nothing_to_delete; 409 listing_changed with details {kind, count, bytes}
// of the current listing, adoption pending; 400 count without bytes or
// the other way round.
func (g *GeodataHandler) CleanupIntermediate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req cleanupIntermediateRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if !req.Confirm {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrConfirmRequired,
			"deleting intermediate files cannot be undone; confirm with \"confirm\": true", nil)
		return
	}
	if (req.Count == nil) != (req.Bytes == nil) {
		writeGeodataInvalid(w, "count and bytes go together")
		return
	}
	var confirmed *geodata.IntermediateListing
	if req.Count != nil {
		confirmed = &geodata.IntermediateListing{Count: *req.Count, Bytes: *req.Bytes}
	}
	got, err := geodata.RequestIntermediateCleanup(r.Context(), g.DB, g.Volumes.Dirs, req.Kind, confirmed)
	if errors.Is(err, geodata.ErrUnknownIntermediate) {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupWrongKind, publicerr.Text(err),
			map[string]any{"kind": req.Kind})
		return
	}
	if le, ok := errors.AsType[*geodata.IntermediateListingError](err); ok {
		status := http.StatusConflict
		if le.Code == geodata.CleanupNothingToDelete {
			status = http.StatusUnprocessableEntity
		}
		httputil.WriteMachineError(w, status, le.Code, le.Error(),
			map[string]any{"kind": le.Kind, "count": le.Current.Count, "bytes": le.Current.Bytes})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRun(r.Context())
	httputil.WriteJSON(w, http.StatusAccepted, cleanupIntermediateRequested{Kind: req.Kind, Count: got.Count, Bytes: got.Bytes})
}

// withdrawIntermediateRequest is the body of DELETE /cleanup-intermediate.
type withdrawIntermediateRequest struct {
	Kind string `json:"kind"`
}

// intermediateWithdrawn is the 200 body of DELETE /cleanup-intermediate.
type intermediateWithdrawn struct {
	Kind      string `json:"kind"`
	Withdrawn bool   `json:"withdrawn"`
}

// WithdrawCleanupIntermediate takes back the pending request to delete an
// intermediate kind.
// DELETE /api/v1/admin/geodata/cleanup-intermediate {kind} → 200 {kind,
// withdrawn} (false: there was no request); 422 wrong_kind with
// details.kind; 409 adoption pending.
func (g *GeodataHandler) WithdrawCleanupIntermediate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req withdrawIntermediateRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	ok, err := geodata.WithdrawIntermediateCleanup(r.Context(), g.DB, req.Kind)
	if errors.Is(err, geodata.ErrUnknownIntermediate) {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupWrongKind, publicerr.Text(err),
			map[string]any{"kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, intermediateWithdrawn{Kind: req.Kind, Withdrawn: ok})
}
