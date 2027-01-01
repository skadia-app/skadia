package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// These tests cover DML on compressed chunks through one pooled connection.
// PostgreSQL may move a statement prepared on a connection to a generic plan
// after five executions; with a generic plan TimescaleDB decompresses nearly
// every compressed chunk instead of the batches of the one activity or user
// the statement targets (see forceCustomPlanTx). Each test runs more than
// five operations on a small pool, once with the server default and once
// with generic plans as session default, and asserts that no row of another
// activity or user was decompressed.

func newSmallPoolDB(t *testing.T, maxConns int32, planCacheMode string) *DB {
	t.Helper()
	return &DB{Pool: testdb.SmallPool(t, maxConns, planCacheMode)}
}

func newCompressedFixture(t *testing.T, ctx context.Context, opts testdb.CompressedFixtureOptions) *testdb.CompressedFixture {
	t.Helper()
	return testdb.NewCompressedFixture(t, ctx, testdb.CompressedWindowDatabase, opts)
}

func withIDs(groups ...[]string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// TestActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches deletes
// activities one after another on a single connection, including an activity
// above TimescaleDB's default per-transaction decompression limit, then a
// bulk delete and a multisport parent. Every delete must remove only the
// target's compressed batches: no chunk becomes partially compressed and no
// other activity is decompressed, with the default decompression limit.
func TestActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, testActivityDeletesCompressed)
}

func testActivityDeletesCompressed(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedFixture(t, ctx, testdb.CompressedFixtureOptions{OwnerActivities: 10, ForeignActivities: 10})

	// One activity above the default limit of 100000 decompressed rows.
	large := f.AddActivity(t, ctx, f.OwnerID, testdb.CompressedWindowDatabase.Start.Add(20*24*time.Hour), 110_000)
	var parentID string
	if err := f.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'multisport', $2) RETURNING id`, f.OwnerID, testdb.CompressedWindowDatabase.Start).Scan(&parentID); err != nil {
		t.Fatalf("insert multisport parent: %v", err)
	}
	f.Compress(t, ctx)

	db := newSmallPoolDB(t, 1, planCacheMode)
	pid := testdb.BackendPID(t, ctx, db.Pool)

	singles := withIDs(f.Owner[:6], []string{large}, f.Owner[6:7])
	for i, id := range singles {
		start := time.Now()
		if err := db.DeleteActivity(ctx, f.OwnerID, id); err != nil {
			t.Fatalf("delete #%d: %v", i+1, err)
		}
		t.Logf("delete #%d (%d rows): %v", i+1, f.Rows[id], time.Since(start).Round(time.Millisecond))
		stage := fmt.Sprintf("DeleteActivity #%d", i+1)
		if n := f.StoredRows(t, ctx, f.Pool, []string{id}); n != 0 {
			t.Fatalf("%s: %d stream rows left", stage, n)
		}
		f.AssertNoPartialChunks(t, ctx, stage, "activity_streams")
		f.AssertForeignCompressed(t, ctx, stage, withIDs(f.Foreign, f.Owner[7:]))
	}

	bulk := f.Owner[7:9]
	if n, err := db.DeleteActivities(ctx, f.OwnerID, bulk); err != nil || n != 2 {
		t.Fatalf("DeleteActivities: deleted %d, err %v; want 2", n, err)
	}
	if n := f.StoredRows(t, ctx, f.Pool, bulk); n != 0 {
		t.Fatalf("DeleteActivities: %d stream rows left", n)
	}
	f.AssertNoPartialChunks(t, ctx, "DeleteActivities", "activity_streams")
	f.AssertForeignCompressed(t, ctx, "DeleteActivities", withIDs(f.Foreign, f.Owner[9:]))

	plan, err := db.PlanActivityDeletion(ctx, f.OwnerID, []string{parentID}, false)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeletePlannedActivities(ctx, f.OwnerID, plan); err != nil || n != 1 {
		t.Fatalf("delete multisport activity: deleted %d, err %v", n, err)
	}
	f.AssertNoPartialChunks(t, ctx, "delete multisport activity", "activity_streams")
	f.AssertForeignCompressed(t, ctx, "delete multisport activity", withIDs(f.Foreign, f.Owner[9:]))

	if got := testdb.BackendPID(t, ctx, db.Pool); got != pid {
		t.Fatalf("deletes ran on backends %d and %d, want one connection", pid, got)
	}
}

// TestStreamRewrites_CompressedChunks_TouchOnlyTargetActivity rewrites,
// updates and deletes the streams of several activities on a single
// connection, recompressing the chunks before each operation. Each operation
// may decompress or replace only the target activity's rows.
func TestStreamRewrites_CompressedChunks_TouchOnlyTargetActivity(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, testStreamRewritesCompressed)
}

func testStreamRewritesCompressed(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedFixture(t, ctx, testdb.CompressedFixtureOptions{OwnerActivities: 8, ForeignActivities: 8})
	db := newSmallPoolDB(t, 1, planCacheMode)
	pid := testdb.BackendPID(t, ctx, db.Pool)

	for i, id := range f.Owner {
		f.Compress(t, ctx)
		err := db.RewriteStreams(ctx, id, func(_ pgx.Tx, streams []model.StreamPoint) (bool, error) {
			speed := 42.5
			streams[0].SpeedMS = &speed
			return true, nil
		})
		if err != nil {
			t.Fatalf("RewriteStreams #%d: %v", i+1, err)
		}
		stage := fmt.Sprintf("RewriteStreams #%d", i+1)
		if n := f.StoredRows(t, ctx, f.Pool, []string{id}); n != f.Rows[id] {
			t.Fatalf("%s: %d stream rows, want %d", stage, n, f.Rows[id])
		}
		var rewritten int
		if err := f.Pool.QueryRow(ctx,
			`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND speed_ms = 42.5`, id).Scan(&rewritten); err != nil {
			t.Fatalf("%s: read back: %v", stage, err)
		}
		if rewritten != 1 {
			t.Fatalf("%s: %d rows carry the rewritten speed, want 1", stage, rewritten)
		}
		f.AssertForeignCompressed(t, ctx, stage, withIDs(f.Foreign, f.Owner[i+1:]))
	}

	for i, id := range f.Owner {
		f.Compress(t, ctx)
		points, err := db.GetStreamPoints(ctx, id)
		if err != nil {
			t.Fatalf("GetStreamPoints: %v", err)
		}
		for j := range points[:10] {
			speed := 7.25
			points[j].SpeedMS = &speed
		}
		if err := db.UpdateStreamSpeeds(ctx, id, points[:10]); err != nil {
			t.Fatalf("UpdateStreamSpeeds #%d: %v", i+1, err)
		}
		stage := fmt.Sprintf("UpdateStreamSpeeds #%d", i+1)
		var updated int
		if err := f.Pool.QueryRow(ctx,
			`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND time <= $2 AND speed_ms = 7.25`,
			id, points[9].Time).Scan(&updated); err != nil {
			t.Fatalf("%s: read back: %v", stage, err)
		}
		if updated != 10 {
			t.Fatalf("%s: %d of the 10 updated points carry the new speed", stage, updated)
		}
		f.AssertForeignCompressed(t, ctx, stage, withIDs(f.Foreign, f.Owner[i+1:]))
	}

	// DeleteStreamsLocked removes compressed batches directly.
	for i, id := range f.Owner {
		f.Compress(t, ctx)
		if err := db.DeleteStreamsLocked(ctx, id); err != nil {
			t.Fatalf("DeleteStreamsLocked #%d: %v", i+1, err)
		}
		stage := fmt.Sprintf("DeleteStreamsLocked #%d", i+1)
		if n := f.StoredRows(t, ctx, f.Pool, []string{id}); n != 0 {
			t.Fatalf("%s: %d stream rows left", stage, n)
		}
		f.AssertNoPartialChunks(t, ctx, stage, "activity_streams")
		f.AssertForeignCompressed(t, ctx, stage, withIDs(f.Foreign, f.Owner[i+1:]))
	}

	if got := testdb.BackendPID(t, ctx, db.Pool); got != pid {
		t.Fatalf("operations ran on backends %d and %d, want one connection", pid, got)
	}
}

// TestDeleteUserData_CompressedChunks_DeleteOnlyUserBatches purges a user
// with more than five activities and compressed health monitoring samples.
// No other user's stream rows or samples may be decompressed.
func TestDeleteUserData_CompressedChunks_DeleteOnlyUserBatches(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, testDeleteUserDataCompressed)
}

func testDeleteUserDataCompressed(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedFixture(t, ctx, testdb.CompressedFixtureOptions{
		OwnerActivities: 8, ForeignActivities: 8, OwnerDeleted: true, HealthDays: 3,
	})
	// DeleteUserData runs every delete on one dedicated connection and writes
	// audit events through a second one.
	db := newSmallPoolDB(t, 2, planCacheMode)

	if err := db.DeleteUserData(ctx, f.OwnerID, nil); err != nil {
		t.Fatalf("DeleteUserData: %v", err)
	}
	assertUserPurged(t, ctx, f)
	f.AssertNoPartialChunks(t, ctx, "DeleteUserData", "activity_streams")
	f.AssertNoPartialChunks(t, ctx, "DeleteUserData", "health_monitoring_samples")
	f.AssertForeignCompressed(t, ctx, "DeleteUserData", f.Foreign)
	f.AssertForeignHealthCompressed(t, ctx, "DeleteUserData")
}

// TestUserDeleteCascade_CompressedChunks_DeleteOnlyUserBatches deletes a user
// whose activities still have compressed stream rows, so the whole stream
// delete runs through the users -> activities -> activity_streams cascade in
// a transaction configured like the purge's final transaction. The cascade
// runs once per activity and chunk, more than five times on the connection.
func TestUserDeleteCascade_CompressedChunks_DeleteOnlyUserBatches(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, testUserDeleteCascadeCompressed)
}

func testUserDeleteCascadeCompressed(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedFixture(t, ctx, testdb.CompressedFixtureOptions{
		OwnerActivities: 8, ForeignActivities: 8, OwnerDeleted: true, HealthDays: 3,
	})
	db := newSmallPoolDB(t, 1, planCacheMode)

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := configureAccountPurgeTx(ctx, tx); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, f.OwnerID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	assertUserPurged(t, ctx, f)
	f.AssertNoPartialChunks(t, ctx, "user cascade", "activity_streams")
	f.AssertNoPartialChunks(t, ctx, "user cascade", "health_monitoring_samples")
	f.AssertForeignCompressed(t, ctx, "user cascade", f.Foreign)
	f.AssertForeignHealthCompressed(t, ctx, "user cascade")
}

func assertUserPurged(t *testing.T, ctx context.Context, f *testdb.CompressedFixture) {
	t.Helper()
	var exists bool
	if err := f.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, f.OwnerID).Scan(&exists); err != nil {
		t.Fatalf("check user: %v", err)
	}
	if exists {
		t.Fatal("user still exists after purge")
	}
	if n := f.StoredRows(t, ctx, f.Pool, f.Owner); n != 0 {
		t.Fatalf("%d stream rows of the purged user left", n)
	}
	var samples int64
	if err := f.Pool.QueryRow(ctx, `SELECT count(*) FROM health_monitoring_samples WHERE user_id = $1`, f.OwnerID).Scan(&samples); err != nil {
		t.Fatalf("count health samples: %v", err)
	}
	if samples != 0 {
		t.Fatalf("%d health samples of the purged user left", samples)
	}
}
