package geodata

import (
	"context"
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
// message is reported last and stays on the run.
const (
	// MessageCleanupSkippedDesired: cells that became desired after the
	// request; their request was taken back. Params: cells (kind/cell, comma
	// separated), count.
	MessageCleanupSkippedDesired = "geodata.cleanup.skipped_desired"
	// MessageCleanupFilesKept: cells whose files could not be deleted; their
	// row and request stay for the next run. Params: cells, count, error
	// (the first error).
	MessageCleanupFilesKept = "geodata.cleanup.files_kept"
	// MessageCleanupIntermediateKept: an intermediate kind that could not be
	// deleted completely. Params: kind, error.
	MessageCleanupIntermediateKept = "geodata.cleanup.intermediate_kept"
)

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
	rep.PauseDiskGuard(true)
	defer rep.PauseDiskGuard(false)

	deletedKinds, err := c.cleanupCells(ctx, rep)
	deleted := len(deletedKinds) > 0
	for _, k := range deletedKinds {
		if wrote != nil {
			wrote[k] = true
		}
	}
	if err != nil {
		return deleted, err
	}
	n, err := c.cleanupRequestedIntermediate(ctx, rep)
	return deleted || n > 0, err
}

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
func (c *Cleanup) cleanupCells(ctx context.Context, rep tasks.Reporter) ([]CellKind, error) {
	flagged, err := flaggedCells(ctx, c.DB)
	if err != nil || len(flagged) == 0 {
		return nil, err
	}
	rep.SetPhase("cleanup")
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
		n, err := deleteCellFiles(dir, cell)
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
		rep.SetMessage(MessageCleanupFilesKept, map[string]any{"cells": strings.Join(kept, ", "), "count": len(kept), "error": firstErr.Error()})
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
// tile and a segment the file and the temporary file of an interrupted
// write, for a coverage cell the file in every layer directory (the internal
// inputs beside the layers included). Names come from the parsed cell.
func cellFiles(dir string, c Cell) ([]string, error) {
	name, ok := c.FileName()
	if !ok {
		return nil, fmt.Errorf("%s has no files of its own", c.Kind)
	}
	switch c.Kind {
	case KindDEMCell:
		return []string{filepath.Join(dir, name), filepath.Join(dir, name+".aux.xml")}, nil
	case KindRoutingTile, KindBRouterSegment:
		return []string{filepath.Join(dir, name), filepath.Join(dir, name+".tmp")}, nil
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
// joined; the other files are still deleted.
func deleteCellFiles(dir string, c Cell) (int64, error) {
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
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("%s: not a regular file", rel)
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	return fi.Size(), nil
}

// ---------------------------------------------------------------------------
// Intermediate files
// ---------------------------------------------------------------------------

// The intermediate kinds that can be deleted, each as a whole only.
const (
	IntermediateSource    = "source"     // source files no area references, with their side files
	IntermediateFiltered  = "filtered"   // filtered copies of source files and extracts (recreated by the next import)
	IntermediateDEMSource = "dem_source" // elevation source GeoTIFFs (input of the raster import)
)

// CleanupKinds are the intermediate kinds CleanupIntermediate accepts.
var CleanupKinds = []string{IntermediateSource, IntermediateFiltered, IntermediateDEMSource}

// Name patterns of the intermediate kinds, matched against the entries
// directly inside their directory.
const (
	sourcePattern    = "*" + SourceFileSuffix
	filteredPattern  = "*-filtered.osm.pbf"
	demSourcePattern = "*.tif"
)

// ErrUnknownIntermediate rejects a kind that is not in CleanupKinds.
var ErrUnknownIntermediate = errors.New("geodata: unknown intermediate kind")

// intermediateRequestPrefix starts the server_settings key that records a
// request to delete an intermediate kind (the key ends with the kind; the
// value is the time of the request). Not a registered setting.
const intermediateRequestPrefix = "geodata.cleanup_intermediate."

// RequestIntermediateCleanup records a request to delete the files of an
// intermediate kind; the cleanup phase of the next reconcile run deletes
// them. The caller then requests a reconcile run. An earlier request keeps
// its time.
func RequestIntermediateCleanup(ctx context.Context, q Querier, kind string) error {
	if !slices.Contains(CleanupKinds, kind) {
		return fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO NOTHING`, intermediateRequestPrefix+kind, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("request cleanup of %s files: %w", kind, err)
	}
	return nil
}

// RequestedIntermediate returns the intermediate kinds with a pending
// request, in the order of CleanupKinds.
func RequestedIntermediate(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT key FROM server_settings WHERE starts_with(key, $1)`, intermediateRequestPrefix)
	if err != nil {
		return nil, fmt.Errorf("list intermediate cleanup requests: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list intermediate cleanup requests: %w", err)
	}
	var out []string
	for _, k := range CleanupKinds {
		if slices.Contains(keys, intermediateRequestPrefix+k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// cleanupRequestedIntermediate deletes the requested intermediate kinds and
// returns the number of files removed. A request is taken back when its kind was
// deleted completely; otherwise it stays for the next run.
func (c *Cleanup) cleanupRequestedIntermediate(ctx context.Context, rep tasks.Reporter) (int, error) {
	kinds, err := RequestedIntermediate(ctx, c.DB)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, kind := range kinds {
		if ctx.Err() != nil {
			break
		}
		rep.SetPhase("cleanup_intermediate")
		res, err := c.CleanupIntermediate(ctx, kind)
		removed += res.Files
		if err != nil {
			slog.Warn("geodata: intermediate files not deleted", "kind", kind, "error", err)
			rep.SetMessage(MessageCleanupIntermediateKept, map[string]any{"kind": kind, "error": err.Error()})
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
	// Done is true when every file of the kind was handled: the request can
	// be taken back. False when the directory is not configured or missing,
	// or files could not be deleted.
	Done bool
}

// IntermediateFiles lists the files of an intermediate kind as the cleanup
// would delete them now: regular files directly inside the kind's directory
// whose name matches the kind's pattern. For source, only files of sources
// that no area references (neither in source_ids nor as a rectangle's
// extract), each with its side files (filtered copy, part file, patch and
// temporary outputs). Missing or unconfigured directories list nothing.
func IntermediateFiles(ctx context.Context, q Querier, d Dirs, kind string) ([]string, error) {
	dir, pattern, ok, err := intermediateDir(d, kind)
	if err != nil || !ok {
		return nil, err
	}
	names, err := matchingFiles(dir, pattern)
	if err != nil {
		return nil, err
	}
	if kind != IntermediateSource {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = filepath.Join(dir, n)
		}
		return out, nil
	}
	used, err := referencedSourceIDs(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		id := strings.TrimSuffix(n, SourceFileSuffix)
		if !ValidID(id) || used[id] {
			continue
		}
		path, err := d.SourcePath(id)
		if err != nil {
			continue
		}
		for _, p := range sourceFilePaths(path) {
			if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// intermediateDir returns the directory and name pattern of kind; ok false
// when the directory is not configured.
func intermediateDir(d Dirs, kind string) (dir, pattern string, ok bool, err error) {
	switch kind {
	case IntermediateSource:
		dir, pattern = d.OSM, sourcePattern
	case IntermediateFiltered:
		dir, pattern = d.OSM, filteredPattern
	case IntermediateDEMSource:
		if d.DEM != "" {
			dir = filepath.Join(d.DEM, demTempSubdir)
		}
		pattern = demSourcePattern
	default:
		return "", "", false, fmt.Errorf("%w %q", ErrUnknownIntermediate, kind)
	}
	return filepath.Clean(dir), pattern, dir != "", nil
}

// matchingFiles returns the names of the regular files directly inside dir
// that match pattern, sorted. A missing dir has none.
func matchingFiles(dir, pattern string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if ok, _ := filepath.Match(pattern, e.Name()); ok {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// referencedSourceIDs returns the ids whose source file an area uses: every
// id in some area's source_ids, and the id of every area (a rectangle's
// extract carries the area id).
func referencedSourceIDs(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT id FROM geo_areas
		UNION SELECT unnest(source_ids) FROM geo_areas`)
	if err != nil {
		return nil, fmt.Errorf("sources in use: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("sources in use: %w", err)
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// CleanupIntermediate deletes every file of an intermediate kind (one of
// CleanupKinds) as IntermediateFiles lists it now; the references of the
// sources are read at this moment. For source, the source row of a removed
// file goes back to known, as when its area is removed. Call it only while
// holding the geodata resource (the cleanup phase): no step may read or
// write the files meanwhile. Files that cannot be deleted are reported in
// the error; the others are deleted.
func (c *Cleanup) CleanupIntermediate(ctx context.Context, kind string) (IntermediateResult, error) {
	res := IntermediateResult{Kind: kind}
	dir, _, ok, err := intermediateDir(c.Dirs, kind)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, errors.New("data directory not configured")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		if kind == IntermediateDEMSource && errors.Is(err, fs.ErrNotExist) {
			// The source directory is created only by the download tools:
			// nothing was ever placed there.
			res.Done = true
			return res, nil
		}
		return res, fmt.Errorf("data directory missing: %s", dir)
	}
	if kind == IntermediateSource {
		return c.cleanupSources(ctx, res)
	}
	files, err := IntermediateFiles(ctx, c.DB, c.Dirs, kind)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, p := range files {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		n, err := removeInside(dir, p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		res.Files++
		res.Bytes += n
	}
	res.Done = len(errs) == 0
	slog.Info("geodata: intermediate files deleted", "kind", kind, "files", res.Files, "freed_bytes", res.Bytes)
	return res, errors.Join(errs...)
}

// cleanupSources deletes the source files no area references, each with its
// side files, and resets their source rows.
func (c *Cleanup) cleanupSources(ctx context.Context, res IntermediateResult) (IntermediateResult, error) {
	names, err := matchingFiles(filepath.Clean(c.Dirs.OSM), sourcePattern)
	if err != nil {
		return res, err
	}
	used, err := referencedSourceIDs(ctx, c.DB)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, n := range names {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		id := strings.TrimSuffix(n, SourceFileSuffix)
		if !ValidID(id) || used[id] {
			continue
		}
		path, err := c.Dirs.SourcePath(id)
		if err != nil {
			continue
		}
		freed, err := removeSourceFiles(c.Dirs.OSM, path)
		res.Bytes += freed
		if err != nil {
			errs = append(errs, fmt.Errorf("source %s: %w", id, err))
			continue
		}
		res.Files++
		rctx, cancel := recordContext(ctx)
		_, err = c.DB.Exec(rctx, `
			UPDATE geo_sources
			   SET state = 'known', size_checked_at = CASE WHEN state = 'present' THEN now() ELSE size_checked_at END,
			       sequence = NULL, source_timestamp = NULL, download_validator = NULL, error = NULL, updated_at = now()
			 WHERE id = $1`, id)
		cancel()
		if err != nil {
			return res, fmt.Errorf("reset source %s: %w", id, err)
		}
		slog.Info("geodata: source file of no area deleted", "source", id, "freed_bytes", freed)
	}
	res.Done = len(errs) == 0
	return res, errors.Join(errs...)
}
