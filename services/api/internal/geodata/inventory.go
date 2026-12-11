package geodata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Dirs are the data directories of the geodata sources and grids. An empty
// field means the directory is not configured on this process; its kinds are
// then neither scanned nor written.
type Dirs struct {
	OSM      string // OSM_DATA_DIR: source files <id>-latest.osm.pbf
	DEM      string // DEM_DATA_DIR: elevation cells under glo30/
	BRouter  string // BROUTER_SEGMENTS_DIR: 5° segments <E10_N45>.rd5
	Routing  string // routing tiles tile_<lat>_<lon>.bin
	Coverage string // coverage grids, one directory per layer
	// OfflineMap is OFFLINE_MAP_DIR: the offline map's local store and the
	// scratch space of its builds. Only the storage view and the plan
	// totals read it.
	OfflineMap string
}

// DirsFromVolumes maps the tasks volume directories (tasks.Config.VolumeDirs)
// to Dirs.
func DirsFromVolumes(v map[string]string) Dirs {
	return Dirs{
		OSM:      v[tasks.VolumeOSM],
		DEM:      v[tasks.VolumeDEM],
		BRouter:  v[tasks.VolumeBRouter],
		Routing:  v[tasks.VolumeRouting],
		Coverage: v[tasks.VolumeCoverage],

		OfflineMap: v[tasks.VolumeOfflineMap],
	}
}

// Volumes returns the configured directories keyed by tasks volume name.
func (d Dirs) Volumes() map[string]string {
	out := map[string]string{}
	for v, dir := range map[string]string{
		tasks.VolumeOSM: d.OSM, tasks.VolumeDEM: d.DEM, tasks.VolumeBRouter: d.BRouter,
		tasks.VolumeRouting: d.Routing, tasks.VolumeCoverage: d.Coverage, tasks.VolumeOfflineMap: d.OfflineMap,
	} {
		if dir != "" {
			out[v] = dir
		}
	}
	return out
}

// demGridSubdir is the directory of the downloaded elevation cells inside
// DEM_DATA_DIR (dem.DefaultGLO30). Higher-resolution directories beside it
// are never written by the geodata tasks and are not part of the inventory.
const demGridSubdir = "glo30"

// KindDir returns the directory holding the files of kind; false when it is
// not configured or the kind has no files of its own (routing_landmarks).
// For coverage it is the base directory that holds one directory per layer.
func (d Dirs) KindDir(kind CellKind) (string, bool) {
	var dir string
	switch kind {
	case KindDEMCell:
		if d.DEM != "" {
			dir = filepath.Join(d.DEM, demGridSubdir)
		}
	case KindBRouterSegment:
		dir = d.BRouter
	case KindRoutingTile:
		dir = d.Routing
	case KindCoverageTile:
		dir = d.Coverage
	}
	return dir, dir != ""
}

// SourceFileSuffix is the file name suffix of a source file.
const SourceFileSuffix = "-latest.osm.pbf"

// SourcePath returns <OSM_DATA_DIR>/<id>-latest.osm.pbf. The id is validated
// and the result verified to lie inside the directory.
func (d Dirs) SourcePath(id string) (string, error) {
	if d.OSM == "" {
		return "", errors.New("geodata: OSM data directory not configured")
	}
	if !ValidID(id) {
		return "", fmt.Errorf("%w: source %q", ErrInvalidArea, id)
	}
	base := filepath.Clean(d.OSM)
	p := filepath.Join(base, id+SourceFileSuffix)
	rel, err := filepath.Rel(base, p)
	if err != nil || rel != filepath.Base(p) || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: source path of %q leaves the data directory", ErrInvalidArea, id)
	}
	return p, nil
}

// CoverageLayers are the layers a coverage cell must have to count as
// present: the landscape layers the map and the route suggestions read. The
// internal traffic inputs are written beside them and count towards the
// cell's size only.
var CoverageLayers = []string{
	coverage.LayerForest, coverage.LayerWater, coverage.LayerRiverProximity, coverage.LayerLanduse,
	coverage.LayerProtected, coverage.LayerUrbanization, coverage.LayerTraffic, coverage.LayerNoise,
}

// InventoryCell is one cell found on disk.
type InventoryCell struct {
	SizeBytes int64     // all files of the cell (coverage: every layer directory)
	ModTime   time.Time // newest file of the cell
}

// Inventory is the result of a scan: per kind, the present cells by id, and
// the cells the scan looked at (nil: every cell of the kind).
type Inventory struct {
	Cells   map[CellKind]map[string]InventoryCell
	Scanned map[CellKind][]string // nil entry for a kind scanned in full
	Kinds   []CellKind            // kinds whose directory was scanned
	// Empty marks the kinds whose directory holds no cell file at all. An
	// empty directory where cells were recorded is what an unmounted volume
	// usually looks like (an empty mount point, a directory of the image),
	// so RecordInventory keeps the kind's present rows then.
	Empty map[CellKind]bool
}

// Present reports whether the scan found the cell.
func (inv Inventory) Present(kind CellKind, cell string) bool {
	_, ok := inv.Cells[kind][cell]
	return ok
}

// Count returns how many of cells the scan found.
func (inv Inventory) Count(kind CellKind, cells []string) int {
	n := 0
	for _, c := range cells {
		if inv.Present(kind, c) {
			n++
		}
	}
	return n
}

// ScanScope restricts an inventory scan.
type ScanScope struct {
	Kinds []CellKind // nil: every kind with files
	BBox  *BBox      // nil: every cell on disk; else the desired cells of the box
}

// ScanInventory looks for the files of the geodata grids. A cell is present
// when its file exists and is not empty (coverage: when every layer of
// CoverageLayers has it). With a bbox only the desired cells of the box are
// looked at; without one the directories are listed. A kind whose directory
// does not exist (coverage: or has no directory of a required layer) is left
// out of the result, Kinds and Scanned included, with a warning in the log:
// a missing mount usually shows up as a missing path and must never be taken
// for missing cells, so RecordInventory then keeps the kind's rows. A kind
// whose directory exists but holds no cell file is marked Empty, for the
// same reason. Other read errors fail the scan.
func ScanInventory(d Dirs, scope ScanScope) (Inventory, error) {
	kinds := scope.Kinds
	if kinds == nil {
		kinds = AllCellKinds
	}
	inv := Inventory{Cells: map[CellKind]map[string]InventoryCell{}, Scanned: map[CellKind][]string{},
		Empty: map[CellKind]bool{}}
	for _, kind := range kinds {
		dir, ok := d.KindDir(kind)
		if !ok {
			continue
		}
		exists, err := kindDirExists(kind, dir)
		if err != nil {
			return Inventory{}, err
		}
		if !exists {
			slog.Warn("geodata: grid directory missing, its cells are not scanned", "kind", kind, "dir", dir)
			continue
		}
		var cells map[string]InventoryCell
		if scope.BBox != nil {
			ids := CellIDsFor(kind, *scope.BBox)
			inv.Scanned[kind] = ids
			cells, err = statCells(kind, dir, ids)
		} else {
			inv.Scanned[kind] = nil
			cells, err = listCells(kind, dir)
		}
		if err != nil {
			return Inventory{}, err
		}
		if len(cells) == 0 {
			has, err := hasCellFile(kind, dir)
			if err != nil {
				return Inventory{}, err
			}
			inv.Empty[kind] = !has
		}
		inv.Cells[kind] = cells
		inv.Kinds = append(inv.Kinds, kind)
	}
	return inv, nil
}

// kindDirExists reports whether the directory of kind exists; for coverage
// the base directory must hold the directory of at least one required layer.
func kindDirExists(kind CellKind, dir string) (bool, error) {
	paths := []string{dir}
	if kind == KindCoverageTile {
		paths = paths[:0]
		for _, l := range CoverageLayers {
			paths = append(paths, filepath.Join(dir, l))
		}
	}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("%s directory: %w", kind, err)
		}
		if fi.IsDir() {
			return true, nil
		}
	}
	return false, nil
}

// hasCellFile reports whether dir (for coverage: the directory of the first
// required layer) holds at least one entry named like a cell of kind,
// whatever its size. It reads the directory in batches and stops at the
// first match.
func hasCellFile(kind CellKind, dir string) (bool, error) {
	if kind == KindCoverageTile {
		dir = filepath.Join(dir, CoverageLayers[0])
	}
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s directory: %w", kind, err)
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(256)
		for _, e := range entries {
			if _, ok := cellIDFromFileName(kind, e.Name()); ok && !e.IsDir() {
				return true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("%s directory: %w", kind, err)
		}
	}
}

// statFile returns the size and time of a non-empty regular file; ok false
// when it does not exist or is empty.
func statFile(path string) (int64, time.Time, bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, time.Time{}, false, nil
	}
	if err != nil {
		return 0, time.Time{}, false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return 0, time.Time{}, false, nil
	}
	return fi.Size(), fi.ModTime(), true, nil
}

// coverageLayerDirs lists the layer directories under the coverage base: the
// required layers first, then every other directory (internal inputs).
func coverageLayerDirs(base string) ([]string, error) {
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read coverage directory: %w", err)
	}
	out := slices.Clone(CoverageLayers)
	for _, e := range entries {
		if e.IsDir() && !slices.Contains(out, e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// statCoverageCell returns the cell when every required layer has its file.
func statCoverageCell(base string, layers []string, file string) (InventoryCell, bool, error) {
	var c InventoryCell
	for i, layer := range layers {
		size, mod, ok, err := statFile(filepath.Join(base, layer, file))
		if err != nil {
			return InventoryCell{}, false, fmt.Errorf("coverage layer %s: %w", layer, err)
		}
		if !ok {
			if i < len(CoverageLayers) {
				return InventoryCell{}, false, nil
			}
			continue
		}
		c.SizeBytes += size
		if mod.After(c.ModTime) {
			c.ModTime = mod
		}
	}
	return c, true, nil
}

func statCells(kind CellKind, dir string, ids []string) (map[string]InventoryCell, error) {
	out := map[string]InventoryCell{}
	var layers []string
	if kind == KindCoverageTile {
		var err error
		if layers, err = coverageLayerDirs(dir); err != nil || layers == nil {
			return out, err
		}
	}
	for _, id := range ids {
		cell, err := ParseCell(kind, id)
		if err != nil {
			return nil, err
		}
		name, ok := cell.FileName()
		if !ok {
			continue
		}
		if kind == KindCoverageTile {
			c, ok, err := statCoverageCell(dir, layers, name)
			if err != nil {
				return nil, err
			}
			if ok {
				out[id] = c
			}
			continue
		}
		size, mod, ok, err := statFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", kind, id, err)
		}
		if ok {
			out[id] = InventoryCell{SizeBytes: size, ModTime: mod}
		}
	}
	return out, nil
}

// cellIDFromFileName parses a file name of kind back to a cell id; false for
// files that are not cells (temp files, side files, other names).
func cellIDFromFileName(kind CellKind, name string) (string, bool) {
	var stem string
	switch kind {
	case KindDEMCell:
		stem = strings.TrimSuffix(name, ".hgt")
		if stem == name {
			return "", false
		}
	case KindRoutingTile:
		s, ok := strings.CutPrefix(name, "tile_")
		if !ok {
			return "", false
		}
		stem = strings.TrimSuffix(s, ".bin")
		if stem == s {
			return "", false
		}
	case KindCoverageTile:
		stem = strings.TrimSuffix(name, ".bin")
		if stem == name {
			return "", false
		}
	case KindBRouterSegment:
		stem = strings.TrimSuffix(name, ".rd5")
		if stem == name {
			return "", false
		}
	default:
		return "", false
	}
	c, err := ParseCell(kind, stem)
	if err != nil {
		return "", false
	}
	return c.ID(), true
}

func listCells(kind CellKind, dir string) (map[string]InventoryCell, error) {
	if kind == KindCoverageTile {
		// A cell is a candidate when the first required layer has it.
		entries, err := os.ReadDir(filepath.Join(dir, CoverageLayers[0]))
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]InventoryCell{}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read coverage directory: %w", err)
		}
		var ids []string
		for _, e := range entries {
			if id, ok := cellIDFromFileName(kind, e.Name()); ok {
				ids = append(ids, id)
			}
		}
		return statCells(kind, dir, ids)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]InventoryCell{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s directory: %w", kind, err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if id, ok := cellIDFromFileName(kind, e.Name()); ok {
			ids = append(ids, id)
		}
	}
	return statCells(kind, dir, ids)
}

// Artifacts converts the scan into present artifact rows with the given
// origin, ordered by kind and cell. BuiltAt is the file time.
func (inv Inventory) Artifacts(origin string) []Artifact {
	var out []Artifact
	for _, kind := range AllCellKinds {
		cells := inv.Cells[kind]
		ids := make([]string, 0, len(cells))
		for id := range cells {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			c := cells[id]
			size, built, o := c.SizeBytes, c.ModTime, origin
			out = append(out, Artifact{Kind: kind, Cell: id, State: ArtifactPresent, Origin: &o, BuiltAt: &built, SizeBytes: &size})
		}
	}
	return out
}

// RecordInventory writes a scan to geo_artifacts: every cell found becomes
// (or stays) present with its size and file time; an existing row keeps its
// origin, a new row gets origin. A row that was present keeps its
// input_version (a landmark run rewrites tile files without changing what
// they were built from); a row that becomes present from empty loses it, as
// nothing records what the found file was built from. A failed row stays
// failed with its error although its file is found: a failed build keeps
// the file it could not replace, and the failure must stay visible until a
// build of the cell succeeds (the steps retry failed cells). A present row
// of a scanned cell whose file is gone is deleted (the cell is then "never
// built" again), unless the kind's directory holds no cell file at all
// (Inventory.Empty): that looks like a volume that is not mounted, so the
// rows are kept and a warning is logged. Rows in state empty or failed of
// cells that were not found are left alone: empty is never inferred from a
// missing file, and the scan does not create it.
func RecordInventory(ctx context.Context, q Querier, inv Inventory, origin string) error {
	arts := inv.Artifacts(origin)
	if len(arts) > 0 {
		kinds := make([]string, len(arts))
		cells := make([]string, len(arts))
		sizes := make([]int64, len(arts))
		built := make([]time.Time, len(arts))
		for i, t := range arts {
			if _, err := ParseCell(t.Kind, t.Cell); err != nil {
				return err
			}
			kinds[i], cells[i], sizes[i], built[i] = string(t.Kind), t.Cell, *t.SizeBytes, *t.BuiltAt
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO geo_artifacts (kind, cell, state, origin, built_at, size_bytes, error, updated_at)
			SELECT k, c, 'present', $5, b, sz, NULL, now()
			  FROM unnest($1::text[], $2::text[], $3::bigint[], $4::timestamptz[]) AS u(k, c, sz, b)
			ON CONFLICT (kind, cell) DO UPDATE SET
			    state = 'present', origin = COALESCE(geo_artifacts.origin, EXCLUDED.origin),
			    input_version = CASE WHEN geo_artifacts.state = 'present' THEN geo_artifacts.input_version END,
			    built_at = EXCLUDED.built_at, size_bytes = EXCLUDED.size_bytes, error = NULL, updated_at = now()
			 WHERE geo_artifacts.state <> 'failed'
			   AND (geo_artifacts.state <> 'present'
			    OR geo_artifacts.size_bytes IS DISTINCT FROM EXCLUDED.size_bytes
			    OR geo_artifacts.built_at IS DISTINCT FROM EXCLUDED.built_at)`,
			kinds, cells, sizes, built, origin); err != nil {
			return fmt.Errorf("record inventory: %w", err)
		}
	}
	for _, kind := range inv.Kinds {
		found := make([]string, 0, len(inv.Cells[kind]))
		for id := range inv.Cells[kind] {
			found = append(found, id)
		}
		scanned, inScope := inv.Scanned[kind]
		if !inScope {
			continue
		}
		if inv.Empty[kind] {
			var kept int64
			if err := q.QueryRow(ctx, `
				SELECT count(*) FROM geo_artifacts
				 WHERE kind = $1 AND state = 'present' AND ($2::text[] IS NULL OR cell = ANY($2::text[]))`,
				string(kind), scanned).Scan(&kept); err != nil {
				return fmt.Errorf("record inventory: count %s cells: %w", kind, err)
			}
			if kept > 0 {
				slog.Warn("geodata: grid directory holds no cell file, its recorded cells are kept (volume not mounted?)",
					"kind", kind, "present_rows", kept)
			}
			continue
		}
		if _, err := q.Exec(ctx, `
			DELETE FROM geo_artifacts
			 WHERE kind = $1 AND state = 'present' AND NOT (cell = ANY($2::text[]))
			   AND ($3::text[] IS NULL OR cell = ANY($3::text[]))`,
			string(kind), found, scanned); err != nil {
			return fmt.Errorf("record inventory: drop missing %s cells: %w", kind, err)
		}
	}
	return nil
}

// AreaInventory is the apply run's InventoryScanner: it scans the desired
// cells of the area's bbox for the given kinds and records them. Cells new to
// geo_artifacts get origin download (elevation, segments) or build (coverage,
// routing tiles); existing rows keep theirs.
type AreaInventory struct {
	DB   Querier
	Dirs Dirs
}

// NewInventoryScanner returns the InventoryScanner over the data directories
// d that records into db.
func NewInventoryScanner(db Querier, d Dirs) AreaInventory { return AreaInventory{DB: db, Dirs: d} }

// ScanArea implements InventoryScanner.
func (s AreaInventory) ScanArea(ctx context.Context, a Area, kinds []CellKind) error {
	bbox := a.BBox
	byOrigin := map[string][]CellKind{}
	for _, k := range kinds {
		origin := OriginBuild
		if k == KindDEMCell || k == KindBRouterSegment {
			origin = OriginDownload
		}
		byOrigin[origin] = append(byOrigin[origin], k)
	}
	for _, origin := range []string{OriginDownload, OriginBuild} {
		if len(byOrigin[origin]) == 0 {
			continue
		}
		inv, err := ScanInventory(s.Dirs, ScanScope{Kinds: byOrigin[origin], BBox: &bbox})
		if err != nil {
			return fmt.Errorf("inventory of area %s: %w", a.ID, err)
		}
		if err := RecordInventory(ctx, s.DB, inv, origin); err != nil {
			return fmt.Errorf("inventory of area %s: %w", a.ID, err)
		}
	}
	return nil
}
