package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/fileutil"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Deleting data no area needs. An admin asks for it through the API, which
// only records the request in a table (the cell's cleanup_requested_at, or a
// server_settings key per intermediate kind); the reconcile run deletes in
// its cleanup phase, while it holds the geodata resource so that no step
// writes or reads the files at the same time. Paths are always built from
// parsed cell components or from directory listings matched against fixed
// patterns, never from caller-supplied names, and are verified to stay inside
// their base directory.

// Codes of a CleanupError (the 422 body of the cleanup request).
const (
	CleanupInvalidCell = "invalid_cell" // the id matches the pattern of no grid kind
	CleanupWrongKind   = "wrong_kind"   // unknown kind, a kind without files, or an id of another kind
	CleanupNoRow       = "no_row"       // no geo_artifacts row for the cell
	CleanupDesired     = "desired"      // an area needs the cell
	// CleanupCellsRequired: the request names no cell (the API checks this
	// before ValidateCleanup, which accepts an empty list).
	CleanupCellsRequired = "cells_required"
)

// CleanupError rejects a cleanup request; it names the first cell that
// failed and why.
type CleanupError struct {
	Cell string
	Code string
}

func (e *CleanupError) Error() string {
	return fmt.Sprintf("geodata: cleanup of cell %q refused: %s", e.Cell, e.Code)
}

// Messages the cleanup phase reports in the run. When both apply, the kept
// message is reported last and stays on the run. Params are made for a
// translated text: kinds come as codes with the i18n key of their label
// (kind_key), counts as count (for plural forms), and the error of the
// operating system as detail, which belongs beside the text, not into it.
const (
	// MessageCleanupSkippedDesired: cells that became desired after the
	// request; their request was taken back. Params: cells (kind/cell, comma
	// separated), count.
	MessageCleanupSkippedDesired = "geodata.cleanup.skipped_desired"
	// MessageCleanupFilesKept: cells whose files could not be deleted; their
	// row and request stay for the next run. Params: cells, count, detail
	// (the first error).
	MessageCleanupFilesKept = "geodata.cleanup.files_kept"
	// MessageCleanupIntermediateKept: an intermediate kind that could not be
	// deleted completely. Params: kind, kind_key (IntermediateLabelKey),
	// count (files left; 0 when the directory is not available), detail.
	MessageCleanupIntermediateKept = "geodata.cleanup.intermediate_kept"
	// MessageCleanupIntermediateChanged: the files of an intermediate kind
	// differed from what the admin confirmed. Only confirmed files were
	// deleted; the request was carried out. Params: kind, kind_key, count
	// (files kept because nobody confirmed them), bytes (their size), gone
	// (confirmed files no longer listed, e.g. a source an area uses again).
	MessageCleanupIntermediateChanged = "geodata.cleanup.intermediate_changed"
)

// IntermediateLabelKey returns the i18n key of the label of an intermediate
// kind, for message params.
func IntermediateLabelKey(kind string) string {
	return "geodata.cleanup.intermediate." + kind + ".label"
}

// cleanupCellKinds are the kinds whose cells can be deleted: the grids with
// files of their own (routing_landmarks has none; its data lives inside the
// routing tiles).
var cleanupCellKinds = []CellKind{KindDEMCell, KindBRouterSegment, KindRoutingTile, KindCoverageTile}

// ValidateCleanup checks a request to delete cells of kind: every id must
// have the canonical form of the kind (ParseCell), every cell an existing
// geo_artifacts row, and no area may desire it (DesiredCells over the
// current areas). The checks run in this order over all cells; the result is
// a *CleanupError naming the first cell that failed, or an error of the
// database. Duplicates are allowed; an empty list is valid and asks for
// nothing.
func ValidateCleanup(ctx context.Context, q Querier, kind CellKind, cells []string) error {
	cells = uniqueCells(cells)
	if len(cells) == 0 {
		return nil
	}
	if !slices.Contains(cleanupCellKinds, kind) {
		return &CleanupError{Cell: cells[0], Code: CleanupWrongKind}
	}
	for _, id := range cells {
		if _, err := ParseCell(kind, id); err != nil {
			code := CleanupInvalidCell
			if cellOfOtherKind(kind, id) {
				code = CleanupWrongKind
			}
			return &CleanupError{Cell: id, Code: code}
		}
	}
	rows, err := ListArtifacts(ctx, q, kind, cells)
	if err != nil {
		return err
	}
	for _, id := range cells {
		if _, ok := rows[id]; !ok {
			return &CleanupError{Cell: id, Code: CleanupNoRow}
		}
	}
	areas, err := ListAreas(ctx, q)
	if err != nil {
		return err
	}
	desired := DesiredCells(areas, kind)
	for _, id := range cells {
		if _, ok := desired[id]; ok {
			return &CleanupError{Cell: id, Code: CleanupDesired}
		}
	}
	return nil
}

// RequestCellCleanup validates a cleanup request (ValidateCleanup) and marks
// the cells (RequestCleanup) in one transaction. It returns the rows marked.
// The caller then requests a reconcile run.
func RequestCellCleanup(ctx context.Context, db DB, kind CellKind, cells []string) (int, error) {
	cells = uniqueCells(cells)
	if len(cells) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ValidateCleanup(ctx, tx, kind, cells); err != nil {
		return 0, err
	}
	n, err := RequestCleanup(ctx, tx, kind, cells)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// WithdrawCellCleanup takes back the cleanup requests of cells of kind and
// returns how many requests it took back. Every id must have the canonical
// form of a grid kind with files (else a *CleanupError invalid_cell or
// wrong_kind, as for a request); a cell without a row or without a request
// is skipped. An empty list asks for nothing.
func WithdrawCellCleanup(ctx context.Context, q Querier, kind CellKind, cells []string) (int, error) {
	cells = uniqueCells(cells)
	if len(cells) == 0 {
		return 0, nil
	}
	if !slices.Contains(cleanupCellKinds, kind) {
		return 0, &CleanupError{Cell: cells[0], Code: CleanupWrongKind}
	}
	for _, id := range cells {
		if _, err := ParseCell(kind, id); err != nil {
			code := CleanupInvalidCell
			if cellOfOtherKind(kind, id) {
				code = CleanupWrongKind
			}
			return 0, &CleanupError{Cell: id, Code: code}
		}
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_artifacts SET cleanup_requested_at = NULL, updated_at = now()
		 WHERE kind = $1 AND cell = ANY($2::text[]) AND cleanup_requested_at IS NOT NULL`,
		string(kind), cells)
	if err != nil {
		return 0, fmt.Errorf("withdraw cleanup of %s cells: %w", kind, err)
	}
	return int(tag.RowsAffected()), nil
}

// ClearDesiredCleanupRequests takes back the cleanup request of every cell
// an area desires now (DesiredCells over the current areas) and returns how
// many it took back. Call it in the transaction that adds an area or
// changes what it desires: a request is about a cell no area needed, and a
// cell that is needed again must not be deleted on that old request when it
// later falls out of use again.
func ClearDesiredCleanupRequests(ctx context.Context, q Querier) (int, error) {
	flagged, err := flaggedCells(ctx, q)
	if err != nil || len(flagged) == 0 {
		return 0, err
	}
	areas, err := ListAreas(ctx, q)
	if err != nil {
		return 0, err
	}
	desired := map[CellKind]map[string][]string{}
	byKind := map[CellKind][]string{}
	for _, f := range flagged {
		d, ok := desired[f.kind]
		if !ok {
			d = DesiredCells(areas, f.kind)
			desired[f.kind] = d
		}
		if _, ok := d[f.cell]; ok {
			byKind[f.kind] = append(byKind[f.kind], f.cell)
		}
	}
	n := 0
	for kind, cells := range byKind {
		if _, err := q.Exec(ctx, `
			UPDATE geo_artifacts SET cleanup_requested_at = NULL, updated_at = now()
			 WHERE kind = $1 AND cell = ANY($2::text[])`, string(kind), cells); err != nil {
			return n, fmt.Errorf("clear cleanup request of desired %s cells: %w", kind, err)
		}
		n += len(cells)
		slog.Info("geodata: cleanup request of cells an area needs again taken back", "kind", kind, "cells", len(cells))
	}
	return n, nil
}

func uniqueCells(cells []string) []string {
	out := make([]string, 0, len(cells))
	for _, c := range cells {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// cellOfOtherKind reports whether id is a valid cell of a grid kind other
// than kind.
func cellOfOtherKind(kind CellKind, id string) bool {
	for _, k := range cleanupCellKinds {
		if k != kind {
			if _, err := ParseCell(k, id); err == nil {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// The cleanup phase
// ---------------------------------------------------------------------------

// Cleanup deletes what admins asked to delete: flagged cells and requested
// intermediate kinds. It runs as a phase of the reconcile run, after the
// areas.
type Cleanup struct {
	DB   Querier
	Dirs Dirs
	// Reload runs the reload hooks of one kind on this process after cells
	// of that kind were deleted; nil: none (other processes follow the
	// geodata version the run bumps).
	Reload func(ctx context.Context, kind ReloadKind) error
}

// cellReloadKind maps a grid kind to the readers that hold its files.
// Segments are read by the routing engine service from disk; nothing to
// reload here.
var cellReloadKind = map[CellKind]ReloadKind{
	KindDEMCell:      ReloadElevation,
	KindCoverageTile: ReloadCoverage,
	KindRoutingTile:  ReloadRouting,
}

// Phase is the cleanup phase of the reconcile run (a RunPhase): it deletes
// the flagged cells and then the requested intermediate kinds, with the disk
// guard paused (it only frees space). Each flagged cell is checked again
// against the current areas right before its files are deleted; a cell that
// became desired is kept, its request taken back and reported. Files that
// cannot be deleted are reported; their cell keeps its row and request for
// the next run. The kinds whose files were deleted are set in wrote (when
// not nil). It returns whether anything was deleted; an error only for a
// failure of the database.
func (c *Cleanup) Phase(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	flagged, err := flaggedCells(ctx, c.DB)
	if err != nil {
		return false, err
	}
	kinds, err := RequestedIntermediate(ctx, c.DB)
	if err != nil {
		return false, err
	}
	if len(flagged) == 0 && len(kinds) == 0 {
		return false, nil
	}
	// Its own unit: the phase does not run on the clock of the last area.
	rep.BeginUnit(PhaseCleanup, 0)
	rep.PauseDiskGuard(true)
	defer rep.PauseDiskGuard(false)

	deletedKinds, err := c.cleanupCells(ctx, rep, flagged)
	deleted := len(deletedKinds) > 0
	for _, k := range deletedKinds {
		if wrote != nil {
			wrote[k] = true
		}
	}
	if err != nil {
		return deleted, err
	}
	n, err := c.cleanupRequestedIntermediate(ctx, rep, kinds)
	return deleted || n > 0, err
}

// Phases the cleanup phase reports (the run's unit and progress phase).
const (
	PhaseCleanup             = "cleanup"
	PhaseCleanupIntermediate = "cleanup_intermediate"
)

type flaggedCell struct {
	kind CellKind
	cell string
}

// flaggedCells returns the cells with a cleanup request, by kind and cell.
func flaggedCells(ctx context.Context, q Querier) ([]flaggedCell, error) {
	rows, err := q.Query(ctx, `
		SELECT kind, cell FROM geo_artifacts WHERE cleanup_requested_at IS NOT NULL ORDER BY kind, cell`)
	if err != nil {
		return nil, fmt.Errorf("list cells to delete: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (flaggedCell, error) {
		var (
			f    flaggedCell
			kind string
		)
		err := r.Scan(&kind, &f.cell)
		f.kind = CellKind(kind)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("list cells to delete: %w", err)
	}
	return out, nil
}

// cleanupCells deletes the flagged cells and returns the kinds of which
// cells were deleted.
func (c *Cleanup) cleanupCells(ctx context.Context, rep tasks.Reporter, flagged []flaggedCell) ([]CellKind, error) {
	if len(flagged) == 0 {
		return nil, nil
	}
	rep.SetPhase(PhaseCleanup)
	rep.SetTotal(int64(len(flagged)))
	var (
		deleted  []CellKind
		skipped  []string
		kept     []string
		firstErr error
		freed    int64
	)
	keep := func(f flaggedCell, err error) {
		slog.Warn("geodata: cell not deleted", "kind", f.kind, "cell", f.cell, "error", err)
		kept = append(kept, string(f.kind)+"/"+f.cell)
		if firstErr == nil {
			firstErr = err
		}
	}
	for i, f := range flagged {
		if ctx.Err() != nil {
			break
		}
		rep.SetProgress(int64(i))
		cell, perr := ParseCell(f.kind, f.cell)
		if perr != nil || !slices.Contains(cleanupCellKinds, f.kind) {
			// Not deletable as a cell (the request checks this; a row of
			// another writer could carry it): take the request back.
			slog.Warn("geodata: cleanup request of a cell without own files dropped", "kind", f.kind, "cell", f.cell)
			if err := clearCleanupRaw(ctx, c.DB, f.kind, f.cell); err != nil {
				return deleted, err
			}
			continue
		}
		// Check again right before deleting: an area added since the request
		// needs the cell now.
		areas, err := ListAreas(ctx, c.DB)
		if err != nil {
			return deleted, err
		}
		if _, ok := DesiredCells(areas, f.kind)[f.cell]; ok {
			if err := ClearCleanupRequest(ctx, c.DB, f.kind, []string{f.cell}); err != nil {
				return deleted, err
			}
			slog.Info("geodata: cell to delete is desired again, kept", "kind", f.kind, "cell", f.cell)
			skipped = append(skipped, string(f.kind)+"/"+f.cell)
			continue
		}
		dir, ok := c.Dirs.KindDir(f.kind)
		if !ok {
			keep(f, errors.New("data directory not configured"))
			continue
		}
		exists, err := kindDirExists(f.kind, dir)
		if err == nil && !exists {
			// A missing mount looks like missing files: never take it for a
			// deleted cell.
			err = errors.New("data directory missing")
		}
		if err != nil {
			keep(f, err)
			continue
		}
		n, err := deleteCellFiles(ctx, dir, cell)
		freed += n
		if err != nil {
			keep(f, err)
			continue
		}
		rctx, cancel := recordContext(ctx)
		_, err = DeleteArtifactRow(rctx, c.DB, f.kind, f.cell)
		cancel()
		if err != nil {
			return deleted, err
		}
		slog.Info("geodata: cell deleted", "kind", f.kind, "cell", f.cell, "freed_bytes", n)
		if !slices.Contains(deleted, f.kind) {
			deleted = append(deleted, f.kind)
		}
	}
	rep.SetProgress(int64(len(flagged)))
	if len(deleted) > 0 {
		slog.Info("geodata: cleanup deleted cells", "kinds", deleted, "freed_bytes", freed)
		rctx, cancel := recordContext(ctx)
		for _, k := range deleted {
			if rk, ok := cellReloadKind[k]; ok && c.Reload != nil {
				if err := c.Reload(rctx, rk); err != nil {
					slog.Warn("geodata: reload after cleanup failed", "kind", rk, "error", err)
				}
			}
		}
		cancel()
	}
	if len(skipped) > 0 {
		rep.SetMessage(MessageCleanupSkippedDesired, map[string]any{"cells": strings.Join(skipped, ", "), "count": len(skipped)})
	}
	if len(kept) > 0 {
		rep.SetMessage(MessageCleanupFilesKept, map[string]any{"cells": strings.Join(kept, ", "), "count": len(kept), "detail": firstErr.Error()})
	}
	return deleted, nil
}

// clearCleanupRaw takes back the request of a row whose id or kind is not
// deletable (ClearCleanupRequest validates the id and would refuse it).
func clearCleanupRaw(ctx context.Context, q Querier, kind CellKind, cell string) error {
	if _, err := q.Exec(ctx, `UPDATE geo_artifacts SET cleanup_requested_at = NULL, updated_at = now()
		WHERE kind = $1 AND cell = $2`, string(kind), cell); err != nil {
		return fmt.Errorf("clear cleanup request of %s/%s: %w", kind, cell, err)
	}
	return nil
}

// cellFiles returns the files of a cell below its kind's directory dir:
// for an elevation cell the HGT file and its metadata sidecar, for a routing
// tile and a segment the file and the temporary files of interrupted
// writes, for a coverage cell the file in every layer directory (the internal
// inputs beside the layers included). Names come from the parsed cell.
func cellFiles(dir string, c Cell) ([]string, error) {
	name, ok := c.FileName()
	if !ok {
		return nil, fmt.Errorf("%s has no files of its own", c.Kind)
	}
	switch c.Kind {
	case KindDEMCell:
		return []string{filepath.Join(dir, name), filepath.Join(dir, name+".aux.xml")}, nil
	case KindRoutingTile:
		return []string{filepath.Join(dir, name), filepath.Join(dir, name+".tmp")}, nil
	case KindBRouterSegment:
		// Every download has a temporary name of its own; earlier versions
		// used the first pattern.
		out := []string{filepath.Join(dir, name), filepath.Join(dir, name+".tmp")}
		temps, err := filepath.Glob(filepath.Join(dir, c.ID()+".*.rd5.tmp"))
		if err != nil {
			return nil, err
		}
		return append(out, temps...), nil
	case KindCoverageTile:
		layers, err := coverageLayerDirs(dir)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(layers))
		for _, l := range layers {
			out = append(out, filepath.Join(dir, l, name))
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s has no files of its own", c.Kind)
}

// deleteCellFiles deletes the files of cell below dir and returns the bytes
// freed. Every path must stay inside dir (filepath.Rel), directories between
// dir and the file must be real directories (no symbolic link leads out),
// and only regular files are removed. Missing files are fine. Failures are
// joined; the other files are still deleted. A segment is removed under the
// lock of its tile (osm.RemoveSegment).
func deleteCellFiles(ctx context.Context, dir string, c Cell) (int64, error) {
	paths, err := cellFiles(dir, c)
	if err != nil {
		return 0, err
	}
	base := filepath.Clean(dir)
	var (
		freed int64
		errs  []error
	)
	for _, p := range paths {
		if c.Kind == KindBRouterSegment && filepath.Base(p) == c.ID()+".rd5" {
			n, _, err := osm.RemoveSegment(ctx, base, c.ID(), 0)
			freed += n
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		n, err := removeInside(base, p)
		freed += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return freed, errors.Join(errs...)
}

// removeInside removes the regular file p, which must lie below base. Each
// directory between base and p must be a real directory. A missing file (or
// a missing directory on the way) is not an error. It returns the bytes
// freed.
func removeInside(base, p string) (int64, error) {
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return 0, fmt.Errorf("%s: outside the data directory", p)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := base
	for _, d := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, d)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if !fi.IsDir() {
			return 0, fmt.Errorf("%s: not a directory", rel)
		}
	}
	return fileutil.RemoveRegular(p, rel)
}

// ---------------------------------------------------------------------------
// Intermediate files
// ---------------------------------------------------------------------------

// CleanupKinds are the intermediate kinds CleanupIntermediate accepts.
// They are the Deletable kinds of AllIntermediateKinds.
var CleanupKinds = []string{string(IntermediateSource), string(IntermediateFiltered), string(IntermediateDEMSource)}

// ErrUnknownIntermediate rejects a kind that is not in CleanupKinds.
var ErrUnknownIntermediate = errors.New("geodata: unknown intermediate kind")

// intermediateRequestPrefix starts the server_settings key that records a
// request to delete an intermediate kind (the key ends with the kind; the
// value is an intermediateRequest as JSON). Not a registered setting.
const intermediateRequestPrefix = "geodata.cleanup_intermediate."

// Codes of a refused intermediate cleanup request.
const (
	// CleanupListingChanged: the files of the kind are not those the admin
	// confirmed (count or bytes differ); the current listing is in the
	// error.
	CleanupListingChanged = "listing_changed"
	// CleanupNothingToDelete: the kind has no files.
	CleanupNothingToDelete = "nothing_to_delete"
)

// IntermediateListing counts the files of an intermediate kind: what the
// storage view showed an admin, and what a request confirmed.
type IntermediateListing struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

// IntermediateListingError refuses a request to delete an intermediate
// kind: Code is CleanupListingChanged or CleanupNothingToDelete; Current is
// what the kind holds now.
type IntermediateListingError struct {
	Kind    string
	Code    string
	Current IntermediateListing
}

func (e *IntermediateListingError) Error() string {
	return fmt.Sprintf("geodata: cleanup of %s files refused: %s (now %d files, %d bytes)",
		e.Kind, e.Code, e.Current.Count, e.Current.Bytes)
}

// intermediateRequest is the stored request: the files listed when the
// admin confirmed it. The cleanup phase deletes only those of them that are
// still listed.
type intermediateRequest struct {
	RequestedAt time.Time `json:"requested_at"`
	Count       int64     `json:"count"`
	Bytes       int64     `json:"bytes"`
	// Files are the base names; every file of a deletable kind lies
	// directly inside the kind's directory (intermediateDir).
	Files []string `json:"files"`
}

// IntermediateRequest is a pending request to delete an intermediate kind,
// as the storage view shows it.
type IntermediateRequest struct {
	RequestedAt time.Time `json:"requested_at"`
	// Count and Bytes are the files the request confirmed.
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

// parseIntermediateRequest reads a stored request. A value that is no
// request object (an older format) is a request that confirmed no file:
// the phase then deletes nothing and reports the files it kept.
func parseIntermediateRequest(value string) intermediateRequest {
	var r intermediateRequest
	if err := json.Unmarshal([]byte(value), &r); err == nil {
		return r
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return intermediateRequest{RequestedAt: t}
	}
	return intermediateRequest{}
}

// RequestIntermediateCleanup records a request to delete the files of an
// intermediate kind that d holds now (ListIntermediate over the current
// areas); the cleanup phase of the next reconcile run deletes those of them
// that are still listed then. With confirmed (what the admin saw) the
// current listing must have the same count and bytes, else an
// *IntermediateListingError CleanupListingChanged; a kind without files is
// refused with CleanupNothingToDelete. A new request replaces an earlier
// one. It returns the listing recorded. The caller then requests a
// reconcile run.
func RequestIntermediateCleanup(ctx context.Context, q Querier, d Dirs, kind string,
	confirmed *IntermediateListing) (IntermediateListing, error) {
	if !slices.Contains(CleanupKinds, kind) {
		return IntermediateListing{}, fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	areas, err := ListAreas(ctx, q)
	if err != nil {
		return IntermediateListing{}, err
	}
	req := intermediateRequest{RequestedAt: time.Now().UTC(), Files: []string{}}
	for _, f := range ListIntermediate(d, areas)[IntermediateKind(kind)] {
		req.Count++
		req.Bytes += f.Bytes
		req.Files = append(req.Files, filepath.Base(f.Path))
	}
	cur := IntermediateListing{Count: req.Count, Bytes: req.Bytes}
	if confirmed != nil && *confirmed != cur {
		return cur, &IntermediateListingError{Kind: kind, Code: CleanupListingChanged, Current: cur}
	}
	if cur.Count == 0 {
		return cur, &IntermediateListingError{Kind: kind, Code: CleanupNothingToDelete, Current: cur}
	}
	value, err := json.Marshal(req)
	if err != nil {
		return cur, err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		intermediateRequestPrefix+kind, string(value)); err != nil {
		return cur, fmt.Errorf("request cleanup of %s files: %w", kind, err)
	}
	return cur, nil
}

// WithdrawIntermediateCleanup takes back the pending request to delete an
// intermediate kind; false when there was none.
func WithdrawIntermediateCleanup(ctx context.Context, q Querier, kind string) (bool, error) {
	if !slices.Contains(CleanupKinds, kind) {
		return false, fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	tag, err := q.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, intermediateRequestPrefix+kind)
	if err != nil {
		return false, fmt.Errorf("withdraw cleanup of %s files: %w", kind, err)
	}
	return tag.RowsAffected() > 0, nil
}

// RequestedIntermediate returns the intermediate kinds with a pending
// request, in the order of CleanupKinds.
func RequestedIntermediate(ctx context.Context, q Querier) ([]string, error) {
	reqs, err := intermediateRequests(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range CleanupKinds {
		if _, ok := reqs[k]; ok {
			out = append(out, k)
		}
	}
	return out, nil
}

// intermediateRequests reads the pending requests by kind.
func intermediateRequests(ctx context.Context, q Querier) (map[string]intermediateRequest, error) {
	rows, err := q.Query(ctx, `SELECT key, value FROM server_settings WHERE starts_with(key, $1)`, intermediateRequestPrefix)
	if err != nil {
		return nil, fmt.Errorf("list intermediate cleanup requests: %w", err)
	}
	out := map[string]intermediateRequest{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list intermediate cleanup requests: %w", err)
		}
		if kind := strings.TrimPrefix(key, intermediateRequestPrefix); slices.Contains(CleanupKinds, kind) {
			out[kind] = parseIntermediateRequest(value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list intermediate cleanup requests: %w", err)
	}
	return out, nil
}

// AnnotateIntermediateRequests sets CleanupRequest on the entries of the
// storage summary whose kind has a pending request.
func AnnotateIntermediateRequests(ctx context.Context, q Querier, entries []StorageIntermediate) error {
	reqs, err := intermediateRequests(ctx, q)
	if err != nil {
		return err
	}
	for i := range entries {
		if r, ok := reqs[string(entries[i].Kind)]; ok {
			entries[i].CleanupRequest = &IntermediateRequest{RequestedAt: r.RequestedAt, Count: r.Count, Bytes: r.Bytes}
		}
	}
	return nil
}

// cleanupRequestedIntermediate deletes the confirmed files of the
// requested intermediate kinds and returns the number of files removed. A
// request is taken back when its confirmed files were handled completely;
// otherwise it stays for the next run. Files nobody confirmed are kept and
// reported.
func (c *Cleanup) cleanupRequestedIntermediate(ctx context.Context, rep tasks.Reporter, kinds []string) (int, error) {
	reqs, err := intermediateRequests(ctx, c.DB)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, kind := range kinds {
		if ctx.Err() != nil {
			break
		}
		rep.SetPhase(PhaseCleanupIntermediate)
		res, err := c.CleanupIntermediate(ctx, kind, reqs[kind].Files)
		removed += res.Files
		if res.Unconfirmed > 0 || res.Gone > 0 {
			rep.SetMessage(MessageCleanupIntermediateChanged, map[string]any{
				"kind": kind, "kind_key": IntermediateLabelKey(kind), "count": res.Unconfirmed,
				"bytes": res.UnconfirmedBytes, "gone": res.Gone,
			})
		}
		if err != nil {
			slog.Warn("geodata: intermediate files not deleted", "kind", kind, "error", err)
			rep.SetMessage(MessageCleanupIntermediateKept, map[string]any{
				"kind": kind, "kind_key": IntermediateLabelKey(kind), "count": res.Left, "detail": err.Error(),
			})
			if ctx.Err() != nil || !res.Done {
				continue
			}
		}
		rctx, cancel := recordContext(ctx)
		_, err = c.DB.Exec(rctx, `DELETE FROM server_settings WHERE key = $1`, intermediateRequestPrefix+kind)
		cancel()
		if err != nil {
			return removed, fmt.Errorf("clear cleanup request of %s files: %w", kind, err)
		}
	}
	return removed, nil
}

// IntermediateResult is what CleanupIntermediate deleted.
type IntermediateResult struct {
	Kind  string
	Files int   // files removed
	Bytes int64 // bytes freed
	Left  int   // confirmed files that could not be removed
	// Unconfirmed files are listed now but were not confirmed: kept.
	Unconfirmed      int
	UnconfirmedBytes int64
	// Gone counts confirmed files that are no longer listed.
	Gone int
	// Done is true when every confirmed file was handled: the request can
	// be taken back. False when the directory is not configured or missing,
	// or files could not be deleted.
	Done bool
}

// IntermediateFiles lists the files of an intermediate kind (one of
// CleanupKinds) exactly as the storage view lists them (ListIntermediate
// over areas, the full area list); CleanupIntermediate deletes those of
// them the request confirmed.
// Unconfigured or missing directories list nothing.
func IntermediateFiles(d Dirs, areas []Area, kind string) ([]string, error) {
	if !slices.Contains(CleanupKinds, kind) {
		return nil, fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	var out []string
	for _, f := range ListIntermediate(d, areas)[IntermediateKind(kind)] {
		out = append(out, f.Path)
	}
	return out, nil
}

// intermediateDir returns the directory the files of kind lie in; ok false
// when it is not configured.
func intermediateDir(d Dirs, kind string) (dir string, ok bool, err error) {
	switch kind {
	case string(IntermediateSource), string(IntermediateFiltered):
		dir = d.OSM
	case string(IntermediateDEMSource):
		if d.DEM != "" {
			dir = filepath.Join(d.DEM, demTempSubdir)
		}
	default:
		return "", false, fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	return filepath.Clean(dir), dir != "", nil
}

// CleanupIntermediate deletes the files of an intermediate kind (one of
// CleanupKinds) that IntermediateFiles lists now and whose base name is in
// confirmed (the listing of the request); the areas are read at this
// moment. Listed files not confirmed are kept and counted (Unconfirmed),
// confirmed files no longer listed are counted as Gone. Each path is
// checked to lie inside the kind's directory and to be a regular file. For
// source, the row of a source whose files were all removed goes back to
// known, as when its area is removed. Call it only while holding the
// geodata resource (the cleanup phase): no step may read or write the files
// meanwhile. Files that cannot be deleted are reported in the error; the
// others are deleted.
func (c *Cleanup) CleanupIntermediate(ctx context.Context, kind string, confirmed []string) (IntermediateResult, error) {
	res := IntermediateResult{Kind: kind}
	dir, ok, err := intermediateDir(c.Dirs, kind)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, errors.New("data directory not configured")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		if kind == string(IntermediateDEMSource) && errors.Is(err, fs.ErrNotExist) {
			// The source directory is created only by the download tools:
			// nothing was ever placed there.
			res.Done, res.Gone = true, len(confirmed)
			return res, nil
		}
		return res, fmt.Errorf("data directory missing: %s", dir)
	}
	areas, err := ListAreas(ctx, c.DB)
	if err != nil {
		return res, err
	}
	files := ListIntermediate(c.Dirs, areas)[IntermediateKind(kind)]
	want := map[string]bool{}
	for _, n := range confirmed {
		want[n] = true
	}
	var (
		errs   []error
		failed = map[string]bool{} // sources with a file left
		gone   []string            // sources with a file removed
	)
	for _, f := range files {
		p := f.Path
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		id, _ := sourceFileOwner(filepath.Base(p))
		if !want[filepath.Base(p)] {
			res.Unconfirmed++
			res.UnconfirmedBytes += f.Bytes
			failed[id] = true
			continue
		}
		delete(want, filepath.Base(p))
		n, err := removeInside(dir, p)
		if err != nil {
			errs = append(errs, err)
			failed[id] = true
			res.Left++
			continue
		}
		res.Files++
		res.Bytes += n
		if !slices.Contains(gone, id) {
			gone = append(gone, id)
		}
	}
	if kind == string(IntermediateSource) {
		for _, id := range gone {
			if failed[id] || id == "" {
				continue
			}
			if err := c.resetSource(ctx, id); err != nil {
				return res, err
			}
		}
	}
	res.Gone = len(want)
	res.Done = len(errs) == 0
	slog.Info("geodata: intermediate files deleted", "kind", kind, "files", res.Files, "freed_bytes", res.Bytes,
		"unconfirmed_kept", res.Unconfirmed, "confirmed_gone", res.Gone)
	return res, errors.Join(errs...)
}

// resetSource sets the row of a source whose files were deleted back to
// known, as sourceRemove does.
func (c *Cleanup) resetSource(ctx context.Context, id string) error {
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if _, err := c.DB.Exec(rctx, `
		UPDATE geo_sources
		   SET state = 'known', size_checked_at = CASE WHEN state = 'present' THEN now() ELSE size_checked_at END,
		       sequence = NULL, source_timestamp = NULL, download_validator = NULL, error = NULL, updated_at = now()
		 WHERE id = $1`, id); err != nil {
		return fmt.Errorf("reset source %s: %w", id, err)
	}
	slog.Info("geodata: source file of no area deleted", "source", id)
	return nil
}
