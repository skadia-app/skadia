package geodata

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// ---------------------------------------------------------------------------
// Unscoped inventory pass
// ---------------------------------------------------------------------------

// InventoryPassInterval is the shortest time between two throttled passes
// (InventoryPass.RunIfDue).
const InventoryPassInterval = 5 * time.Minute

// inventoryPassTimeout bounds a pass. The pass runs on a context detached
// from its caller, so that a client that goes away never leaves half a pass
// behind.
const inventoryPassTimeout = 2 * time.Minute

// InventoryPass records every grid file on disk in geo_artifacts, not only
// the cells of an area: files copied by hand, or left by a run that was
// killed before it recorded them, then show up in the storage listing. It
// lists the directories (no file is read). A kind whose directory is not
// configured or missing, or holds no cell file while present rows of the
// kind exist, is left alone (ScanInventory, RecordInventory). The listing
// runs outside any transaction; what it found is recorded in one
// transaction.
//
// It does nothing before the existing installation has been adopted: the
// adoption records the cells it finds with origin adopted, and an earlier
// pass would take that mark from them (an existing row keeps its origin).
// Cells new to geo_artifacts get origin download (elevation, segments) or
// build (coverage, routing tiles), as the area scans give them; origin
// adopted stays reserved for what the adoption found.
//
// Only a process that mounts every geodata volume should run the throttled
// pass (the server wires it on the process that adopts the installation);
// a process that sees other directories would record what it sees.
//
// The throttle is per process; a pass runs under a mutex, so concurrent
// callers wait for it and then find it done.
type InventoryPass struct {
	DB   DB
	Dirs Dirs
	// Interval between throttled passes; 0: InventoryPassInterval.
	Interval time.Duration
	// Now is the clock; nil: time.Now.
	Now func() time.Time

	// listed, when set, is called after the directories were listed and
	// before the result is recorded (tests).
	listed func()

	mu   sync.Mutex
	last time.Time
}

// NewInventoryPass returns the pass over the data directories d that
// records into db.
func NewInventoryPass(db DB, d Dirs) *InventoryPass {
	return &InventoryPass{DB: db, Dirs: d}
}

func (p *InventoryPass) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run runs the pass now. It is the pass of the reconcile run start, which
// holds the geodata slot itself, so it does not check the slot. It reports
// whether the pass ran; false before the adoption.
func (p *InventoryPass) Run(ctx context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.run(ctx, false)
}

// RunIfDue runs the pass unless one ran less than Interval ago (GET
// /storage). It leaves the files to geodata jobs, which record their cells
// themselves: it skips while a job holds the cluster-wide geodata slot or
// another process claims it, and it records nothing when a geodata job ran
// while it listed the directories. The lock of the slot is held only for
// those two short checks (the second one in the transaction that records),
// never while it lists, so a geodata job that starts meanwhile does not
// wait for it. It reports whether the pass ran.
func (p *InventoryPass) RunIfDue(ctx context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	interval := p.Interval
	if interval <= 0 {
		interval = InventoryPassInterval
	}
	if !p.last.IsZero() && p.now().Sub(p.last) < interval {
		return false, nil
	}
	return p.run(ctx, true)
}

func (p *InventoryPass) run(ctx context.Context, checkSlot bool) (bool, error) {
	ctx = dbaccount.System(context.WithoutCancel(ctx), dbaccount.Maps)
	ctx, cancel := context.WithTimeout(ctx, inventoryPassTimeout)
	defer cancel()
	started := time.Now()
	ready, since, err := p.ready(ctx, checkSlot)
	if err != nil || !ready {
		return false, err
	}
	// A failed pass counts too: the next caller retries after the interval
	// instead of on every request.
	p.last = p.now()
	scans, err := scanFullInventory(p.Dirs)
	if err != nil {
		return true, err
	}
	if p.listed != nil {
		p.listed()
	}
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return true, fmt.Errorf("inventory pass: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if checkSlot {
		var quiet bool
		if err := dbaccount.InSystem(ctx, tx, dbaccount.Jobs, func(ctx context.Context) (err error) {
			quiet, err = geodataSlotQuietSince(ctx, tx, since)
			return err
		}); err != nil {
			return true, fmt.Errorf("inventory pass: %w", err)
		}
		if !quiet {
			slog.Debug("geodata: inventory pass dropped, a geodata job ran while it listed the files")
			return false, nil
		}
	}
	if err := recordScans(ctx, tx, scans); err != nil {
		return true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return true, fmt.Errorf("inventory pass: %w", err)
	}
	slog.Debug("geodata: inventory pass done", "duration", time.Since(started))
	return true, nil
}

// ready reports whether the pass may list the files: the installation is
// adopted and, with checkSlot, the geodata slot is free and not being
// claimed. since is the database time of the check, from which on
// geodataSlotQuietSince looks for geodata jobs. The slot's lock is released
// when ready returns.
func (p *InventoryPass) ready(ctx context.Context, checkSlot bool) (ok bool, since time.Time, err error) {
	err = pgx.BeginFunc(ctx, p.DB, func(tx pgx.Tx) error {
		if _, adopted, err := ReadAdopted(ctx, tx); err != nil || !adopted {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&since); err != nil {
			return err
		}
		if checkSlot {
			var free bool
			err := dbaccount.InSystem(ctx, tx, dbaccount.Jobs, func(ctx context.Context) (err error) {
				free, err = geodataSlotFree(ctx, tx)
				return err
			})
			if err != nil || !free {
				if err == nil {
					slog.Debug("geodata: inventory pass skipped, a geodata job holds the slot")
				}
				return err
			}
		}
		ok = true
		return nil
	})
	if err != nil {
		return false, time.Time{}, fmt.Errorf("inventory pass: %w", err)
	}
	return ok, since, nil
}

// geodataSlotFree takes the lock of the geodata slot for the transaction
// tx without waiting (the lock the task engine takes to claim a geodata
// job) and reports whether no geodata job runs. False when another process
// holds the lock. The slot belongs to the jobs of every account, so ctx
// works as the queue (dbaccount.Jobs).
func geodataSlotFree(ctx context.Context, tx pgx.Tx) (bool, error) {
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`,
		database.ResourceLockName(database.ResourceClassGeodata)).Scan(&locked); err != nil {
		return false, fmt.Errorf("lock geodata slot: %w", err)
	}
	if !locked {
		return false, nil
	}
	busy, err := database.GeodataSlotBusy(ctx, tx)
	if err != nil {
		return false, err
	}
	return !busy, nil
}

// geodataSlotQuietSince takes the lock of the geodata slot for the
// transaction tx without waiting and reports whether no geodata job runs
// and none ended at or after since: a job that ran meanwhile may have
// written cells the listing did not see, and recording the listing would
// delete their rows. A job that ends after the check waits for the lock,
// which tx holds until it commits.
func geodataSlotQuietSince(ctx context.Context, tx pgx.Tx, since time.Time) (bool, error) {
	free, err := geodataSlotFree(ctx, tx)
	if err != nil || !free {
		return false, err
	}
	var ran bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM background_jobs
			 WHERE finished_at >= $1
			   AND (resource_class = $2 OR job_type = ANY($3::text[]))
		)`, since, database.ResourceClassGeodata, database.LegacyGeodataJobTypes).Scan(&ran); err != nil {
		return false, fmt.Errorf("check geodata jobs: %w", err)
	}
	return !ran, nil
}

// inventoryScan is the listing of the kinds of one origin.
type inventoryScan struct {
	origin string
	inv    Inventory
}

// scanFullInventory lists every grid directory in full, by the origin new
// cells get (scanOrigin).
func scanFullInventory(d Dirs) ([]inventoryScan, error) {
	byOrigin := map[string][]CellKind{}
	for _, k := range AllCellKinds {
		if _, ok := d.KindDir(k); !ok {
			continue
		}
		o := scanOrigin(k)
		byOrigin[o] = append(byOrigin[o], k)
	}
	var out []inventoryScan
	for _, origin := range []string{OriginDownload, OriginBuild} {
		if len(byOrigin[origin]) == 0 {
			continue
		}
		inv, err := ScanInventory(d, ScanScope{Kinds: byOrigin[origin]})
		if err != nil {
			return nil, fmt.Errorf("inventory pass: %w", err)
		}
		out = append(out, inventoryScan{origin: origin, inv: inv})
	}
	return out, nil
}

// recordScans records the listings (RecordInventory).
func recordScans(ctx context.Context, q Querier, scans []inventoryScan) error {
	for _, sc := range scans {
		if err := RecordInventory(ctx, q, sc.inv, sc.origin); err != nil {
			return fmt.Errorf("inventory pass: %w", err)
		}
	}
	return nil
}

// RecordFullInventory scans every grid directory in full and records the
// result (RecordInventory): files found become present rows, present rows
// whose file is gone are deleted. New rows get the origin the area scans
// give their kind. Run it in one transaction.
func RecordFullInventory(ctx context.Context, q Querier, d Dirs) error {
	scans, err := scanFullInventory(d)
	if err != nil {
		return err
	}
	return recordScans(ctx, q, scans)
}

// scanOrigin is the origin a scan gives a cell new to geo_artifacts: the
// downloaded kinds download, the built kinds build (AreaInventory).
func scanOrigin(k CellKind) string {
	if k == KindDEMCell || k == KindBRouterSegment {
		return OriginDownload
	}
	return OriginBuild
}

// ---------------------------------------------------------------------------
// Unassigned cells
// ---------------------------------------------------------------------------

// UnassignedCellKinds are the kinds whose cells are listed as unassigned:
// the grids with files of their own. routing_landmarks has no file of its
// own (its data lives in the routing tiles).
var UnassignedCellKinds = []CellKind{KindDEMCell, KindBRouterSegment, KindRoutingTile, KindCoverageTile}

// UnassignedGroup is a set of 8-connected present cells of one kind that no
// area desires.
type UnassignedGroup struct {
	// Cells are the cell ids, south to north, then west to east.
	Cells []string `json:"cells"`
	// Bytes is the sum of the cells' sizes.
	Bytes int64 `json:"bytes"`
	// Adopted is true when at least one cell was found by the adoption of
	// the existing installation (origin adopted).
	Adopted bool `json:"adopted"`
	// BBox is the union of the cells' boxes.
	BBox BBox `json:"bbox"`
	// CleanupRequested are the cells of the group an admin asked to delete
	// that the next reconcile run has not deleted yet (in the order of
	// Cells; empty when none).
	CleanupRequested []string `json:"cleanup_requested"`
	// CleanupRequestedAt is the time of the earliest of those requests;
	// null when no cell of the group is requested.
	CleanupRequestedAt *time.Time `json:"cleanup_requested_at"`
}

// UnassignedKind lists the unassigned groups of one kind.
type UnassignedKind struct {
	Kind   CellKind          `json:"kind"`
	Groups []UnassignedGroup `json:"groups"`
}

// UnassignedGroups returns, per kind of UnassignedCellKinds and in that
// order, the present cells of artifacts that no area desires (DesiredCells
// over areas, which must be the full area list), grouped into 8-connected
// groups on the kind's grid. Groups are ordered by bytes, largest first,
// then by their first cell. Rows in state empty or failed have no file and
// are not listed; rows with an invalid cell id are skipped. Neighbours are
// not connected across the antimeridian. Every kind is in the result, with
// an empty group list when it has no unassigned cell.
func UnassignedGroups(artifacts []Artifact, areas []Area) []UnassignedKind {
	byKind := map[CellKind][]Artifact{}
	for _, a := range artifacts {
		if a.State == ArtifactPresent {
			byKind[a.Kind] = append(byKind[a.Kind], a)
		}
	}
	out := make([]UnassignedKind, 0, len(UnassignedCellKinds))
	for _, kind := range UnassignedCellKinds {
		out = append(out, UnassignedKind{Kind: kind, Groups: groupUnassigned(kind, byKind[kind], DesiredCells(areas, kind))})
	}
	return out
}

type gridPos struct{ lat, lon int }

type unassignedCell struct {
	cell Cell
	art  Artifact
}

func groupUnassigned(kind CellKind, arts []Artifact, desired map[string][]string) []UnassignedGroup {
	cells := map[gridPos]unassignedCell{}
	for _, a := range arts {
		if _, ok := desired[a.Cell]; ok {
			continue
		}
		c, err := ParseCell(kind, a.Cell)
		if err != nil {
			continue
		}
		cells[gridPos{c.Lat, c.Lon}] = unassignedCell{cell: c, art: a}
	}
	step := kind.StepDegrees()
	seen := map[gridPos]bool{}
	starts := make([]gridPos, 0, len(cells))
	for p := range cells {
		starts = append(starts, p)
	}
	slices.SortFunc(starts, cmpPos)
	groups := []UnassignedGroup{}
	for _, start := range starts {
		if seen[start] {
			continue
		}
		seen[start] = true
		members := []gridPos{start}
		for i := 0; i < len(members); i++ {
			p := members[i]
			for dLat := -step; dLat <= step; dLat += step {
				for dLon := -step; dLon <= step; dLon += step {
					n := gridPos{p.lat + dLat, p.lon + dLon}
					if _, ok := cells[n]; ok && !seen[n] {
						seen[n] = true
						members = append(members, n)
					}
				}
			}
		}
		slices.SortFunc(members, cmpPos)
		g := UnassignedGroup{Cells: make([]string, 0, len(members)), CleanupRequested: []string{}}
		for i, p := range members {
			uc := cells[p]
			g.Cells = append(g.Cells, uc.cell.ID())
			if uc.art.SizeBytes != nil {
				g.Bytes += *uc.art.SizeBytes
			}
			if uc.art.Origin != nil && *uc.art.Origin == OriginAdopted {
				g.Adopted = true
			}
			if at := uc.art.CleanupRequestedAt; at != nil {
				g.CleanupRequested = append(g.CleanupRequested, uc.cell.ID())
				if g.CleanupRequestedAt == nil || at.Before(*g.CleanupRequestedAt) {
					g.CleanupRequestedAt = at
				}
			}
			b := uc.cell.BBox()
			if i == 0 {
				g.BBox = b
				continue
			}
			g.BBox.MinLon = min(g.BBox.MinLon, b.MinLon)
			g.BBox.MinLat = min(g.BBox.MinLat, b.MinLat)
			g.BBox.MaxLon = max(g.BBox.MaxLon, b.MaxLon)
			g.BBox.MaxLat = max(g.BBox.MaxLat, b.MaxLat)
		}
		groups = append(groups, g)
	}
	// starts is sorted, so the stable sort keeps groups of equal size in
	// the order of their first cell.
	slices.SortStableFunc(groups, func(a, b UnassignedGroup) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return groups
}

func cmpPos(a, b gridPos) int {
	if c := cmp.Compare(a.lat, b.lat); c != 0 {
		return c
	}
	return cmp.Compare(a.lon, b.lon)
}

// ---------------------------------------------------------------------------
// Intermediate files
// ---------------------------------------------------------------------------

// IntermediateKind is a kind of file the steps write on the way to their
// results, or keep beside them.
type IntermediateKind string

const (
	// IntermediateSource: source files <id>-latest.osm.pbf that no area
	// lists in its sources, with the files beside them that belong to the
	// same source (filtered copy, partial download, update output,
	// temporary output).
	IntermediateSource IntermediateKind = "source"
	// IntermediateFiltered: the filtered copies <stem>-filtered.osm.pbf of
	// the sources the areas use and of the extracts, with the filter's
	// temporary output.
	IntermediateFiltered IntermediateKind = "filtered"
	// IntermediateExtract: the extracts of rectangle areas, their temporary
	// output and the directories of their parts.
	IntermediateExtract IntermediateKind = "extract"
	// IntermediatePart: downloads in progress or aborted (source .part
	// files, segment .rd5.tmp files, elevation conversion directories).
	IntermediatePart IntermediateKind = "part"
	// IntermediatePatched: the output of a source update and the
	// directories of its diff downloads.
	IntermediatePatched IntermediateKind = "patched"
	// IntermediateSegmentBuild: the work directories of the local segment
	// build (and the leftovers of the earlier one).
	IntermediateSegmentBuild IntermediateKind = "segment_build"
	// IntermediateLandmarkCheckpoint: the checkpoints of the landmark
	// preprocessing in the routing tile directory.
	IntermediateLandmarkCheckpoint IntermediateKind = "landmark_checkpoint"
	// IntermediateTileTemp: grid files being written: routing tiles and
	// coverage cells.
	IntermediateTileTemp IntermediateKind = "tile_temp"
	// IntermediateDEMSource: the elevation source GeoTIFFs in
	// DEM_DATA_DIR/glo30_tiles (input of the raster import).
	IntermediateDEMSource IntermediateKind = "dem_source"
)

// AllIntermediateKinds lists every intermediate kind in a stable order.
var AllIntermediateKinds = []IntermediateKind{
	IntermediateSource, IntermediateFiltered, IntermediateExtract, IntermediatePart, IntermediatePatched,
	IntermediateSegmentBuild, IntermediateLandmarkCheckpoint, IntermediateTileTemp, IntermediateDEMSource,
}

// Deletable reports whether the kind may be deleted as a whole through the
// API (source, filtered, dem_source). The others are removed by their own
// steps or by the next run after a killed one.
func (k IntermediateKind) Deletable() bool {
	switch k {
	case IntermediateSource, IntermediateFiltered, IntermediateDEMSource:
		return true
	}
	return false
}

// IntermediateFile is one intermediate file or directory found on disk.
type IntermediateFile struct {
	// Path lies directly inside the data directory it was listed from.
	Path  string
	Bytes int64 // a directory: the regular files below it
	Dir   bool
}

// demSourceSuffix ends the elevation source files (any case).
const demSourceSuffix = ".tif"

// Leftovers of the earlier segment build, which merged every source into
// one file in the OSM data directory and worked in one directory of the
// segment directory. Listed as segment build files and removed by the
// clean-up after killed runs (prepareRun).
const (
	segmentMergedName = "brouter-merged.osm.pbf" // OSM data directory
	segmentWorkDir    = "brouter-tmp"            // segment directory
)

// ListIntermediate lists the intermediate files on disk by kind, in the
// directories that are configured. areas must be the full area list: a
// source file counts as intermediate only when no area with osm_data lists
// its id in SourceIDs (a map-only area keeps its sources without ever
// downloading them, and its removal does not keep a file either), and the
// extract of a rectangle area is the file named after
// the area. The name patterns are those prepareRun clears after killed
// runs. Only entries directly inside the data directories (for coverage:
// inside its layer directories) are listed; symbolic links never. A
// directory that cannot be read is logged and skipped. Every kind is in the
// result, nil when nothing was found; entries are ordered by path. The
// cleanup of an intermediate kind deletes what this lists and the request
// confirmed (RequestIntermediateCleanup, CleanupIntermediate).
func ListIntermediate(d Dirs, areas []Area) map[IntermediateKind][]IntermediateFile {
	out := map[IntermediateKind][]IntermediateFile{}
	for _, k := range AllIntermediateKinds {
		out[k] = nil
	}
	add := func(k IntermediateKind, f IntermediateFile) { out[k] = append(out[k], f) }
	if d.OSM != "" {
		referenced := map[string]bool{}
		extracts := map[string]bool{}
		for _, a := range areas {
			if a.HasFeature(FeatureOSMData) {
				for _, id := range a.SourceIDs {
					referenced[id] = true
				}
			}
			if a.Kind == AreaKindBBox {
				extracts[a.ID] = true
			}
		}
		listDir(d.OSM, func(name string, f IntermediateFile) {
			if k, ok := osmIntermediateKind(name, f.Dir, referenced, extracts); ok {
				add(k, f)
			}
		})
	}
	if d.BRouter != "" {
		listDir(d.BRouter, func(name string, f IntermediateFile) {
			switch {
			case f.Dir && matchAny(segmentBuildTempPatterns, name):
				add(IntermediateSegmentBuild, f)
			case !f.Dir && matchAny(segmentDownloadTempPatterns, name):
				add(IntermediatePart, f)
			}
		})
	}
	if d.DEM != "" {
		listDir(filepath.Join(d.DEM, demTempSubdir), func(name string, f IntermediateFile) {
			switch {
			case f.Dir && matchAny(demTempPatterns, name):
				add(IntermediatePart, f)
			case !f.Dir && strings.EqualFold(filepath.Ext(name), demSourceSuffix):
				add(IntermediateDEMSource, f)
			}
		})
	}
	if d.Routing != "" {
		listDir(d.Routing, func(name string, f IntermediateFile) {
			switch {
			case f.Dir:
			case matchAny(tileTempPatterns, name):
				add(IntermediateTileTemp, f)
			case matchAny(landmarkCheckpointPatterns, name), matchAny(landmarkTempPatterns, name):
				add(IntermediateLandmarkCheckpoint, f)
			}
		})
	}
	if d.Coverage != "" {
		layers, err := coverageLayerDirs(d.Coverage)
		if err != nil {
			slog.Warn("geodata: listing intermediate files failed", "dir", d.Coverage, "error", err)
		}
		for _, l := range layers {
			listDir(filepath.Join(d.Coverage, l), func(name string, f IntermediateFile) {
				if !f.Dir && matchAny(coverageTempPatterns, name) {
					add(IntermediateTileTemp, f)
				}
			})
		}
	}
	for k := range out {
		slices.SortFunc(out[k], func(a, b IntermediateFile) int { return strings.Compare(a.Path, b.Path) })
	}
	return out
}

// osmIntermediateKind classifies an entry of the OSM data directory. The
// files of a source no area uses (sourceFilePaths) are all source: deleting
// that kind removes the source with everything beside it.
func osmIntermediateKind(name string, dir bool, referenced, extracts map[string]bool) (IntermediateKind, bool) {
	if !dir {
		if id, ok := sourceFileOwner(name); ok && !referenced[id] && !extracts[id] {
			return IntermediateSource, true
		}
	}
	if dir {
		switch {
		case strings.HasPrefix(name, extractWorkPrefix):
			return IntermediateExtract, true
		case matchAny(patchTempPatterns, name):
			return IntermediatePatched, true
		}
		return "", false
	}
	switch {
	case strings.HasSuffix(name, ".part"):
		return IntermediatePart, true
	case strings.HasSuffix(name, "-filtered.osm.pbf"), strings.HasSuffix(name, "-filtered.osm.pbf.tmp"):
		return IntermediateFiltered, true
	case strings.HasSuffix(name, "-patched.osm.pbf"):
		return IntermediatePatched, true
	case strings.HasSuffix(name, SourceFileSuffix+".tmp"):
		return IntermediateExtract, true
	case name == segmentMergedName:
		return IntermediateSegmentBuild, true
	}
	if id, ok := strings.CutSuffix(name, SourceFileSuffix); ok && ValidID(id) && extracts[id] {
		return IntermediateExtract, true
	}
	return "", false
}

// sourceFileSuffixes are the name endings of the files of one source
// (sourceFilePaths of <id>-latest.osm.pbf without the id), longest first.
var sourceFileSuffixes = func() []string {
	const id = "x"
	var out []string
	for _, p := range sourceFilePaths(id + SourceFileSuffix) {
		out = append(out, strings.TrimPrefix(p, id))
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return out
}()

// sourceFileOwner returns the source id a file of the OSM data directory
// belongs to (one of sourceFilePaths of <id>-latest.osm.pbf).
func sourceFileOwner(name string) (string, bool) {
	for _, suf := range sourceFileSuffixes {
		if id, ok := strings.CutSuffix(name, suf); ok && ValidID(id) {
			return id, true
		}
	}
	return "", false
}

// listDir calls fn for every regular file and directory directly inside
// dir, with its size (a directory: the regular files below it). Symbolic
// links and other entries are skipped; a missing dir is fine.
func listDir(dir string, fn func(name string, f IntermediateFile)) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("geodata: listing intermediate files failed", "dir", dir, "error", err)
		}
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		switch {
		case fi.Mode().IsRegular():
			fn(e.Name(), IntermediateFile{Path: p, Bytes: fi.Size()})
		case fi.IsDir():
			fn(e.Name(), IntermediateFile{Path: p, Bytes: treeSize(p), Dir: true})
		}
	}
}

func matchAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { ok, _ := filepath.Match(p, name); return ok })
}

// StorageIntermediate is the space the intermediate files of one kind take.
type StorageIntermediate struct {
	Kind      IntermediateKind `json:"kind"`
	Count     int64            `json:"count"`
	Bytes     int64            `json:"bytes"`
	Deletable bool             `json:"deletable"`
	// CleanupRequest is the pending request to delete the kind's files;
	// nil (null) when there is none (AnnotateIntermediateRequests).
	CleanupRequest *IntermediateRequest `json:"cleanup_request"`
}

// SummarizeIntermediate counts a ListIntermediate result per kind, in the
// order of AllIntermediateKinds; every kind is listed.
func SummarizeIntermediate(files map[IntermediateKind][]IntermediateFile) []StorageIntermediate {
	out := make([]StorageIntermediate, 0, len(AllIntermediateKinds))
	for _, k := range AllIntermediateKinds {
		s := StorageIntermediate{Kind: k, Deletable: k.Deletable()}
		for _, f := range files[k] {
			s.Count++
			s.Bytes += f.Bytes
		}
		out = append(out, s)
	}
	return out
}
