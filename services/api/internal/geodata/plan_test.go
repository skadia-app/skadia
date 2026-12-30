package geodata

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func stepNames(p AreaPlan) []StepID {
	var out []StepID
	for _, s := range p.Steps {
		out = append(out, s.Step)
	}
	return out
}

func findStep(t *testing.T, p AreaPlan, step StepID) PlanStep {
	t.Helper()
	for _, s := range p.Steps {
		if s.Step == step {
			return s
		}
	}
	t.Fatalf("step %s missing in %v", step, stepNames(p))
	return PlanStep{}
}

var planTestBox = BBox{MinLon: 9.5, MinLat: 47.2, MaxLon: 10.5, MaxLat: 47.8} // 2 cells per 1° kind

// planTestInputs: one source of 100 MB not on disk, no cells present.
func planTestInputs(present bool) areaInputs {
	in := areaInputs{sources: map[string]Source{}, sizes: map[string]planSize{"tl": {bytes: 100 * mb, measured: true}},
		tooOld: map[string]bool{}, cells: map[CellKind]CellCounts{
			KindDEMCell: {Total: 2}, KindBRouterSegment: {Total: 1}, KindRoutingTile: {Total: 2}, KindCoverageTile: {Total: 2},
		}}
	if present {
		in.sources["tl"] = Source{ID: "tl", State: SourcePresent, SizeBytes: new(int64(100 * mb)),
			Sequence: new(int64(10)), SourceTimestamp: new(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
		in.importedCats = []string{}
	}
	return in
}

func newPlanArea(features ...Feature) Area {
	return Area{ID: "tl", Kind: AreaKindCatalog, Label: "Testland", BBox: planTestBox, Features: features,
		Categories: []string{}, SourceIDs: []string{"tl"}, DesiredRev: 1}
}

func TestPlan_AddAllFeatures(t *testing.T) {
	a := newPlanArea(AllFeatures...)
	p, warns := planSteps(a, planTestInputs(false), rates{}, nil)
	want := []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepDEMDownload,
		StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}
	if !slices.Equal(stepNames(p), want) || len(warns) != 0 {
		t.Fatalf("steps = %v warns %v", stepNames(p), warns)
	}
	fetch := findStep(t, p, StepSourceFetch)
	if fetch.DownloadBytes != 100*mb || fetch.Volumes[0] != (PlanVolume{Name: tasks.VolumeOSM, Persistent: 100 * mb}) {
		t.Fatalf("fetch = %+v", fetch)
	}
	// The first enrichment grows the tables too: the start value per
	// source byte.
	if enr := findStep(t, p, StepOSMEnrich); enr.DatabasePersistent != startDBEnrichPerSourceByte*100*mb {
		t.Fatalf("enrich = %+v", enr)
	}
	// The peak of 13 times the source contains the growth of 4 times.
	imp := findStep(t, p, StepOSMImport)
	if imp.DatabasePersistent != 400*mb || imp.DatabaseTransient != 900*mb || imp.Basis != BasisDefault ||
		imp.Volumes[0] != (PlanVolume{Name: tasks.VolumeOSM, Persistent: int64(startFilteredPerSourceByte * 100 * mb)}) {
		t.Fatalf("import = %+v", imp)
	}
	dem := findStep(t, p, StepDEMDownload)
	if dem.Cells != 2 || dem.Volumes[0] != (PlanVolume{Name: tasks.VolumeDEM, Persistent: 2 * startDEMCellBytes,
		Transient: startDEMCellTransientBytes}) {
		t.Fatalf("dem = %+v", dem)
	}
	seg := findStep(t, p, StepBRouterSegments)
	if seg.Volumes[0].Name != tasks.VolumeBRouter || seg.Volumes[0].Persistent != startSegmentBytes {
		t.Fatalf("segments = %+v", seg)
	}
	// A new area imports in any case: nothing is conditional.
	for _, st := range p.Steps {
		if st.Conditional {
			t.Fatalf("%s conditional in a new area", st.Step)
		}
	}
	// No measured durations: the start value for the whole area.
	if p.Basis != BasisDefault || p.Seconds != StartSecondsPerSourceMB*100 {
		t.Fatalf("duration = %v %s", p.Seconds, p.Basis)
	}
	need := p.DiskNeed()
	if need.DatabasePersistent != 500*mb || need.DatabaseTransient != 900*mb || need.DatabaseMeasured || len(need.Volumes) != 7 {
		t.Fatalf("need = %+v", need)
	}
	// The landmark checkpoints after the tile build: no tiles on disk, two
	// added at the start value.
	if lm := need.Volumes[6]; lm.Volume != tasks.VolumeRouting || lm.Persistent != 0 ||
		lm.Transient != 2*startLandmarkNodesPerTile*landmarkBytesPerNode*landmarkCheckpoints {
		t.Fatalf("landmark need = %+v", lm)
	}
}

func TestPlan_MeasuredRates(t *testing.T) {
	a := newPlanArea(FeatureOSMData, FeatureElevation)
	r := rates{
		secPerMB: map[StepID]float64{StepOSMImport: 2, StepOSMEnrich: 0.5},
		// The planned fetch is a download: the much slower patch rate is
		// not used for it.
		secPerMBFetch: map[string]float64{FetchDownload: 1, FetchPatch: 50},
		secPerCell:    map[StepID]float64{StepDEMDownload: 30},
		bytesPerCell:  map[CellKind]float64{KindDEMCell: 20 * mb},
		dbPerByte:     4, dbPeakPerByte: 15, filteredPerByte: 0.7, dbEnrichPerByte: 1.2,
	}
	p, _ := planSteps(a, planTestInputs(false), r, nil)
	if p.Basis != BasisMeasured || p.Seconds != 100+200+50+60 {
		t.Fatalf("duration = %v %s", p.Seconds, p.Basis)
	}
	imp := findStep(t, p, StepOSMImport)
	if imp.Basis != BasisMeasured || imp.DatabasePersistent != 400*mb || imp.DatabaseTransient != 1100*mb {
		t.Fatalf("import = %+v", imp)
	}
	if dem := findStep(t, p, StepDEMDownload); dem.Volumes[0].Persistent != 40*mb || dem.Basis != BasisMeasured {
		t.Fatalf("dem = %+v", dem)
	}
	if !p.DiskNeed().DatabaseMeasured {
		t.Fatal("database need not measured")
	}
	// One step without a figure: the larger of the measured sum (350 s) and
	// the start value for the whole area (100 MB at 3 s, a plan with grid
	// steps).
	r.secPerCell = nil
	p, _ = planSteps(a, planTestInputs(false), r, nil)
	if p.Basis != BasisDefault || p.Seconds != 350 {
		t.Fatalf("partial duration = %v %s", p.Seconds, p.Basis)
	}
	r.secPerMB = map[StepID]float64{StepOSMImport: 0.5, StepOSMEnrich: 0.1}
	p, _ = planSteps(a, planTestInputs(false), r, nil)
	if p.Basis != BasisDefault || p.Seconds != StartSecondsPerSourceMB*100 {
		t.Fatalf("partial duration = %v %s", p.Seconds, p.Basis)
	}
}

// An area without osm_data has no OSM step: its duration rests on the grid
// steps, not on the size of a source file it never reads.
func TestPlan_NoOSMDataIgnoresSourceSize(t *testing.T) {
	a := newPlanArea(FeatureElevation)
	in := planTestInputs(false)
	in.sizes["tl"] = planSize{bytes: 4500 * mb, measured: true} // a large country file
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepDEMDownload}) {
		t.Fatalf("steps = %v", stepNames(p))
	}
	want := 2 * startSecondsPerCell[StepDEMDownload]
	if p.Basis != BasisDefault || p.Seconds != want {
		t.Fatalf("duration = %v %s, want %v from the per-cell start value", p.Seconds, p.Basis, want)
	}
	if dem := findStep(t, p, StepDEMDownload); dem.Seconds != want || dem.Basis != BasisDefault {
		t.Fatalf("dem = %+v", dem)
	}
	// A measured rate replaces the start value.
	p, _ = planSteps(a, in, rates{secPerCell: map[StepID]float64{StepDEMDownload: 5}}, nil)
	if p.Seconds != 10 {
		t.Fatalf("measured duration = %v", p.Seconds)
	}
}

func adoptedArea(features ...Feature) Area {
	a := newPlanArea(features...)
	a.AppliedRev, a.OSMGeneration, a.EnrichedGeneration = 1, 1, 1
	a.OSMImportedSources = map[string]ImportedSource{"tl": {Sequence: new(int64(10)),
		SourceTimestamp: new(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}}
	a.DerivedGeneration = map[Feature]int64{FeatureCoverage: 1, FeatureRoutingBadRouter: 1}
	return a
}

func TestPlan_NothingPending(t *testing.T) {
	p, _ := planSteps(adoptedArea(AllFeatures...), planTestInputs(true), rates{}, nil)
	if len(p.Steps) != 0 || p.Seconds != 0 {
		t.Fatalf("adopted area plans %v", stepNames(p))
	}
}

func TestPlan_RefreshRunsOSMStepsOnly(t *testing.T) {
	a := adoptedArea(AllFeatures...)
	a.RefreshRequestedAt = new(time.Now())
	p, warns := planSteps(a, planTestInputs(true), rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich}) || len(warns) != 0 {
		t.Fatalf("refresh steps = %v %v", stepNames(p), warns)
	}
	fetch := findStep(t, p, StepSourceFetch)
	if fetch.DownloadBytes != 0 || fetch.Volumes[0].Transient != 100*mb || fetch.Volumes[0].Persistent != 0 {
		t.Fatalf("patch = %+v", fetch)
	}
	if imp := findStep(t, p, StepOSMImport); imp.DatabasePersistent != 0 || imp.DatabaseTransient != 1300*mb {
		t.Fatalf("reimport database = %+v", imp)
	}
	// Map data alone: the lower start value per source megabyte.
	if p.Basis != BasisDefault || p.Seconds != StartSecondsPerSourceMBMapOnly*100 {
		t.Fatalf("refresh duration = %v %s", p.Seconds, p.Basis)
	}
	// The import and what follows it run only when the patch finds news.
	for _, st := range p.Steps {
		if st.Conditional != (st.Step != StepSourceFetch) {
			t.Fatalf("conditional %s = %v", st.Step, st.Conditional)
		}
	}

	// Too old to patch: planned as a download, flagged unless the op allows it.
	in := planTestInputs(true)
	in.tooOld["tl"] = true
	p, warns = planSteps(a, in, rates{}, nil)
	fetch = findStep(t, p, StepSourceFetch)
	if fetch.DownloadBytes != 100*mb || fetch.Volumes[0].Transient != 100*mb || len(warns) != 1 ||
		warns[0].Code != WarnRedownloadNeeded {
		t.Fatalf("too old: %+v %v", fetch, warns)
	}
	a.RequestedOps = []Op{OpRedownloadIfTooOld}
	if _, warns = planSteps(a, in, rates{}, nil); len(warns) != 0 {
		t.Fatalf("with redownload_if_too_old: %v", warns)
	}
}

func TestPlan_ChangesOfAnAdoptedArea(t *testing.T) {
	in := planTestInputs(true)
	in.cells[KindDEMCell] = CellCounts{Present: 1, Empty: 1, Total: 2}
	in.cells[KindRoutingTile] = CellCounts{Present: 1, Total: 2}

	// Rebuild: the derived steps only; missing cells grow, present ones are replaced.
	a := adoptedArea(AllFeatures...)
	a.DesiredRev, a.RequestedOps = 2, []Op{OpRebuild}
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("rebuild steps = %v", stepNames(p))
	}
	if rt := findStep(t, p, StepRoutingTiles); rt.Cells != 2 || rt.Volumes[0].Persistent != startRoutingTileBytes {
		t.Fatalf("tiles = %+v", rt)
	}

	// Category change: import and everything derived from it.
	a = adoptedArea(FeatureOSMData, FeatureCoverage)
	a.DesiredRev, a.Categories = 2, []string{"summits"}
	p, _ = planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepOSMImport, StepOSMEnrich, StepCoverageBuild}) {
		t.Fatalf("category steps = %v", stepNames(p))
	}

	// Without an import record there is nothing to compare the categories
	// with: the step rules plan no import.
	noRecord := planTestInputs(true)
	noRecord.importedCats = nil
	noRecord.cells[KindCoverageTile] = CellCounts{Present: 2, Total: 2}
	if p, _ = planSteps(a, noRecord, rates{}, nil); len(p.Steps) != 0 {
		t.Fatalf("category steps without import record = %v", stepNames(p))
	}

	// Feature added: only its own step.
	a = adoptedArea(FeatureOSMData, FeatureRoutingBRouter)
	a.DesiredRev = 2
	p, _ = planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepBRouterSegments}) {
		t.Fatalf("feature steps = %v", stepNames(p))
	}

	// A source patched by another run: import again.
	in2 := planTestInputs(true)
	s := in2.sources["tl"]
	s.Sequence = new(int64(11))
	in2.sources["tl"] = s
	a = adoptedArea(FeatureOSMData)
	a.DesiredRev = 2
	p, _ = planSteps(a, in2, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("changed source steps = %v", stepNames(p))
	}
}

func TestPlan_ContinuedAttemptSkipsDoneSteps(t *testing.T) {
	a := newPlanArea(FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	a.Attempt = Attempt{Rev: 1, Done: []string{string(StepSourceFetch), string(StepOSMImport), string(StepDEMDownload)}, DEMAdded: true}
	a.OSMGeneration = 1
	in := planTestInputs(true)
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepOSMEnrich, StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("continued steps = %v", stepNames(p))
	}
	// A new revision starts a new attempt from step 1.
	a.DesiredRev = 2
	p, _ = planSteps(a, in, rates{}, nil)
	if !p.HasStep(StepDEMDownload) {
		t.Fatalf("new attempt steps = %v", stepNames(p))
	}
}

func TestPlan_Removal(t *testing.T) {
	a := adoptedArea(AllFeatures...)
	a.DesiredRev, a.RequestedOps = 2, []Op{OpDelete}
	p, warns := planSteps(a, planTestInputs(true), rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepOSMRemove, StepSourceRemove}) || len(warns) != 0 {
		t.Fatalf("delete steps = %v %v", stepNames(p), warns)
	}
	if fr := findStep(t, p, StepSourceRemove); fr.FreedBytes != 100*mb {
		t.Fatalf("freed = %d", fr.FreedBytes)
	}
	if p.Seconds != 0 || p.Basis != BasisMeasured {
		t.Fatalf("removal duration = %v %s", p.Seconds, p.Basis)
	}
	other := Area{ID: "other", SourceIDs: []string{"tl"}, Features: []Feature{FeatureOSMData}}
	p, warns = planSteps(a, planTestInputs(true), rates{}, []Area{a, other})
	if len(warns) != 1 || warns[0].Code != WarnSourceShared || findStep(t, p, StepSourceRemove).FreedBytes != 0 {
		t.Fatalf("shared source: %v", warns)
	}
	// A map-only area lists the source without using the file: the removal
	// deletes it (as sourceRemove does), so nothing is shared.
	mapOnly := Area{ID: "maponly", SourceIDs: []string{"tl"}, Features: []Feature{FeatureOfflineMap}}
	p, warns = planSteps(a, planTestInputs(true), rates{}, []Area{a, mapOnly})
	if len(warns) != 0 || findStep(t, p, StepSourceRemove).FreedBytes != 100*mb {
		t.Fatalf("source listed by a map-only area: %v freed %d", warns, findStep(t, p, StepSourceRemove).FreedBytes)
	}

	// A rectangle frees its extract with its unshared sources.
	r := adoptedArea(FeatureOSMData)
	r.ID, r.Kind, r.DesiredRev, r.RequestedOps = "area-0000abce", AreaKindBBox, 2, []Op{OpDelete}
	rin := planTestInputs(true)
	rin.extract.present = 30 * mb
	p, _ = planSteps(r, rin, rates{}, nil)
	if fr := findStep(t, p, StepSourceRemove); fr.FreedBytes != 130*mb {
		t.Fatalf("rectangle freed = %d", fr.FreedBytes)
	}
	p, _ = planSteps(r, rin, rates{}, []Area{r, other})
	if fr := findStep(t, p, StepSourceRemove); fr.FreedBytes != 30*mb {
		t.Fatalf("rectangle with shared source freed = %d", fr.FreedBytes)
	}

	// remove_osm: removal first, then the remaining features.
	b := adoptedArea(FeatureElevation)
	b.DesiredRev, b.RequestedOps = 2, []Op{OpRemoveOSM}
	in := planTestInputs(true)
	p, _ = planSteps(b, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepOSMRemove, StepSourceRemove, StepDEMDownload}) {
		t.Fatalf("remove_osm steps = %v", stepNames(p))
	}
}

func TestPlan_ApplyChanges(t *testing.T) {
	areas := []Area{adoptedArea(FeatureOSMData, FeatureCoverage)}
	now := time.Now()
	hypo, order, err := applyChanges(areas, []PlanChange{
		{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "liechtenstein", Features: []string{"osm_data", "elevation"}}},
		{Op: ChangeUpdate, ID: "tl", Area: &PlanAreaInput{Features: []string{"elevation"}}},
		{Op: ChangeRefresh, ID: "liechtenstein"},
	}, now, planRules{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"liechtenstein", "tl"}) {
		t.Fatalf("order = %v", order)
	}
	li := hypo["liechtenstein"]
	if li.DesiredRev != 1 || li.AppliedRev != 0 || li.RefreshRequestedAt == nil || li.Label != "Liechtenstein" {
		t.Fatalf("added = %+v", li)
	}
	tl := hypo["tl"]
	if tl.DesiredRev != 2 || !slices.Equal(tl.RequestedOps, []Op{OpRemoveOSM}) {
		t.Fatalf("updated = %+v", tl)
	}
	if areas[0].DesiredRev != 1 {
		t.Fatal("stored area changed")
	}
	for _, bad := range [][]PlanChange{
		{{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "tl", Features: []string{"osm_data"}}}},
		{{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "nowhere-land", Features: []string{"osm_data"}}}},
		{{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "malta", Features: []string{"coverage"}}}},
		{{Op: ChangeRebuild, ID: "missing"}},
		{{Op: "explode", ID: "tl"}},
	} {
		if _, _, err := applyChanges(areas, bad, now, planRules{}); err == nil {
			t.Errorf("change %+v accepted", bad[0])
		}
	}
}

func TestPlan_RetryChange(t *testing.T) {
	now := time.Now()
	// Nothing pending: nothing to retry.
	if _, _, err := applyChanges([]Area{adoptedArea(FeatureOSMData)}, []PlanChange{{Op: ChangeRetry, ID: "tl"}}, now, planRules{}); !errors.Is(err, ErrNothingPending) {
		t.Fatalf("retry without work = %v", err)
	}
	// A failed new area: the preview shows its pending work as stored.
	failed := newPlanArea(FeatureOSMData, FeatureElevation)
	failed.LastError = &ErrorInfo{Code: CodeInsufficientDisk}
	hypo, order, err := applyChanges([]Area{failed}, []PlanChange{{Op: ChangeRetry, ID: "tl"}}, now, planRules{})
	if err != nil || !slices.Equal(order, []string{"tl"}) || hypo["tl"].DesiredRev != 1 {
		t.Fatalf("retry = %+v %v %v", hypo, order, err)
	}
	p, _ := planSteps(hypo["tl"], planTestInputs(false), rates{}, nil)
	if !p.HasStep(StepSourceFetch) || !p.HasStep(StepDEMDownload) {
		t.Fatalf("retry steps = %v", stepNames(p))
	}
	// A pending delete may be retried, unlike other changes.
	deleting := adoptedArea(FeatureOSMData)
	deleting.RequestedOps, deleting.DesiredRev = []Op{OpDelete}, 2
	if _, _, err := applyChanges([]Area{deleting}, []PlanChange{{Op: ChangeRetry, ID: "tl"}}, now, planRules{}); err != nil {
		t.Fatalf("retry of a delete = %v", err)
	}
	if _, _, err := applyChanges([]Area{deleting}, []PlanChange{{Op: ChangeReimport, ID: "tl"}}, now, planRules{}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("reimport of a deleting area = %v", err)
	}
}

func TestPlan_RemoveOSMFollowsTheActionRules(t *testing.T) {
	now := time.Now()
	fresh := newPlanArea(FeatureOSMData, FeatureElevation) // never imported
	drop := []PlanChange{{Op: ChangeUpdate, ID: "tl", Area: &PlanAreaInput{Features: []string{"elevation"}}}}
	hypo, _, err := applyChanges([]Area{fresh}, drop, now, planRules{})
	if err != nil || len(hypo["tl"].RequestedOps) != 0 {
		t.Fatalf("nothing to delete: %+v %v", hypo["tl"].RequestedOps, err)
	}
	hypo, _, err = applyChanges([]Area{fresh}, drop, now, planRules{ownSource: map[string]bool{"tl": true}})
	if err != nil || !slices.Equal(hypo["tl"].RequestedOps, []Op{OpRemoveOSM}) {
		t.Fatalf("own source on disk: %+v %v", hypo["tl"].RequestedOps, err)
	}
	// Re-selecting osm_data while the run removes it is refused.
	removing := adoptedArea(FeatureElevation)
	removing.RequestedOps = []Op{OpRemoveOSM}
	running := planRules{running: map[string]*Attempt{"tl": {Rev: 2, Ops: []Op{OpRemoveOSM}}}}
	back := []PlanChange{{Op: ChangeUpdate, ID: "tl", Area: &PlanAreaInput{Features: []string{"osm_data", "elevation"}}}}
	if _, _, err := applyChanges([]Area{removing}, back, now, running); !errors.Is(err, ErrAreaWorking) {
		t.Fatalf("re-select during removal = %v", err)
	}
}

func TestPlan_FileSystems(t *testing.T) {
	fss := []FileSystem{
		{Volumes: []string{tasks.VolumeOSM, tasks.DatabaseVolumeLabel, tasks.VolumeDEM}, FreeBytes: 1000},
		{Volumes: []string{tasks.VolumeRouting}, FreeBytes: 50},
	}
	need := tasks.DiskNeed{Volumes: []tasks.VolumeNeed{
		{Volume: tasks.VolumeOSM, Persistent: 100, Transient: 30},
		{Volume: tasks.VolumeDEM, Persistent: 10, Transient: 40},
		{Volume: tasks.VolumeRouting, Persistent: 70},
	}, DatabasePersistent: 200, DatabaseTransient: 300}
	check := tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Volumes: []string{tasks.VolumeRouting}, Bytes: 20}}}
	got := planFileSystems(fss, need, check)
	if got[0].NeedBytes != 100+10+200+300 || !got[0].OK || got[1].NeedBytes != 70 || got[1].OK {
		t.Fatalf("file systems = %+v", got)
	}
}

// timeLimitSettings is a SettingsSource with fixed values.
type timeLimitSettings map[string]string

func (s timeLimitSettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: s[key]}
}

func TestTimeLimit(t *testing.T) {
	small := AreaPlan{Seconds: 3600}
	if got := TimeLimit(nil, small); got != 24*time.Hour {
		t.Fatalf("default lower bound = %v", got)
	}
	large := AreaPlan{Seconds: 28000 * StartSecondsPerSourceMB} // a 28 GB continent file at the start value
	if got := TimeLimit(nil, large); got != 3*84000*time.Second {
		t.Fatalf("three times the estimate = %v", got)
	}
	set := timeLimitSettings{tasks.SettingGeodataMaxRuntimeH: "48"}
	if got := TimeLimit(set, small); got != 48*time.Hour {
		t.Fatalf("setting = %v", got)
	}
	set[tasks.SettingGeodataMaxRuntimeH] = "0"
	if got := TimeLimit(set, large); got != tasks.NoLimit {
		t.Fatalf("off = %v", got)
	}
	// Estimates that are not a finite positive number count as unknown; a
	// huge one is bounded instead of overflowing.
	for _, sec := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5} {
		if got := TimeLimit(nil, AreaPlan{Seconds: sec}); got != 24*time.Hour {
			t.Fatalf("estimate %v: limit %v, want the lower bound", sec, got)
		}
	}
	if got := TimeLimit(nil, AreaPlan{Seconds: 1e300}); got != 3*maxEstimate {
		t.Fatalf("huge estimate: limit %v, want %v", got, 3*maxEstimate)
	}
}

// The import keeps its filtered copy: a new copy is persistent, a copy that
// replaces a stale one is transient, and a copy newer than its source is
// reused when the plan does not fetch the source.
func TestPlan_ImportBooksTheFilteredCopy(t *testing.T) {
	r := rates{filteredPerByte: 0.5}
	osmVol := func(p AreaPlan) PlanVolume { return findStep(t, p, StepOSMImport).Volumes[0] }

	reimport := adoptedArea(FeatureOSMData)
	reimport.RequestedOps, reimport.DesiredRev = []Op{OpReimport}, reimport.AppliedRev+1
	in := planTestInputs(true)
	in.filtered = map[string]filteredCopy{"tl": {exists: true, fresh: true}}
	p, _ := planSteps(reimport, in, r, nil)
	if p.HasStep(StepSourceFetch) || osmVol(p) != (PlanVolume{Name: tasks.VolumeOSM}) {
		t.Fatalf("reused copy: %v %+v", stepNames(p), osmVol(p))
	}
	in.filtered["tl"] = filteredCopy{exists: true}
	if p, _ = planSteps(reimport, in, r, nil); osmVol(p) != (PlanVolume{Name: tasks.VolumeOSM, Transient: 50 * mb}) {
		t.Fatalf("stale copy: %+v", osmVol(p))
	}
	in.filtered["tl"] = filteredCopy{}
	if p, _ = planSteps(reimport, in, r, nil); osmVol(p) != (PlanVolume{Name: tasks.VolumeOSM, Persistent: 50 * mb}) ||
		!findStep(t, p, StepOSMImport).sizeMeasured {
		t.Fatalf("missing copy: %+v", findStep(t, p, StepOSMImport))
	}
	// A refresh fetches the source: the fresh copy is rewritten.
	refresh := adoptedArea(FeatureOSMData)
	refresh.RefreshRequestedAt = new(time.Now())
	in.filtered["tl"] = filteredCopy{exists: true, fresh: true}
	if p, _ = planSteps(refresh, in, r, nil); osmVol(p) != (PlanVolume{Name: tasks.VolumeOSM, Transient: 50 * mb}) {
		t.Fatalf("refresh: %+v", osmVol(p))
	}
}

func TestLastRunPicksTheLatestMarker(t *testing.T) {
	early, late := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	stats := map[string]StepStats{
		"source_fetch":   {Seconds: 1, RunAt: &early},
		"osm_import":     {Seconds: 2, RunAt: &late},
		"dem_download":   {Seconds: 3, RunAt: &early},
		"coverage_build": {Seconds: 4},
	}
	last := LastRun(stats)
	if len(last) != 1 || last["osm_import"].Seconds != 2 {
		t.Fatalf("last run = %v", last)
	}
	// Figures without markers (written before the marker existed) all stand.
	legacy := map[string]StepStats{"osm_import": {Seconds: 2}, "osm_enrich": {Seconds: 1}}
	if got := LastRun(legacy); len(got) != 2 {
		t.Fatalf("legacy = %v", got)
	}
}

// A measured database factor may lower the estimate only where it is
// representative: the peak never goes below its start value, the lasting
// growth only when it was measured on regions at least half the size of
// the source planned.
func TestPlan_DatabaseFactorsAreFloored(t *testing.T) {
	a := newPlanArea(FeatureOSMData) // first import of a 100 MB source
	imp := func(r rates) PlanStep {
		p, _ := planSteps(a, planTestInputs(false), r, nil)
		return findStep(t, p, StepOSMImport)
	}
	// Measured on a 60 MB region (at least half of 100 MB): the lasting
	// factor stands, the low peak is raised to the start value.
	s := imp(rates{dbPerByte: 3, dbPerByteMaxSource: 60 * mb, dbPeakPerByte: 6})
	if s.DatabasePersistent != 300*mb || s.DatabaseTransient != (startDBPeakPerSourceByte-3)*100*mb || !s.dbMeasured {
		t.Fatalf("representative: %+v", s)
	}
	// Measured on a 40 MB region only: the start value is the floor.
	s = imp(rates{dbPerByte: 3, dbPerByteMaxSource: 40 * mb, dbPeakPerByte: 15})
	if s.DatabasePersistent != startDBPerSourceByte*100*mb || s.DatabaseTransient != (15-startDBPerSourceByte)*100*mb || !s.dbMeasured {
		t.Fatalf("small regions: %+v", s)
	}
	// A larger measured factor from small regions stands.
	s = imp(rates{dbPerByte: 6, dbPerByteMaxSource: 40 * mb, dbPeakPerByte: 15})
	if s.DatabasePersistent != 600*mb || s.DatabaseTransient != 900*mb || !s.dbMeasured {
		t.Fatalf("larger measured factor: %+v", s)
	}
	// A floored figure is measured; only a factor without any measurement
	// is a start value.
	s = imp(rates{dbPeakPerByte: 6})
	if s.DatabasePersistent != startDBPerSourceByte*100*mb ||
		s.DatabaseTransient != (startDBPeakPerSourceByte-startDBPerSourceByte)*100*mb || s.dbMeasured {
		t.Fatalf("persistent not measured: %+v", s)
	}
	s = imp(rates{dbPerByte: 3, dbPerByteMaxSource: 60 * mb})
	if s.DatabasePersistent != 300*mb || s.DatabaseTransient != (startDBPeakPerSourceByte-3)*100*mb || s.dbMeasured {
		t.Fatalf("peak not measured: %+v", s)
	}
}

// The peak of an import is counted from the size before it and contains what
// a first import leaves behind: the transient need is the rest of the peak,
// and both figures together are the peak.
func TestPlan_FirstImportPeakContainsGrowth(t *testing.T) {
	const source = 100 * mb
	for _, tc := range []struct {
		name                  string
		r                     rates
		persistent, transient int64 // per source byte
	}{
		{"start values", rates{}, 4, 9},
		{"measured", rates{dbPerByte: 3, dbPerByteMaxSource: source, dbPeakPerByte: 15}, 3, 12},
		{"measured growth, start peak", rates{dbPerByte: 3, dbPerByteMaxSource: source}, 3, 10},
		{"start growth, measured peak", rates{dbPeakPerByte: 15}, 4, 11},
		{"growth equal to the peak", rates{dbPerByte: 15, dbPerByteMaxSource: source, dbPeakPerByte: 15}, 15, 0},
		{"growth above the measured peak", rates{dbPerByte: 16, dbPerByteMaxSource: source, dbPeakPerByte: 15}, 16, 0},
		{"growth above the start peak", rates{dbPerByte: 14, dbPerByteMaxSource: source}, 14, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, _ := planSteps(newPlanArea(FeatureOSMData), planTestInputs(false), tc.r, nil)
			s := findStep(t, first, StepOSMImport)
			if s.DatabasePersistent != tc.persistent*source || s.DatabaseTransient != tc.transient*source {
				t.Fatalf("first import: persistent %d MB, transient %d MB", s.DatabasePersistent/mb, s.DatabaseTransient/mb)
			}
			// An update leaves nothing behind: its transient need is the
			// whole peak, at least the start value.
			a := adoptedArea(FeatureOSMData)
			a.RefreshRequestedAt = new(time.Now())
			update, _ := planSteps(a, planTestInputs(true), tc.r, nil)
			s = findStep(t, update, StepOSMImport)
			peak := max(int64(tc.r.dbPeakPerByte), startDBPeakPerSourceByte) * source
			if s.DatabasePersistent != 0 || s.DatabaseTransient != peak {
				t.Fatalf("update: persistent %d MB, transient %d MB", s.DatabasePersistent/mb, s.DatabaseTransient/mb)
			}
		})
	}
}

type fakeReplication struct{ cur int64 }

func (f fakeReplication) CurrentSequence(context.Context, string) (int64, error) { return f.cur, nil }

// tooOldToPatch follows the source_fetch step: a server behind the stored
// sequence leaves the file as it is; a source without stored sequence or
// replication URL (a changed feed resets the sequence) needs a download.
func TestPlan_TooOldToPatch(t *testing.T) {
	url := "https://example.invalid/updates"
	s := Source{ID: "tl", ReplicationURL: &url, Sequence: new(int64(5000)), State: SourcePresent}
	for cur, want := range map[int64]bool{4990: false, 5000: false, 5090: false, 5091: true} {
		e := PlanEnv{Replication: fakeReplication{cur: cur}}
		if got := e.tooOldToPatch(context.Background(), s); got != want {
			t.Errorf("server at %d: too old = %v", cur, got)
		}
	}
	e := PlanEnv{Replication: fakeReplication{cur: 5000}}
	reset := s
	reset.Sequence = nil
	if !e.tooOldToPatch(context.Background(), reset) {
		t.Error("source without sequence is not too old")
	}
	noURL := s
	noURL.ReplicationURL = nil
	if !e.tooOldToPatch(context.Background(), noURL) {
		t.Error("source without replication URL is not too old")
	}
}

func TestExtractEstimate(t *testing.T) {
	// austria's catalogue bbox; a rectangle covering a quarter of it.
	at := RegionBBoxOf("austria")
	if at == (BBox{}) {
		t.Fatal("austria not in the catalogue")
	}
	q := BBox{MinLon: at.MinLon, MinLat: at.MinLat, MaxLon: (at.MinLon + at.MaxLon) / 2, MaxLat: (at.MinLat + at.MaxLat) / 2}
	// A country source adds the allowance for its country boundaries: 5 %
	// of the source (40 MB of 800 MB).
	sizes := map[string]planSize{"austria": {bytes: 800 * mb}, "bayern": {bytes: 800 * mb}}
	if got := extractEstimate(q, []string{"austria"}, sizes, true); got < 240*mb-1024 || got > 240*mb {
		t.Fatalf("quarter = %d MB", got/mb)
	}
	// The allowance is at least 1 MB: the whole of a 12 MB source adds
	// 1 MB, not 0.6 MB.
	if got := extractEstimate(at, []string{"austria"}, map[string]planSize{"austria": {bytes: 12 * mb}}, true); got != 13*mb {
		t.Fatalf("whole small source = %d", got)
	}
	if got := countryBoundaryAllowance(4 * mb); got != mb {
		t.Fatalf("allowance of a 4 MB source = %v", got)
	}
	if got := countryBoundaryAllowance(430 * mb); got != 21.5*mb {
		t.Fatalf("allowance of a 430 MB source = %v", got)
	}
	// Without the boundaries category there is no allowance.
	if got := extractEstimate(q, []string{"austria"}, sizes, false); got < 200*mb-1024 || got > 200*mb {
		t.Fatalf("quarter without boundaries = %d MB", got/mb)
	}
	// At least 10 MB (a subdivision source has no boundary allowance).
	by := RegionBBoxOf("bayern")
	small := BBox{MinLon: by.MinLon, MinLat: by.MinLat, MaxLon: by.MinLon + 0.05, MaxLat: by.MinLat + 0.05}
	if got := extractEstimate(small, []string{"bayern"}, sizes, true); got != minExtractBytes {
		t.Fatalf("small = %d", got)
	}
	// A source the catalogue does not know counts whole.
	if got := extractEstimate(q, []string{"testland"}, map[string]planSize{"testland": {bytes: 50 * mb}}, true); got != 50*mb {
		t.Fatalf("unknown = %d MB", got/mb)
	}
}

// osm_extract books the rectangle's own file and, transient, the second copy
// osm.BuildExtract holds at its peak; a file on disk is replaced.
func TestPlan_ExtractStep(t *testing.T) {
	a := Area{ID: "area-0000abcd", Kind: AreaKindBBox, SourceIDs: []string{"austria", "nord-est"}}
	in := areaInputs{sizes: map[string]planSize{"austria": {bytes: 700 * mb}, "nord-est": {bytes: 380 * mb}},
		extract: extractFile{bytes: 60 * mb}}
	b := &stepBuilder{r: rates{secPerMB: map[StepID]float64{StepOSMExtract: 0.1}}}
	b.extractStep(a, in)
	st, ok := b.plan.Step(StepOSMExtract)
	if !ok || st.Volumes[0].Name != "osm" || st.Volumes[0].Persistent != 60*mb || st.Volumes[0].Transient != 60*mb ||
		st.Seconds != 0.1*1080 || st.Basis != BasisDefault {
		t.Fatalf("new extract = %+v", st)
	}
	in.extract.present = 50 * mb
	b = &stepBuilder{}
	b.extractStep(a, in)
	st, _ = b.plan.Step(StepOSMExtract)
	if st.Volumes[0].Persistent != 10*mb || st.Volumes[0].Transient != 110*mb || st.secondsMeasured {
		t.Fatalf("replaced extract = %+v", st)
	}
	// A larger old file: no negative growth, the whole peak is transient.
	in.extract.present = 100 * mb
	b = &stepBuilder{}
	b.extractStep(a, in)
	st, _ = b.plan.Step(StepOSMExtract)
	if st.Volumes[0].Persistent != 0 || st.Volumes[0].Transient != 120*mb {
		t.Fatalf("smaller new extract = %+v", st)
	}
	in.extract.present = 50 * mb
	// The import of a rectangle reads its own file; a fresh filtered copy
	// is reused only when nothing was extracted.
	in.extract.filtered = filteredCopy{exists: true, fresh: true}
	b = &stepBuilder{}
	b.importStep(a, in, in.importBytes(a))
	imp, _ := b.plan.Step(StepOSMImport)
	if imp.Volumes[0].Persistent != 0 || imp.Volumes[0].Transient != 0 || imp.DatabasePersistent != startDBPerSourceByte*60*mb ||
		imp.DatabaseTransient != (startDBPeakPerSourceByte-startDBPerSourceByte)*60*mb {
		t.Fatalf("import without extract = %+v", imp)
	}
	b = &stepBuilder{}
	b.extractStep(a, in)
	b.importStep(a, in, in.importBytes(a))
	imp, _ = b.plan.Step(StepOSMImport)
	if imp.Volumes[0].Transient != int64(startFilteredPerSourceByte*60*mb) {
		t.Fatalf("import after extract = %+v", imp)
	}
	// A stale file without osm_extract: the import cuts it again and books
	// the extract's need and time; the filtered copy is not reused.
	in.extract.stale = true
	b = &stepBuilder{r: rates{secPerMB: map[StepID]float64{StepOSMExtract: 0.1, StepOSMImport: 1}}}
	b.importStep(a, in, in.importBytes(a))
	imp, _ = b.plan.Step(StepOSMImport)
	ex := extractNeed(in.extract)
	if imp.Volumes[0].Persistent != ex.Persistent ||
		imp.Volumes[0].Transient != max(ex.Transient, int64(startFilteredPerSourceByte*60*mb)) ||
		imp.Seconds != 60+0.1*1080 {
		t.Fatalf("import with re-cut = %+v (extract %+v)", imp, ex)
	}
}

// A refresh or reimport of an installed area whose source no longer exists
// upstream warns source_gone; the area's other work does not.
func TestPlan_SourceGoneWarns(t *testing.T) {
	if r, ok := osm.RegionByID("san-marino"); !ok || !r.SourceMissing {
		t.Fatalf("san-marino: %+v", r)
	}
	gone := func(warns []PlanWarning) bool {
		return slices.ContainsFunc(warns, func(w PlanWarning) bool {
			return w.Code == WarnSourceGone && w.Params["area"] == "san-marino" && w.Params["source"] == "san-marino"
		})
	}
	base := adoptedArea(FeatureOSMData)
	base.ID, base.SourceIDs = "san-marino", []string{"san-marino"}
	base.OSMImportedSources = map[string]ImportedSource{"san-marino": base.OSMImportedSources["tl"]}
	in := planTestInputs(true)
	in.sources["san-marino"] = in.sources["tl"]
	in.sizes["san-marino"] = in.sizes["tl"]

	now := time.Now()
	refresh := base
	refresh.RefreshRequestedAt = &now
	if _, warns := planSteps(refresh, in, rates{}, nil); !gone(warns) {
		t.Fatalf("refresh warns %+v", warns)
	}
	reimport := base
	reimport.DesiredRev, reimport.RequestedOps = 2, []Op{OpReimport}
	if _, warns := planSteps(reimport, in, rates{}, nil); !gone(warns) {
		t.Fatalf("reimport warns %+v", warns)
	}
	// A new feature only (no refresh, no reimport): no warning.
	other := base
	other.DesiredRev, other.Features = 2, []Feature{FeatureOSMData, FeatureElevation}
	if _, warns := planSteps(other, in, rates{}, nil); gone(warns) {
		t.Fatalf("feature change warns %+v", warns)
	}
}

// TestPlan_CellsToBuild: the derived steps count the missing, failed and
// outdated cells only, grown by what earlier steps change.
func TestPlan_CellsToBuild(t *testing.T) {
	present := func() areaInputs {
		in := planTestInputs(true)
		for _, k := range []CellKind{KindDEMCell, KindRoutingTile, KindCoverageTile} {
			in.cells[k] = CellCounts{Present: 2, Total: 2}
		}
		in.cells[KindBRouterSegment] = CellCounts{Present: 1, Total: 1}
		in.build = map[CellKind]CellStatus{KindDEMCell: {}, KindBRouterSegment: {}, KindRoutingTile: {}, KindCoverageTile: {}}
		return in
	}

	// A revision with one outdated tile: one tile, and the landmark need
	// from the tiles on disk.
	a := adoptedArea(FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	a.DesiredRev = 2
	in := present()
	in.build[KindRoutingTile] = CellStatus{Outdated: []string{"47_10"}}
	in.tiles = tileNodes{tiles: 10, nodes: 1000}
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepRoutingTiles}) {
		t.Fatalf("steps = %v", stepNames(p))
	}
	rt := findStep(t, p, StepRoutingTiles)
	if rt.Cells != 1 || rt.Volumes[0].Persistent != 0 || len(rt.Volumes) != 2 ||
		rt.Volumes[1].Transient != 1000*landmarkBytesPerNode*landmarkCheckpoints {
		t.Fatalf("tiles = %+v", rt)
	}

	// An outdated coverage cell rebuilds its tile too.
	in = present()
	in.build[KindCoverageTile] = CellStatus{Outdated: []string{"47_9"}}
	p, _ = planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepCoverageBuild, StepRoutingTiles}) ||
		findStep(t, p, StepCoverageBuild).Cells != 1 || findStep(t, p, StepRoutingTiles).Cells != 1 {
		t.Fatalf("coverage then tile = %+v", p.Steps)
	}

	// A new elevation cell rebuilds the tiles that read it: N47E009 lies
	// within one degree of both tiles.
	in = present()
	in.cells[KindDEMCell] = CellCounts{Present: 1, Total: 2}
	in.build[KindDEMCell] = CellStatus{Missing: []string{"N47E009"}}
	p, _ = planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepDEMDownload, StepRoutingTiles}) ||
		findStep(t, p, StepRoutingTiles).Cells != 2 {
		t.Fatalf("elevation then tiles = %+v", p.Steps)
	}

	// A forced rebuild counts every cell.
	a.RequestedOps = []Op{OpRebuild}
	p, _ = planSteps(a, present(), rates{}, nil)
	if findStep(t, p, StepCoverageBuild).Cells != 2 || findStep(t, p, StepRoutingTiles).Cells != 2 {
		t.Fatalf("forced = %+v", p.Steps)
	}

	// Segments built here: outdated cells; downloaded: only missing ones.
	b := adoptedArea(FeatureOSMData, FeatureRoutingBRouter)
	b.DesiredRev = 2
	in = present()
	in.build[KindBRouterSegment] = CellStatus{Outdated: []string{"E5_N45"}}
	in.policy = Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}
	p, _ = planSteps(b, in, rates{}, nil)
	if seg := findStep(t, p, StepBRouterSegments); seg.Cells != 1 || seg.Volumes[0].Persistent != 0 {
		t.Fatalf("built segment = %+v", seg)
	}
}

// TestPlan_RefreshWithUpdates: under with_updates a refresh continues with
// the derived steps over every cell the import feeds; under manual it
// stays with the OSM steps.
func TestPlan_RefreshWithUpdates(t *testing.T) {
	a := adoptedArea(FeatureOSMData, FeatureCoverage, FeatureRoutingBadRouter)
	a.RefreshRequestedAt = new(time.Now())
	in := planTestInputs(true)
	in.cells[KindRoutingTile] = CellCounts{Present: 2, Total: 2}
	in.cells[KindCoverageTile] = CellCounts{Present: 2, Total: 2}
	in.build = map[CellKind]CellStatus{KindRoutingTile: {}, KindCoverageTile: {}}
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("manual refresh = %v", stepNames(p))
	}
	in.policy = Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}
	p, _ = planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("with_updates refresh = %v", stepNames(p))
	}
	for _, st := range []StepID{StepCoverageBuild, StepRoutingTiles} {
		if s := findStep(t, p, st); s.Cells != 2 || !s.Conditional {
			t.Fatalf("%s = %+v", st, s)
		}
	}
}

func TestReadTileNodes(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, magic string, nodes uint32) {
		h := make([]byte, 64)
		copy(h, magic)
		binary.LittleEndian.PutUint32(h[8:12], nodes)
		if err := os.WriteFile(filepath.Join(dir, name), h, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tile_47_9.bin", graph.Magic, 100)
	write("tile_47_10.bin", graph.Magic, 250)
	write("tile_48_9.bin", "XXXX", 999)          // another format
	write("tile_48_9.bin.tmp", graph.Magic, 999) // not a tile name
	write("landmark_checkpoint_S0_L00.bin", graph.Magic, 999)
	if err := os.WriteFile(filepath.Join(dir, "tile_1_1.bin"), []byte("FR"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readTileNodes(dir); got != (tileNodes{tiles: 2, nodes: 350}) {
		t.Fatalf("tile nodes = %+v", got)
	}
	if got := readTileNodes(filepath.Join(dir, "missing")); got != (tileNodes{}) {
		t.Fatalf("missing dir = %+v", got)
	}
}

// TestPlan_GenerationOnlyStep: every cell is current but the area's derived
// generation lags (another area's run rebuilt the shared cells): the steps
// run to record the generation and show with no cell, space or duration.
func TestPlan_GenerationOnlyStep(t *testing.T) {
	a := adoptedArea(FeatureOSMData, FeatureCoverage, FeatureRoutingBadRouter, FeatureElevation)
	a.DesiredRev = 2
	a.DerivedGeneration = map[Feature]int64{FeatureCoverage: 0, FeatureRoutingBadRouter: 0}
	in := planTestInputs(true)
	for _, k := range []CellKind{KindDEMCell, KindRoutingTile, KindCoverageTile} {
		in.cells[k] = CellCounts{Present: 2, Total: 2}
	}
	in.build = map[CellKind]CellStatus{KindDEMCell: {}, KindRoutingTile: {}, KindCoverageTile: {}}
	in.tiles = tileNodes{tiles: 10, nodes: 1000}
	p, _ := planSteps(a, in, rates{}, nil)
	if !slices.Equal(stepNames(p), []StepID{StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("steps = %v", stepNames(p))
	}
	for _, st := range p.Steps {
		if st.Cells != 0 || st.Seconds != 0 || len(st.Volumes) != 1 || st.Volumes[0].Persistent != 0 || st.Volumes[0].Transient != 0 {
			t.Fatalf("%s = %+v", st.Step, st)
		}
	}
	if p.Seconds != 0 {
		t.Fatalf("duration = %v", p.Seconds)
	}
}

// In build mode the preview refuses what adding or editing would refuse:
// routing_brouter without osm_data.
func TestPlan_ApplyChangesBuildModeNeedsMapData(t *testing.T) {
	areas := []Area{adoptedArea(FeatureOSMData, FeatureRoutingBRouter)}
	now := time.Now()
	build := planRules{buildsSegments: true}
	routeOnly := []string{"routing_brouter"}
	for name, changes := range map[string][]PlanChange{
		"add":           {{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "liechtenstein", Features: routeOnly}}},
		"drop map data": {{Op: ChangeUpdate, ID: "tl", Area: &PlanAreaInput{Features: routeOnly}}},
	} {
		_, _, err := applyChanges(areas, changes, now, build)
		fe, ok := errors.AsType[*FeatureError](err)
		if !ok || fe.Code != CodeRequirementMissing || fe.Feature != FeatureRoutingBRouter || fe.Requires != FeatureOSMData {
			t.Errorf("%s in build mode: %v", name, err)
		}
		if _, _, err := applyChanges(areas, changes, now, planRules{}); err != nil {
			t.Errorf("%s in download mode: %v", name, err)
		}
	}
	// With map data it passes.
	if _, _, err := applyChanges(areas, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{RegionID: "liechtenstein",
		Features: []string{"osm_data", "routing_brouter"}}}}, now, build); err != nil {
		t.Errorf("add with map data: %v", err)
	}
}

func TestPlan_ApplyChangesOffline(t *testing.T) {
	now := time.Now()
	osmArea := adoptedArea(FeatureOSMData)
	twelve, sixteen := 12, 16

	// A map-only add is applied at once and gets the default detail.
	hypo, _, err := applyChanges(nil, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{
		RegionID: "liechtenstein", Features: []string{"offline_map"}}}}, now, planRules{})
	if err != nil {
		t.Fatal(err)
	}
	if a := hypo["liechtenstein"]; a.Pending() || a.OfflineMaxZoom == nil || *a.OfflineMaxZoom != DefaultOfflineDetail {
		t.Fatalf("map-only add = %+v", a)
	}
	hypo, _, err = applyChanges(nil, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{
		RegionID: "liechtenstein", Features: []string{"osm_data", "offline_map"}, OfflineDetail: &twelve}}}, now, planRules{})
	if err != nil {
		t.Fatal(err)
	}
	if a := hypo["liechtenstein"]; !a.Pending() || *a.OfflineMaxZoom != 12 {
		t.Fatalf("osm and offline add = %+v", a)
	}

	// Gaining offline_map alone leaves the area run nothing to do.
	hypo, _, err = applyChanges([]Area{osmArea}, []PlanChange{{Op: ChangeUpdate, ID: "tl",
		Area: &PlanAreaInput{Features: []string{"osm_data", "offline_map"}}}}, now, planRules{})
	if err != nil {
		t.Fatal(err)
	}
	if a := hypo["tl"]; a.Pending() || a.OfflineMaxZoom == nil || *a.OfflineMaxZoom != DefaultOfflineDetail {
		t.Fatalf("gain offline_map = %+v", a)
	}
	withOffline := hypo["tl"]

	// The detail alone; out of range; without the feature.
	hypo, _, err = applyChanges([]Area{withOffline}, []PlanChange{{Op: ChangeUpdate, ID: "tl",
		Area: &PlanAreaInput{OfflineDetail: &twelve}}}, now, planRules{})
	if err != nil || *hypo["tl"].OfflineMaxZoom != 12 || hypo["tl"].Pending() {
		t.Fatalf("detail = %+v, %v", hypo["tl"], err)
	}
	_, _, err = applyChanges([]Area{withOffline}, []PlanChange{{Op: ChangeUpdate, ID: "tl",
		Area: &PlanAreaInput{OfflineDetail: &sixteen}}}, now, planRules{})
	if ae, ok := errors.AsType[*AreaError](err); !ok || ae.Code != CodeOfflineDetailInvalid {
		t.Fatalf("detail 16 = %v", err)
	}
	_, _, err = applyChanges([]Area{osmArea}, []PlanChange{{Op: ChangeUpdate, ID: "tl",
		Area: &PlanAreaInput{OfflineDetail: &twelve}}}, now, planRules{})
	if ae, ok := errors.AsType[*AreaError](err); !ok || ae.Code != CodeOfflineDetailWithoutFeature {
		t.Fatalf("detail without feature = %v", err)
	}
	// Dropping offline_map clears the detail and leaves the area run idle.
	hypo, _, err = applyChanges([]Area{withOffline}, []PlanChange{{Op: ChangeUpdate, ID: "tl",
		Area: &PlanAreaInput{Features: []string{"osm_data"}}}}, now, planRules{})
	if err != nil || hypo["tl"].OfflineMaxZoom != nil || hypo["tl"].Pending() {
		t.Fatalf("drop offline_map = %+v, %v", hypo["tl"], err)
	}

	// "Aktualisieren" is split per feature; a map-only area may refresh.
	mapOnly := newPlanArea(FeatureOfflineMap)
	mapOnly.OfflineMaxZoom = &twelve
	mapOnly.AppliedRev = mapOnly.DesiredRev
	hypo, _, err = applyChanges([]Area{mapOnly}, []PlanChange{{Op: ChangeRefresh, ID: "tl"}}, now, planRules{})
	if err != nil || hypo["tl"].Pending() || hypo["tl"].OfflineRefreshRequestedAt == nil {
		t.Fatalf("map-only refresh = %+v, %v", hypo["tl"], err)
	}
	if _, _, err := applyChanges([]Area{mapOnly}, []PlanChange{{Op: ChangeRedownload, ID: "tl"}}, now, planRules{}); !errors.Is(err, ErrNoOSMData) {
		t.Fatalf("map-only redownload = %v", err)
	}
	hypo, _, err = applyChanges([]Area{withOffline}, []PlanChange{{Op: ChangeRefresh, ID: "tl"}}, now, planRules{})
	if err != nil || hypo["tl"].RefreshRequestedAt == nil || hypo["tl"].OfflineRefreshRequestedAt == nil {
		t.Fatalf("refresh of both = %+v, %v", hypo["tl"], err)
	}
	hypo, _, err = applyChanges([]Area{osmArea}, []PlanChange{{Op: ChangeRefresh, ID: "tl"}}, now, planRules{})
	if err != nil || hypo["tl"].OfflineRefreshRequestedAt != nil {
		t.Fatalf("osm refresh = %+v, %v", hypo["tl"], err)
	}
}

func TestOfflineChanged(t *testing.T) {
	ten, twelve := 10, 12
	at := time.Now()
	base := newPlanArea(FeatureOfflineMap)
	base.OfflineMaxZoom = &ten
	detail := base
	detail.OfflineMaxZoom = &twelve
	refreshed := base
	refreshed.OfflineRefreshRequestedAt = &at
	deleting := base
	deleting.RequestedOps = []Op{OpDelete}
	osmOnly := newPlanArea(FeatureOSMData)
	for _, c := range []struct {
		name             string
		before           *Area
		after            Area
		changed, refresh bool
	}{
		{"add", nil, base, true, false},
		{"add without the feature", nil, osmOnly, false, false},
		{"same", &base, base, false, false},
		{"detail", &base, detail, true, false},
		{"refresh", &base, refreshed, true, true},
		{"refresh again later", &refreshed, refreshed, false, false},
		{"delete", &base, deleting, true, false},
		{"drop", &base, osmOnly, true, false},
	} {
		changed, refresh := offlineChanged(c.before, c.after)
		if changed != c.changed || refresh != c.refresh {
			t.Errorf("%s: changed %v refresh %v", c.name, changed, refresh)
		}
	}
}

func TestPlanFeatureEditSources(t *testing.T) {
	before := adoptedArea(FeatureOSMData)
	in := planTestInputs(true)
	in.tooOld["tl"] = true
	before.RefreshRequestedAt = new(time.Now())
	offline := before
	offline.Features = []Feature{FeatureOSMData, FeatureOfflineMap}
	offline.OfflineMaxZoom = new(13)
	changes := []PlanChange{{Op: ChangeUpdate, ID: before.ID}}
	check := func(a Area, kind string, decision bool) {
		t.Helper()
		plan, warnings := planSteps(a, in, rates{}, nil)
		fetch := plan.HasStep(StepSourceFetch)
		src := planSources(a, in, fetch)[0]
		if src.Fetch != kind || fetch != (kind != "") || (src.DownloadBytes > 0) != (kind == FetchDownload) ||
			(src.SourceTimestamp != nil) != (src.State == SourcePresent) ||
			slices.ContainsFunc(warnings, func(w PlanWarning) bool { return w.Code == WarnRedownloadNeeded }) != decision {
			t.Fatalf("sources = %+v, steps = %v, warnings = %v", src, stepNames(plan), warnings)
		}
	}
	// The offline-only edit leaves the earlier request alone. An explicit
	// refresh or a change triggering the area run must account for it.
	check(previewRunArea(before, offline, changes), "", false)
	check(previewRunArea(before, offline, append(changes, PlanChange{Op: ChangeRefresh, ID: before.ID})), FetchDownload, true)
	a := before
	a.DesiredRev++
	a.Categories = []string{"summits"}
	check(previewRunArea(before, a, changes), FetchDownload, true)
	in.tooOld["tl"] = false
	check(a, FetchPatch, false)
	a.RefreshRequestedAt = nil
	check(a, "", false)
	if p, _ := planSteps(a, in, rates{}, nil); !p.HasStep(StepOSMImport) {
		t.Fatal("expected import from installed data")
	}
	in = planTestInputs(false)
	check(a, FetchDownload, false)
}

func TestPlan_ReplacesNewerCopyWithoutFilterID(t *testing.T) {
	env := PlanEnv{Volumes: Volumes{Dirs: Dirs{OSM: t.TempDir()}}}
	raw, err := env.Volumes.Dirs.SourcePath("tl")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{raw, osm.FilteredPath(raw)} {
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(raw, old, old); err != nil {
		t.Fatal(err)
	}
	reimport := adoptedArea(FeatureOSMData)
	reimport.RequestedOps, reimport.DesiredRev = []Op{OpReimport}, reimport.AppliedRev+1
	in := planTestInputs(true)
	in.filtered = map[string]filteredCopy{"tl": env.filteredCopy("tl")}
	p, _ := planSteps(reimport, in, rates{filteredPerByte: 0.5}, nil)
	if got := findStep(t, p, StepOSMImport).Volumes[0]; got.Transient != 50*mb || got.Persistent != 0 {
		t.Errorf("replacement space: %+v", got)
	}
}
