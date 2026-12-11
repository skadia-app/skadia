package handler

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// noSteps fails every step: the run below has no areas, so no step runs.
type noSteps struct{}

func (noSteps) RunStep(context.Context, geodata.StepID, geodata.StepInput) (geodata.StepResult, error) {
	return geodata.StepResult{}, errors.New("no step expected")
}

// The two cleanup endpoints only mark; the next run deletes what they
// marked: the files of the cell and its row, and the intermediate files of
// the kind. Files that were not requested stay.
func TestGeodataAPI_CleanupDeletesInTheNextRun(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}

	cell := geodata.Cell{Kind: geodata.KindCoverageTile, Lat: 40, Lon: 0}
	name, ok := cell.FileName()
	if !ok {
		t.Fatal("coverage cell without file name")
	}
	e.seedGeoArtifacts(geodata.KindCoverageTile, cell.ID())
	cellFile := write(filepath.Join(e.dirs.Coverage, "forest", name))
	source := write(filepath.Join(e.dirs.OSM, "orphan"+geodata.SourceFileSuffix))
	// A temporary file beside the cell (kind tile_temp, not requested).
	temp := write(filepath.Join(e.dirs.Coverage, "forest", "."+name+".1.tmp"))

	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/cleanup",
		`{"kind":"coverage_tile","cells":["`+cell.ID()+`"],"confirm":true}`), http.StatusAccepted, "")
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/cleanup-intermediate",
		`{"kind":"source","confirm":true}`), http.StatusAccepted, "")
	if !exists(cellFile) || !exists(source) {
		t.Fatal("a cleanup request deleted files before the run")
	}

	// The run of the server wiring with its cleanup phase.
	env := geodata.PlanEnv{DB: e.tx, Volumes: e.h.Volumes}
	cfg := geodata.NewReconcileConfig(e.tx, noSteps{}, env, nil)
	cfg.Phases = []geodata.RunPhase{(&geodata.Cleanup{DB: e.tx, Dirs: e.dirs}).Phase}
	cfg.CheckDisk = func(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }
	cfg.WindowOpen = func() bool { return true }
	cfg.RequestRun = func(context.Context, tasks.RequestMode) error { return nil }
	if err := geodata.NewReconciler(cfg).Run(ctx, tasks.RunContext{}); err != nil {
		t.Fatalf("run: %v", err)
	}

	if exists(cellFile) || exists(source) {
		t.Errorf("after the run: cell file kept %v, source kept %v", exists(cellFile), exists(source))
	}
	if !exists(temp) {
		t.Error("the run deleted a file of a kind that was not requested")
	}
	rows, err := geodata.ListArtifacts(ctx, e.tx, geodata.KindCoverageTile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows[cell.ID()]; ok {
		t.Errorf("row of %s kept", cell.ID())
	}
	if got, err := geodata.RequestedIntermediate(ctx, e.tx); err != nil || len(got) != 0 {
		t.Errorf("requested intermediate kinds after the run = %v %v", got, err)
	}
}
