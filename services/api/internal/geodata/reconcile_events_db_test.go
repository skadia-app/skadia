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
	cancelled bool // the hook's context was already done
}

// emitHarness runs the reconcile harness with an EmitEvent hook that records
// every call. Its OSM steps report OSMChanged (the harness's own report only
// Wrote, as the file steps do).
type emitHarness struct {
	*recHarness
	emits   []emitCall
	emitErr error
}

func newEmitHarness(t *testing.T) *emitHarness {
	h := &emitHarness{recHarness: newRecHarness(t)}
	for _, st := range []StepID{StepOSMImport, StepOSMEnrich, StepOSMRemove} {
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
		h.emits = append(h.emits, emitCall{key: key, event: ev, cancelled: ctx.Err() != nil})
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

// A deleted area's bbox is emitted after its removal.
func TestReconcileEvents_DeletedAreaIsEmitted(t *testing.T) {
	h := newEmitHarness(t)
	h.addArea("ev-del", FeatureOSMData)
	h.settle("ev-del")
	h.moveTo("ev-del", emitBBoxB)
	if _, err := RequestDelete(context.Background(), h.tx, "ev-del", ActionOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := h.runEmit(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := GetArea(context.Background(), h.tx, "ev-del"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("area not deleted: %v", err)
	}
	h.wantOneEmit(emitBBoxB)
}

// A run stopped in order emits what it changed before the stop, on a context
// that is not cancelled: a step stopped after its rows changed, an area whose
// import was done before a later step was stopped, and a stop in the grid
// pass, which comes after the map-data steps of every area.
func TestReconcileEvents_StoppedRunEmitsWhatItChanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop StepID
		// laterRan: the later area's map-data steps ran before the stop.
		laterRan bool
	}{
		{"within the import", StepOSMImport, false},
		{"after the import", StepOSMEnrich, false},
		{"in the grid pass", StepCoverageBuild, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEmitHarness(t)
			h.addArea("ev-a-stop", FeatureOSMData, FeatureCoverage)
			h.addArea("ev-z-later", FeatureOSMData)
			h.moveTo("ev-z-later", emitBBoxB)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			h.override[tc.stop] = func(ctx context.Context, in StepInput) (StepResult, error) {
				cancel(tasks.ErrCauseShutdown)
				res := StepResult{}
				if tc.stop == StepOSMImport {
					res = StepResult{Wrote: true, OSMChanged: true}
				}
				return res, ctx.Err()
			}

			if err := h.runEmit(ctx); !errors.Is(err, tasks.ErrCauseShutdown) {
				t.Fatalf("run = %v", err)
			}
			if !tc.laterRan {
				if got := h.stepsOf("ev-z-later"); len(got) != 0 {
					t.Fatalf("the area after the stop ran: %v", got)
				}
				h.wantOneEmit(recBBox)
				return
			}
			if got := h.stepsOf("ev-z-later"); !slices.Contains(got, StepOSMImport) {
				t.Fatalf("the later area's map-data steps did not run: %v", got)
			}
			h.wantOneEmit(recBBox, emitBBoxB)
		})
	}
}

// An area that failed after its import wrote is emitted; one that failed
// before it wrote is not.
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

	// Removal: a change when the area had rows, none when it had none.
	if res, err := e.run(StepOSMRemove, StepInput{Area: a}); err != nil || !res.OSMChanged {
		t.Fatalf("removal with rows: %+v %v", res, err)
	}
	if res, err := e.run(StepOSMRemove, StepInput{Area: a}); err != nil || res.OSMChanged || !res.Wrote {
		t.Fatalf("removal without rows: %+v %v", res, err)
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
