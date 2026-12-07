package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// These tests cover DML on compressed activity_streams chunks through one
// pooled connection. PostgreSQL may switch a statement prepared on a
// connection to a generic plan after five executions; with a generic plan
// TimescaleDB decompresses every compressed chunk instead of the batches of
// the one activity the statement targets. Each test therefore runs more than
// five operations on a pool of size one and asserts that no row of another
// activity was decompressed.

const compressedTestRowsPerActivity = 2000

type compressedStreamFixture struct {
	ownerID   string
	foreignID string
	owner     []string // activities of ownerID
	foreign   []string // activities of foreignID, never touched by the tests
	rows      map[string]int64
	lo, hi    time.Time
}

// newSmallPoolDB returns a DB whose pool holds at most maxConns connections.
// With one connection every statement runs on the same backend and shares
// its plan cache. A non-empty planCacheMode becomes the session default of
// every connection.
func newSmallPoolDB(t *testing.T, maxConns int32, planCacheMode string) *DB {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse test dsn: %v", err)
	}
	cfg.MinConns = 1
	cfg.MaxConns = maxConns
	if planCacheMode != "" {
		cfg.ConnConfig.RuntimeParams["plan_cache_mode"] = planCacheMode
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open single-connection pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return &DB{Pool: pool}
}

// forEachPlanCacheMode runs test with the server's default plan cache mode,
// where PostgreSQL decides after five executions whether to switch a
// statement to a generic plan, and with generic plans as the session default,
// the worst case that decision can produce. The code under test must force
// custom plans for its DML in both cases.
func forEachPlanCacheMode(t *testing.T, test func(t *testing.T, planCacheMode string)) {
	t.Helper()
	t.Run("default", func(t *testing.T) { test(t, "") })
	t.Run("generic_session_default", func(t *testing.T) { test(t, "force_generic_plan") })
}

func backendPID(t *testing.T, ctx context.Context, db *DB) int32 {
	t.Helper()
	var pid int32
	if err := db.Pool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	return pid
}

func insertCompressedTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, deleted bool) string {
	t.Helper()
	name := "compressed-dml-" + uuid.NewString()
	var deletedAt any
	if deleted {
		deletedAt = time.Now().Add(-31 * 24 * time.Hour)
	}
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source, deleted_at)
		VALUES ($1, $2, 'test', $3)
		RETURNING id`, name, name+"@example.test", deletedAt).Scan(&id); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		tx, err := pool.Begin(cleanupCtx)
		if err != nil {
			return
		}
		defer tx.Rollback(cleanupCtx) //nolint:errcheck
		if ForceCustomPlanTx(cleanupCtx, tx) != nil {
			return
		}
		if _, err := tx.Exec(cleanupCtx, `DELETE FROM users WHERE id = $1`, id); err != nil {
			return
		}
		_ = tx.Commit(cleanupCtx)
	})
	return id
}

func insertCompressedTestActivity(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	f *compressedStreamFixture, userID string, start time.Time, rows int) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', $2)
		RETURNING id`, userID, start).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	src := make([][]any, rows)
	for r := range rows {
		src[r] = []any{id, start.Add(time.Duration(r) * time.Second), float64(r%7) + 1.5, int16(100 + r%50)}
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"activity_streams"},
		[]string{"activity_id", "time", "speed_ms", "heart_rate"}, pgx.CopyFromRows(src)); err != nil {
		t.Fatalf("insert streams: %v", err)
	}
	f.rows[id] = int64(rows)
	end := start.Add(time.Duration(rows) * time.Second)
	if f.lo.IsZero() || start.Before(f.lo) {
		f.lo = start
	}
	if end.After(f.hi) {
		f.hi = end
	}
	return id
}

// newCompressedStreamFixture stores ownerActivities activities of one user
// and foreignActivities of another user, two per week over consecutive
// weeks, so most chunks hold activities of both users, and compresses every
// chunk in the range. The range starts after every activity_streams chunk
// before 2010, so the fixture owns its chunks; they are dropped on cleanup.
func newCompressedStreamFixture(t *testing.T, ctx context.Context, ownerActivities, foreignActivities int, ownerDeleted bool) *compressedStreamFixture {
	t.Helper()
	setup := testdb.Open(t)
	f := &compressedStreamFixture{rows: map[string]int64{}}

	var base time.Time
	if err := setup.QueryRow(ctx, `
		SELECT coalesce(max(range_end), '1985-01-03 00:00:00+00'::timestamptz)
		FROM timescaledb_information.chunks
		WHERE hypertable_name = 'activity_streams' AND range_end < '2010-01-01 00:00:00+00'`).Scan(&base); err != nil {
		t.Fatalf("find free chunk range: %v", err)
	}
	week := 7 * 24 * time.Hour
	base = base.Add(week + 6*time.Hour)
	if base.After(time.Date(2009, 6, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("no free activity_streams chunk range before 2010 (next start %s)", base.Format(time.RFC3339))
	}

	// Registered before the users so it runs after their deletion.
	t.Cleanup(func() { f.dropChunks(t, context.Background(), setup) })
	f.ownerID = insertCompressedTestUser(t, ctx, setup, ownerDeleted)
	f.foreignID = insertCompressedTestUser(t, ctx, setup, false)

	for i := range max(ownerActivities, foreignActivities) {
		day := base.Add(time.Duration(i) * week / 2)
		if i < ownerActivities {
			f.owner = append(f.owner, insertCompressedTestActivity(t, ctx, setup, f, f.ownerID, day, compressedTestRowsPerActivity))
		}
		if i < foreignActivities {
			f.foreign = append(f.foreign, insertCompressedTestActivity(t, ctx, setup, f, f.foreignID, day.Add(2*time.Hour), compressedTestRowsPerActivity))
		}
	}
	f.compress(t, ctx, setup)
	return f
}

func (f *compressedStreamFixture) compress(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		SELECT compress_chunk(format('%I.%I', chunk_schema, chunk_name)::regclass, if_not_compressed => true)
		FROM timescaledb_information.chunks
		WHERE hypertable_name = 'activity_streams'
		  AND range_start < $2 AND range_end > $1`, f.lo, f.hi); err != nil {
		t.Fatalf("compress chunks: %v", err)
	}
	// compress_chunk has been seen to leave a partially compressed chunk
	// partial while other test packages load the database; decompress and
	// compress such chunks explicitly.
	if _, err := pool.Exec(ctx, `
		SELECT compress_chunk(decompress_chunk(format('%I.%I', c.schema_name, c.table_name)::regclass))
		FROM _timescaledb_catalog.chunk c
		JOIN timescaledb_information.chunks i
		  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
		WHERE i.hypertable_name = 'activity_streams'
		  AND i.range_start < $2 AND i.range_end > $1
		  AND c.status & 8 = 8`, f.lo, f.hi); err != nil {
		t.Fatalf("recompress partial chunks: %v", err)
	}
	chunks, partial := f.chunkStatus(t, ctx, pool)
	if chunks < 2 || partial != 0 {
		t.Fatalf("fixture: %d chunks, %d partially compressed; want >= 2 fully compressed", chunks, partial)
	}
	if got := f.compressedRows(t, ctx, pool, f.foreign); got != f.sumRows(f.foreign) {
		t.Fatalf("fixture: %d foreign rows compressed, want %d", got, f.sumRows(f.foreign))
	}
}

// dropChunks drops the fixture's chunks once its users are deleted. Chunks
// that still hold rows are kept.
func (f *compressedStreamFixture) dropChunks(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	if f.lo.IsZero() {
		return
	}
	var rows int64
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM activity_streams WHERE time >= $1 AND time < $2`, f.lo, f.hi).Scan(&rows); err != nil || rows != 0 {
		t.Logf("keeping fixture chunks: %d rows left, err %v", rows, err)
		return
	}
	if _, err := pool.Exec(ctx, `
		SELECT drop_chunks('activity_streams', newer_than => min(range_start), older_than => max(range_end))
		FROM timescaledb_information.chunks
		WHERE hypertable_name = 'activity_streams'
		  AND range_start < $2 AND range_end > $1
		HAVING count(*) > 0`, f.lo, f.hi); err != nil {
		t.Logf("drop fixture chunks: %v", err)
	}
}

func (f *compressedStreamFixture) sumRows(ids []string) int64 {
	var n int64
	for _, id := range ids {
		n += f.rows[id]
	}
	return n
}

// chunkStatus counts the fixture's chunks and those flagged partially
// compressed (status bit 8: rows outside the compressed batches).
func (f *compressedStreamFixture) chunkStatus(t *testing.T, ctx context.Context, q Querier) (chunks, partial int) {
	t.Helper()
	if err := q.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE c.status & 8 = 8)
		FROM _timescaledb_catalog.chunk c
		JOIN timescaledb_information.chunks i
		  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
		WHERE i.hypertable_name = 'activity_streams'
		  AND i.range_start < $2 AND i.range_end > $1`, f.lo, f.hi).Scan(&chunks, &partial); err != nil {
		t.Fatalf("chunk status: %v", err)
	}
	return chunks, partial
}

// compressedRows counts the rows of ids that are still stored in compressed
// batches. A row decompressed by DML leaves its batch.
func (f *compressedStreamFixture) compressedRows(t *testing.T, ctx context.Context, q Querier, ids []string) int64 {
	t.Helper()
	rows, err := q.Query(ctx, `
		SELECT format('%I.%I', cc.schema_name, cc.table_name)
		FROM _timescaledb_catalog.chunk c
		JOIN _timescaledb_catalog.chunk cc ON cc.id = c.compressed_chunk_id
		JOIN timescaledb_information.chunks i
		  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
		WHERE i.hypertable_name = 'activity_streams'
		  AND i.range_start < $2 AND i.range_end > $1`, f.lo, f.hi)
	if err != nil {
		t.Fatalf("list compressed chunks: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list compressed chunks: %v", err)
	}
	var total int64
	for _, table := range tables {
		var n int64
		if err := q.QueryRow(ctx,
			`SELECT coalesce(sum(_ts_meta_count), 0) FROM `+table+` WHERE activity_id = ANY($1::uuid[])`,
			ids).Scan(&n); err != nil {
			t.Fatalf("count compressed rows in %s: %v", table, err)
		}
		total += n
	}
	return total
}

func (f *compressedStreamFixture) storedRows(t *testing.T, ctx context.Context, q Querier, ids []string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx,
		`SELECT count(*) FROM activity_streams WHERE activity_id = ANY($1::uuid[])`, ids).Scan(&n); err != nil {
		t.Fatalf("count stream rows: %v", err)
	}
	return n
}

// assertForeignCompressed fails when any row of an activity the operation did
// not target left its compressed batch.
func (f *compressedStreamFixture) assertForeignCompressed(t *testing.T, ctx context.Context, q Querier, stage string, untouched []string) {
	t.Helper()
	want := f.sumRows(untouched)
	if got := f.compressedRows(t, ctx, q, untouched); got != want {
		t.Fatalf("%s: %d rows of untouched activities were decompressed (%d of %d still compressed)",
			stage, want-got, got, want)
	}
}

func (f *compressedStreamFixture) assertNoPartialChunks(t *testing.T, ctx context.Context, q Querier, stage string) {
	t.Helper()
	if chunks, partial := f.chunkStatus(t, ctx, q); partial != 0 {
		t.Fatalf("%s: %d of %d chunks partially compressed, want 0", stage, partial, chunks)
	}
}

// TestActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches deletes
// activities one after another on a single connection, including an activity
// above TimescaleDB's default per-transaction decompression limit, then a
// bulk delete and a multisport parent. Every delete must remove only the
// target's compressed batches: no chunk becomes partially compressed and no
// other activity is decompressed, with the default decompression limit.
func TestActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches(t *testing.T) {
	forEachPlanCacheMode(t, testActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches)
}

func testActivityDeletes_CompressedChunks_DeleteOnlyTargetBatches(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedStreamFixture(t, ctx, 10, 10, false)
	setup := testdb.Open(t)

	// One activity above the default limit of 100000 decompressed rows.
	week := 7 * 24 * time.Hour
	large := insertCompressedTestActivity(t, ctx, setup, f, f.ownerID, f.lo.Add(week+12*time.Hour), 110_000)
	var parentID string
	if err := setup.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'multisport', $2) RETURNING id`, f.ownerID, f.lo).Scan(&parentID); err != nil {
		t.Fatalf("insert multisport parent: %v", err)
	}
	f.compress(t, ctx, setup)

	db := newSmallPoolDB(t, 1, planCacheMode)
	pid := backendPID(t, ctx, db)

	singles := append([]string{}, f.owner[:6]...)
	singles = append(singles, large, f.owner[6])
	for i, id := range singles {
		start := time.Now()
		if err := db.DeleteActivity(ctx, f.ownerID, id); err != nil {
			t.Fatalf("delete #%d: %v", i+1, err)
		}
		t.Logf("delete #%d (%d rows): %v", i+1, f.rows[id], time.Since(start).Round(time.Millisecond))
		stage := fmt.Sprintf("DeleteActivity #%d", i+1)
		if n := f.storedRows(t, ctx, setup, []string{id}); n != 0 {
			t.Fatalf("%s: %d stream rows left", stage, n)
		}
		f.assertNoPartialChunks(t, ctx, setup, stage)
		f.assertForeignCompressed(t, ctx, setup, stage, append(append([]string{}, f.foreign...), f.owner[7:]...))
	}

	bulk := f.owner[7:9]
	if n, err := db.DeleteActivities(ctx, f.ownerID, bulk); err != nil || n != 2 {
		t.Fatalf("DeleteActivities: deleted %d, err %v; want 2", n, err)
	}
	if n := f.storedRows(t, ctx, setup, bulk); n != 0 {
		t.Fatalf("DeleteActivities: %d stream rows left", n)
	}
	f.assertNoPartialChunks(t, ctx, setup, "DeleteActivities")
	f.assertForeignCompressed(t, ctx, setup, "DeleteActivities", append(append([]string{}, f.foreign...), f.owner[9]))

	if err := db.DeleteMultisportParent(ctx, f.ownerID, parentID); err != nil {
		t.Fatalf("DeleteMultisportParent: %v", err)
	}
	f.assertNoPartialChunks(t, ctx, setup, "DeleteMultisportParent")
	f.assertForeignCompressed(t, ctx, setup, "DeleteMultisportParent", append(append([]string{}, f.foreign...), f.owner[9]))

	if got := backendPID(t, ctx, db); got != pid {
		t.Fatalf("deletes ran on backends %d and %d, want one connection", pid, got)
	}
}

// TestStreamRewrites_CompressedChunks_TouchOnlyTargetActivity rewrites,
// updates and deletes the streams of several activities on a single
// connection, recompressing the chunks before each operation. Each operation
// may decompress or replace only the target activity's rows.
func TestStreamRewrites_CompressedChunks_TouchOnlyTargetActivity(t *testing.T) {
	forEachPlanCacheMode(t, testStreamRewrites_CompressedChunks_TouchOnlyTargetActivity)
}

func testStreamRewrites_CompressedChunks_TouchOnlyTargetActivity(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedStreamFixture(t, ctx, 8, 8, false)
	setup := testdb.Open(t)
	db := newSmallPoolDB(t, 1, planCacheMode)
	pid := backendPID(t, ctx, db)

	for i, id := range f.owner {
		f.compress(t, ctx, setup)
		err := db.RewriteStreams(ctx, id, func(_ pgx.Tx, streams []model.StreamPoint) (bool, error) {
			speed := 42.5
			streams[0].SpeedMS = &speed
			return true, nil
		})
		if err != nil {
			t.Fatalf("RewriteStreams #%d: %v", i+1, err)
		}
		stage := fmt.Sprintf("RewriteStreams #%d", i+1)
		if n := f.storedRows(t, ctx, setup, []string{id}); n != f.rows[id] {
			t.Fatalf("%s: %d stream rows, want %d", stage, n, f.rows[id])
		}
		f.assertForeignCompressed(t, ctx, setup, stage, append(append([]string{}, f.foreign...), f.owner[i+1:]...))
	}

	for i, id := range f.owner {
		f.compress(t, ctx, setup)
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
		f.assertForeignCompressed(t, ctx, setup, stage, append(append([]string{}, f.foreign...), f.owner[i+1:]...))
	}

	// DeleteStreamsLocked removes compressed batches directly.
	for i, id := range f.owner {
		f.compress(t, ctx, setup)
		if err := db.DeleteStreamsLocked(ctx, id); err != nil {
			t.Fatalf("DeleteStreamsLocked #%d: %v", i+1, err)
		}
		stage := fmt.Sprintf("DeleteStreamsLocked #%d", i+1)
		if n := f.storedRows(t, ctx, setup, []string{id}); n != 0 {
			t.Fatalf("%s: %d stream rows left", stage, n)
		}
		f.assertNoPartialChunks(t, ctx, setup, stage)
		f.assertForeignCompressed(t, ctx, setup, stage, append(append([]string{}, f.foreign...), f.owner[i+1:]...))
	}

	if got := backendPID(t, ctx, db); got != pid {
		t.Fatalf("operations ran on backends %d and %d, want one connection", pid, got)
	}
}

// TestDeleteUserData_CompressedChunks_DeleteOnlyUserBatches purges a user
// with more than five activities on a single connection. The user delete
// cascades to activities and, per activity, to every activity_streams chunk;
// no other user's rows may be decompressed.
func TestDeleteUserData_CompressedChunks_DeleteOnlyUserBatches(t *testing.T) {
	forEachPlanCacheMode(t, testDeleteUserData_CompressedChunks_DeleteOnlyUserBatches)
}

func testDeleteUserData_CompressedChunks_DeleteOnlyUserBatches(t *testing.T, planCacheMode string) {
	ctx := context.Background()
	f := newCompressedStreamFixture(t, ctx, 8, 8, true)
	setup := testdb.Open(t)
	// DeleteUserData runs every delete on one dedicated connection and writes
	// audit events through a second one.
	db := newSmallPoolDB(t, 2, planCacheMode)

	if err := db.DeleteUserData(ctx, f.ownerID, nil); err != nil {
		t.Fatalf("DeleteUserData: %v", err)
	}
	var exists bool
	if err := setup.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, f.ownerID).Scan(&exists); err != nil {
		t.Fatalf("check user: %v", err)
	}
	if exists {
		t.Fatal("user still exists after purge")
	}
	if n := f.storedRows(t, ctx, setup, f.owner); n != 0 {
		t.Fatalf("%d stream rows of the purged user left", n)
	}
	f.assertNoPartialChunks(t, ctx, setup, "DeleteUserData")
	f.assertForeignCompressed(t, ctx, setup, "DeleteUserData", f.foreign)
}
