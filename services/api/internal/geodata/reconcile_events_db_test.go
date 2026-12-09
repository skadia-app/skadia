package geodata

import (
	"context"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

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
