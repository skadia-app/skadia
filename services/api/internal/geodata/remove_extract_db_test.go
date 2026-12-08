package geodata

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestSteps_RemovingARectangleDeletesItsExtract(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := e.addRectangle("area-0000e005", "luxembourg")
	keep := e.addRectangle("area-0000e006", "luxembourg")
	files := []string{
		e.writeFile("area-0000e005-latest.osm.pbf", 3000), e.writeFile("area-0000e005-latest-filtered.osm.pbf", 1000),
		e.writeFile("area-0000e005-latest.osm.pbf.tmp", 500),
	}
	work := extractWorkDir(e.dirs.OSM, a.ID)
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "part-0.osm.pbf"), make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	other := e.writeFile("area-0000e006-latest.osm.pbf", 3000)
	shared := e.writeFile("luxembourg-latest.osm.pbf", 3000)

	res, err := e.run(StepSourceRemove, StepInput{Area: a, Work: Work{Rev: 1, Ops: []Op{OpDelete}}, Reporter: h.rep})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeOSM] != -4700 {
		t.Fatalf("remove: %+v %v", res, err)
	}
	for _, f := range append(files, work) {
		if !fileGone(t, f) {
			t.Fatalf("%s left", f)
		}
	}
	// The other rectangle's extract and the shared source stay.
	for _, f := range []string{other, shared} {
		if fileGone(t, f) {
			t.Fatalf("%s deleted", f)
		}
	}
	_ = keep
}

func TestSteps_PrepareRunRemovesExtractLeftovers(t *testing.T) {
	e := newStepEnv(t)
	tmp := e.writeFile("area-0000e007-latest.osm.pbf.tmp", 100)
	work := extractWorkDir(e.dirs.OSM, "area-0000e007")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "merged.osm.pbf"), make([]byte, 10), 0o644); err != nil {
		t.Fatal(err)
	}
	extract := e.writeFile("area-0000e007-latest.osm.pbf", 100)
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{tmp, filepath.Join(work, "merged.osm.pbf"), work, extract} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	e.steps.PrepareRun(context.Background(), time.Now())
	if !fileGone(t, tmp) || !fileGone(t, work) {
		t.Fatal("extract leftovers kept")
	}
	if fileGone(t, extract) {
		t.Fatal("the extract itself was removed")
	}
}

func TestStorage_CountsExtracts(t *testing.T) {
	e := newStepEnv(t)
	e.addRectangle("area-0000e008", "luxembourg")
	e.addRectangle("area-0000e009", "luxembourg")
	e.writeFile("area-0000e008-latest.osm.pbf", 3000)
	e.writeFile("area-0000e008-latest-filtered.osm.pbf", 1000)
	// A catalogue source file is not an extract.
	e.writeFile("luxembourg-latest.osm.pbf", 7000)
	got, err := Storage(context.Background(), e.h.tx, Volumes{Dirs: e.dirs, Probe: fakeProbe(1 << 30)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Extracts != (StorageExtracts{Count: 1, Bytes: 4000}) {
		t.Fatalf("extracts %+v", got.Extracts)
	}
	got, err = Storage(context.Background(), e.h.tx, Volumes{Probe: fakeProbe(1 << 30)})
	if err != nil || got.Extracts != (StorageExtracts{}) {
		t.Fatalf("without a data directory: %+v %v", got.Extracts, err)
	}
}
