package testdb

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CompressedWindow is a time range of the test database reserved for one
// test package's compressed-chunk fixtures. Fixtures drop every
// activity_streams and health_monitoring_samples chunk inside the window at
// setup and teardown, so tests in one package must not run such fixtures in
// parallel, and packages must use distinct windows.
type CompressedWindow struct {
	Start, End time.Time
}

// Compressed-chunk windows per test package. Far in the past, so no other
// fixture writes there.
var (
	CompressedWindowAutomation = CompressedWindow{
		Start: time.Date(1985, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(1987, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	CompressedWindowDatabase = CompressedWindow{
		Start: time.Date(1975, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(1979, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	CompressedWindowHandler = CompressedWindow{
		Start: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(1984, 12, 1, 0, 0, 0, 0, time.UTC),
	}
)

// CompressedRowsPerActivity is the stream length of fixture activities.
const CompressedRowsPerActivity = 2000

// CompressedFixtureOptions configures NewCompressedFixture.
type CompressedFixtureOptions struct {
	OwnerActivities   int
	ForeignActivities int
	// OwnerDeleted marks the owner deleted 31 days ago (purge candidate).
	OwnerDeleted bool
	// HealthDays stores health_monitoring_samples for both users on that
	// many consecutive days (one chunk per day).
	HealthDays int
}

// CompressedFixture holds two users with stream rows (and optionally health
// monitoring samples) in compressed chunks: the owner, whose data the test
// changes, and a foreign user, whose rows must stay compressed.
//
// The assertions read TimescaleDB internals, checked against 2.25:
// _timescaledb_catalog.chunk.status bit 8 marks a partially compressed chunk
// (rows outside compressed batches), and compressed chunk tables carry the
// segmentby column plus _ts_meta_count, the row count of each batch.
// Compress verifies both against the inserted rows, so a change in a later
// version fails loudly instead of making the assertions pass vacuously.
type CompressedFixture struct {
	Pool      *pgxpool.Pool
	OwnerID   string
	ForeignID string
	Owner     []string // owner's activities
	Foreign   []string // foreign user's activities
	Rows      map[string]int64

	window      CompressedWindow
	healthRows  map[string]int64 // per user
	next        time.Time        // start of the next fixture activity
	streamLo    time.Time
	streamHi    time.Time
	healthLo    time.Time
	healthHi    time.Time
	healthUsers []string
}

// NewCompressedFixture wipes window, stores the fixture data in it and
// compresses its chunks. Cleanup deletes the users and wipes window again.
func NewCompressedFixture(t testing.TB, ctx context.Context, window CompressedWindow, opts CompressedFixtureOptions) *CompressedFixture {
	t.Helper()
	pool := Open(t)
	f := &CompressedFixture{
		Pool:       pool,
		Rows:       map[string]int64{},
		window:     window,
		healthRows: map[string]int64{},
		next:       window.Start.Add(14*24*time.Hour + 6*time.Hour),
	}
	f.wipe(t, ctx)
	// Registered before the users, so it runs after their deletion.
	t.Cleanup(func() { f.wipe(t, context.Background()) })

	f.OwnerID = f.insertUser(t, ctx, opts.OwnerDeleted)
	f.ForeignID = f.insertUser(t, ctx, false)

	for i := range max(opts.OwnerActivities, opts.ForeignActivities) {
		day := f.next.Add(time.Duration(i) * 84 * time.Hour) // two per week
		if i < opts.OwnerActivities {
			f.Owner = append(f.Owner, f.AddActivity(t, ctx, f.OwnerID, day, CompressedRowsPerActivity))
		}
		if i < opts.ForeignActivities {
			f.Foreign = append(f.Foreign, f.AddActivity(t, ctx, f.ForeignID, day.Add(2*time.Hour), CompressedRowsPerActivity))
		}
	}
	if opts.HealthDays > 0 {
		f.addHealthSamples(t, ctx, opts.HealthDays)
	}
	f.Compress(t, ctx)
	return f
}

func (f *CompressedFixture) wipe(t testing.TB, ctx context.Context) {
	t.Helper()
	for _, table := range []string{"activity_streams", "health_monitoring_samples"} {
		if _, err := f.Pool.Exec(ctx,
			`SELECT drop_chunks($1::regclass, newer_than => $2::timestamptz, older_than => $3::timestamptz)`,
			table, f.window.Start, f.window.End); err != nil {
			t.Fatalf("wipe %s chunks in fixture window: %v", table, err)
		}
	}
	var left int
	if err := f.Pool.QueryRow(ctx, `
		SELECT count(*) FROM timescaledb_information.chunks
		WHERE hypertable_name IN ('activity_streams', 'health_monitoring_samples')
		  AND range_start < $2 AND range_end > $1`, f.window.Start.Add(7*24*time.Hour), f.window.End.Add(-7*24*time.Hour)).Scan(&left); err != nil {
		t.Fatalf("check fixture window: %v", err)
	}
	if left != 0 {
		t.Skipf("fixture window %s..%s still holds %d chunks after wiping; the test database needs a reset (scripts/test_db.sh drop)",
			f.window.Start.Format(time.DateOnly), f.window.End.Format(time.DateOnly), left)
	}
}

func (f *CompressedFixture) insertUser(t testing.TB, ctx context.Context, deleted bool) string {
	t.Helper()
	name := "compressed-dml-" + uuid.NewString()
	var deletedAt any
	if deleted {
		deletedAt = time.Now().Add(-31 * 24 * time.Hour)
	}
	var id string
	if err := f.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source, deleted_at)
		VALUES ($1, $2, 'test', $3)
		RETURNING id`, name, name+"@example.test", deletedAt).Scan(&id); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		tx, err := f.Pool.Begin(cleanupCtx)
		if err != nil {
			return
		}
		defer tx.Rollback(cleanupCtx) //nolint:errcheck
		if _, err := tx.Exec(cleanupCtx, `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
			return
		}
		if _, err := tx.Exec(cleanupCtx, `SET LOCAL timescaledb.max_tuples_decompressed_per_dml_transaction = 0`); err != nil {
			return
		}
		if _, err := tx.Exec(cleanupCtx, `DELETE FROM users WHERE id = $1`, id); err != nil {
			return
		}
		_ = tx.Commit(cleanupCtx)
	})
	return id
}

// AddActivity stores an activity of userID with rows one-second stream
// points from start. Call Compress afterwards.
func (f *CompressedFixture) AddActivity(t testing.TB, ctx context.Context, userID string, start time.Time, rows int) string {
	t.Helper()
	end := start.Add(time.Duration(rows) * time.Second)
	if start.Before(f.window.Start.Add(14*24*time.Hour)) || end.After(f.window.End.Add(-14*24*time.Hour)) {
		t.Fatalf("activity %s..%s outside the fixture window", start, end)
	}
	var id string
	if err := f.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', $2)
		RETURNING id`, userID, start).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	src := make([][]any, rows)
	for r := range rows {
		lat, lng := -47.6+float64(r%100)*0.0001, -132.4+float64(r%100)*0.0001
		src[r] = []any{id, start.Add(time.Duration(r) * time.Second), float64(r%7) + 1.5, int16(100 + r%50), lat, lng}
	}
	if _, err := f.Pool.CopyFrom(ctx, pgx.Identifier{"activity_streams"},
		[]string{"activity_id", "time", "speed_ms", "heart_rate", "lat", "lng"}, pgx.CopyFromRows(src)); err != nil {
		t.Fatalf("insert streams: %v", err)
	}
	f.Rows[id] = int64(rows)
	if f.streamLo.IsZero() || start.Before(f.streamLo) {
		f.streamLo = start
	}
	if end.After(f.streamHi) {
		f.streamHi = end
	}
	return id
}

func (f *CompressedFixture) addHealthSamples(t testing.TB, ctx context.Context, days int) {
	t.Helper()
	const perDay = 480 // every 3 minutes
	start := f.window.Start.Add(21 * 24 * time.Hour)
	for _, user := range []string{f.OwnerID, f.ForeignID} {
		var src [][]any
		for d := range days {
			for i := range perDay {
				src = append(src, []any{user, start.Add(time.Duration(d)*24*time.Hour + time.Duration(i)*3*time.Minute), int16(60 + i%40)})
			}
		}
		if _, err := f.Pool.CopyFrom(ctx, pgx.Identifier{"health_monitoring_samples"},
			[]string{"user_id", "ts", "heart_rate"}, pgx.CopyFromRows(src)); err != nil {
			t.Fatalf("insert health samples: %v", err)
		}
		f.healthRows[user] = int64(len(src))
		f.healthUsers = append(f.healthUsers, user)
	}
	f.healthLo = start
	f.healthHi = start.Add(time.Duration(days) * 24 * time.Hour)
}

// tables lists the fixture's hypertables with their segmentby column and
// data range.
func (f *CompressedFixture) tables() []struct {
	name, segment string
	lo, hi        time.Time
} {
	var out []struct {
		name, segment string
		lo, hi        time.Time
	}
	if !f.streamLo.IsZero() {
		out = append(out, struct {
			name, segment string
			lo, hi        time.Time
		}{"activity_streams", "activity_id", f.streamLo, f.streamHi})
	}
	if !f.healthLo.IsZero() {
		out = append(out, struct {
			name, segment string
			lo, hi        time.Time
		}{"health_monitoring_samples", "user_id", f.healthLo, f.healthHi})
	}
	return out
}

// Compress compresses every fixture chunk, recompressing partially
// compressed ones, and checks the fixture invariants. Tables without
// fixture data are skipped.
func (f *CompressedFixture) Compress(t testing.TB, ctx context.Context) {
	t.Helper()
	for _, tb := range f.tables() {
		if _, err := f.Pool.Exec(ctx, `
			SELECT compress_chunk(format('%I.%I', chunk_schema, chunk_name)::regclass, if_not_compressed => true)
			FROM timescaledb_information.chunks
			WHERE hypertable_name = $1 AND range_start < $3 AND range_end > $2`, tb.name, tb.lo, tb.hi); err != nil {
			t.Fatalf("compress %s chunks: %v", tb.name, err)
		}
		// compress_chunk has been seen to leave a partially compressed chunk
		// partial while other test packages load the database; decompress
		// and compress such chunks explicitly.
		if _, err := f.Pool.Exec(ctx, `
			SELECT compress_chunk(decompress_chunk(format('%I.%I', c.schema_name, c.table_name)::regclass))
			FROM _timescaledb_catalog.chunk c
			JOIN timescaledb_information.chunks i
			  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
			WHERE i.hypertable_name = $1 AND i.range_start < $3 AND i.range_end > $2
			  AND c.status & 8 = 8`, tb.name, tb.lo, tb.hi); err != nil {
			t.Fatalf("recompress partial %s chunks: %v", tb.name, err)
		}
		chunks, partial := f.ChunkStatus(t, ctx, f.Pool, tb.name)
		if chunks < 2 || partial != 0 {
			t.Fatalf("fixture %s: %d chunks, %d partially compressed; want >= 2 fully compressed", tb.name, chunks, partial)
		}
	}
	// Every stored row must be counted in a compressed batch; otherwise the
	// internals the assertions read do not mean what they assume.
	all := append(append([]string{}, f.Owner...), f.Foreign...)
	for id := range f.Rows {
		if !contains(all, id) {
			all = append(all, id)
		}
	}
	stored := f.StoredRows(t, ctx, f.Pool, all)
	if got := f.CompressedRows(t, ctx, f.Pool, all); got != stored {
		t.Fatalf("fixture: %d of %d stored stream rows found in compressed batches; TimescaleDB internals changed?", got, stored)
	}
	if len(f.healthUsers) > 0 {
		var stored int64
		if err := f.Pool.QueryRow(ctx, `SELECT count(*) FROM health_monitoring_samples WHERE user_id = ANY($1::uuid[])`,
			f.healthUsers).Scan(&stored); err != nil {
			t.Fatalf("count health samples: %v", err)
		}
		if got := f.CompressedHealthRows(t, ctx, f.Pool, f.healthUsers); got != stored {
			t.Fatalf("fixture: %d of %d health samples found in compressed batches; TimescaleDB internals changed?", got, stored)
		}
	}
}

func contains(list []string, s string) bool {
	return slices.Contains(list, s)
}

// Querier is the query subset the assertions need.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (f *CompressedFixture) bounds(table string) (time.Time, time.Time) {
	for _, tb := range f.tables() {
		if tb.name == table {
			return tb.lo, tb.hi
		}
	}
	return time.Time{}, time.Time{}
}

// ChunkStatus counts the fixture's chunks of table and those flagged
// partially compressed.
func (f *CompressedFixture) ChunkStatus(t testing.TB, ctx context.Context, q Querier, table string) (chunks, partial int) {
	t.Helper()
	lo, hi := f.bounds(table)
	if err := q.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE c.status & 8 = 8)
		FROM _timescaledb_catalog.chunk c
		JOIN timescaledb_information.chunks i
		  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
		WHERE i.hypertable_name = $1 AND i.range_start < $3 AND i.range_end > $2`, table, lo, hi).Scan(&chunks, &partial); err != nil {
		t.Fatalf("chunk status: %v", err)
	}
	return chunks, partial
}

func (f *CompressedFixture) compressedRows(t testing.TB, ctx context.Context, q Querier, table, segment string, ids []string) int64 {
	t.Helper()
	lo, hi := f.bounds(table)
	rows, err := q.Query(ctx, `
		SELECT format('%I.%I', cc.schema_name, cc.table_name)
		FROM _timescaledb_catalog.chunk c
		JOIN _timescaledb_catalog.chunk cc ON cc.id = c.compressed_chunk_id
		JOIN timescaledb_information.chunks i
		  ON i.chunk_schema = c.schema_name AND i.chunk_name = c.table_name
		WHERE i.hypertable_name = $1 AND i.range_start < $3 AND i.range_end > $2`, table, lo, hi)
	if err != nil {
		t.Fatalf("list compressed chunks: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list compressed chunks: %v", err)
	}
	var total int64
	for _, ct := range tables {
		var n int64
		if err := q.QueryRow(ctx, fmt.Sprintf(
			`SELECT coalesce(sum(_ts_meta_count), 0) FROM %s WHERE %s = ANY($1::uuid[])`, ct, pgx.Identifier{segment}.Sanitize()),
			ids).Scan(&n); err != nil {
			t.Fatalf("count compressed rows in %s: %v", ct, err)
		}
		total += n
	}
	return total
}

// CompressedRows counts the stream rows of activity ids still stored in
// compressed batches. A row decompressed by DML leaves its batch.
func (f *CompressedFixture) CompressedRows(t testing.TB, ctx context.Context, q Querier, ids []string) int64 {
	t.Helper()
	return f.compressedRows(t, ctx, q, "activity_streams", "activity_id", ids)
}

// CompressedHealthRows counts the health samples of users still stored in
// compressed batches.
func (f *CompressedFixture) CompressedHealthRows(t testing.TB, ctx context.Context, q Querier, users []string) int64 {
	t.Helper()
	return f.compressedRows(t, ctx, q, "health_monitoring_samples", "user_id", users)
}

// StoredRows counts the stream rows of activity ids.
func (f *CompressedFixture) StoredRows(t testing.TB, ctx context.Context, q Querier, ids []string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx,
		`SELECT count(*) FROM activity_streams WHERE activity_id = ANY($1::uuid[])`, ids).Scan(&n); err != nil {
		t.Fatalf("count stream rows: %v", err)
	}
	return n
}

// SumRows sums the fixture's stream rows of ids.
func (f *CompressedFixture) SumRows(ids []string) int64 {
	var n int64
	for _, id := range ids {
		n += f.Rows[id]
	}
	return n
}

// AssertForeignCompressed fails when any stream row of the untouched
// activities left its compressed batch.
func (f *CompressedFixture) AssertForeignCompressed(t *testing.T, ctx context.Context, stage string, untouched []string) {
	t.Helper()
	want := f.SumRows(untouched)
	if got := f.CompressedRows(t, ctx, f.Pool, untouched); got != want {
		t.Fatalf("%s: %d rows of untouched activities were decompressed (%d of %d still compressed)",
			stage, want-got, got, want)
	}
}

// AssertForeignHealthCompressed fails when any health sample of the foreign
// user left its compressed batch.
func (f *CompressedFixture) AssertForeignHealthCompressed(t *testing.T, ctx context.Context, stage string) {
	t.Helper()
	want := f.healthRows[f.ForeignID]
	if got := f.CompressedHealthRows(t, ctx, f.Pool, []string{f.ForeignID}); got != want {
		t.Fatalf("%s: %d health samples of the foreign user were decompressed (%d of %d still compressed)",
			stage, want-got, got, want)
	}
}

// AssertNoPartialChunks fails when a fixture chunk of table is partially
// compressed.
func (f *CompressedFixture) AssertNoPartialChunks(t *testing.T, ctx context.Context, stage, table string) {
	t.Helper()
	if chunks, partial := f.ChunkStatus(t, ctx, f.Pool, table); partial != 0 {
		t.Fatalf("%s: %d of %d %s chunks partially compressed, want 0", stage, partial, chunks, table)
	}
}

// SmallPool returns a pool of at most maxConns connections to the test
// database. With one connection every statement runs on the same backend and
// shares its prepared statements. A non-empty planCacheMode becomes the
// session default of every connection.
func SmallPool(t *testing.T, maxConns int32, planCacheMode string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(RequireSafeDSN(t))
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
		t.Fatalf("open small pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// ForEachPlanCacheMode runs test with the server's default plan cache mode,
// where PostgreSQL decides after five executions whether to move a statement
// to a generic plan, and with generic plans as the session default, the
// worst case that decision can produce.
func ForEachPlanCacheMode(t *testing.T, test func(t *testing.T, planCacheMode string)) {
	t.Helper()
	t.Run("default", func(t *testing.T) { test(t, "") })
	t.Run("generic_session_default", func(t *testing.T) { test(t, "force_generic_plan") })
}

// BackendPID returns the backend process id serving q.
func BackendPID(t *testing.T, ctx context.Context, q Querier) int32 {
	t.Helper()
	var pid int32
	if err := q.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	return pid
}
