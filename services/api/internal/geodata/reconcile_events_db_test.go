package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Harness: the reconcile harness with the event hook
// ---------------------------------------------------------------------------

type emitCall struct {
	key       string
	event     ChangedEvent
	cancelled bool     // the hook's context was already done
	before    []string // the steps the run had called when it emitted ("area:step")
}

// emitHarness runs the reconcile harness with an EmitEvent hook that records
// every call. Its import and enrichment report OSMChanged (the harness's own
// steps report only Wrote, as the removal and the file steps do).
type emitHarness struct {
	*recHarness
	emits   []emitCall
	emitErr error
}

func newEmitHarness(t *testing.T) *emitHarness { return emitHarnessOn(newRecHarness(t)) }

func emitHarnessOn(rec *recHarness) *emitHarness {
	h := &emitHarness{recHarness: rec}
	for _, st := range []StepID{StepOSMImport, StepOSMEnrich} {
		h.override[st] = func(context.Context, StepInput) (StepResult, error) {
			return StepResult{Wrote: true, OSMChanged: true}, nil
		}
	}
	return h
}

// runEmit runs the reconciler with the hook and a fresh call log.
func (h *emitHarness) runEmit(ctx context.Context) error {
	h.t.Helper()
	h.calls, h.requests, h.emits = nil, nil, nil
	r := h.reconciler()
	r.cfg.EmitEvent = func(ctx context.Context, key string, payload json.RawMessage) error {
		var ev ChangedEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			h.t.Errorf("payload %s: %v", payload, err)
		}
		h.emits = append(h.emits, emitCall{key: key, event: ev, cancelled: ctx.Err() != nil, before: callOrder(h.calls)})
		return h.emitErr
	}
	return r.Run(ctx, tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID, Reporter: h.rep, TriggeredBy: tasks.TriggerManual})
}

// moveTo gives the area its own bbox.
func (h *emitHarness) moveTo(id string, b BBox) {
	h.t.Helper()
	h.exec(`UPDATE geo_areas SET min_lon = $2, min_lat = $3, max_lon = $4, max_lat = $5 WHERE id = $1`,
		id, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat)
}

// wantOneEmit checks that the run emitted EventChanged exactly once, on a
// live context, with the bboxes want in this order.
func (h *emitHarness) wantOneEmit(want ...BBox) {
	h.t.Helper()
	if len(h.emits) != 1 {
		h.t.Fatalf("emits = %+v, want one", h.emits)
	}
	got := h.emits[0]
	var lonLat [][4]float64
	for _, b := range want {
		lonLat = append(lonLat, b.LonLat())
	}
	if got.key != EventChanged || got.cancelled || !slices.Equal(got.event.BBoxes, lonLat) {
		h.t.Fatalf("emit = %+v, want key %s with %v on a live context", got, EventChanged, lonLat)
	}
}

var emitBBoxB = BBox{MinLon: 11.1, MinLat: 47.2, MaxLon: 11.6, MaxLat: 47.5}

// ---------------------------------------------------------------------------
// The run
// ---------------------------------------------------------------------------

// Two areas whose import wrote in one run give one event with both bboxes;
// a third area with the same bbox as the first adds no duplicate.
func TestReconcileEvents_AreasOfOneRunEmitOnceWithTheirBBoxes(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-a", FeatureOSMData)
	h.addArea("ev-b", FeatureOSMData)
	h.addArea("ev-c", FeatureOSMData)
	h.moveTo("ev-b", emitBBoxB)

	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, id := range []string{"ev-a", "ev-b", "ev-c"} {
		if got := h.stepsOf(id); !slices.Contains(got, StepOSMImport) {
			t.Fatalf("%s: steps %v", id, got)
		}
	}
	h.wantOneEmit(recBBox, emitBBoxB)
}

// Steps that change files only (the grid steps, and an OSM step that reports
// Wrote alone) emit nothing, although the run bumps the version.
func TestReconcileEvents_FileChangesEmitNothing(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-files", FeatureElevation)
	h.addArea("ev-wrote", FeatureOSMData)
	h.moveTo("ev-wrote", emitBBoxB)
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{Wrote: true}, nil
	}
	h.override[StepOSMEnrich] = h.override[StepOSMImport]

	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("ev-files"); !slices.Contains(got, StepDEMDownload) {
		t.Fatalf("file steps did not run: %v", got)
	}
	if len(h.versions) == 0 {
		t.Fatal("the file changes bumped no version")
	}
	if len(h.emits) != 0 {
		t.Fatalf("emits = %+v, want none", h.emits)
	}
}

// Removed map data is not emitted: a recompute there would find none and
// replace good results with empty ones. That holds for a deleted area, for
// one that only gives up its map data, and for one whose earlier attempt
// left a change to report. What the same run imports is emitted as ever.
func TestReconcileEvents_RemovedMapDataIsNotEmitted(t *testing.T) {
	ctx := context.Background()
	remove := func(t *testing.T, h *emitHarness) {
		if _, err := RequestDelete(ctx, h.tx, "ev-del", ActionOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, h *emitHarness)
		deleted bool
	}{
		{"deleted area", remove, true},
		{"map data given up", func(t *testing.T, h *emitHarness) {
			if _, err := PatchArea(ctx, h.tx, "ev-del",
				AreaPatch{Features: []Feature{FeatureElevation}, ConfirmRemoveOSM: true}, ActionOptions{}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"deleted area with an unreported change", func(t *testing.T, h *emitHarness) {
			h.exec(`UPDATE geo_areas SET attempt = jsonb_build_object('rev', desired_rev, 'done', '["osm_import"]'::jsonb,
				'osm_changed', true) WHERE id = 'ev-del'`)
			if !h.area("ev-del").Attempt.OSMChanged {
				t.Fatal("the attempt carries no change")
			}
			remove(t, h)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStepEnv(t)
			h := emitHarnessOn(e.h)
			e.useRealSteps(StepOSMRemove)
			h.addArea("ev-del", FeatureOSMData, FeatureElevation)
			h.settle("ev-del")
			insertWayRegion(t, h.tx, "ev-del", 8_400_002)
			tc.prepare(t, h)
			h.addArea("ev-new", FeatureOSMData)
			h.moveTo("ev-new", emitBBoxB)

			if err := h.runEmit(ctx); err != nil {
				t.Fatalf("run: %v", err)
			}
			if got := h.stepsOf("ev-del"); !slices.Contains(got, StepOSMRemove) {
				t.Fatalf("steps %v", got)
			}
			if _, err := GetArea(ctx, h.tx, "ev-del"); errors.Is(err, ErrNotFound) != tc.deleted {
				t.Fatalf("area after the run: %v", err)
			}
			h.wantOneEmit(emitBBoxB)
		})
	}
}

// An area that gives up its map data and gets it back is emitted by the run
// that imports it again: its new rows are there when the event's recompute
// reads them.
func TestReconcileEvents_ReimportAfterARemovalIsEmitted(t *testing.T) {
	h := newEmitHarness(t)
	ctx := context.Background()
	h.addArea("ev-again", FeatureOSMData, FeatureElevation)
	h.settle("ev-again")
	for _, step := range []struct {
		features []Feature
		runs     StepID
		emits    int
	}{
		{[]Feature{FeatureElevation}, StepOSMRemove, 0},
		{[]Feature{FeatureElevation, FeatureOSMData}, StepOSMImport, 1},
	} {
		if _, err := PatchArea(ctx, h.tx, "ev-again", AreaPatch{Features: step.features, ConfirmRemoveOSM: true}, ActionOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := h.runEmit(ctx); err != nil {
			t.Fatalf("run: %v", err)
		}
		if got := h.stepsOf("ev-again"); !slices.Contains(got, step.runs) || len(h.emits) != step.emits {
			t.Fatalf("steps %v, %d emits, want %s and %d", got, len(h.emits), step.runs, step.emits)
		}
	}
	h.wantOneEmit(recBBox)
}

// The run emits after the grid pass: the grid steps of a changed area have
// run when the event is emitted, so what the event triggers reads the new
// routing tiles and coverage.
func TestReconcileEvents_EmittedAfterTheGridPass(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-grid-a", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	h.addArea("ev-grid-b", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	h.moveTo("ev-grid-b", emitBBoxB)

	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.wantOneEmit(recBBox, emitBBoxB)
	for _, want := range []string{
		"ev-grid-a:" + string(StepCoverageBuild), "ev-grid-a:" + string(StepRoutingTiles),
		"ev-grid-b:" + string(StepCoverageBuild), "ev-grid-b:" + string(StepRoutingTiles),
	} {
		if !slices.Contains(h.emits[0].before, want) {
			t.Fatalf("emitted before %s: steps before the emit %v", want, h.emits[0].before)
		}
	}
	if got := callOrder(h.calls); !slices.Equal(got, h.emits[0].before) {
		t.Fatalf("steps after the emit: %v, before %v", got, h.emits[0].before)
	}
}

// A run stopped in order emits, on a context that is not cancelled, the
// changes of the areas it ended. An area it releases for a later run (an
// orderly shutdown keeps the attempt, a stop before the grid pass releases
// the waiting areas) is not emitted yet: its routing tiles are not rebuilt.
// The later run that applies it emits it, also when that run changes no
// OSM rows itself. A stop that records an error (cancelled) ends the area
// and emits it at once.
func TestReconcileEvents_StoppedRunEmitsWhatItEnded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stop  StepID
		cause error
		// laterRan: the later area's map-data steps ran before the stop
		// (it has no grid steps, so it is applied in the map-data pass).
		laterRan bool
		// now: the bboxes the stopped run emits, in the order it ended the
		// areas; next: those the run after it emits for the stopped area.
		now, next []BBox
	}{
		{"shutdown within the import", StepOSMImport, tasks.ErrCauseShutdown, false, nil, []BBox{recBBox}},
		{"shutdown after the import", StepOSMEnrich, tasks.ErrCauseShutdown, false, nil, []BBox{recBBox}},
		{"shutdown in the grid pass", StepCoverageBuild, tasks.ErrCauseShutdown, true, []BBox{emitBBoxB}, []BBox{recBBox}},
		{"cancelled within the import", StepOSMImport, tasks.ErrCauseCancelled, false, []BBox{recBBox}, nil},
		{"cancelled in the grid pass", StepCoverageBuild, tasks.ErrCauseCancelled, true, []BBox{emitBBoxB, recBBox}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEmitHarness(t)
			h.addArea("ev-a-stop", FeatureOSMData, FeatureCoverage)
			h.addArea("ev-z-later", FeatureOSMData)
			h.moveTo("ev-z-later", emitBBoxB)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			restore := h.override[tc.stop]
			h.override[tc.stop] = func(ctx context.Context, in StepInput) (StepResult, error) {
				cancel(tc.cause)
				res := StepResult{}
				if tc.stop == StepOSMImport {
					res = StepResult{Wrote: true, OSMChanged: true}
				}
				return res, ctx.Err()
			}

			if err := h.runEmit(ctx); !errors.Is(err, tc.cause) {
				t.Fatalf("run = %v", err)
			}
			if got := h.stepsOf("ev-z-later"); tc.laterRan != slices.Contains(got, StepOSMImport) {
				t.Fatalf("later area's steps %v, ran before the stop: %v", got, tc.laterRan)
			}
			if tc.now == nil {
				if len(h.emits) != 0 {
					t.Fatalf("emits = %+v, want none", h.emits)
				}
			} else {
				h.wantOneEmit(tc.now...)
			}
			if tc.next == nil {
				return
			}
			if a := h.area("ev-a-stop"); a.LastError != nil || !a.Attempt.OSMChanged {
				t.Fatalf("released area: error %+v attempt %+v", a.LastError, a.Attempt)
			}

			// The next run applies the released area (and the later one).
			if restore == nil {
				delete(h.override, tc.stop)
			} else {
				h.override[tc.stop] = restore
			}
			if err := h.runEmit(context.Background()); err != nil {
				t.Fatalf("next run: %v", err)
			}
			if a := h.area("ev-a-stop"); a.Pending() || a.Attempt.OSMChanged {
				t.Fatalf("released area after the next run: pending %v attempt %+v", a.Pending(), a.Attempt)
			}
			// The bboxes come in the order the run ends the areas: the
			// later one in the map-data pass, the stopped one after its grid
			// step.
			want := tc.next
			if !tc.laterRan {
				want = append([]BBox{emitBBoxB}, want...)
			}
			h.wantOneEmit(want...)
		})
	}
}

// A run that changed areas but stopped before the grid pass emits only the
// areas it ended: the waiting areas it released are emitted by the run that
// applies them, after their grid steps; a waiting area whose map-data steps
// failed after a change records the failure and is emitted at once.
func TestReconcileEvents_ReleasedWaitingAreasAreEmittedByTheRunThatAppliesThem(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-w-a", FeatureOSMData, FeatureCoverage)
	h.addArea("ev-w-b", FeatureOSMData, FeatureCoverage, FeatureElevation)
	h.addArea("ev-w-c", FeatureOSMData, FeatureCoverage)
	emitBBoxC := BBox{MinLon: 12.1, MinLat: 47.6, MaxLon: 12.5, MaxLat: 47.9}
	h.moveTo("ev-w-b", emitBBoxB)
	h.moveTo("ev-w-c", emitBBoxC)
	// Area b's elevation fails after its import changed rows; its coverage
	// still waits for the grid pass.
	h.override[StepDEMDownload] = func(ctx context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "ev-w-b" {
			return StepResult{}, &StepError{Code: CodeCellsFailed, Message: "elevation broke"}
		}
		return h.defaultStep(ctx, StepDEMDownload, in)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	imp := h.override[StepOSMImport]
	h.override[StepOSMImport] = func(ctx context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "ev-w-c" {
			cancel(tasks.ErrCauseShutdown)
			return StepResult{}, ctx.Err()
		}
		return imp(ctx, in)
	}

	if err := h.runEmit(ctx); !errors.Is(err, tasks.ErrCauseShutdown) {
		t.Fatalf("run = %v", err)
	}
	if a := h.area("ev-w-a"); a.WorkingJobID != nil || a.LastError != nil || !a.Attempt.OSMChanged {
		t.Fatalf("released area: working %v error %+v attempt %+v", a.WorkingJobID, a.LastError, a.Attempt)
	}
	if b := h.area("ev-w-b"); b.LastError == nil || b.LastError.Code != CodeCellsFailed {
		t.Fatalf("waiting area with a failure: %+v", b.LastError)
	}
	h.wantOneEmit(emitBBoxB)

	h.override[StepOSMImport] = imp
	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("next run: %v", err)
	}
	if got := h.stepsOf("ev-w-a"); !slices.Equal(got, []StepID{StepCoverageBuild}) {
		t.Fatalf("released area in the next run: %v", got)
	}
	// Area a: handed on by the first run; area c: imported in this run.
	h.wantOneEmit(recBBox, emitBBoxC)
	if !slices.Contains(h.emits[0].before, "ev-w-a:"+string(StepCoverageBuild)) {
		t.Fatalf("emitted before the released area's grid step: %v", h.emits[0].before)
	}
}

// An area that failed after its import wrote is emitted; one that failed
// before it wrote is not. The run that later applies the failed area emits
// it again.
func TestReconcileEvents_FailedAreaIsEmittedOnlyAfterAChange(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-fail-late", FeatureOSMData)
	h.addArea("ev-fail-early", FeatureOSMData)
	h.moveTo("ev-fail-early", emitBBoxB)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("enrichment failed")
	}
	imp := h.override[StepOSMImport]
	h.override[StepOSMImport] = func(ctx context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "ev-fail-early" {
			return StepResult{}, errors.New("import failed")
		}
		return imp(ctx, in)
	}

	if err := h.runEmit(context.Background()); err == nil {
		t.Fatal("expected the run to fail")
	}
	for _, id := range []string{"ev-fail-late", "ev-fail-early"} {
		if h.area(id).LastError == nil {
			t.Fatalf("%s did not fail", id)
		}
	}
	h.wantOneEmit(recBBox)
	if a := h.area("ev-fail-late"); !a.Attempt.OSMChanged {
		t.Fatalf("failed area's attempt lost the change: %+v", a.Attempt)
	}

	// The retry that applies the failed area emits it again, although its
	// own steps change no OSM rows: the derived data is complete only now.
	h.exec(`UPDATE geo_areas SET next_attempt_at = now() - interval '1 minute' WHERE id = 'ev-fail-late'`)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{Wrote: true}, nil
	}
	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := h.stepsOf("ev-fail-late"); !slices.Equal(got, []StepID{StepOSMEnrich}) {
		t.Fatalf("retry steps %v", got)
	}
	if a := h.area("ev-fail-late"); a.Pending() || a.LastError != nil {
		t.Fatalf("retried area: pending %v error %+v", a.Pending(), a.LastError)
	}
	h.wantOneEmit(recBBox)
}

// A run without a change emits nothing: no area eligible, and an area whose
// OSM steps found nothing to do.
func TestReconcileEvents_RunWithoutChangeEmitsNothing(t *testing.T) {
	h := newEmitHarness(t)
	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("empty run: %v", err)
	}
	if len(h.emits) != 0 {
		t.Fatalf("empty run emitted %+v", h.emits)
	}

	h.addArea("ev-nowork", FeatureOSMData)
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{NoWork: true}, nil
	}
	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("ev-nowork"); !slices.Contains(got, StepOSMImport) {
		t.Fatalf("steps %v", got)
	}
	if len(h.emits) != 0 {
		t.Fatalf("emits = %+v, want none", h.emits)
	}
}

// A failing hook is logged; the run and its areas succeed.
func TestReconcileEvents_EmitFailureDoesNotFailTheRun(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-emitfail", FeatureOSMData)
	h.emitErr = errors.New("no scheduler")
	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.wantOneEmit(recBBox)
	if h.area("ev-emitfail").Pending() {
		t.Fatal("area not applied")
	}
}

// ---------------------------------------------------------------------------
// The real OSM steps report OSMChanged
// ---------------------------------------------------------------------------

func TestReconcileEvents_OSMStepsReportTheirChanges(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("ev-real", FeatureOSMData)
	if res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil || !res.Wrote || res.OSMChanged {
		t.Fatalf("source fetch: %+v %v", res, err)
	}
	if res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil || !res.Wrote || !res.OSMChanged {
		t.Fatalf("import: %+v %v", res, err)
	}
	// A pipeline that fails replaces nothing (its merge is one transaction).
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error {
		return &osm.PipelineError{Code: "osm.import.osm2pgsql_failed"}
	}
	if res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); err == nil || res.OSMChanged {
		t.Fatalf("failed import: %+v %v", res, err)
	}

	// Enrichment: no change without ways, a change when it ran.
	if res, err := e.run(StepOSMEnrich, StepInput{Area: a}); err != nil || res.OSMChanged {
		t.Fatalf("enrich without ways: %+v %v", res, err)
	}
	insertWayRegion(t, h.tx, "ev-real", 8_400_001)
	if res, err := e.run(StepOSMEnrich, StepInput{Area: a}); err != nil || !res.OSMChanged {
		t.Fatalf("enrich: %+v %v", res, err)
	}

	// Removal: written, but no change to report.
	if res, err := e.run(StepOSMRemove, StepInput{Area: a}); err != nil || res.OSMChanged || !res.Wrote {
		t.Fatalf("removal: %+v %v", res, err)
	}
}

// A rectangle whose import replaced its rows reports the change also when
// the trim after it is stopped.
func TestReconcileEvents_RectangleImportStoppedAfterTheMergeReportsTheChange(t *testing.T) {
	e := newStepEnv(t)
	a := e.addRectangle("area-0000e0a1", "luxembourg")
	// The extract is present and no source is newer: the import reads it.
	e.writeFile("area-0000e0a1-latest.osm.pbf", 2000)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error {
		cancel(tasks.ErrCauseShutdown)
		return nil
	}
	res, err := e.steps.RunStep(ctx, StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}})
	if !errors.Is(err, tasks.ErrCauseShutdown) || !res.Wrote || !res.OSMChanged {
		t.Fatalf("stopped import: %+v %v", res, err)
	}
}
