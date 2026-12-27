package geodata

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func firstImportStep(t *testing.T) (*osm.Pipeline, *Reconciler, *areaRun) {
	t.Helper()
	for _, tool := range []string{"osmium", "osm2pgsql"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	ctx := t.Context()
	url := testdb.EmptyDSN(t)
	pool, job := osmtest.ImportWorker(t, url)
	dirs := Dirs{OSM: t.TempDir()}
	const id = "sample"
	path, err := dirs.SourcePath(id)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "osmium", "cat", "-F", "opl", "-", "-o", path)
	cmd.Stdin = strings.NewReader("n1 v1 x10.5 y46.7\nn2 v1 x10.6 y46.7\nw1 v1 Thighway=path Nn1,n2\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create source: %v: %s", err, out)
	}
	if _, err := CreateArea(ctx, pool, newTestArea(id, FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	p := &osm.Pipeline{Pool: pool, DBURL: url, DataDir: dirs.OSM}
	steps := NewSteps(StepsConfig{DB: pool, Dirs: dirs, Pipeline: p})
	r := NewReconciler(ReconcileConfig{DB: pool, Steps: steps})
	run, _, err := r.claimArea(ctx, job, id, true)
	if err != nil || run == nil {
		t.Fatalf("claim area: %v", err)
	}
	return p, r, run
}

func TestFirstImportReadState(t *testing.T) {
	for _, mode := range []string{"swap", "merge"} {
		t.Run(mode, func(t *testing.T) {
			p, r, run := firstImportStep(t)
			ctx := t.Context()
			if mode == "merge" {
				if err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
					insertPOI(t, tx, "other", 42, 10.5, 46.7)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			var before uint32
			if err := p.Pool.QueryRow(ctx, "SELECT 'osm_ways'::regclass::oid").Scan(&before); err != nil {
				t.Fatal(err)
			}
			// The schema is checked before starting the builders and again
			// under the publication locks. The read must already be complete.
			var read *osm.ImportRead
			var checks int
			p.CheckSchema = func(ctx context.Context, tx pgx.Tx) error {
				a, err := GetArea(ctx, tx, run.area.ID)
				if err != nil {
					return err
				}
				checks++
				if a.Import.Latest == nil || a.Import.Latest.Reason == "" || a.Import.JobID != run.jobID ||
					a.Import.ReadingMemory || a.Import.Interrupted || a.Import.ContentVersion != 0 || a.OSMGeneration != 0 {
					t.Errorf("before publication: %+v", a.Import)
				}
				if checks == 1 {
					read = a.Import.Latest
				} else if !reflect.DeepEqual(a.Import.Latest, read) {
					t.Errorf("read changed during build: got %+v, want %+v", a.Import.Latest, read)
				}
				return migrate.RequireCurrentSchema(ctx, tx)
			}
			if err := r.execute(ctx, reconcileNopReporter{}, run, StepOSMImport); err != nil || run.failure != nil {
				t.Fatalf("import: %v, failure=%+v", err, run.failure)
			}
			var swapped bool
			if err := p.Pool.QueryRow(ctx, "SELECT 'osm_ways'::regclass::oid <> $1", before).Scan(&swapped); err != nil || swapped != (mode == "swap") {
				t.Fatalf("swapped=%v: %v", swapped, err)
			}
			if swapped && checks < 2 {
				t.Fatal("missing read observation at publication")
			}
			a, err := GetArea(ctx, p.Pool, run.area.ID)
			want := ImportState{Generation: 1, ContentVersion: ImportContentVersion, Latest: read}
			if err != nil || read == nil || a.OSMGeneration != 1 || !reflect.DeepEqual(a.Import, want) {
				t.Fatalf("after import: generation=%d state=%+v, want %+v: %v", a.OSMGeneration, a.Import, want, err)
			}
		})
	}
}

type stopDuringBuild struct {
	reconcileNopReporter
	stop func()
}

func (s *stopDuringBuild) SetProgress(done int64) {
	if done == 1 && s.stop != nil {
		s.stop()
	}
}

func TestFirstImportWorkerLostAfterRead(t *testing.T) {
	for _, phase := range []string{"build", "swap"} {
		t.Run(phase, func(t *testing.T) {
			p, r, run := firstImportStep(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			stop := func() { cancel(tasks.ErrCauseOwnershipLost) }
			rep := &stopDuringBuild{}
			prepared := false
			p.CheckSchema = func(ctx context.Context, tx pgx.Tx) error {
				if prepared && phase == "swap" {
					stop()
					return ctx.Err()
				}
				prepared = true
				if phase == "build" {
					rep.stop = stop
				}
				return migrate.RequireCurrentSchema(ctx, tx)
			}
			if err := r.execute(ctx, rep, run, StepOSMImport); err != nil || !errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost) {
				t.Fatalf("worker loss: %v, cause=%v", err, context.Cause(ctx))
			}
			if _, err := p.Pool.Exec(t.Context(), "UPDATE background_jobs SET status='failed', error='interrupted' WHERE id=$1", run.jobID); err != nil {
				t.Fatal(err)
			}
			if n, err := ReleaseStaleAreas(t.Context(), p.Pool); err != nil || n != 1 {
				t.Fatalf("release: %d %v", n, err)
			}
			a, err := GetArea(t.Context(), p.Pool, run.area.ID)
			if err != nil || a.LastError == nil || a.LastError.Code != CodeInterrupted || a.OSMGeneration != 0 ||
				a.Import.Latest == nil || a.Import.Interrupted || a.Import.ReadingMemory || a.Import.ContentVersion != 0 {
				t.Fatalf("after worker loss: %+v, last error=%+v: %v", a.Import, a.LastError, err)
			}
		})
	}
}
