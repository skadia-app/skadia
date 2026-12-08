package geodata

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestSteps_RemovingMapDataDropsTheStagingSchema(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-stage", FeatureOSMData)
	h.settle("st-stage")
	if _, err := RequestDelete(context.Background(), h.tx, "st-stage", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	e.useRealSteps(StepOSMRemove, StepSourceRemove)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !slices.Equal(e.pipe.droppedStaging, []string{"st-stage"}) {
		t.Fatalf("staging schemas dropped: %v", e.pipe.droppedStaging)
	}
}

// PrepareRun drops the staging schemas and removes the temporary files of
// killed steps that are older than the run; newer files and other files
// stay.
func TestSteps_PrepareRunRemovesWhatKilledRunsLeft(t *testing.T) {
	e := newStepEnv(t)
	started := time.Now()
	old := started.Add(-time.Hour)
	mk := func(path string, dir bool, mtime time.Time) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if dir {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "x.tif"), make([]byte, 64), 0o644); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, make([]byte, 64), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stale := []string{
		mk(filepath.Join(e.dirs.OSM, ".osm-patch-123"), true, old),
		mk(filepath.Join(e.dirs.OSM, "a-latest-patched.osm.pbf"), false, old),
		mk(filepath.Join(e.dirs.OSM, "a-latest-filtered.osm.pbf.tmp"), false, old),
		mk(filepath.Join(e.dirs.DEM, "glo30_tiles", "download-77"), true, old),
		mk(filepath.Join(e.dirs.Coverage, "forest", ".N46E010.fcov.99.tmp"), false, old),
		mk(filepath.Join(e.dirs.Coverage, "_traffic_populate", ".N46E010.fcov.98.tmp"), false, old),
		mk(filepath.Join(e.dirs.BRouter, "E10_N45.rd5.tmp"), false, old),
		mk(filepath.Join(e.dirs.BRouter, osm.SegmentBuildWorkPrefix+"E10_N45-123"), true, old),
		mk(filepath.Join(e.dirs.BRouter, segmentWorkDir), true, old),
		mk(filepath.Join(e.dirs.OSM, segmentMergedName), false, old),
	}
	kept := []string{
		mk(filepath.Join(e.dirs.OSM, "a-latest.osm.pbf"), false, old),
		mk(filepath.Join(e.dirs.OSM, "a-latest-filtered.osm.pbf"), false, old),
		mk(filepath.Join(e.dirs.OSM, "a-latest.osm.pbf.part"), false, old),
		mk(filepath.Join(e.dirs.OSM, ".osm-patch-new"), true, started.Add(time.Minute)),
		mk(filepath.Join(e.dirs.DEM, "glo30", "N46E010.hgt"), false, old),
		mk(filepath.Join(e.dirs.Coverage, "forest", "N46E010.fcov"), false, old),
		mk(filepath.Join(e.dirs.BRouter, "E10_N45.rd5"), false, old),
		mk(filepath.Join(e.dirs.BRouter, osm.SegmentBuildWorkPrefix+"E5_N45-456"), true, started.Add(time.Minute)),
	}

	e.steps.PrepareRun(context.Background(), started)

	for _, p := range stale {
		if !fileGone(t, p) {
			t.Errorf("%s not removed", p)
		}
	}
	for _, p := range kept {
		if fileGone(t, p) {
			t.Errorf("%s removed", p)
		}
	}
	if e.pipe.sweeps != 1 {
		t.Fatalf("staging sweeps = %d", e.pipe.sweeps)
	}
}

// A source removal also removes the diff downloads of killed patches.
func TestSteps_SourceRemoveRemovesPatchLeftovers(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-patchdir", FeatureOSMData)
	h.settle("st-patchdir")
	dir := filepath.Join(e.dirs.OSM, ".osm-patch-555")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	tmp := e.writeFile("st-patchdir-latest-filtered.osm.pbf.tmp", 10)
	if _, err := RequestDelete(context.Background(), h.tx, "st-patchdir", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	e.useRealSteps(StepOSMRemove, StepSourceRemove)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !fileGone(t, dir) || !fileGone(t, tmp) {
		t.Fatalf("leftovers: patch dir gone %v, filter output gone %v", fileGone(t, dir), fileGone(t, tmp))
	}
}
