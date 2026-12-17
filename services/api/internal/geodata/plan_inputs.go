package geodata

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// ---------------------------------------------------------------------------
// Inputs of one area
// ---------------------------------------------------------------------------

// areaInputs is the data the steps of an area are decided on.
type areaInputs struct {
	sources      map[string]Source // by id; a source without row is absent
	sizes        map[string]planSize
	importedCats []string // osm_import_regions.categories; nil without row
	cells        map[CellKind]CellCounts
	// build holds, per grid kind of the area's features, the desired cells
	// of its bbox that are missing, failed or outdated (CellsToBuild).
	build map[CellKind]CellStatus
	// policy is the derived data policy the run would apply.
	policy Policy
	// tiles is what the routing tiles on disk hold (landmark estimate).
	tiles  tileNodes
	tooOld map[string]bool // source id → too old to patch
	// filtered is the state of each source's filtered copy on disk.
	filtered map[string]filteredCopy
	// extract is the own file of a rectangle area with map data.
	extract extractFile
}

// extractFile is the estimate of a rectangle's own file, cut out of its
// sources by osm_extract.
type extractFile struct {
	bytes    int64        // estimated size
	present  int64        // size of the file on disk; 0 without one
	filtered filteredCopy // the import's filtered copy of it
	// stale: the file is missing or older than a source file on disk, so an
	// import cuts it again (ensureExtract) when osm_extract does not run.
	stale bool
}

// minExtractBytes is the smallest estimate of a rectangle's own file.
const minExtractBytes = 10 * mb

// countryBoundaryShare is the allowance for the country boundaries
// osm_extract copies whole out of a country or territory source (relations
// with admin_level=2 and their members), which the extract keeps, as a share
// of the source's size. Measured copies were 1.3 to 3.5 % of their source
// (0.12 MB of a 3.5 MB file to 5.4 MB of a 430 MB one).
const countryBoundaryShare = 0.05

// minCountryBoundaryBytes is the smallest country boundary allowance.
const minCountryBoundaryBytes = 1 * mb

// countryBoundaryAllowance returns the allowance for the country boundaries
// of a country or territory source of the given size.
func countryBoundaryAllowance(sourceBytes int64) float64 {
	return max(countryBoundaryShare*float64(sourceBytes), minCountryBoundaryBytes)
}

// extractEstimate returns the estimated size of a rectangle's own file: per
// source its size times the share of its catalogue bbox the rectangle
// covers (a source the catalogue does not know counts whole), plus, with
// boundaries (countryBoundariesWanted), countryBoundaryAllowance per country
// or territory source; at least minExtractBytes.
func extractEstimate(b BBox, sources []string, sizes map[string]planSize, boundaries bool) int64 {
	var est float64
	for _, id := range sources {
		share := 1.0
		if r, ok := osm.RegionByID(id); ok {
			share = bboxShare(b, RegionBBox(r))
			if boundaries && (r.Class == osm.ClassCountry || r.Class == osm.ClassTerritory) {
				est += countryBoundaryAllowance(sizes[id].bytes)
			}
		}
		est += share * float64(sizes[id].bytes)
	}
	return max(int64(est), minExtractBytes)
}

// bboxShare returns the share of src that b covers (0..1); 1 for a
// degenerate src.
func bboxShare(b, src BBox) float64 {
	full := src.AreaSqDeg()
	if full <= 0 {
		return 1
	}
	w := min(b.MaxLon, src.MaxLon) - max(b.MinLon, src.MinLon)
	h := min(b.MaxLat, src.MaxLat) - max(b.MinLat, src.MinLat)
	if w <= 0 || h <= 0 {
		return 0
	}
	return min(w*h/full, 1)
}

// importFile is a file osm_import reads: a source of a catalogue area, or
// the own file of a rectangle.
type importFile struct {
	bytes    int64
	measured bool
	filtered filteredCopy
}

// importFiles returns the files osm_import of a reads.
func (in areaInputs) importFiles(a Area) []importFile {
	if a.Kind == AreaKindBBox {
		return []importFile{{bytes: in.extract.bytes, filtered: in.extract.filtered}}
	}
	out := make([]importFile, 0, len(a.SourceIDs))
	for _, id := range a.SourceIDs {
		out = append(out, importFile{bytes: in.sizes[id].bytes, measured: in.sizes[id].measured, filtered: in.filtered[id]})
	}
	return out
}

// importBytes returns the size of the files osm_import of a reads.
func (in areaInputs) importBytes(a Area) int64 {
	var n int64
	for _, f := range in.importFiles(a) {
		n += f.bytes
	}
	return n
}

// sourceBytes returns the size of a's source files.
func (in areaInputs) sourceBytes(a Area) int64 {
	var n int64
	for _, id := range a.SourceIDs {
		n += in.sizes[id].bytes
	}
	return n
}

// filteredCopy is the filtered copy of a source the import keeps.
type filteredCopy struct {
	exists bool
	fresh  bool // newer than the source: the import reuses it
}

type planSize struct {
	bytes    int64
	measured bool // exact (file or server), not the catalogue's estimate
	// If a remote replacement size is unavailable, bytes is only a fallback
	// for the scratch space, import and time budgets, never a download quote.
	replacementUnknown bool
}

func (s planSize) downloadBytes() int64 {
	if s.replacementUnknown {
		return 0
	}
	return s.bytes
}

// loadInputs reads the inputs of area a; areas is the full list of areas
// (stored, or as a preview's changes leave them) the input versions of its
// cells are computed from.
func (e PlanEnv) loadInputs(ctx context.Context, a Area, areas []Area) (areaInputs, []PlanWarning, error) {
	in := areaInputs{sources: map[string]Source{}, sizes: map[string]planSize{}, tooOld: map[string]bool{},
		cells: map[CellKind]CellCounts{}, filtered: map[string]filteredCopy{}, policy: e.policy()}
	var warns []PlanWarning
	srcs, err := ListSources(ctx, e.DB, a.SourceIDs)
	if err != nil {
		return areaInputs{}, nil, err
	}
	for _, s := range srcs {
		in.sources[s.ID] = s
	}
	// An independent offline edit can show installed file dates without
	// probing the files, their patchability, or any of the area-run inputs.
	if !a.Pending() {
		return in, nil, nil
	}
	// Only osm_data has a source step (fetch, import, enrichment read the
	// file); without it the area's sources are neither sized nor probed.
	var sized []string
	if a.HasFeature(FeatureOSMData) {
		sized = a.SourceIDs
	}
	fetch := !a.HasOp(OpDelete) && HasWork(StepSourceFetch, planWorkState(a, in))
	for _, id := range sized {
		s, ok := in.sources[id]
		if fetch && s.State == SourcePresent && a.RefreshRequestedAt != nil && !a.HasOp(OpRedownload) {
			in.tooOld[id] = e.tooOldToPatch(ctx, s)
		}
		replace := fetch && s.State == SourcePresent && sourceFetchKind(a, in, id) == FetchDownload
		size, err := e.sourceSize(ctx, id, s, ok, replace)
		if err != nil {
			return areaInputs{}, nil, err
		}
		if size.replacementUnknown {
			warns = append(warns, PlanWarning{Code: WarnSizeUnknown, Params: map[string]any{"source": id, "replacement": true}})
		} else if size.bytes <= 0 {
			warns = append(warns, PlanWarning{Code: WarnSizeUnknown, Params: map[string]any{"source": id}})
		}
		in.sizes[id] = size
		in.filtered[id] = e.filteredCopy(id)
	}
	if a.Kind == AreaKindBBox {
		// The extract on disk counts for a removal too, which may come
		// with map data no longer wanted.
		if path, err := e.Volumes.Dirs.SourcePath(a.ID); err == nil {
			size, mod, ok, _ := statFile(path)
			if ok {
				in.extract.present = size
			}
			in.extract.stale = !ok || e.sourceNewerThan(a.SourceIDs, mod)
		}
		if a.HasFeature(FeatureOSMData) {
			in.extract.bytes = extractEstimate(a.BBox, a.SourceIDs, in.sizes, countryBoundariesWanted(a.Categories))
			in.extract.filtered = e.filteredCopy(a.ID)
		}
	}
	var cats []string
	err = e.DB.QueryRow(ctx, `SELECT categories FROM osm_import_regions WHERE region_id = $1`, a.ID).Scan(&cats)
	switch {
	case err == nil:
		if cats == nil {
			cats = []string{}
		}
		in.importedCats = cats
	case !errors.Is(err, pgx.ErrNoRows):
		return areaInputs{}, nil, fmt.Errorf("plan: imported categories of %s: %w", a.ID, err)
	}
	for _, f := range a.Features {
		kind, ok := f.CellKind()
		if !ok {
			continue
		}
		c, err := CountCells(ctx, e.DB, kind, CellIDsFor(kind, a.BBox))
		if err != nil {
			return areaInputs{}, nil, err
		}
		in.cells[kind] = c
	}
	build, err := AreaCellStatus(ctx, e.DB, e.versionEnv(in.policy), a, areas)
	if err != nil {
		return areaInputs{}, nil, fmt.Errorf("plan: %w", err)
	}
	in.build = build
	if a.HasFeature(FeatureRoutingBadRouter) {
		if dir, ok := e.Volumes.Dirs.KindDir(KindRoutingTile); ok {
			in.tiles = readTileNodes(dir)
		}
	}
	return in, warns, nil
}

// sourceNewerThan reports whether a source file of ids on disk was written
// after t (the rule of ensureExtract).
func (e PlanEnv) sourceNewerThan(ids []string, t time.Time) bool {
	for _, id := range ids {
		path, err := e.Volumes.Dirs.SourcePath(id)
		if err != nil {
			continue
		}
		if _, mod, ok, _ := statFile(path); ok && mod.After(t) {
			return true
		}
	}
	return false
}

// filteredCopy returns the state of the filtered copy of source id on the
// osm volume (none without the volume).
func (e PlanEnv) filteredCopy(id string) filteredCopy {
	path, err := e.Volumes.Dirs.SourcePath(id)
	if err != nil {
		return filteredCopy{}
	}
	_, srcMod, srcOK, _ := statFile(path)
	_, mod, ok, _ := statFile(osm.FilteredPath(path))
	return filteredCopy{exists: ok, fresh: ok && srcOK && mod.After(srcMod)}
}

// sourceSize returns the expected input size. A present row records the
// installed file, even when SizeCheckedAt is recent. A full replacement
// must probe the remote file separately and leave that row untouched.
func (e PlanEnv) sourceSize(ctx context.Context, id string, s Source, exists, replace bool) (planSize, error) {
	if !replace && exists && s.State == SourcePresent && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	now := e.now()
	if !replace && exists && s.SizeBytes != nil && s.SizeCheckedAt != nil && now.Sub(*s.SizeCheckedAt) < sourceRefreshAfter {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	url := s.PBFURL
	cat, inCat := osm.RegionByID(id)
	if url == "" && inCat {
		url = cat.URL
	}
	if e.Sizes != nil && url != "" {
		if n, ok := e.contentLength(ctx, url); ok {
			if exists && s.State != SourcePresent {
				if err := storeKnownSize(ctx, e.DB, id, n, now); err != nil {
					return planSize{}, err
				}
			}
			return planSize{bytes: n, measured: true}, nil
		}
	}
	if replace {
		fallback := int64(cat.SizeMB) * mb
		if s.SizeBytes != nil {
			fallback = max(fallback, *s.SizeBytes)
		}
		return planSize{bytes: fallback, replacementUnknown: true}, nil
	}
	if exists && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: s.SizeCheckedAt != nil}, nil
	}
	if inCat && cat.SizeMB > 0 {
		return planSize{bytes: int64(cat.SizeMB) * mb}, nil
	}
	return planSize{}, nil
}

// storeKnownSize remembers a probed remote size on an existing source row
// that is not on disk; a present source keeps its file size. A preview never
// creates a row: the size of a source no area lists yet stays in the plan.
func storeKnownSize(ctx context.Context, q Querier, id string, n int64, at time.Time) error {
	if _, err := q.Exec(ctx, `
		UPDATE geo_sources SET size_bytes = $2, size_checked_at = $3, updated_at = now()
		 WHERE id = $1 AND state <> 'present'`, id, n, at); err != nil {
		return fmt.Errorf("plan: store size of %s: %w", id, err)
	}
	return nil
}

// tooOldToPatch reports whether a refresh of the source would need a new
// download, by the rules of the source_fetch step: no stored replication URL
// or sequence (never recorded, or reset by RefreshSourceURLs because the
// feed changed), more than maxPatchDiffs behind the replication server (a
// server behind the stored sequence leaves the file as it is), or, when the
// server cannot be asked (or the probe budget is used up), data older than
// maxPatchDiffs days.
func (e PlanEnv) tooOldToPatch(ctx context.Context, s Source) bool {
	if s.ReplicationURL == nil || *s.ReplicationURL == "" || s.Sequence == nil {
		return true
	}
	if e.Replication != nil {
		if pctx, cancel, ok := e.probeContext(ctx); ok {
			cur, err := e.Replication.CurrentSequence(pctx, *s.ReplicationURL)
			cancel()
			if err == nil {
				return cur-*s.Sequence > maxPatchDiffs
			}
		}
	}
	if s.SourceTimestamp == nil {
		return false
	}
	return e.now().Sub(*s.SourceTimestamp) > maxPatchDiffs*24*time.Hour
}

// planSources includes the currently installed date even for a planned update.
func planSources(a Area, in areaInputs, fetch bool) []PlanSource {
	out := make([]PlanSource, 0, len(a.SourceIDs))
	for _, id := range a.SourceIDs {
		ps := PlanSource{ID: id, Label: id, State: SourceKnown}
		if r, ok := osm.RegionByID(id); ok {
			ps.Label = r.Label
		}
		if s, ok := in.sources[id]; ok {
			ps.State = s.State
			if s.State == SourcePresent {
				ps.SourceTimestamp = s.SourceTimestamp
			}
		}
		if fetch {
			ps.Fetch = sourceFetchKind(a, in, id)
			if ps.Fetch == FetchDownload {
				ps.DownloadBytes = in.sizes[id].downloadBytes()
			}
		}
		out = append(out, ps)
	}
	return out
}
