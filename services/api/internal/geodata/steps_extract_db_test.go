package geodata

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeOsmium puts an "osmium" script first in PATH. It appends each call's
// arguments as one line to the returned log, writes a few bytes to the -o
// target and fails for the subcommand written to the returned fail file.
func fakeOsmium(t *testing.T) (logPath, failPath string) {
	t.Helper()
	bin := t.TempDir()
	logPath, failPath = filepath.Join(bin, "calls.log"), filepath.Join(bin, "fail")
	script := `#!/bin/sh
echo "$*" >> "` + logPath + `"
sub="$1"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
if [ -e "` + failPath + `" ] && [ "$(cat "` + failPath + `")" = "$sub" ]; then
  printf partial > "$out"
  echo "failing $sub" >&2
  exit 1
fi
printf "out-of-$sub-0123456789" > "$out"
`
	if err := os.WriteFile(filepath.Join(bin, "osmium"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath, failPath
}

func osmiumCalls(t *testing.T, logPath string) []string {
	t.Helper()
	b, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for l := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		out = append(out, strings.Fields(l)[0])
	}
	return out
}

var extractBBox = BBox{MinLon: 6.3, MinLat: 49.4, MaxLon: 6.5, MaxLat: 49.6}

// addRectangle creates a rectangle area over the given catalogue sources.
func (e *stepEnv) addRectangle(id string, sources ...string) Area {
	e.h.t.Helper()
	n := NewArea{ID: id, Kind: AreaKindBBox, Label: "Ausschnitt " + id, BBox: extractBBox,
		Features: []Feature{FeatureOSMData}, AutoUpdate: true}
	for _, s := range sources {
		n.Sources = append(n.Sources, NewSource{ID: s, PBFURL: "https://example.invalid/" + s + "-latest.osm.pbf"})
	}
	if _, err := CreateArea(context.Background(), e.h.tx, n, ActionOptions{}); err != nil {
		e.h.t.Fatalf("create rectangle %s: %v", id, err)
	}
	return e.h.area(id)
}

func TestSteps_ExtractCutsMergesAndKeepsTheFile(t *testing.T) {
	logPath, failPath := fakeOsmium(t)
	e := newStepEnv(t)
	a := e.addRectangle("area-0000e001", "luxembourg", "bayern")
	e.writeFile("luxembourg-latest.osm.pbf", 3000)
	e.writeFile("bayern-latest.osm.pbf", 5000)
	path := filepath.Join(e.dirs.OSM, "area-0000e001-latest.osm.pbf")

	res, err := e.run(StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || res.NoWork || !res.Wrote {
		t.Fatalf("extract: %+v %v", res, err)
	}
	// The country source adds its country boundaries; the subdivision does
	// not. The merge is reduced to one version per object.
	if got, want := osmiumCalls(t, logPath), []string{"extract", "tags-filter", "extract", "merge", "time-filter"}; !slices.Equal(got, want) {
		t.Fatalf("osmium calls %v, want %v", got, want)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "out-of-time-filter-0123456789" {
		t.Fatalf("extract %q %v", b, err)
	}
	if res.Stats.SourceBytes != 8000 || res.Stats.VolumeBytes[tasks.VolumeOSM] != int64(len(b)) {
		t.Fatalf("stats %+v", res.Stats)
	}
	if !fileGone(t, extractTempPath(path)) || !fileGone(t, extractWorkDir(e.dirs.OSM, a.ID)) {
		t.Fatal("temporary files left")
	}
	line, _ := os.ReadFile(logPath)
	if !strings.Contains(string(line), "--bbox 6.3,49.4,6.5,49.6 --strategy smart -S types=multipolygon,boundary") {
		t.Fatalf("calls %s", line)
	}

	// A failing build keeps the previous extract and leaves nothing behind.
	if err := os.WriteFile(failPath, []byte("merge"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = e.run(StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}})
	if stepCode(err) != CodeExtractFailed || !strings.Contains(err.Error(), "failing merge") {
		t.Fatalf("failing merge: %v", err)
	}
	if b2, _ := os.ReadFile(path); string(b2) != string(b) {
		t.Fatalf("previous extract replaced: %q", b2)
	}
	if !fileGone(t, extractTempPath(path)) || !fileGone(t, extractWorkDir(e.dirs.OSM, a.ID)) {
		t.Fatal("temporary files left after a failure")
	}

	// A source that is not on disk fails the step before any call.
	os.Remove(failPath)
	os.Remove(logPath)
	os.Remove(filepath.Join(e.dirs.OSM, "bayern-latest.osm.pbf"))
	if _, err := e.run(StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}}); stepCode(err) != CodeSourceMissing {
		t.Fatalf("missing source: %v", err)
	}
	if calls := osmiumCalls(t, logPath); len(calls) != 0 {
		t.Fatalf("osmium called: %v", calls)
	}

	// A catalogue area has no extract.
	c := e.h.addArea("st-ex-cat", FeatureOSMData)
	if res, err := e.run(StepOSMExtract, StepInput{Area: c, Work: Work{Rev: 1}}); err != nil || !res.NoWork {
		t.Fatalf("catalogue area: %+v %v", res, err)
	}
}

func TestSteps_ExtractStopped(t *testing.T) {
	fakeOsmium(t)
	e := newStepEnv(t)
	a := e.addRectangle("area-0000e002", "luxembourg")
	e.writeFile("luxembourg-latest.osm.pbf", 3000)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(tasks.ErrCauseCancelled)
	_, err := e.steps.RunStep(ctx, StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}})
	if err == nil || stepCode(err) != "" {
		t.Fatalf("stopped extract: %v", err)
	}
	path := filepath.Join(e.dirs.OSM, "area-0000e002-latest.osm.pbf")
	if !fileGone(t, path) || !fileGone(t, extractTempPath(path)) || !fileGone(t, extractWorkDir(e.dirs.OSM, a.ID)) {
		t.Fatal("files left by a stopped extract")
	}
}

func TestSteps_ImportOfARectangleReadsTheExtractAndAddsCountryShapes(t *testing.T) {
	logPath, _ := fakeOsmium(t)
	e := newStepEnv(t)
	h := e.h
	a := e.addRectangle("area-0000e003", "luxembourg", "bayern")
	e.writeFile("luxembourg-latest.osm.pbf", 3000)
	e.writeFile("bayern-latest.osm.pbf", 5000)
	if _, err := e.run(StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	os.Remove(logPath)
	var regions []osm.Region
	e.pipe.importFn = func(ctx context.Context, reg osm.Region, cfg osm.PipelineConfig) error {
		regions = append(regions, reg)
		// The pipeline replaces the area's rows, shapes included.
		if _, err := h.tx.Exec(ctx, `DELETE FROM osm_boundaries WHERE source_region = $1`, reg.ID); err != nil {
			return err
		}
		insertPOI(t, h.tx, reg.ID, 8_300_001, 6.4, 49.5)
		// A summit on a border way far outside the rectangle.
		insertPOI(t, h.tx, reg.ID, 8_300_002, 7.5, 47.5)
		_, err := h.tx.Exec(ctx, `INSERT INTO osm_pois (osm_id, osm_type, category, type, geom, source_region)
            VALUES (8300003, 'W', 'parking', 'amenity', ST_MakeEnvelope(7.5,47.5,7.6,47.6,4326), $1),
                   (8300004, 'R', 'gastronomy', 'amenity', ST_Multi(ST_MakeEnvelope(7.5,47.5,7.6,47.6,4326)), $1)`, reg.ID)
		return err
	}
	var indexed []string
	e.steps.s.cfg.RefreshCountryIndex = func(_ context.Context, region string) error {
		indexed = append(indexed, region)
		return nil
	}

	res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || res.NoData {
		t.Fatalf("import: %+v %v", res, err)
	}
	path := filepath.Join(e.dirs.OSM, "area-0000e003-latest.osm.pbf")
	// The import's byte basis is the extract, not its sources.
	if fi, err := os.Stat(path); err != nil || res.Stats.SourceBytes != fi.Size() {
		t.Fatalf("source bytes %d, extract %v %v", res.Stats.SourceBytes, fi, err)
	}
	if len(e.pipe.imports) != 1 || e.pipe.imports[0].SourcePath != path || !e.pipe.imports[0].LocalPBFOnly {
		t.Fatalf("imports %+v", e.pipe.imports)
	}
	if r := regions[0]; r.ID != a.ID || r.Continent != "custom" || r.Label != a.Label || r.MinLon != extractBBox.MinLon || r.SizeMB != 1 {
		t.Fatalf("region %+v", r)
	}
	// The extract was current: not cut again.
	if calls := osmiumCalls(t, logPath); len(calls) != 0 {
		t.Fatalf("extract cut again: %v", calls)
	}
	shapes := func() []string {
		rows, err := h.tx.Query(context.Background(), `
			SELECT osm_id::text || ' ' || country_code || ' ' || name || ' ' || admin_level || ' ' || boundary_type || ' ' ||
			       GeometryType(geom) || ' ' || ST_IsValid(geom)::text
			  FROM osm_boundaries WHERE source_region = $1 ORDER BY osm_id`, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	want := []string{"9000000000000083 DE Germany 2 administrative MULTIPOLYGON true"}
	if got := shapes(); !slices.Equal(got, want) {
		t.Fatalf("shapes %v, want %v", got, want)
	}
	if !slices.Equal(indexed, []string{a.ID}) {
		t.Fatalf("index refreshed for %v", indexed)
	}
	// Only the point inside the rectangle stays.
	prows, err := h.tx.Query(context.Background(), `SELECT osm_id FROM osm_pois WHERE source_region = $1 ORDER BY osm_id`, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pois, err := pgx.CollectRows(prows, pgx.RowTo[int64]); err != nil || !slices.Equal(pois, []int64{8_300_001}) {
		t.Fatalf("points of the rectangle %v %v", pois, err)
	}

	// A second import (pipeline that keeps rows) leaves one shape, and a
	// source newer than the extract makes the import cut it again first.
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error { return nil }
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(e.dirs.OSM, "bayern-latest.osm.pbf"), later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	if got := shapes(); !slices.Equal(got, want) {
		t.Fatalf("shapes after a reimport %v", got)
	}
	if calls := osmiumCalls(t, logPath); !slices.Equal(calls, []string{"extract", "tags-filter", "extract", "merge", "time-filter"}) {
		t.Fatalf("stale extract: calls %v", calls)
	}

	// A missing extract is cut by the import too (a category change has no
	// extract step).
	os.Remove(logPath)
	os.Remove(path)
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 2}}); err != nil {
		t.Fatal(err)
	}
	if len(osmiumCalls(t, logPath)) != 5 {
		t.Fatal("missing extract not cut")
	}
}

// Without the boundaries category a rectangle gets neither the whole country
// boundaries of its country sources nor catalogue shapes; switching the
// category on cuts the extract again.
func TestSteps_RectangleWithoutBoundariesCategory(t *testing.T) {
	logPath, _ := fakeOsmium(t)
	e := newStepEnv(t)
	h := e.h
	a := e.addRectangle("area-0000e009", "luxembourg", "bayern")
	h.exec(`UPDATE geo_areas SET categories = '{ways}' WHERE id = $1`, a.ID)
	a = h.area(a.ID)
	e.writeFile("luxembourg-latest.osm.pbf", 3000)
	e.writeFile("bayern-latest.osm.pbf", 5000)
	if _, err := e.run(StepOSMExtract, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	if got, want := osmiumCalls(t, logPath), []string{"extract", "extract", "merge", "time-filter"}; !slices.Equal(got, want) {
		t.Fatalf("osmium calls %v, want %v", got, want)
	}
	e.pipe.importFn = func(ctx context.Context, reg osm.Region, _ osm.PipelineConfig) error {
		insertPOI(t, h.tx, reg.ID, 8_300_009, 6.4, 49.5)
		return nil
	}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.tx.QueryRow(context.Background(),
		`SELECT count(*) FROM osm_boundaries WHERE source_region = $1`, a.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("shapes without boundaries: %d %v", n, err)
	}

	// Boundaries switched on after an import without them: the extract is
	// cut again; switched off, it is not.
	a.OSMGeneration, a.AppliedRev = 1, 1
	a.OSMImportedSources = map[string]ImportedSource{"luxembourg": {}, "bayern": {}}
	srcs := []Source{{ID: "luxembourg", State: SourcePresent}, {ID: "bayern", State: SourcePresent}}
	state := func(cats, imported []string) WorkState {
		b := a
		b.Categories = cats
		return WorkState{Area: b, Work: Work{Rev: 2}, Sources: srcs, ImportedCategories: imported}
	}
	if !HasWork(StepOSMExtract, state([]string{}, []string{"ways"})) {
		t.Fatal("boundaries switched on: no new cut")
	}
	if HasWork(StepOSMExtract, state([]string{"ways"}, []string{})) {
		t.Fatal("boundaries switched off: new cut")
	}
	if HasWork(StepOSMExtract, state([]string{"ways", "forests"}, []string{"ways"})) {
		t.Fatal("other category change: new cut")
	}
}

func TestSteps_ImportRefusesInvalidSources(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-inv", FeatureOSMData)
	a.SourceIDs = []string{"st-inv", "st-other"}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); stepCode(err) != CodeSourcesInvalid {
		t.Fatalf("catalogue area with two sources: %v", err)
	}
	b := e.addRectangle("area-0000e004", "luxembourg")
	b.SourceIDs = []string{"alps"}
	if _, err := e.run(StepOSMExtract, StepInput{Area: b, Work: Work{Rev: 1}}); stepCode(err) != CodeSourcesInvalid {
		t.Fatalf("rectangle over a collection: %v", err)
	}
	if len(e.pipe.imports) != 0 {
		t.Fatal("imported")
	}
}

// The enrichment of a rectangle records the extract's size as its byte
// basis, like the import and the plan's estimate.
func TestSteps_EnrichOfARectangleCountsTheExtract(t *testing.T) {
	e := newStepEnv(t)
	a := e.addRectangle("area-0000e005", "luxembourg", "bayern")
	e.writeFile("luxembourg-latest.osm.pbf", 3000)
	e.writeFile("bayern-latest.osm.pbf", 5000)
	e.writeFile("area-0000e005-latest.osm.pbf", 700)
	e.h.exec(`INSERT INTO osm_way_regions (osm_id, region_id) VALUES (8300005, $1)`, a.ID)
	res, err := e.run(StepOSMEnrich, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || !res.Wrote || res.Stats.SourceBytes != 700 {
		t.Fatalf("enrich: %+v %v", res, err)
	}
	if !slices.Equal(e.pipe.enriched, []string{a.ID}) {
		t.Fatalf("enriched %v", e.pipe.enriched)
	}
	// The extent is the rectangle grown by the margin its points keep, not
	// the extent of its ways.
	want := osm.ExtractBBox{MinLon: extractBBox.MinLon - rectangleMargin, MinLat: extractBBox.MinLat - rectangleMargin,
		MaxLon: extractBBox.MaxLon + rectangleMargin, MaxLat: extractBBox.MaxLat + rectangleMargin}
	if o := e.pipe.enrichO[0]; !o.NoGlobalFallback || o.Extent == nil || *o.Extent != want {
		t.Fatalf("enrichment options %+v (extent %v), want %v", o, o.Extent, want)
	}
}
