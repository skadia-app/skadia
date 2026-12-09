package geodata

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// freeGeodataSlot ends, inside tx, every running geodata job other tests may
// have left in the shared database, so that the slot is free.
func freeGeodataSlot(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		UPDATE background_jobs SET status = 'failed'
		 WHERE status = 'running' AND (resource_class = $1 OR job_type = ANY($2::text[]))`,
		database.ResourceClassGeodata, database.LegacyGeodataJobTypes); err != nil {
		t.Fatal(err)
	}
}

func inventoryPassTx(t *testing.T) (pgx.Tx, Dirs) {
	t.Helper()
	tx := adoptTestTx(t)
	freeGeodataSlot(t, tx)
	if err := MarkAdopted(context.Background(), tx, AdoptionVersion); err != nil {
		t.Fatal(err)
	}
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_10_20.bin"), 10)
	return tx, d
}

func routingTileRow(t *testing.T, q Querier, cell string) (Artifact, bool) {
	t.Helper()
	rows, err := ListArtifacts(context.Background(), q, KindRoutingTile, []string{cell})
	if err != nil {
		t.Fatal(err)
	}
	a, ok := rows[cell]
	return a, ok
}

// The throttled pass leaves the files to a running geodata job: it would
// race the job's steps, which write cells and their rows meanwhile.
func TestInventoryPassDB_SkipsWhileGeodataJobRuns(t *testing.T) {
	tx, d := inventoryPassTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, resource_class)
		VALUES ($1, 'system', 'inv_pass_test', 'running', $2)`, uuid.NewString(), database.ResourceClassGeodata); err != nil {
		t.Fatal(err)
	}
	p := NewInventoryPass(tx, d)
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("pass during a geodata job = %v %v, want skipped", ran, err)
	}
	if _, ok := routingTileRow(t, tx, "10_20"); ok {
		t.Fatal("pass recorded a file while a geodata job runs")
	}
	// The run start's own pass runs inside the job.
	if ran, err := p.Run(ctx); err != nil || !ran {
		t.Fatalf("run start pass = %v %v", ran, err)
	}
	if _, ok := routingTileRow(t, tx, "10_20"); !ok {
		t.Fatal("run start pass did not record the file")
	}
}

// While another process holds the lock of the geodata slot (it is claiming
// a geodata job), the throttled pass skips; once the lock is free it runs.
func TestInventoryPassDB_SkipsWhileSlotLockHeld(t *testing.T) {
	tx, d := inventoryPassTx(t)
	ctx := context.Background()
	other, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	if _, err := other.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`,
		database.ResourceLockName(database.ResourceClassGeodata)); err != nil {
		t.Fatal(err)
	}
	p := NewInventoryPass(tx, d)
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("pass while the slot lock is held = %v %v, want skipped", ran, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// A skipped pass does not start the throttle.
	if ran, err := p.RunIfDue(ctx); err != nil || !ran {
		t.Fatalf("pass after the lock was released = %v %v", ran, err)
	}
	if _, ok := routingTileRow(t, tx, "10_20"); !ok {
		t.Fatal("file not recorded")
	}
}

// A caller that goes away (a closed request) does not stop the pass: it
// runs on a context of its own and completes.
func TestInventoryPassDB_DetachedFromCaller(t *testing.T) {
	tx, d := inventoryPassTx(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ran, err := NewInventoryPass(tx, d).RunIfDue(ctx); err != nil || !ran {
		t.Fatalf("pass with a cancelled caller = %v %v", ran, err)
	}
	if _, ok := routingTileRow(t, tx, "10_20"); !ok {
		t.Fatal("file not recorded")
	}
}

// A geodata job that ran while the pass listed the files may have written
// cells the listing did not see: the pass records nothing then.
func TestInventoryPassDB_DropsListingWhenJobRanMeanwhile(t *testing.T) {
	tx, d := inventoryPassTx(t)
	ctx := context.Background()
	p := NewInventoryPass(tx, d)
	p.listed = func() {
		if _, err := tx.Exec(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status, resource_class, finished_at)
			VALUES ($1, 'system', 'inv_pass_test', 'completed', $2, now())`, uuid.NewString(), database.ResourceClassGeodata); err != nil {
			t.Fatal(err)
		}
	}
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("pass after a job ran meanwhile = %v %v, want dropped", ran, err)
	}
	if _, ok := routingTileRow(t, tx, "10_20"); ok {
		t.Fatal("listing recorded although a geodata job ran meanwhile")
	}
}

// The throttled pass holds the lock of the geodata slot only for its
// checks: while it lists the directories another process can take it.
func TestInventoryPassDB_ListsWithoutSlotLock(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	var committed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM geo_artifacts WHERE kind = $1`, KindRoutingTile).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed > 0 {
		t.Skip("the test database holds routing tile rows; the pass would change them")
	}
	var adopted *string
	if err := pool.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, AdoptedKey).Scan(&adopted); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM geo_artifacts WHERE kind = $1 AND cell = '10_20'`, KindRoutingTile)
		if adopted == nil {
			_, _ = pool.Exec(bg, `DELETE FROM server_settings WHERE key = $1`, AdoptedKey)
		} else {
			_ = MarkAdopted(bg, pool, *adopted)
		}
	})
	if err := MarkAdopted(ctx, pool, AdoptionVersion); err != nil {
		t.Fatal(err)
	}
	var busy bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM background_jobs WHERE status = 'running'
		AND (resource_class = $1 OR job_type = ANY($2::text[])))`, database.ResourceClassGeodata,
		database.LegacyGeodataJobTypes).Scan(&busy); err != nil || busy {
		t.Skipf("the geodata slot of the test database is busy (%v)", err)
	}
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_10_20.bin"), 10)
	p := NewInventoryPass(pool, d)
	lockedMeanwhile := false
	p.listed = func() {
		other, err := pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = other.Rollback(ctx) }()
		if err := other.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`,
			database.ResourceLockName(database.ResourceClassGeodata)).Scan(&lockedMeanwhile); err != nil {
			t.Error(err)
		}
	}
	if ran, err := p.RunIfDue(ctx); err != nil || !ran {
		t.Fatalf("pass = %v %v", ran, err)
	}
	if !lockedMeanwhile {
		t.Fatal("the slot lock was held while the pass listed the files")
	}
	if _, ok := routingTileRow(t, pool, "10_20"); !ok {
		t.Fatal("file not recorded")
	}
}
