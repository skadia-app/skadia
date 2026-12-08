package geodata

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The landmark phase runs after the cleanup phase whatever their order in
// the configuration: a routing tile the cleanup deletes changes the
// landmark data in the same run, not in some later one.
func TestReconcile_LandmarksSeeTilesTheCleanupDeleted(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	ctx := context.Background()
	const keep, drop = "80_170", "80_171" // far north: no area wants them
	for _, c := range []string{keep, drop} {
		writeFile(t, filepath.Join(e.dirs.Routing, "tile_"+c+".bin"), "tile")
		setTileRow(t, h.tx, c, "v-"+c)
	}
	// Landmark data current over both tiles.
	vers, err := InputVersions(ctx, h.tx, VersionEnv{}, KindRoutingLandmarks, []string{LandmarksCell}, nil)
	if err != nil {
		t.Fatal(err)
	}
	v0 := vers[LandmarksCell]
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, h.tx, []Artifact{{Kind: KindRoutingLandmarks, Cell: LandmarksCell,
		State: ArtifactPresent, Origin: &origin, InputVersion: &v0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestCellCleanup(ctx, txDB{h.tx}, KindRoutingTile, []string{drop}); err != nil {
		t.Fatal(err)
	}

	lm := &fakeLandmarks{}
	cl := &Cleanup{DB: h.tx, Dirs: e.dirs, Reload: func(context.Context, ReloadKind) error { return nil }}
	var order []string
	cfg := h.reconciler().cfg
	landmarks := e.steps.LandmarksPhase(lm)
	cfg.Phases = []RunPhase{
		func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
			order = append(order, "landmarks")
			return landmarks(ctx, rep, wrote)
		},
		func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
			order = append(order, "cleanup")
			return cl.Phase(ctx, rep, wrote)
		},
	}
	// An admin run outside the maintenance window: the landmark data is
	// computed because this run deleted a tile.
	h.window = false
	if err := NewReconciler(cfg).Run(ctx, tasks.RunContext{JobID: h.jobID, Reporter: h.rep, TriggeredBy: tasks.TriggerManual}); err != nil {
		t.Fatalf("run: %v", err)
	}
	mustBeGone(t, filepath.Join(e.dirs.Routing, "tile_"+drop+".bin"))
	if len(lm.opts) != 1 {
		t.Fatalf("landmark runs %d, phase calls %v", len(lm.opts), order)
	}
	row, ok := landmarksRow(t, h.tx)
	if !ok || row.State != ArtifactPresent || row.InputVersion == nil || *row.InputVersion == v0 {
		t.Fatalf("landmarks row %+v", row)
	}
	want, err := InputVersions(ctx, h.tx, VersionEnv{}, KindRoutingLandmarks, []string{LandmarksCell}, nil)
	if err != nil || *row.InputVersion != want[LandmarksCell] {
		t.Fatalf("landmark version is not that of the remaining tile: %v", err)
	}
	if len(h.versions) != 1 {
		t.Fatalf("version bumps %v", h.versions)
	}
}

// LastPhase runs a phase after all others of the run, in its own order
// among several, and at once outside a run.
func TestLastPhase_RunsAfterTheOthers(t *testing.T) {
	h := newRecHarness(t)
	var log []string
	phase := func(name string) RunPhase {
		return func(context.Context, tasks.Reporter, map[CellKind]bool) (bool, error) {
			log = append(log, name)
			return false, nil
		}
	}
	cfg := h.reconciler().cfg
	cfg.Phases = []RunPhase{LastPhase(phase("last-1")), phase("a"), LastPhase(phase("last-2")), phase("b")}
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := []string{"a", "b", "last-1", "last-2"}; !slices.Equal(log, want) {
		t.Fatalf("order %v, want %v", log, want)
	}
	log = nil
	if _, err := LastPhase(phase("direct"))(context.Background(), h.rep, map[CellKind]bool{}); err != nil || !slices.Equal(log, []string{"direct"}) {
		t.Fatalf("direct call: %v %v", log, err)
	}
}
