package geodata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// segEnv is a step env whose segment step uses the given downloader and
// builder and mode.
type segEnv struct {
	*stepEnv
	mode      string
	downloads []osm.SegmentDownloadOptions
	asked     [][]string
	download  func(tiles []string, opts osm.SegmentDownloadOptions) []osm.SegmentOutcome
	// callErr fails a download call as a whole when it returns an error.
	callErr func(opts osm.SegmentDownloadOptions) error
	builds  []osm.SegmentCellBuild
	build   func(b osm.SegmentCellBuild) (osm.SegmentCellResult, error)
}

func newSegEnv(t *testing.T, mode string) *segEnv {
	t.Helper()
	e := &segEnv{stepEnv: newStepEnv(t), mode: mode}
	e.steps = NewSteps(StepsConfig{
		DB: e.h.tx, Dirs: e.dirs,
		DownloadSegments: func(_ context.Context, tiles []string, _ string, o osm.SegmentDownloadOptions) ([]osm.SegmentOutcome, error) {
			e.asked = append(e.asked, slices.Clone(tiles))
			e.downloads = append(e.downloads, o)
			if e.callErr != nil {
				if err := e.callErr(o); err != nil {
					return nil, err
				}
			}
			if e.download != nil {
				return e.download(tiles, o), nil
			}
			out := make([]osm.SegmentOutcome, len(tiles))
			for i, id := range tiles {
				out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellDownloaded, Bytes: 5000, Validator: httpfetch.Validator{ETag: `"` + id + `"`}}
			}
			return out, nil
		},
		Segments: SegmentStepConfig{
			ProfilesDir: filepath.Join(e.dirs.BRouter, "profiles"),
			Jar:         filepath.Join(e.dirs.BRouter, "builder.jar"),
			Build: func(_ context.Context, b osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
				e.builds = append(e.builds, b)
				if e.build != nil {
					return e.build(b)
				}
				data := []byte("built-" + b.Cell)
				if err := os.WriteFile(filepath.Join(b.SegmentsDir, b.Cell+".rd5"), data, 0o644); err != nil {
					return osm.SegmentCellResult{}, err
				}
				return osm.SegmentCellResult{Bytes: int64(len(data))}, nil
			},
		},
	})
	return e
}

// run runs a step under the env's segment mode (the run's policy), unless
// the input names a policy of its own.
func (e *segEnv) run(id StepID, in StepInput) (StepResult, error) {
	if in.Policy == (Policy{}) {
		in.Policy = Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: e.mode}
	}
	return e.stepEnv.run(id, in)
}

func (e *segEnv) segRows() map[string]Artifact {
	e.h.t.Helper()
	rows, err := ListArtifacts(context.Background(), e.h.tx, KindBRouterSegment, nil)
	if err != nil {
		e.h.t.Fatal(err)
	}
	return rows
}

// putSegment writes a present segment row with the given version.
func (e *segEnv) putSegment(cell, state string, version *string) {
	e.h.t.Helper()
	origin := OriginDownload
	size := int64(3000)
	a := Artifact{Kind: KindBRouterSegment, Cell: cell, State: state, Origin: &origin, InputVersion: version}
	if state == ArtifactPresent {
		a.SizeBytes = &size
	}
	if err := UpsertArtifacts(context.Background(), e.h.tx, []Artifact{a}); err != nil {
		e.h.t.Fatal(err)
	}
}

var segBBox = BBox{MinLon: 8, MinLat: 46, MaxLon: 12, MaxLat: 48} // E5_N45, E10_N45

// ---------------------------------------------------------------------------
// Download mode
// ---------------------------------------------------------------------------

func TestSegments_DownloadStoresTheValidator(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-dl", FeatureRoutingBRouter)
	a.BBox = segBBox
	// A pass applying a new revision (not a refresh, no rebuild).
	apply := Work{Rev: a.DesiredRev}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: apply})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 10000 {
		t.Fatalf("download: %+v %v", res, err)
	}
	rows := e.segRows()
	for _, id := range []string{"E5_N45", "E10_N45"} {
		r := rows[id]
		if r.State != ArtifactPresent || r.InputVersion == nil || storedValidator(r.InputVersion).ETag != `"`+id+`"` {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	// A normal pass asks for nothing more: downloaded cells are never
	// outdated on read.
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: apply}); err != nil || !res.NoWork {
		t.Fatalf("second pass: %+v %v", res, err)
	}
}

// A rebuild pass asks upstream about present cells with their stored
// validator: unchanged ones keep their file and row, changed ones are
// replaced with their new validator stored; empty cells are asked again.
func TestSegments_RebuildPassChecksUpstreamConditionally(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-check", FeatureRoutingBRouter)
	a.BBox = BBox{MinLon: 3, MinLat: 46, MaxLon: 17, MaxLat: 48} // E0, E5, E10, E15 (_N45)
	v5 := segmentDownloadVersion(httpfetch.Validator{ETag: `"a1"`})
	e.putSegment("E0_N45", ArtifactEmpty, nil)
	e.putSegment("E5_N45", ArtifactPresent, &v5)
	e.putSegment("E10_N45", ArtifactPresent, nil) // adopted: no validator
	e.putSegment("E15_N45", ArtifactPresent, &v5)
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		return []osm.SegmentOutcome{
			{Tile: "E0_N45", Outcome: osm.CellNoData},
			{Tile: "E5_N45", Outcome: osm.CellNotModified, Bytes: 3000, Validator: httpfetch.Validator{ETag: `"a1"`}},
			{Tile: "E10_N45", Outcome: osm.CellNotModified, Bytes: 3000, Validator: httpfetch.Validator{LastModified: "Mon, 07 Dec 2026 10:00:00 GMT"}},
			{Tile: "E15_N45", Outcome: osm.CellDownloaded, Bytes: 4000, Validator: httpfetch.Validator{ETag: `"a2"`}},
		}
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.AppliedRev, Ops: []Op{OpRebuildOutdated}}})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 1000 {
		t.Fatalf("check: %+v %v", res, err)
	}
	o := e.downloads[0]
	if o.Replace || len(o.Check) != 3 || o.Check["E5_N45"].ETag != `"a1"` || !o.Check["E10_N45"].IsZero() {
		t.Fatalf("options %+v", o)
	}
	if !slices.Equal(e.asked[0], []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45"}) {
		t.Fatalf("asked %v", e.asked[0])
	}
	rows := e.segRows()
	if rows["E0_N45"].State != ArtifactEmpty || rows["E5_N45"].State != ArtifactPresent || *rows["E5_N45"].InputVersion != v5 {
		t.Fatalf("rows %+v", rows)
	}
	if storedValidator(rows["E10_N45"].InputVersion).LastModified == "" {
		t.Fatalf("confirmed validator not stored: %+v", rows["E10_N45"])
	}
	if storedValidator(rows["E15_N45"].InputVersion).ETag != `"a2"` || *rows["E15_N45"].SizeBytes != 4000 {
		t.Fatalf("replaced cell: %+v", rows["E15_N45"])
	}
}

// The admin's rebuild downloads every segment again without a condition.
func TestSegments_AdminRebuildReplacesEverySegment(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-force", FeatureRoutingBRouter)
	a.BBox = segBBox
	v := segmentDownloadVersion(httpfetch.Validator{ETag: `"x"`})
	e.putSegment("E5_N45", ArtifactPresent, &v)
	e.putSegment("E10_N45", ArtifactPresent, &v)
	if _, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev, Ops: []Op{OpRebuild}}}); err != nil {
		t.Fatal(err)
	}
	if o := e.downloads[0]; !o.Replace || o.Check != nil || len(e.asked[0]) != 2 {
		t.Fatalf("options %+v, asked %v", o, e.asked)
	}
}

// A failed check of a present cell keeps its row: the file stays usable.
// Upstream losing a present cell keeps it too.
func TestSegments_FailedCheckKeepsPresentCell(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-keep", FeatureRoutingBRouter)
	a.BBox = segBBox
	e.putSegment("E5_N45", ArtifactPresent, nil)
	e.putSegment("E10_N45", ArtifactPresent, nil)
	e.download = func([]string, osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		return []osm.SegmentOutcome{
			{Tile: "E5_N45", Outcome: osm.CellFailed, Err: errors.New("busy")},
			{Tile: "E10_N45", Outcome: osm.CellNoData, Bytes: 3000},
		}
	}
	// A refresh pass reaches the step only under with_updates.
	_, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.AppliedRev},
		Policy: Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	for id, r := range e.segRows() {
		if r.State != ArtifactPresent {
			t.Fatalf("%s: %+v", id, r)
		}
	}
}

// Segments of another format version than lookups.dat are refused: the
// step names the cause, a present cell keeps its row and file, an absent
// one is recorded failed with the versions.
func TestSegments_FormatMismatchIsNamed(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-format", FeatureRoutingBRouter)
	a.BBox = segBBox
	e.putSegment("E5_N45", ArtifactPresent, nil)
	mismatch := &osm.SegmentVersionError{Got: 11, Want: 10}
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		out := make([]osm.SegmentOutcome, len(tiles))
		for i, id := range tiles {
			out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellFailed, Err: mismatch}
		}
		return out
	}
	_, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.AppliedRev},
		Policy: Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Code != CodeSegmentFormatMismatch || se.Params["got"] != 11 || se.Params["want"] != 10 || se.Params["failed"] != 2 {
		t.Fatalf("err = %#v", err)
	}
	rows := e.segRows()
	if r := rows["E5_N45"]; r.State != ArtifactPresent {
		t.Fatalf("present cell: %+v", r)
	}
	if r := rows["E10_N45"]; r.State != ArtifactFailed || r.Error == nil || r.Error.Code != CodeSegmentFormatMismatch {
		t.Fatalf("absent cell: %+v", r)
	}

	// Mixed with another failure the generic code stays.
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		out := make([]osm.SegmentOutcome, len(tiles))
		for i, id := range tiles {
			out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellFailed, Err: mismatch}
		}
		out[0].Err = errors.New("busy")
		return out
	}
	_, err = e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.AppliedRev},
		Policy: Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("mixed: err = %v", err)
	}
}

// putBuiltSegment records a present segment built here (hash version).
func (e *segEnv) putBuiltSegment(cell string) {
	e.h.t.Helper()
	origin, size, version := OriginBuild, int64(2000), "3f9a0c"
	if err := UpsertArtifacts(context.Background(), e.h.tx, []Artifact{{Kind: KindBRouterSegment, Cell: cell,
		State: ArtifactPresent, Origin: &origin, InputVersion: &version, SizeBytes: &size}}); err != nil {
		e.h.t.Fatal(err)
	}
}

// After a switch from build to download, a segment built here is downloaded
// without a condition in every pass (a conditional request would send the
// local build's time and keep it), in a call of its own with Replace; the
// other cells keep their conditional check.
func TestSegments_DownloadReplacesSegmentsBuiltHere(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-switch", FeatureRoutingBRouter)
	a.BBox = segBBox
	v := segmentDownloadVersion(httpfetch.Validator{ETag: `"d1"`})
	e.putSegment("E5_N45", ArtifactPresent, &v)
	e.putBuiltSegment("E10_N45")
	e.download = func(tiles []string, o osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		out := make([]osm.SegmentOutcome, len(tiles))
		for i, id := range tiles {
			out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellNotModified, Bytes: 3000, Validator: httpfetch.Validator{ETag: `"d1"`}}
			if o.Replace {
				out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellDownloaded, Bytes: 5000, Validator: httpfetch.Validator{ETag: `"u-` + id + `"`}}
			}
		}
		return out
	}

	// A pass that checks upstream: the downloaded cell is asked
	// conditionally, the built one replaced.
	res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.AppliedRev, Ops: []Op{OpRebuildOutdated}}})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 3000 {
		t.Fatalf("check pass: %+v %v", res, err)
	}
	if len(e.downloads) != 2 || !slices.Equal(e.asked[0], []string{"E5_N45"}) || !slices.Equal(e.asked[1], []string{"E10_N45"}) {
		t.Fatalf("asked %v", e.asked)
	}
	if o := e.downloads[0]; o.Replace || o.Check["E5_N45"].ETag != `"d1"` {
		t.Fatalf("check call %+v", o)
	}
	if o := e.downloads[1]; !o.Replace || o.Check != nil {
		t.Fatalf("replace call %+v", o)
	}
	// Both calls check the files against the router's lookups.dat.
	for i, o := range e.downloads {
		if o.ProfilesDir != filepath.Join(e.dirs.BRouter, "profiles") {
			t.Fatalf("call %d: profiles dir %q", i, o.ProfilesDir)
		}
	}
	r := e.segRows()["E10_N45"]
	if r.State != ArtifactPresent || r.Origin == nil || *r.Origin != OriginDownload ||
		storedValidator(r.InputVersion).ETag != `"u-E10_N45"` || *r.SizeBytes != 5000 {
		t.Fatalf("replaced row: %+v", r)
	}

	// A pass that does not check upstream still replaces a built cell.
	e.putBuiltSegment("E10_N45")
	e.asked, e.downloads = nil, nil
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}}); err != nil || !res.Wrote {
		t.Fatalf("plain pass: %+v %v", res, err)
	}
	if len(e.downloads) != 1 || !e.downloads[0].Replace || !slices.Equal(e.asked[0], []string{"E10_N45"}) {
		t.Fatalf("plain pass asked %v with %+v", e.asked, e.downloads)
	}
	// Then nothing is left to do.
	e.asked, e.downloads = nil, nil
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}}); err != nil || !res.NoWork {
		t.Fatalf("after replacing: %+v %v", res, err)
	}

	// The admin's rebuild replaces everything in one call.
	e.putBuiltSegment("E10_N45")
	e.asked, e.downloads = nil, nil
	if _, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev, Ops: []Op{OpRebuild}}}); err != nil {
		t.Fatal(err)
	}
	if len(e.downloads) != 1 || !e.downloads[0].Replace || len(e.asked[0]) != 2 {
		t.Fatalf("rebuild asked %v with %+v", e.asked, e.downloads)
	}
}

// A failed replacement keeps the built file and its row; a second call
// failing as a whole does not hide the first call's downloads.
func TestSegments_FailedReplacementKeepsBuiltSegment(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-switch-fail", FeatureRoutingBRouter)
	a.BBox = segBBox
	e.putBuiltSegment("E10_N45")
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		return []osm.SegmentOutcome{{Tile: tiles[0], Outcome: osm.CellDownloaded, Bytes: 5000, Validator: httpfetch.Validator{ETag: `"n"`}}}
	}
	e.callErr = func(o osm.SegmentDownloadOptions) error {
		if o.Replace {
			return errors.New("upstream down")
		}
		return nil
	}
	_, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	rows := e.segRows()
	if r := rows["E5_N45"]; r.State != ArtifactPresent || storedValidator(r.InputVersion).ETag != `"n"` {
		t.Fatalf("new cell: %+v", r)
	}
	if r := rows["E10_N45"]; r.State != ArtifactPresent || r.Origin == nil || *r.Origin != OriginBuild {
		t.Fatalf("built cell: %+v", r)
	}

	// The replacement alone failing as a whole fails the step.
	e.callErr = func(osm.SegmentDownloadOptions) error { return errors.New("upstream down") }
	if _, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}}); stepCode(err) != CodeStepFailed {
		t.Fatalf("replacement only: %v", err)
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactPresent || *r.Origin != OriginBuild {
		t.Fatalf("built cell after the failed step: %+v", r)
	}
}

// ---------------------------------------------------------------------------
// Build mode
// ---------------------------------------------------------------------------

// importedArea inserts an area with imported map data (generation 1).
func (e *segEnv) importedArea(id, kind string, b BBox, sources []string, fs ...Feature) Area {
	e.h.t.Helper()
	for _, s := range sources {
		if err := EnsureSource(context.Background(), e.h.tx, s, "https://example.invalid/"+s+SourceFileSuffix); err != nil {
			e.h.t.Fatal(err)
		}
	}
	if err := InsertAreaRow(context.Background(), e.h.tx, Area{ID: id, Kind: kind, Label: "Testland " + id, BBox: b,
		Features: fs, SourceIDs: sources, AutoUpdate: true, DesiredRev: 1, AppliedRev: 1, OSMGeneration: 1}); err != nil {
		e.h.t.Fatal(err)
	}
	return e.h.area(id)
}

func TestSegments_BuildFromCatalogueSourceAndRectangleExtract(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	cat := e.importedArea("sg-cat", AreaKindCatalog, recBBox, []string{"sg-cat-src"}, FeatureOSMData, FeatureRoutingBRouter)
	rect := e.importedArea("area-0000a5e1", AreaKindBBox, BBox{MinLon: 11, MinLat: 47, MaxLon: 11.5, MaxLat: 47.5},
		[]string{"sg-cat-src"}, FeatureOSMData)
	catFile := e.writeFile("sg-cat-src"+SourceFileSuffix, 4000)
	rectFile := e.writeFile(rect.ID+SourceFileSuffix, 1000)
	// A downloaded segment of the cell is replaced by the build.
	if err := os.WriteFile(filepath.Join(e.dirs.BRouter, "E10_N45.rd5"), make([]byte, 9000), 0o644); err != nil {
		t.Fatal(err)
	}
	v := segmentDownloadVersion(httpfetch.Validator{ETag: `"up"`})
	e.putSegment("E10_N45", ArtifactPresent, &v)

	res, err := e.run(StepBRouterSegments, StepInput{Area: cat})
	if err != nil || !res.Wrote {
		t.Fatalf("build: %+v %v", res, err)
	}
	if len(e.builds) != 1 {
		t.Fatalf("builds %+v", e.builds)
	}
	b := e.builds[0]
	if b.Cell != "E10_N45" || !slices.Equal(b.Sources, []string{rectFile, catFile}) || b.SegmentsDir != e.dirs.BRouter {
		t.Fatalf("build %+v", b)
	}
	if b.Bounds != (osm.ExtractBBox{MinLon: 10, MinLat: 45, MaxLon: 15, MaxLat: 50}) {
		t.Fatalf("bounds %+v", b.Bounds)
	}
	if b.Clip != (osm.ExtractBBox{MinLon: 10 - SegmentSourceBuffer, MinLat: 45 - SegmentSourceBuffer,
		MaxLon: 15 + SegmentSourceBuffer, MaxLat: 50 + SegmentSourceBuffer}) {
		t.Fatalf("clip %+v", b.Clip)
	}
	if b.Paths.ProfilesDir != filepath.Join(e.dirs.BRouter, "profiles") || b.Paths.DEMDir != e.dirs.DEM {
		t.Fatalf("paths %+v", b.Paths)
	}
	env := VersionEnv{Dirs: e.dirs, ProfilesDir: b.Paths.ProfilesDir, BRouterJar: b.Paths.Jar, Mode: BRouterModeBuild}
	areas, _ := ListAreas(context.Background(), e.h.tx)
	want, err := InputVersions(context.Background(), e.h.tx, env, KindBRouterSegment, []string{"E10_N45"}, areas)
	if err != nil {
		t.Fatal(err)
	}
	r := e.segRows()["E10_N45"]
	if r.State != ArtifactPresent || *r.Origin != OriginBuild || r.InputVersion == nil || *r.InputVersion != want["E10_N45"] {
		t.Fatalf("row %+v, want version %s", r, want["E10_N45"])
	}
	// Current now: the next pass builds nothing.
	if res, err := e.run(StepBRouterSegments, StepInput{Area: cat}); err != nil || !res.NoWork {
		t.Fatalf("second pass: %+v %v", res, err)
	}
	// A new import of the rectangle makes the cell outdated.
	e.h.exec(`UPDATE geo_areas SET osm_generation = 2 WHERE id = $1`, rect.ID)
	if _, err := e.run(StepBRouterSegments, StepInput{Area: cat}); err != nil || len(e.builds) != 2 {
		t.Fatalf("after import: %v, builds %d", err, len(e.builds))
	}
}

// An input area whose file is missing fails the cell with source_missing;
// the other cells are built.
func TestSegments_BuildFailsCellWithoutSourceFile(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-wide", AreaKindCatalog, BBox{MinLon: 8, MinLat: 46, MaxLon: 12, MaxLat: 47},
		[]string{"sg-wide"}, FeatureOSMData, FeatureRoutingBRouter)
	e.importedArea("sg-nofile", AreaKindCatalog, BBox{MinLon: 14.95, MinLat: 46, MaxLon: 16, MaxLat: 47},
		[]string{"sg-nofile"}, FeatureOSMData)
	e.writeFile("sg-wide"+SourceFileSuffix, 4000)
	_, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	rows := e.segRows()
	if rows["E5_N45"].State != ArtifactPresent {
		t.Fatalf("E5_N45: %+v", rows["E5_N45"])
	}
	f := rows["E10_N45"]
	if f.State != ArtifactFailed || f.Error == nil || f.Error.Code != CodeSourceMissing || f.Error.Params["area"] != "sg-nofile" {
		t.Fatalf("E10_N45: %+v %+v", f, f.Error)
	}
	if len(e.builds) != 1 || e.builds[0].Cell != "E5_N45" {
		t.Fatalf("builds %+v", e.builds)
	}
}

// Build mode needs the area's own map data.
func TestSegments_BuildNeedsTheAreasMapData(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.h.addArea("sg-route-only", FeatureRoutingBRouter)
	_, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if se, ok := errors.AsType[*StepError](err); !ok || se.Code != CodeSourceMissing || se.Params["reason"] != "no_osm_data" {
		t.Fatalf("err = %v", err)
	}
	if len(e.builds) != 0 || len(e.segRows()) != 0 {
		t.Fatal("built or recorded without map data")
	}
}

// A cell the map data does not reach becomes empty, and a file there (an
// earlier download) goes away.
func TestSegments_BuildWithoutDataEmptiesTheCell(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-empty", AreaKindCatalog, recBBox, []string{"sg-empty"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-empty"+SourceFileSuffix, 4000)
	old := filepath.Join(e.dirs.BRouter, "E10_N45.rd5")
	if err := os.WriteFile(old, make([]byte, 700), 0o644); err != nil {
		t.Fatal(err)
	}
	e.build = func(osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		return osm.SegmentCellResult{NoData: true}, nil
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if err != nil || !res.Wrote {
		t.Fatalf("build: %+v %v", res, err)
	}
	if !fileGone(t, old) {
		t.Fatal("stale segment kept")
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactEmpty || r.InputVersion == nil {
		t.Fatalf("row %+v", r)
	}
}

// A failed build records the cell failed with the builder's error.
func TestSegments_BuildFailureRecordsTheCell(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-fail", AreaKindCatalog, recBBox, []string{"sg-fail"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-fail"+SourceFileSuffix, 4000)
	e.build = func(osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		return osm.SegmentCellResult{}, errors.New("builder ran out of memory")
	}
	_, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactFailed || r.Error == nil || r.Error.Message != "builder ran out of memory" {
		t.Fatalf("row %+v", r)
	}
}

// A failed build of a present cell keeps its file and records the cell
// failed; the next build that succeeds counts only the change of the file
// on disk towards the volume, not its whole size.
func TestSegments_BuildFailureKeepsTheExistingFile(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-keepfile", AreaKindCatalog, recBBox, []string{"sg-keepfile"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-keepfile"+SourceFileSuffix, 4000)
	old := filepath.Join(e.dirs.BRouter, "E10_N45.rd5")
	if err := os.WriteFile(old, make([]byte, 9000), 0o644); err != nil {
		t.Fatal(err)
	}
	e.putSegment("E10_N45", ArtifactPresent, nil)
	e.build = func(osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		return osm.SegmentCellResult{}, errors.New("segment build wrote no output for the cell (12 routable ways in it)")
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	if fi, serr := os.Stat(old); serr != nil || fi.Size() != 9000 {
		t.Fatalf("existing segment: %v %v", fi, serr)
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactFailed || r.Error == nil || r.Error.Code != CodeCellsFailed {
		t.Fatalf("row %+v", r)
	}
	if res.Wrote || res.Stats.VolumeBytes != nil {
		t.Fatalf("result %+v", res)
	}

	// The retry replaces the 9000 bytes on disk with a smaller build.
	e.build = func(b osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		data := make([]byte, 5000)
		if err := os.WriteFile(filepath.Join(b.SegmentsDir, b.Cell+".rd5"), data, 0o644); err != nil {
			return osm.SegmentCellResult{}, err
		}
		return osm.SegmentCellResult{Bytes: int64(len(data))}, nil
	}
	res, err = e.run(StepBRouterSegments, StepInput{Area: a})
	if err != nil || !res.Wrote {
		t.Fatalf("retry: %+v %v", res, err)
	}
	if res.Stats.VolumeBytes != nil {
		t.Fatalf("a smaller replacement grew the volume: %v", res.Stats.VolumeBytes)
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactPresent || r.SizeBytes == nil || *r.SizeBytes != 5000 {
		t.Fatalf("row %+v", r)
	}
}

// The capability of the process running the step changes between runs
// while build stays stored: without it the step neither builds nor
// downloads, it fails the cells it would build with build_unavailable and
// keeps their files; once a run has the capability again it builds them.
func TestSegments_BuildUnavailableBetweenRuns(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-cap", AreaKindCatalog, recBBox, []string{"sg-cap"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-cap"+SourceFileSuffix, 4000)
	capable := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}
	without := capable
	without.SegmentBuildUnavailable = true

	// Run 1, with the capability: built.
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Policy: capable}); err != nil || !res.Wrote {
		t.Fatalf("run 1: %+v %v", res, err)
	}
	built := filepath.Join(e.dirs.BRouter, "E10_N45.rd5")
	before, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}

	// A new import makes the cell outdated; run 2 lacks the capability.
	e.h.exec(`UPDATE geo_areas SET osm_generation = 2 WHERE id = $1`, a.ID)
	a = e.h.area(a.ID)
	res, err := e.run(StepBRouterSegments, StepInput{Area: a, Policy: without})
	if se, ok := errors.AsType[*StepError](err); !ok || se.Code != CodeBuildUnavailable || se.Params["cells"] != 1 {
		t.Fatalf("run 2: %+v %v", res, err)
	}
	if len(e.builds) != 1 || len(e.downloads) != 0 {
		t.Fatalf("run 2 built %d / downloaded %d times", len(e.builds), len(e.downloads))
	}
	if res.Wrote {
		t.Fatalf("run 2 result %+v", res)
	}
	if after, err := os.ReadFile(built); err != nil || string(after) != string(before) {
		t.Fatalf("file after run 2: %q %v", after, err)
	}
	r := e.segRows()["E10_N45"]
	if r.State != ArtifactFailed || r.Error == nil || r.Error.Code != CodeBuildUnavailable {
		t.Fatalf("row after run 2: %+v %+v", r, r.Error)
	}

	// Run 3 has the capability again: the failed cell is built.
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Policy: capable}); err != nil || !res.Wrote {
		t.Fatalf("run 3: %+v %v", res, err)
	}
	if r := e.segRows()["E10_N45"]; r.State != ArtifactPresent || len(e.builds) != 2 {
		t.Fatalf("row after run 3: %+v, builds %d", r, len(e.builds))
	}
}

// Without the capability and nothing to build, the step has no work and
// reports no failure.
func TestSegments_BuildUnavailableWithoutWork(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-cap-idle", AreaKindCatalog, recBBox, []string{"sg-cap-idle"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-cap-idle"+SourceFileSuffix, 4000)
	if _, err := e.run(StepBRouterSegments, StepInput{Area: a}); err != nil {
		t.Fatal(err)
	}
	without := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild, SegmentBuildUnavailable: true}
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a, Policy: without}); err != nil || !res.NoWork {
		t.Fatalf("current cells without the capability: %+v %v", res, err)
	}
}

func TestSegments_GoneUpstreamPreservesActualLocalState(t *testing.T) {
	for _, status := range []int{404, 410} {
		for _, replace := range []bool{false, true} {
			for _, kind := range []string{"invalid row", "invalid untracked", "valid row", "valid untracked", "missing", "missing row"} {
				t.Run(fmt.Sprintf("%d/%t/%s", status, replace, kind), func(t *testing.T) {
					e := newSegEnv(t, BRouterModeDownload)
					a := e.h.addArea("segment-retained", FeatureRoutingBRouter)
					a.BBox = BBox{MinLon: 1, MinLat: 1, MaxLon: 2, MaxLat: 2}
					profiles := osmtest.ProfilesDir(t, 10)
					path := filepath.Join(e.dirs.BRouter, "E0_N0.rd5")
					var body []byte
					if kind != "missing" && kind != "missing row" {
						version := 10
						if kind != "valid row" && kind != "valid untracked" {
							version = 11
						}
						body = osmtest.SegmentBody(version, 300, 0)
						if err := os.MkdirAll(e.dirs.BRouter, 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, body, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if kind == "invalid row" || kind == "valid row" || kind == "missing row" {
						e.putSegment("E0_N0", ArtifactPresent, nil)
					}
					srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
					defer srv.Close()
					client := httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(srv.URL)}, TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig})
					e.download = func(tiles []string, opts osm.SegmentDownloadOptions) []osm.SegmentOutcome {
						opts.ProfilesDir, opts.BaseURL, opts.Client = profiles, srv.URL, client
						out, err := osm.DownloadSegments(context.Background(), tiles, e.dirs.BRouter, opts)
						if err != nil {
							t.Fatal(err)
						}
						return out
					}
					op := OpRebuildOutdated
					if replace {
						op = OpRebuild
					}
					res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev, Ops: []Op{op}}})
					if (kind == "valid untracked" && !res.Wrote) || (kind == "valid row" && res.Wrote) {
						t.Fatalf("adoption/unchanged write signal: %+v", res)
					}
					invalid := kind == "invalid row" || kind == "invalid untracked"
					if (err != nil) != invalid {
						t.Fatalf("error=%v invalid=%t", err, invalid)
					}
					row := e.segRows()["E0_N0"]
					want := ArtifactEmpty
					if kind == "valid row" || kind == "valid untracked" {
						want = ArtifactPresent
					}
					if invalid {
						want = ArtifactFailed
					}
					if row.State != want {
						t.Fatalf("row=%+v want=%s", row, want)
					}
					if invalid && (row.Error == nil || row.Error.Code != CodeSegmentFormatMismatch || row.SizeBytes == nil || *row.SizeBytes != int64(len(body))) {
						t.Fatalf("failed row=%+v", row)
					}
					if kind != "missing" && kind != "missing row" {
						after, readErr := os.ReadFile(path)
						if readErr != nil || string(after) != string(body) {
							t.Fatal("retained file changed", readErr)
						}
					}
				})
			}
		}
	}
}

func TestSegments_MixedFormatVersionsDoNotClaimOneVersion(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("segment-mixed", FeatureRoutingBRouter)
	a.BBox = segBBox
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		out := make([]osm.SegmentOutcome, len(tiles))
		for i, id := range tiles {
			out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellFailed, Err: &osm.SegmentVersionError{Got: 11 + i, Want: 10}}
		}
		return out
	}
	_, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Code != CodeSegmentFormatMismatch || se.Params["mixed_versions"] != true || se.Params["failed"] != 2 {
		t.Fatalf("error=%#v", err)
	}
	if _, ok := se.Params["got"]; ok {
		t.Fatal("aggregate claims one received version")
	}
	for _, row := range e.segRows() {
		if row.Error == nil || row.Error.Params["got"] == nil {
			t.Fatalf("cell lost its actual version: %+v", row)
		}
	}
}

func TestSegments_FailedReplacementDistinguishesKnownMissing(t *testing.T) {
	for _, kind := range []string{"missing", "valid", "unknown", "unreadable"} {
		for _, versionFailure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", kind, versionFailure), func(t *testing.T) {
				e := newSegEnv(t, BRouterModeDownload)
				a := e.h.addArea("segment-replacement", FeatureRoutingBRouter)
				a.BBox = BBox{MinLon: 1, MinLat: 1, MaxLon: 2, MaxLat: 2}
				e.putSegment("E0_N0", ArtifactPresent, nil)
				failure := errors.New("upstream unavailable")
				if versionFailure {
					failure = &osm.SegmentVersionError{Got: 11, Want: 10}
				}
				if kind == "unreadable" {
					failure = &os.PathError{Op: "stat", Path: "fixture.rd5", Err: syscall.ENOTDIR}
				}
				if kind == "unknown" {
					e.callErr = func(osm.SegmentDownloadOptions) error { return failure }
				} else {
					e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
						var size int64
						if kind == "valid" {
							size = 3000
						}
						return []osm.SegmentOutcome{{Tile: tiles[0], Outcome: osm.CellFailed, Err: failure, KnownMissing: kind == "missing", Bytes: size}}
					}
				}
				_, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev, Ops: []Op{OpRebuild}}})
				if err == nil {
					t.Fatal("replacement failure lost")
				}
				want := ArtifactPresent
				if kind == "missing" {
					want = ArtifactFailed
				}
				row := e.segRows()["E0_N0"]
				if row.State != want {
					t.Fatalf("row=%+v want=%s", row, want)
				}
				if kind != "missing" && (row.SizeBytes == nil || *row.SizeBytes != 3000) {
					t.Fatalf("unverified failure replaced existing metadata: %+v", row)
				}
			})
		}
	}
}

// A segment another writer changed during the download stays (the
// downloader reports it as found on disk, Changed): the row records its
// size, keeps the origin of the cell's row, so that a segment built here
// stays one, and has no input version, so the next pass checks it again.
func TestSegments_DownloadRecordsASegmentChangedMeanwhile(t *testing.T) {
	e := newSegEnv(t, BRouterModeDownload)
	a := e.h.addArea("sg-changed", FeatureRoutingBRouter)
	a.BBox = segBBox
	e.putBuiltSegment("E10_N45")
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		out := make([]osm.SegmentOutcome, len(tiles))
		for i, id := range tiles {
			out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellSkipped, Changed: true, Bytes: 4200}
		}
		return out
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a, Work: Work{Rev: a.DesiredRev}})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 4200+4200-2000 {
		t.Fatalf("run: %+v %v", res, err)
	}
	rows := e.segRows()
	for id, origin := range map[string]string{"E5_N45": OriginDownload, "E10_N45": OriginBuild} {
		r := rows[id]
		if r.State != ArtifactPresent || r.Origin == nil || *r.Origin != origin || r.InputVersion != nil ||
			r.SizeBytes == nil || *r.SizeBytes != 4200 {
			t.Fatalf("%s: %+v", id, r)
		}
	}
}

// A segment another writer changed during the build stays: the cell is
// present with that file's size and no input version, so the next pass
// builds it again.
func TestSegments_BuildRecordsASegmentChangedMeanwhile(t *testing.T) {
	e := newSegEnv(t, BRouterModeBuild)
	a := e.importedArea("sg-bchanged", AreaKindCatalog, recBBox, []string{"sg-bchanged"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sg-bchanged"+SourceFileSuffix, 4000)
	e.build = func(b osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		data := make([]byte, 4200) // the other writer's segment
		if err := os.WriteFile(filepath.Join(b.SegmentsDir, b.Cell+".rd5"), data, 0o644); err != nil {
			return osm.SegmentCellResult{}, err
		}
		return osm.SegmentCellResult{Bytes: int64(len(data)), Changed: true}, nil
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 4200 {
		t.Fatalf("run: %+v %v", res, err)
	}
	r := e.segRows()["E10_N45"]
	if r.State != ArtifactPresent || r.Origin == nil || *r.Origin != OriginBuild || r.InputVersion != nil ||
		r.SizeBytes == nil || *r.SizeBytes != 4200 {
		t.Fatalf("row %+v", r)
	}
}
