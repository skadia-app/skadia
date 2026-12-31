package geodata

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeSizes is a SizeProber with fixed answers that counts its calls.
type fakeSizes struct {
	sizes map[string]int64
	calls int
}

func (f *fakeSizes) ContentLength(_ context.Context, url string) (int64, error) {
	f.calls++
	if n, ok := f.sizes[url]; ok {
		return n, nil
	}
	return 0, errors.New("no answer")
}

func planTestEnv(tx pgx.Tx, d Dirs, sizes SizeProber, check func(context.Context, tasks.DiskNeed) tasks.DiskCheck) PlanEnv {
	return PlanEnv{
		DB: tx, Volumes: Volumes{Dirs: d, Probe: fakeProbe(5 << 30)}, CheckDisk: check, Sizes: sizes,
		Now: func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
	}
}

func okCheck(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }

func TestPlanDB_AddRegionProbesSizeOnce(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	li, _ := osm.RegionByID("liechtenstein")
	url := li.URL
	sizes := &fakeSizes{sizes: map[string]int64{url: 3 * mb}}
	var seen tasks.DiskNeed
	check := func(_ context.Context, n tasks.DiskNeed) tasks.DiskCheck {
		seen = n
		return tasks.DiskCheck{OK: false, Missing: []tasks.DiskShortfall{{Volumes: []string{tasks.VolumeOSM}, Bytes: 1}}}
	}
	env := planTestEnv(tx, d, sizes, check)
	changes := []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindCatalog, RegionID: "liechtenstein",
		Features: []string{"osm_data", "elevation"}}}}
	p, err := BuildPlan(ctx, env, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Areas) != 1 || p.Areas[0].ID != "liechtenstein" || p.OK {
		t.Fatalf("plan = %+v", p)
	}
	// The import's peak contains its lasting growth: only the enrichment
	// comes on top of it.
	if p.Totals.DownloadBytes != 3*mb || p.Totals.DatabaseBytes != (startDBEnrichPerSourceByte+startDBPeakPerSourceByte)*3*mb {
		t.Fatalf("totals = %+v", p.Totals)
	}
	if len(p.Totals.FileSystems) != 1 || p.Totals.FileSystems[0].OK || p.Totals.FileSystems[0].FreeBytes != 5<<30 {
		t.Fatalf("file systems = %+v", p.Totals.FileSystems)
	}
	// The shortfall of the disk check (margins and reserve included) is
	// reported although the need without them fits the free space.
	if fs := p.Totals.FileSystems[0]; fs.MissingBytes != 1 || fs.NeedBytes >= fs.FreeBytes {
		t.Fatalf("missing bytes = %+v", fs)
	}
	if seen.DatabasePersistent != 15*mb || seen.DatabaseTransient != 27*mb || len(seen.Volumes) == 0 {
		t.Fatalf("checked need = %+v", seen)
	}
	// A preview of a hypothetical add writes nothing: no source row, no area.
	if _, err := GetSource(ctx, tx, "liechtenstein"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plan created a source row: %v", err)
	}
	if _, err := GetArea(ctx, tx, "liechtenstein"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plan created the area: %v", err)
	}
	// An existing row that is not on disk remembers the probed size, which
	// is then used for a week.
	if err := EnsureSource(ctx, tx, "liechtenstein", url); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildPlan(ctx, env, changes); err != nil || sizes.calls != 2 {
		t.Fatalf("plan with a row: %d calls, %v", sizes.calls, err)
	}
	s, err := GetSource(ctx, tx, "liechtenstein")
	if err != nil || s.State != SourceKnown || s.SizeBytes == nil || *s.SizeBytes != 3*mb || s.SizeCheckedAt == nil {
		t.Fatalf("stored size = %+v %v", s, err)
	}
	if _, err := BuildPlan(ctx, env, changes); err != nil || sizes.calls != 2 {
		t.Fatalf("remembered size: %d calls, %v", sizes.calls, err)
	}
}

// Several new areas in one preview: the lasting growth of all of them and the
// largest transient need, which is the rest of that area's peak.
func TestPlanDB_NewAreasShareTheLargestTransientNeed(t *testing.T) {
	tx := adoptTestTx(t)
	// The largest area is neither the first nor the last one.
	ids := []string{"liechtenstein", "andorra", "ireland"}
	sizes := &fakeSizes{sizes: map[string]int64{}}
	for i, bytes := range []int64{3 * mb, 5 * mb, 2 * mb} {
		region, ok := osm.RegionByID(ids[i])
		if !ok {
			t.Fatalf("region %s missing", ids[i])
		}
		sizes.sizes[region.URL] = bytes
	}
	var seen tasks.DiskNeed
	check := func(_ context.Context, n tasks.DiskNeed) tasks.DiskCheck {
		seen = n
		return tasks.DiskCheck{OK: true}
	}
	var changes []PlanChange
	for _, id := range ids {
		changes = append(changes, PlanChange{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindCatalog, RegionID: id,
			Features: []string{"osm_data"}}})
	}
	p, err := BuildPlan(context.Background(), planTestEnv(tx, inventoryTestDirs(t), sizes, check), changes)
	if err != nil || len(p.Areas) != 3 {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	const (
		persistent = (startDBPerSourceByte + startDBEnrichPerSourceByte) * (3 + 5 + 2) * mb
		transient  = (startDBPeakPerSourceByte - startDBPerSourceByte) * 5 * mb
	)
	if seen.DatabasePersistent != persistent || seen.DatabaseTransient != transient || seen.DatabaseMeasured ||
		p.Totals.DatabaseBytes != persistent+transient {
		t.Fatalf("checked need = %+v, total %d MB", seen, p.Totals.DatabaseBytes/mb)
	}
}

func TestPlanDB_MeasuredFiguresAndLongRun(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	// A present 4.5 GB source with an adopted area, and stats of earlier runs
	// in another area.
	if err := UpsertSource(ctx, tx, Source{ID: "germany", PBFURL: "https://example.invalid/de.pbf", State: SourcePresent,
		SizeBytes: new(int64(4500 * mb)), Sequence: new(int64(1)),
		SourceTimestamp: new(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}); err != nil {
		t.Fatal(err)
	}
	de := adoptedArea(FeatureOSMData)
	de.ID, de.SourceIDs, de.Label = "germany", []string{"germany"}, "Deutschland"
	de.OSMImportedSources = map[string]ImportedSource{"germany": {Sequence: new(int64(1)),
		SourceTimestamp: new(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}}
	if err := InsertAreaRow(ctx, tx, de); err != nil {
		t.Fatal(err)
	}
	other := adoptedArea(FeatureOSMData)
	other.ID, other.SourceIDs = "testland-stats", []string{}
	other.LastRunStats = map[string]StepStats{
		string(StepOSMImport): {Seconds: 2000, SourceBytes: 100 * mb, DBBytes: 300 * mb, DBPeakBytes: 1500 * mb, FilteredBytes: 70 * mb},
		string(StepOSMEnrich): {Seconds: 100, SourceBytes: 100 * mb},
	}
	if err := InsertAreaRow(ctx, tx, other); err != nil {
		t.Fatal(err)
	}
	env := planTestEnv(tx, d, nil, okCheck)
	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: "germany"}})
	if err != nil {
		t.Fatal(err)
	}
	ap := p.Areas[0]
	imp := findStep(t, ap, StepOSMImport)
	if imp.Basis != BasisMeasured || imp.DatabaseTransient != 15*4500*mb || imp.DatabasePersistent != 0 {
		t.Fatalf("import = %+v", imp)
	}
	// 20 s/MB import + 1 s/MB enrichment, every step measured.
	if ap.Basis != BasisMeasured || ap.Seconds != 21*4500 {
		t.Fatalf("duration = %v %s", ap.Seconds, ap.Basis)
	}
	if !p.OK || len(p.Warnings) != 1 || p.Warnings[0].Code != WarnLongRun {
		t.Fatalf("ok %v warnings %+v", p.OK, p.Warnings)
	}
	if got := TimeLimit(nil, ap); got != 3*94500*time.Second {
		t.Fatalf("time limit = %v", got)
	}

	// The stored area as the apply run sees it: nothing pending, no steps.
	stored, err := PlanArea(ctx, env, mustArea(t, tx, "germany"))
	if err != nil || len(stored.Steps) != 0 {
		t.Fatalf("stored plan = %+v %v", stored, err)
	}
}

// Downloads and patches are learned apart; a fetch that handled its sources
// differently teaches neither rate.
func TestPlanDB_FetchRatesPerKind(t *testing.T) {
	tx := adoptTestTx(t)
	stats := func(st StepStats) Area {
		return Area{LastRunStats: map[string]StepStats{string(StepSourceFetch): st}}
	}
	r, err := loadRates(context.Background(), tx, []Area{
		stats(StepStats{Seconds: 100, SourceBytes: 100 * mb, Fetch: FetchDownload}),
		stats(StepStats{Seconds: 300, SourceBytes: 100 * mb, Fetch: FetchDownload}),
		stats(StepStats{Seconds: 1000, SourceBytes: 100 * mb, Fetch: FetchPatch}),
		stats(StepStats{Seconds: 9000, SourceBytes: 100 * mb}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.secPerMBFetch[FetchDownload] != 2 || r.secPerMBFetch[FetchPatch] != 10 || len(r.secPerMBFetch) != 2 {
		t.Fatalf("fetch rates = %v", r.secPerMBFetch)
	}
	if _, ok := r.secPerMB[StepSourceFetch]; ok {
		t.Fatalf("fetch counted as a source step rate: %v", r.secPerMB)
	}
}

func TestPlanDB_ApplyRunAdapters(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 30)
	a := Area{ID: "wire", BBox: BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27}}

	cfg := NewReconcileConfig(tx, StepSet{}, planTestEnv(nil, d, nil, okCheck), nil)
	if err := cfg.Inventory.ScanArea(ctx, a, []CellKind{KindDEMCell, KindRoutingTile, KindRoutingLandmarks}); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[CellKind]string{KindDEMCell: OriginDownload, KindRoutingTile: OriginBuild} {
		cell := "N47E009"
		if kind == KindRoutingTile {
			cell = "47_9"
		}
		var origin string
		if err := tx.QueryRow(ctx, `SELECT origin FROM geo_artifacts WHERE kind = $1 AND cell = $2 AND state = 'present'`,
			string(kind), cell).Scan(&origin); err != nil || origin != want {
			t.Fatalf("%s origin = %q %v, want %s", kind, origin, err, want)
		}
	}

	// The estimator plans on the run's database and bounds the area by the
	// preview's duration.
	a = newPlanArea(FeatureOSMData)
	p, err := cfg.DiskPlanner.DiskPlan(ctx, a)
	if err != nil || !p.HasStep(StepSourceFetch) || !p.HasStep(StepOSMImport) {
		t.Fatalf("plan = %+v %v", p, err)
	}
	if limit := cfg.TimeLimiter.TimeLimit(p); limit != TimeLimit(nil, p) {
		t.Fatalf("limit = %v, want %v", limit, TimeLimit(nil, p))
	}
}

func TestPlanDB_CategoriesUnknownWarns(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	a := adoptedArea(FeatureOSMData)
	a.SourceIDs = []string{}
	a.Categories = []string{"gone-category"}
	if err := InsertAreaRow(ctx, tx, a); err != nil {
		t.Fatal(err)
	}
	env := planTestEnv(tx, inventoryTestDirs(t), nil, okCheck)
	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, w := range p.Warnings {
		if w.Code == WarnCategoriesUnknown && w.Params["area"] == a.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %+v, want %s", p.Warnings, WarnCategoriesUnknown)
	}
	// A list with a known category does not warn.
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET categories = '{ways}' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	p, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range p.Warnings {
		if w.Code == WarnCategoriesUnknown {
			t.Fatalf("known categories warn: %+v", p.Warnings)
		}
	}
}

// slowSizes answers after a delay unless the context ends first.
type slowSizes struct {
	delay time.Duration
	calls int
}

func (f *slowSizes) ContentLength(ctx context.Context, _ string) (int64, error) {
	f.calls++
	select {
	case <-time.After(f.delay):
		return 7 * mb, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestPlanDB_ProbesAreBounded(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	var changes []PlanChange
	for _, r := range osm.Regions[:maxPlanProbes+4] {
		changes = append(changes, PlanChange{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: r.ID, Features: []string{"osm_data"}}})
	}

	// The number of requests is bounded; the rest uses the catalogue size.
	sizes := &fakeSizes{sizes: map[string]int64{}}
	for _, r := range osm.Regions {
		sizes.sizes[r.URL] = 7 * mb
	}
	p, err := BuildPlan(ctx, planTestEnv(tx, inventoryTestDirs(t), sizes, okCheck), changes)
	if err != nil {
		t.Fatal(err)
	}
	if sizes.calls != maxPlanProbes {
		t.Fatalf("probes = %d, want %d", sizes.calls, maxPlanProbes)
	}
	last := osm.Regions[maxPlanProbes+3]
	fetch := findStep(t, p.Areas[maxPlanProbes+3], StepSourceFetch)
	if fetch.DownloadBytes != int64(last.SizeMB)*mb || fetch.Basis != BasisDefault {
		t.Fatalf("unprobed %s = %+v, want the catalogue size", last.ID, fetch)
	}

	// So is the time: a server that does not answer costs the deadline once.
	defer func(d time.Duration) { maxPlanProbeTime = d }(maxPlanProbeTime)
	maxPlanProbeTime = 50 * time.Millisecond
	slow := &slowSizes{delay: time.Hour}
	start := time.Now()
	if _, err := BuildPlan(ctx, planTestEnv(tx, inventoryTestDirs(t), slow, okCheck), changes); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second || slow.calls != 1 {
		t.Fatalf("slow server: %d probes in %v", slow.calls, took)
	}
}

// Without osm_data the area's source file is never downloaded, so the
// preview neither sizes nor probes it.
func TestPlanDB_NoOSMDataDoesNotProbe(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	sizes := &fakeSizes{sizes: map[string]int64{}}
	p, err := BuildPlan(ctx, planTestEnv(tx, inventoryTestDirs(t), sizes, okCheck), []PlanChange{{Op: ChangeAdd,
		Area: &PlanAreaInput{RegionID: "germany", Features: []string{"elevation"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if sizes.calls != 0 {
		t.Fatalf("probes = %d, want 0", sizes.calls)
	}
	for _, w := range p.Warnings {
		if w.Code == WarnLongRun || w.Code == WarnSizeUnknown {
			t.Fatalf("warnings = %+v", p.Warnings)
		}
	}
}

// insertPlanArea stores an adopted area with its own id, bbox and sources.
func insertPlanArea(t *testing.T, tx pgx.Tx, id string, box BBox, sources []string, features ...Feature) {
	t.Helper()
	a := adoptedArea(features...)
	a.ID, a.BBox, a.SourceIDs = id, box, sources
	a.OSMImportedSources = nil
	if err := InsertAreaRow(context.Background(), tx, a); err != nil {
		t.Fatal(err)
	}
}

func TestPlanDB_RemovalCountsSharedSourceOnce(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	if err := UpsertSource(ctx, tx, Source{ID: "pl-shared", PBFURL: "https://example.invalid/s.pbf", State: SourcePresent,
		SizeBytes: new(int64(50 * mb))}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pl-a", "pl-b", "pl-c"} {
		insertPlanArea(t, tx, id, planTestBox, []string{"pl-shared"}, FeatureOSMData)
	}
	env := planTestEnv(tx, inventoryTestDirs(t), nil, okCheck)
	freed := func(p Plan) int64 {
		var n int64
		for _, ap := range p.Areas {
			for _, st := range ap.Steps {
				n += st.FreedBytes
			}
		}
		return n
	}
	hasShared := func(p Plan) bool {
		return slices.ContainsFunc(p.Warnings, func(w PlanWarning) bool { return w.Code == WarnSourceShared })
	}

	// pl-c stays: the file stays, nothing is freed.
	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeRemove, ID: "pl-a"}, {Op: ChangeRemove, ID: "pl-b"}})
	if err != nil {
		t.Fatal(err)
	}
	if freed(p) != 0 || !hasShared(p) {
		t.Fatalf("freed %d, warnings %+v", freed(p), p.Warnings)
	}

	// pl-c waits for its removal already: it is no user any more, and the
	// file counts once although two removed areas list it.
	if err := AddOps(ctx, tx, "pl-c", OpDelete); err != nil {
		t.Fatal(err)
	}
	p, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeRemove, ID: "pl-a"}, {Op: ChangeRemove, ID: "pl-b"}})
	if err != nil {
		t.Fatal(err)
	}
	if freed(p) != 50*mb || hasShared(p) {
		t.Fatalf("freed %d, warnings %+v", freed(p), p.Warnings)
	}
}

func TestPlanDB_SharedCellsWarns(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	neighbour := BBox{MinLon: 10.2, MinLat: 47.3, MaxLon: 10.8, MaxLat: 47.7} // shares cell 47_10
	insertPlanArea(t, tx, "sc-a", planTestBox, []string{}, FeatureOSMData, FeatureCoverage)
	insertPlanArea(t, tx, "sc-b", neighbour, []string{}, FeatureOSMData, FeatureCoverage)
	insertPlanArea(t, tx, "sc-c", neighbour, []string{}, FeatureOSMData) // no coverage: not affected
	far := BBox{MinLon: 20.2, MinLat: 47.3, MaxLon: 20.8, MaxLat: 47.7}
	insertPlanArea(t, tx, "sc-d", far, []string{}, FeatureOSMData, FeatureCoverage)
	env := planTestEnv(tx, inventoryTestDirs(t), nil, okCheck)

	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeRebuild, ID: "sc-a"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []PlanWarning
	for _, w := range p.Warnings {
		if w.Code == WarnSharedCells {
			got = append(got, w)
		}
	}
	if len(got) != 1 || got[0].Params["area"] != "sc-a" || got[0].Params["kind"] != string(KindCoverageTile) ||
		!slices.Equal(got[0].Params["areas"].([]string), []string{"sc-b"}) {
		t.Fatalf("shared_cells = %+v", got)
	}

	// A neighbour that is removed in the same preview shares nothing.
	p, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeRebuild, ID: "sc-a"}, {Op: ChangeRemove, ID: "sc-b"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range p.Warnings {
		if w.Code == WarnSharedCells {
			t.Fatalf("removed neighbour shares cells: %+v", w)
		}
	}
}

// The median cell size replaces the start value only from five present
// cells of a kind on: one large cell does not decide every estimate.
func TestPlanDB_CellSizeMedianNeedsFiveCells(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	origin := OriginAdopted
	add := func(kind CellKind, cells []string, size int64) {
		t.Helper()
		var arts []Artifact
		for _, c := range cells {
			arts = append(arts, Artifact{Kind: kind, Cell: c, State: ArtifactPresent, Origin: &origin, SizeBytes: new(size)})
		}
		if err := UpsertArtifacts(ctx, tx, arts); err != nil {
			t.Fatal(err)
		}
	}
	add(KindRoutingTile, []string{"47_9"}, 414*mb)
	add(KindCoverageTile, []string{"40_1", "40_2", "40_3", "40_4", "40_5"}, 20*mb)
	r, err := loadRates(ctx, tx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.bytesPerCell[KindRoutingTile]; ok {
		t.Fatalf("one routing tile decides the size: %v", r.bytesPerCell)
	}
	if r.bytesPerCell[KindCoverageTile] != 20*mb {
		t.Fatalf("coverage median = %v", r.bytesPerCell[KindCoverageTile])
	}
}

// The rates of the filtered copy and of the first enrichment's growth come
// from the steps' stats.
func TestPlanDB_FilteredAndEnrichmentRates(t *testing.T) {
	tx := adoptTestTx(t)
	r, err := loadRates(context.Background(), tx, []Area{{LastRunStats: map[string]StepStats{
		string(StepOSMImport): {Seconds: 10, SourceBytes: 100 * mb, FilteredBytes: 70 * mb, DBBytes: 350 * mb},
		string(StepOSMEnrich): {Seconds: 5, SourceBytes: 100 * mb, DBBytes: 90 * mb},
	}}, {LastRunStats: map[string]StepStats{
		string(StepOSMImport): {Seconds: 2, SourceBytes: 40 * mb, DBBytes: 150 * mb},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.filteredPerByte != 0.7 || r.dbEnrichPerByte != 0.9 || r.dbPerByteMaxSource != 100*mb {
		t.Fatalf("rates %+v", r)
	}
}

// A rectangle add plans its sources, with their download sizes, and the
// warnings of the source choice; its id is new-<n>.
func TestPlanDB_AddRectangle(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	at, _ := osm.RegionByID("austria")
	ne, _ := osm.RegionByID("nord-est")
	sizes := &fakeSizes{sizes: map[string]int64{ne.URL: 380 * mb}}
	if err := UpsertSource(ctx, tx, Source{ID: "austria", PBFURL: at.URL, State: SourcePresent,
		SizeBytes: new(int64(700 * mb)), Sequence: new(int64(1))}); err != nil {
		t.Fatal(err)
	}
	env := planTestEnv(tx, inventoryTestDirs(t), sizes, okCheck)
	tyrol := BBox{MinLon: 10.8, MinLat: 46.6, MaxLon: 12.4, MaxLat: 47.3}
	border := BBox{MinLon: 10.5, MinLat: 46.6, MaxLon: 12.5, MaxLat: 47.5}
	p, err := BuildPlan(ctx, env, []PlanChange{
		{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "Tirol", BBox: &tyrol, Features: []string{"osm_data"}}},
		{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "Grenze", BBox: &border, Features: []string{"osm_data"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Areas) != 2 || p.Areas[0].ID != "new-1" || p.Areas[1].ID != "new-2" {
		t.Fatalf("areas = %+v", p.Areas)
	}
	want := []PlanSource{
		{ID: "austria", Label: at.Label, State: SourcePresent},
		{ID: "nord-est", Label: ne.Label, State: SourceKnown, Fetch: FetchDownload, DownloadBytes: 380 * mb},
	}
	ap := p.Areas[0]
	if !slices.Equal(ap.Sources, want) {
		t.Fatalf("sources = %+v", ap.Sources)
	}
	fetch, ok := ap.Step(StepSourceFetch)
	if !ok || fetch.DownloadBytes != 380*mb || !ap.HasStep(StepOSMImport) {
		t.Fatalf("steps = %v", stepNames(ap))
	}
	// The import reads the rectangle's own file, not the whole sources. Its
	// lasting growth and its transient need are together the peak.
	imp, _ := ap.Step(StepOSMImport)
	if peak := imp.DatabasePersistent + imp.DatabaseTransient; peak >= startDBPeakPerSourceByte*1080*mb ||
		imp.DatabasePersistent <= 0 || peak*startDBPerSourceByte != imp.DatabasePersistent*startDBPeakPerSourceByte {
		t.Fatalf("import: persistent %d MB, transient %d MB", imp.DatabasePersistent/mb, imp.DatabaseTransient/mb)
	}
	if !slices.ContainsFunc(p.Warnings, func(w PlanWarning) bool {
		return w.Code == WarnApproximateBorder && w.Params["area"] == "new-2"
	}) {
		t.Fatalf("warnings = %+v", p.Warnings)
	}
	// Probed per area and source not on disk (nord-est twice, bayern once):
	// a preview creates no row to remember a size on.
	if sizes.calls != 3 {
		t.Fatalf("size probes = %d", sizes.calls)
	}
	if _, err := GetSource(ctx, tx, "nord-est"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("preview created a source row: %v", err)
	}

	// The rectangle is cut out of its sources before the import.
	if got := stepNames(ap); !slices.Equal(got, []StepID{StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("steps = %v", got)
	}
	ex, _ := ap.Step(StepOSMExtract)
	if len(ex.Volumes) != 1 || ex.Volumes[0].Persistent < minExtractBytes ||
		ex.Volumes[0].Transient != ex.Volumes[0].Persistent {
		t.Fatalf("extract = %+v", ex)
	}

	var ae *AreaError
	big := BBox{MinLon: 0, MinLat: 40, MaxLon: 6, MaxLat: 45}
	_, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "X",
		BBox: &big, Features: []string{"osm_data"}}}})
	if !errors.As(err, &ae) || ae.Code != CodeBBoxInvalid || ae.Params["rule"] != RectangleRuleArea {
		t.Fatalf("too large = %v", err)
	}
	env.MaxBBoxSqDeg = 40
	if _, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "X",
		BBox: &big, Features: []string{"osm_data"}}}}); err != nil {
		t.Fatalf("larger setting = %v", err)
	}
	_, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "X",
		Features: []string{"osm_data"}}}})
	if !errors.As(err, &ae) || ae.Code != CodeBBoxInvalid {
		t.Fatalf("no bbox = %v", err)
	}
}

// A rectangle inside an installed catalogue area is allowed with a warning.
func TestPlanDB_RectangleInsideArea(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	insertPlanArea(t, tx, "austria", RegionBBoxOf("austria"), []string{"austria"}, FeatureOSMData)
	env := planTestEnv(tx, inventoryTestDirs(t), nil, okCheck)
	inner := BBox{MinLon: 14.0, MinLat: 47.3, MaxLon: 14.5, MaxLat: 47.6}
	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindBBox, Label: "Innen",
		BBox: &inner, Features: []string{"elevation"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(p.Warnings, func(w PlanWarning) bool {
		return w.Code == WarnInsideArea && w.Params["inside"] == "austria" && w.Params["area"] == "new-1"
	}) {
		t.Fatalf("warnings = %+v", p.Warnings)
	}
	// Without map data the sources are neither fetched nor sized.
	if ap := p.Areas[0]; ap.HasStep(StepSourceFetch) || !slices.Equal(ap.Sources,
		[]PlanSource{{ID: "austria", Label: "Österreich", State: SourceKnown}}) {
		t.Fatalf("plan = %v %+v", stepNames(ap), ap.Sources)
	}
}

// TestPlanDB_CountsCellsToBuild: a derived step of a stored area counts the
// outdated cells only; the forced rebuild every cell.
func TestPlanDB_CountsCellsToBuild(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	insertPlanArea(t, tx, "pc-a", planTestBox, []string{}, FeatureOSMData, FeatureCoverage) // cells 47_9, 47_10
	// A neighbour east of 47_10 imported again without rebuilding: the
	// cells that read its data (47_10, not 47_9) are outdated.
	b := adoptedArea(FeatureOSMData, FeatureCoverage)
	b.ID, b.BBox, b.SourceIDs, b.OSMImportedSources = "pc-b", BBox{MinLon: 11.2, MinLat: 47.3, MaxLon: 11.8, MaxLat: 47.7}, []string{}, nil
	b.OSMGeneration = 2
	if err := InsertAreaRow(ctx, tx, b); err != nil {
		t.Fatal(err)
	}
	origin := OriginAdopted
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindCoverageTile, Cell: "47_9", State: ArtifactPresent, Origin: &origin},
		{Kind: KindCoverageTile, Cell: "47_10", State: ArtifactPresent, Origin: &origin},
	}); err != nil {
		t.Fatal(err)
	}
	if err := AddOps(ctx, tx, "pc-a", OpRebuildOutdated); err != nil {
		t.Fatal(err)
	}
	if _, err := BumpRevision(ctx, tx, "pc-a"); err != nil {
		t.Fatal(err)
	}
	env := planTestEnv(tx, inventoryTestDirs(t), nil, okCheck)
	a, err := GetArea(ctx, tx, "pc-a")
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanArea(ctx, env, a)
	if err != nil {
		t.Fatal(err)
	}
	cov, ok := p.Step(StepCoverageBuild)
	if !ok || len(p.Steps) != 1 || cov.Cells != 1 {
		t.Fatalf("rebuild_outdated plan = %+v", p.Steps)
	}

	fp, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeRebuild, ID: "pc-a"}})
	if err != nil {
		t.Fatal(err)
	}
	if cov, ok := fp.Areas[0].Step(StepCoverageBuild); !ok || cov.Cells != 2 {
		t.Fatalf("forced rebuild plan = %+v", fp.Areas[0].Steps)
	}
}

// A source outside the catalogue whose size cannot be requested has no
// size: the plan says so and counts no download for it.
func TestPlanDB_UnknownSourceSize(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	const id = "test-unsized"
	if _, ok := osm.RegionByID(id); ok {
		t.Fatalf("%s is a catalogue entry", id)
	}
	if err := UpsertSource(ctx, tx, Source{ID: id, PBFURL: "https://example.invalid/unsized.pbf", State: SourceKnown}); err != nil {
		t.Fatal(err)
	}
	insertPlanArea(t, tx, id, planTestBox, []string{id}, FeatureOSMData)
	// Neither the server nor a missing size service gives a size.
	for name, sizes := range map[string]SizeProber{"no answer": &fakeSizes{sizes: map[string]int64{}}, "no service": nil} {
		p, err := BuildPlan(ctx, planTestEnv(tx, inventoryTestDirs(t), sizes, okCheck), []PlanChange{{Op: ChangeRedownload, ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		st := findStep(t, p.Areas[0], StepSourceFetch)
		if st.DownloadBytes != 0 || !slices.ContainsFunc(p.Warnings, func(w PlanWarning) bool {
			return w.Code == WarnSizeUnknown && w.Params["source"] == id && w.Params["replacement"] == nil
		}) {
			t.Errorf("%s: fetch=%+v warnings=%+v", name, st, p.Warnings)
		}
	}
}

func TestPlanDB_ReplacementSizes(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	const id = "test-replacement"
	const url = "https://example.invalid/replacement.pbf"
	sizes := &fakeSizes{sizes: map[string]int64{}}
	env := planTestEnv(tx, inventoryTestDirs(t), sizes, okCheck)
	if err := UpsertSource(ctx, tx, Source{ID: id, PBFURL: url, State: SourcePresent, SizeBytes: new(int64(100 * mb)), SizeCheckedAt: new(env.now())}); err != nil {
		t.Fatal(err)
	}
	insertPlanArea(t, tx, id, planTestBox, []string{id}, FeatureOSMData)
	for _, c := range []struct {
		op            ChangeOp
		remote, delta int64
		unknown       bool
	}{
		{ChangeRedownload, 80 * mb, -20 * mb, false},
		{ChangeRefresh, 120 * mb, 20 * mb, false}, // no replication data: too old to patch
		{ChangeRedownload, 100 * mb, 0, false},
		{ChangeRefresh, 0, 0, true},
	} {
		sizes.sizes[url] = c.remote
		p, err := BuildPlan(ctx, env, []PlanChange{{Op: c.op, ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		st := findStep(t, p.Areas[0], StepSourceFetch)
		vol := st.Volumes[0]
		if st.DownloadBytes != c.remote || p.Areas[0].Sources[0].DownloadBytes != c.remote || vol.Persistent != c.delta ||
			vol.PersistentUnknown != c.unknown || (!c.unknown && vol.Transient != c.remote) ||
			(c.unknown && vol.Transient < 100*mb) ||
			slices.ContainsFunc(p.Warnings, func(w PlanWarning) bool { return w.Code == WarnSizeUnknown }) != c.unknown {
			t.Fatalf("case %+v: fetch=%+v sources=%+v warnings=%+v", c, st, p.Areas[0].Sources, p.Warnings)
		}
	}
	if _, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: id}}); err != nil {
		t.Fatal(err)
	}
	if sizes.calls != 4 {
		t.Fatalf("got %d probes, want one per replacement and none for local reuse", sizes.calls)
	}
	if s, err := GetSource(ctx, tx, id); err != nil || s.SizeBytes == nil || *s.SizeBytes != 100*mb {
		t.Fatalf("installed size changed: %+v, %v", s, err)
	}
}
