package geodata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// BuildVersion is a number per kind that developers bump when the builder
// of the kind changes its output for the same inputs. It is part of every
// input version, so a bump makes every cell of the kind with a stored
// version outdated. A cell without a stored version (adopted, or built
// before the versions were recorded) predates every bump above 1: once the
// number of its kind is above 1, CellsToBuild counts it as outdated too.
var BuildVersion = map[CellKind]int{
	KindRoutingTile:      1,
	KindCoverageTile:     1,
	KindBRouterSegment:   1,
	KindDEMCell:          1,
	KindRoutingLandmarks: 1,
}

// Values of the geodata.brouter_mode setting: how segments are made.
const (
	BRouterModeDownload = "download" // segments come from upstream
	BRouterModeBuild    = "build"    // segments are built from the areas' map data
)

// VersionEnv is what input versions read besides the database: the data
// directories, the segment builder's profile directory and jar, and the
// segment mode ("" counts as download).
type VersionEnv struct {
	Dirs        Dirs
	ProfilesDir string // BROUTER_PROFILES_DIR: lookups.dat and the build profiles
	BRouterJar  string // the segment builder's jar
	Mode        string // BRouterModeDownload | BRouterModeBuild

	// builder holds the hashes of the profiles and the jar once they were
	// read (Snapshot); nil reads them at every use.
	builder *builderMemo
}

// builderMemo holds the segment builder's file hashes of one snapshot.
type builderMemo struct {
	once  sync.Once
	files []versionFile
	err   error
}

// Snapshot returns env that reads the segment builder's files (profiles and
// jar) at most once: every version computed from it, and from the copies
// Policy.VersionEnv derives, sees them as they were at the first use. One
// request or one run takes a snapshot; a long-lived env must not, or it
// would miss later changes of the files.
func (e VersionEnv) Snapshot() VersionEnv {
	e.builder = &builderMemo{}
	return e
}

func (e VersionEnv) buildsSegments() bool { return e.Mode == BRouterModeBuild }

// SegmentSourceBuffer is the margin in degrees around a 5° cell within which
// an area's map data feeds the cell's local segment build; the build clips
// its sources to the cell plus this margin.
const SegmentSourceBuffer = 0.1

// segmentProfileFiles are the files of the profile directory the segment
// build reads; other profiles in the directory do not count.
var segmentProfileFiles = []string{osm.LookupsFile, "all.brf", "trekking.brf", "softaccess.brf"}

// segmentDEMDirs are the elevation directories the segment build reads, in
// the roles the builder gives them.
var segmentDEMDirs = []string{"sonny-05", "glo30"}

// demCellSource is the source name of the downloaded elevation cells.
const demCellSource = demGridSubdir

// inputBox returns the box whose map data a cell of kind is built from:
// coverage and routing tiles read beyond their cell (coverage up to 0.6°,
// tiles 0.02°), so the cell and its eight neighbours; segments their cell
// plus SegmentSourceBuffer. ok is false for kinds without map data input.
func inputBox(c Cell) (BBox, bool) {
	b := c.BBox()
	var m float64
	switch c.Kind {
	case KindRoutingTile, KindCoverageTile:
		m = 1
	case KindBRouterSegment:
		m = SegmentSourceBuffer
	default:
		return BBox{}, false
	}
	return BBox{MinLon: b.MinLon - m, MinLat: b.MinLat - m, MaxLon: b.MaxLon + m, MaxLat: b.MaxLat + m}, true
}

// InputAreas returns the areas whose map data a cell of kind is built from,
// sorted by id: for coverage and routing tiles the areas whose map data is
// in the tables (mapDataInTables) and whose bbox intersects the cell and
// its eight neighbours; for segments the areas whose source file the build
// reads (segmentSourceArea) and whose bbox intersects the cell plus
// SegmentSourceBuffer. Elevation cells and landmarks have none.
func InputAreas(c Cell, areas []Area) []Area {
	box, ok := inputBox(c)
	if !ok {
		return nil
	}
	feeds := mapDataInTables
	if c.Kind == KindBRouterSegment {
		feeds = segmentSourceArea
	}
	var out []Area
	for _, a := range areas {
		if feeds(a) && a.BBox.Intersects(box) {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(x, y Area) int { return strings.Compare(x.ID, y.ID) })
	return out
}

// mapDataInTables reports whether the area's map data is in the tables: it
// was imported (osm_generation > 0) and the area has osm_data, or its
// removal (remove_osm, delete) is pending. A pending removal has already
// taken osm_data out of the features, but the rows stay until the removal
// step ran, which resets the generation (or deletes the area). Until then a
// neighbour built meanwhile reads them, so its version must name the area:
// otherwise it would look current after the rows are gone.
func mapDataInTables(a Area) bool {
	if a.OSMGeneration == 0 {
		return false
	}
	return a.HasFeature(FeatureOSMData) || a.HasOp(OpRemoveOSM) || a.HasOp(OpDelete)
}

// segmentSourceArea reports whether the segment build reads the area's
// source file: its map data is available. The build reads files, not the
// tables, so an area on its way out feeds no segment: its file may be gone
// already, or go with the removal, and a segment built from it would keep
// the removed map data.
func segmentSourceArea(a Area) bool {
	return a.MapDataAvailable()
}

// Version documents. Hashed as JSON; field order is fixed by the structs and
// every list is sorted, so equal inputs give equal versions.

type versionArea struct {
	ID         string          `json:"id"`
	Generation int64           `json:"gen"`
	Sources    []versionSource `json:"sources,omitempty"`
}

type versionSource struct {
	ID        string `json:"id"`
	Sequence  *int64 `json:"seq"`
	Timestamp string `json:"ts"`
}

type versionFile struct {
	Name  string `json:"name"`
	Dir   string `json:"dir,omitempty"`  // directory the file was found in ("" = none)
	Size  int64  `json:"size,omitempty"` // elevation files: size and mtime
	MTime int64  `json:"mtime,omitempty"`
	Hash  string `json:"hash,omitempty"` // profile and jar files: content hash
}

type versionDoc struct {
	Kind     CellKind      `json:"kind"`
	Build    int           `json:"build"`
	Format   uint32        `json:"format,omitempty"`
	Source   string        `json:"source,omitempty"`
	Areas    []versionArea `json:"areas,omitempty"`
	DEM      []versionFile `json:"dem,omitempty"`
	Coverage string        `json:"coverage,omitempty"`
	Files    []versionFile `json:"files,omitempty"`
	Tiles    []string      `json:"tiles,omitempty"` // landmarks: "<cell>=<version>" of present tiles
}

func (d versionDoc) hash() (string, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func versionAreas(c Cell, areas []Area, withSources bool) []versionArea {
	in := InputAreas(c, areas)
	out := make([]versionArea, len(in))
	for i, a := range in {
		out[i] = versionArea{ID: a.ID, Generation: a.OSMGeneration}
		if withSources {
			for _, id := range slices.Sorted(maps.Keys(a.OSMImportedSources)) {
				s := a.OSMImportedSources[id]
				vs := versionSource{ID: id, Sequence: s.Sequence}
				if s.SourceTimestamp != nil {
					vs.Timestamp = s.SourceTimestamp.UTC().Format(time.RFC3339Nano)
				}
				out[i].Sources = append(out[i].Sources, vs)
			}
		}
	}
	return out
}

// statHGT returns the elevation file name in the first of dirs holding it
// (dirs in read order), with its size and mtime. Dir is "" when no
// directory has it.
func statHGT(name string, dirs []string) (versionFile, error) {
	for _, dir := range dirs {
		fi, err := os.Stat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return versionFile{}, fmt.Errorf("stat elevation file: %w", err)
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		return versionFile{Name: name, Dir: filepath.Base(dir), Size: fi.Size(), MTime: fi.ModTime().UnixNano()}, nil
	}
	return versionFile{Name: name}, nil
}

// tileDEM returns the elevation inputs of a routing tile: every HGT cell of
// the tile's bbox expanded by the builder's border, in the directory the
// builder reads it from.
func tileDEM(c Cell, demDir string) ([]versionFile, error) {
	tileID := graph.TileIDFromCoord(float64(c.Lat)+0.5, float64(c.Lon)+0.5)
	var dirs []string
	if demDir != "" {
		dirs = dem.HGTDirsForConfig(demDir)
	}
	var out []versionFile
	for _, h := range dem.HGTCellsForBBox(graph.TileBBoxExpanded(tileID, graph.BorderBuffer)) {
		f, err := statHGT(h.FileName(), dirs)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// segmentDEM returns the elevation inputs of a 5° segment: its 25 HGT
// cells in each directory the segment build reads, directory by directory
// (a file absent from a directory has no Dir).
func segmentDEM(c Cell, demDir string) ([]versionFile, error) {
	var out []versionFile
	for _, sub := range segmentDEMDirs {
		var dirs []string
		if demDir != "" {
			dirs = []string{filepath.Join(demDir, sub)}
		}
		for lat := c.Lat; lat < c.Lat+5; lat++ {
			for lon := c.Lon; lon < c.Lon+5; lon++ {
				f, err := statHGT(dem.HGTCell{Lat: lat, Lon: lon}.FileName(), dirs)
				if err != nil {
					return nil, err
				}
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// fileHashes caches content hashes by path, size and mtime: profiles and the
// jar are read for every version computation.
var fileHashes = struct {
	sync.Mutex
	m map[string]fileHash
}{m: map[string]fileHash{}}

type fileHash struct {
	size  int64
	mtime time.Time
	hash  string
}

// hashFile returns the hex SHA-256 of the file's content, or "" when the
// path is empty or the file does not exist.
func hashFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	fileHashes.Lock()
	h, ok := fileHashes.m[path]
	fileHashes.Unlock()
	if ok && h.size == fi.Size() && h.mtime.Equal(fi.ModTime()) {
		return h.hash, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", filepath.Base(path), err)
	}
	h = fileHash{size: fi.Size(), mtime: fi.ModTime(), hash: hex.EncodeToString(sum.Sum(nil))}
	fileHashes.Lock()
	fileHashes.m[path] = h
	fileHashes.Unlock()
	return h.hash, nil
}

// tileHeaders caches the versions in the header of routing tile files by
// path, size and mtime: CellsToBuild reads them for every tile.
var tileHeaders = struct {
	sync.Mutex
	m map[string]tileHeader
}{m: map[string]tileHeader{}}

type tileHeader struct {
	size    int64
	mtime   time.Time
	format  uint32
	content uint16
	ok      bool
}

// readTileHeader returns the header of the file of routing tile id in dir. ok
// is false when the file is missing, cannot be read or has no tile header:
// nothing can be told from it then, and the inventory decides about it.
func readTileHeader(dir, id string) (h tileHeader, ok bool) {
	if dir == "" {
		return h, false
	}
	c, err := ParseCell(KindRoutingTile, id)
	if err != nil {
		return h, false
	}
	name, ok := c.FileName()
	if !ok {
		return h, false
	}
	path := filepath.Join(dir, name)
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return h, false
	}
	tileHeaders.Lock()
	h, hit := tileHeaders.m[path]
	tileHeaders.Unlock()
	if hit && h.size == fi.Size() && h.mtime.Equal(fi.ModTime()) {
		return h, h.ok
	}
	h = tileHeader{size: fi.Size(), mtime: fi.ModTime()}
	h.format, h.content, err = graph.TileVersions(path)
	h.ok = err == nil
	tileHeaders.Lock()
	tileHeaders.m[path] = h
	tileHeaders.Unlock()
	return h, h.ok
}

// tileFormatOutdated reports whether the file of routing tile id in dir
// carries another format version than graph.FormatVersion.
func tileFormatOutdated(dir, id string) bool {
	h, ok := readTileHeader(dir, id)
	return ok && h.format != graph.FormatVersion
}

// tileContentOlder reports whether the file of routing tile id in dir was
// built with an older graph.ContentVersion.
func tileContentOlder(dir, id string) bool {
	h, ok := readTileHeader(dir, id)
	return ok && h.content < graph.ContentVersion
}

// segmentBuilderFiles returns the content hashes of the profile files the
// segment build reads and of the builder jar.
func segmentBuilderFiles(env VersionEnv) ([]versionFile, error) {
	if m := env.builder; m != nil {
		m.once.Do(func() { m.files, m.err = readSegmentBuilderFiles(env) })
		return slices.Clone(m.files), m.err
	}
	return readSegmentBuilderFiles(env)
}

func readSegmentBuilderFiles(env VersionEnv) ([]versionFile, error) {
	var out []versionFile
	for _, name := range segmentProfileFiles {
		path := ""
		if env.ProfilesDir != "" {
			path = filepath.Join(env.ProfilesDir, name)
		}
		h, err := hashFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, versionFile{Name: name, Hash: h})
	}
	h, err := hashFile(env.BRouterJar)
	if err != nil {
		return nil, err
	}
	return append(out, versionFile{Name: "jar", Hash: h}), nil
}

// coverageInput is what a routing tile records of its coverage cell: the
// state and the time the cell was built.
func coverageInput(a Artifact, ok bool) string {
	if !ok {
		return "none"
	}
	s := a.State
	if a.BuiltAt != nil {
		s += "@" + a.BuiltAt.UTC().Format(time.RFC3339Nano)
	}
	return s
}

// presentTiles returns the stored versions of the present routing tiles,
// keyed by cell ("" for a tile without version).
func presentTiles(ctx context.Context, q Querier) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT cell, COALESCE(input_version, '') FROM geo_artifacts
		WHERE kind = $1 AND state = 'present'`, string(KindRoutingTile))
	if err != nil {
		return nil, fmt.Errorf("list routing tiles: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var c, v string
		if err := rows.Scan(&c, &v); err != nil {
			return nil, err
		}
		out[c] = v
	}
	return out, rows.Err()
}

func landmarkDoc(tiles map[string]string) versionDoc {
	ids := slices.Sorted(maps.Keys(tiles))
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = id + "=" + tiles[id]
	}
	return versionDoc{Kind: KindRoutingLandmarks, Build: BuildVersion[KindRoutingLandmarks],
		Format: graph.FormatVersion, Tiles: list}
}

// InputVersions returns the current input version of each cell of kind:
// the hex SHA-256 over everything the cell is built from.
//
//   - routing_tile: (area id, osm_generation) of InputAreas, the elevation
//     cells the tile reads and their directory, the coverage cell's state
//     and built_at, graph.FormatVersion, BuildVersion.
//   - coverage_tile: InputAreas generations, BuildVersion.
//   - brouter_segment in build mode: InputAreas generations with the source
//     state their last import read, the 25 elevation cells in both
//     directories the build reads, the profile and jar hashes,
//     BuildVersion. In download mode the version is the upstream validator,
//     which only a request can tell: no entry is returned.
//   - dem_cell: the source name, BuildVersion.
//   - routing_landmarks: the cells and versions of every present routing
//     tile, graph.FormatVersion, BuildVersion.
//
// areas are all areas (the caller's ListAreas); cells are ids of kind.
func InputVersions(ctx context.Context, q Querier, env VersionEnv, kind CellKind, cells []string,
	areas []Area) (map[string]string, error) {
	parsed := make([]Cell, len(cells))
	for i, id := range cells {
		c, err := ParseCell(kind, id)
		if err != nil {
			return nil, err
		}
		parsed[i] = c
	}
	out := make(map[string]string, len(cells))
	if len(cells) == 0 || (kind == KindBRouterSegment && !env.buildsSegments()) {
		return out, nil
	}

	var (
		coverage map[string]Artifact
		builder  []versionFile
		tiles    map[string]string
		err      error
	)
	switch kind {
	case KindRoutingTile:
		if coverage, err = ListArtifacts(ctx, q, KindCoverageTile, cells); err != nil {
			return nil, err
		}
	case KindBRouterSegment:
		if builder, err = segmentBuilderFiles(env); err != nil {
			return nil, err
		}
	case KindRoutingLandmarks:
		if tiles, err = presentTiles(ctx, q); err != nil {
			return nil, err
		}
	}

	for _, c := range parsed {
		d := versionDoc{Kind: kind, Build: BuildVersion[kind]}
		switch kind {
		case KindRoutingTile:
			d.Format = graph.FormatVersion
			d.Areas = versionAreas(c, areas, false)
			if d.DEM, err = tileDEM(c, env.Dirs.DEM); err != nil {
				return nil, err
			}
			cov, ok := coverage[c.ID()]
			d.Coverage = coverageInput(cov, ok)
		case KindCoverageTile:
			d.Areas = versionAreas(c, areas, false)
		case KindBRouterSegment:
			d.Areas = versionAreas(c, areas, true)
			if d.DEM, err = segmentDEM(c, env.Dirs.DEM); err != nil {
				return nil, err
			}
			d.Files = builder
		case KindDEMCell:
			d.Source = demCellSource
		case KindRoutingLandmarks:
			d = landmarkDoc(tiles)
		}
		v, err := d.hash()
		if err != nil {
			return nil, err
		}
		out[c.ID()] = v
	}
	return out, nil
}

// CellStatus lists the cells of a CellsToBuild call that need work, each in
// the order of the input.
type CellStatus struct {
	Missing  []string // no row: never built or downloaded
	Failed   []string // the last build or download failed
	Outdated []string // present or empty, built from inputs that changed since
	// OlderContent lists the present routing tiles that are current, but were
	// built with an older graph.ContentVersion, as the header of their file
	// tells. They need no work: building all of them takes hours, and an
	// outdated cell would start that with the next update. The administration
	// points to the rebuild, which an admin starts.
	OlderContent []string
}

// All returns every cell needing work: missing, failed and outdated, in id
// order. Cells with older content are not among them.
func (s CellStatus) All() []string {
	out := slices.Concat(s.Missing, s.Failed, s.Outdated)
	slices.Sort(out)
	return out
}

// CellsToBuild sorts the given cells of kind (normally desired cells) into
// those that need a build or download. A present or empty cell is outdated
// when its stored input version differs from InputVersions. A cell without
// a stored version (adopted, or built before versions were recorded)
// counts as current until something it is built from changes, as far as the
// stored state and its file tell. Such a cell is outdated once the
// BuildVersion of its kind is above 1 (it predates the bump), and else:
//
//   - coverage_tile: current while every area of InputAreas with the
//     feature has built it from its current import (derived_generation =
//     osm_generation);
//   - routing_tile: as coverage_tile, and while the header of its file
//     carries graph.FormatVersion (a file in an older format is outdated);
//   - routing_landmarks: current while no present routing tile has a
//     version (no tile was built since);
//   - dem_cell: current;
//   - brouter_segment: in build mode outdated (a downloaded or adopted
//     segment is replaced by a local build); in download mode no segment is
//     ever outdated, as only a conditional request can tell.
func CellsToBuild(ctx context.Context, q Querier, env VersionEnv, kind CellKind, cells []string,
	areas []Area) (CellStatus, error) {
	var st CellStatus
	if len(cells) == 0 {
		return st, nil
	}
	rows, err := ListArtifacts(ctx, q, kind, cells)
	if err != nil {
		return st, err
	}
	var compare []string
	for _, id := range cells {
		if _, err := ParseCell(kind, id); err != nil {
			return st, err
		}
		r, ok := rows[id]
		switch {
		case !ok:
			st.Missing = append(st.Missing, id)
		case r.State == ArtifactFailed:
			st.Failed = append(st.Failed, id)
		default:
			compare = append(compare, id)
		}
	}
	if len(compare) == 0 || (kind == KindBRouterSegment && !env.buildsSegments()) {
		return st, nil
	}
	current, err := InputVersions(ctx, q, env, kind, compare, areas)
	if err != nil {
		return st, err
	}
	var tilesVersioned *bool
	for _, id := range compare {
		r := rows[id]
		var outdated bool
		if r.InputVersion != nil {
			outdated = *r.InputVersion != current[id]
		} else if BuildVersion[kind] > 1 {
			outdated = true
		} else {
			switch kind {
			case KindRoutingTile:
				outdated = !generationsCurrent(id, kind, FeatureRoutingBadRouter, areas) ||
					tileFormatOutdated(env.Dirs.Routing, id)
			case KindCoverageTile:
				outdated = !generationsCurrent(id, kind, FeatureCoverage, areas)
			case KindBRouterSegment:
				outdated = true
			case KindRoutingLandmarks:
				if tilesVersioned == nil {
					v, err := anyTileVersioned(ctx, q)
					if err != nil {
						return st, err
					}
					tilesVersioned = &v
				}
				outdated = *tilesVersioned
			}
		}
		switch {
		case outdated:
			st.Outdated = append(st.Outdated, id)
		case kind == KindRoutingTile && r.State == ArtifactPresent && tileContentOlder(env.Dirs.Routing, id):
			st.OlderContent = append(st.OlderContent, id)
		}
	}
	return st, nil
}

// generationsCurrent reports whether every input area of the cell that has
// feature f built it from its current import.
func generationsCurrent(id string, kind CellKind, f Feature, areas []Area) bool {
	c, err := ParseCell(kind, id)
	if err != nil {
		return false
	}
	for _, a := range InputAreas(c, areas) {
		if a.HasFeature(f) && a.DerivedGeneration[f] != a.OSMGeneration {
			return false
		}
	}
	return true
}

func anyTileVersioned(ctx context.Context, q Querier) (bool, error) {
	var ok bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM geo_artifacts
		WHERE kind = $1 AND state = 'present' AND input_version IS NOT NULL)`, string(KindRoutingTile)).Scan(&ok); err != nil {
		return false, fmt.Errorf("check routing tile versions: %w", err)
	}
	return ok, nil
}
