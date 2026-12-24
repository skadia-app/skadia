package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func fusionTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(func() { pool.Close() })
	return pool
}

// queryHook is a pgx tracer for tests: it calls onStart before and onEnd
// after every Query, QueryRow or Exec whose statement text contains text.
// Either may be nil. Batches and COPY do not pass through it.
//
// fail, when set, is asked for each of these statements. One it accepts ends
// with context.Canceled before it is sent, so a single database call of a
// handler fails while its request stays open.
type queryHook struct {
	text    string
	onStart func()
	onEnd   func()
	fail    func(sql string) bool
}

type queryHookMatch struct{}

func (h queryHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, h.text) {
		return ctx
	}
	if h.onStart != nil {
		h.onStart()
	}
	ctx = context.WithValue(ctx, queryHookMatch{}, true)
	if h.fail != nil && h.fail(data.SQL) {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		return stopped
	}
	return ctx
}

func (h queryHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if h.onEnd != nil && ctx.Value(queryHookMatch{}) != nil {
		h.onEnd()
	}
}

// hookedTestPool opens a pool of its own whose statements pass through hook.
func hookedTestPool(t *testing.T, hook queryHook) *pgxpool.Pool {
	t.Helper()
	return tracedTestPool(t, hook)
}

// tracedTestPool opens a pool of its own whose statements pass through tracer.
func tracedTestPool(t *testing.T, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type loggedStatement struct {
	sql  string
	args []any
}

// statementLog is a pgx tracer for tests that records the statements of a pool
// in their order. Batches and COPY do not pass through it.
type statementLog struct {
	mu   sync.Mutex
	list []loggedStatement
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, loggedStatement{data.SQL, data.Args})
	return ctx
}

func (*statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) statements() []loggedStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

// containing returns the statements with text in their SQL.
func (l *statementLog) containing(text string) []loggedStatement {
	return slices.DeleteFunc(l.statements(), func(s loggedStatement) bool { return !strings.Contains(s.sql, text) })
}

// counterValue reads a metric, so that a test can compare it before and after.
func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

func newTestHandler(t *testing.T, pool *pgxpool.Pool) *Handler {
	t.Helper()
	return &Handler{
		DB: &database.DB{Pool: pool},
	}
}

type TestUserOpt func(*testUserOpts)
type testUserOpts struct {
	isAdmin bool
}

func WithIsAdmin(b bool) TestUserOpt { return func(o *testUserOpts) { o.isAdmin = b } }

func insertTestUser(t *testing.T, pool *pgxpool.Pool, opts ...TestUserOpt) string {
	t.Helper()
	o := testUserOpts{}
	for _, opt := range opts {
		opt(&o)
	}
	email := "test-" + randomHex(8) + "@example.com"
	username := "testuser-" + randomHex(4)
	var userID string
	err := pool.QueryRow(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		 VALUES (gen_random_uuid(), $1, $2, true, 'test', $3) RETURNING id`,
		username, email, o.isAdmin).Scan(&userID)
	if err != nil {
		t.Fatalf("insertTestUser: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		// segments.created_by hat keinen CASCADE auf users → erst segments weg,
		// sonst scheitert der users-DELETE silent an der FK und Test-Rows leaken.
		// segment_versions + segment_efforts kommen über ihre CASCADEs mit.
		if _, err := pool.Exec(ctx, "DELETE FROM segments WHERE created_by = $1", userID); err != nil {
			t.Logf("cleanup segments: %v", err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM activities WHERE user_id = $1", userID); err != nil {
			t.Logf("cleanup activities: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1", userID); err != nil {
			t.Logf("cleanup system tags: %v", err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID); err != nil {
			t.Logf("cleanup user: %v", err)
		}
	})
	return userID
}

type TestSegmentOpts struct {
	Track         string // WKT
	SegmentType   string
	Bidirectional *bool // nil = default true; use new(false) to explicitly disable
}

func insertTestSegment(t *testing.T, pool *pgxpool.Pool, userID string, opts TestSegmentOpts) string {
	t.Helper()
	if opts.Track == "" {
		opts.Track = "LINESTRING(0 0, 1 1)"
	}
	if opts.SegmentType == "" {
		opts.SegmentType = "standard"
	}
	bidi := true
	if opts.Bidirectional != nil {
		bidi = *opts.Bidirectional
	}

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	var segID string
	err = tx.QueryRow(ctx, `
		INSERT INTO segments (id, name, sport_group, segment_type, created_by, visibility, bidirectional)
		VALUES (gen_random_uuid(), 'test-seg-'||gen_random_uuid(), 'generic', $1, $2, 'public', $3)
		RETURNING id`,
		opts.SegmentType, userID, bidi).Scan(&segID)
	if err != nil {
		t.Fatalf("insert segment: %v", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES (gen_random_uuid(), $1, 1, ST_GeomFromText($2, 4326), CURRENT_DATE, $3)`,
		segID, opts.Track, userID)
	if err != nil {
		t.Fatalf("insert segment_version: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	db := &database.DB{Pool: pool}
	if err := db.RebuildSegmentCourseEligibilityProjection(ctx, segID); err != nil {
		t.Fatalf("rebuild course eligibility projection: %v", err)
	}
	return segID
}

func insertTestEffort(t *testing.T, pool *pgxpool.Pool, segmentID, userID string, isReverse bool) string {
	t.Helper()
	versionID := lookupLatestTestSegmentVersion(t, pool, segmentID)
	activityID := insertTestActivityAt(t, pool, userID, time.Now().UTC())

	return insertTestEffortForActivity(t, pool, segmentID, versionID, activityID, userID, isReverse)
}

func lookupLatestTestSegmentVersion(t *testing.T, pool *pgxpool.Pool, segmentID string) string {
	t.Helper()
	var versionID string
	if err := pool.QueryRow(context.Background(),
		`SELECT id FROM segment_versions WHERE segment_id = $1 ORDER BY version_number DESC LIMIT 1`,
		segmentID).Scan(&versionID); err != nil {
		t.Fatalf("lookup version: %v", err)
	}
	return versionID
}

func insertTestActivityAt(t *testing.T, pool *pgxpool.Pool, userID string, startedAt time.Time) string {
	t.Helper()
	var activityID string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO activities (id, user_id, sport_type, started_at)
			 VALUES (gen_random_uuid(), $1, 'running', $2) RETURNING id`,
		userID, startedAt).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func insertTestEffortForActivity(t *testing.T, pool *pgxpool.Pool, segmentID, versionID, activityID, userID string, isReverse bool) string {
	t.Helper()
	var effortID string
	err := pool.QueryRow(context.Background(), `
			INSERT INTO segment_efforts
			  (id, segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type)
			SELECT gen_random_uuid(), $1, $2, $3, $4, a.started_at, 100, $5, 'running', 'generic'
			FROM activities a
			WHERE a.id = $3
			RETURNING id`,
		segmentID, versionID, activityID, userID, isReverse).Scan(&effortID)
	if err != nil {
		t.Fatalf("insert effort: %v", err)
	}
	return effortID
}

func insertMinimalActivity(t *testing.T, db *database.DB, userID string) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	act, err := db.InsertActivity(context.Background(), userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: now,
		EndedAt:   now.Add(30 * time.Minute),
		FileHash:  uuid.New().String(),
	})
	if err != nil {
		t.Fatalf("insertMinimalActivity: %v", err)
	}
	return act.ID
}

func withUserAndAdmin(ctx context.Context, userID string, isAdmin bool) context.Context {
	ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, isAdmin)
	return ctx
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// waitForJobEnd waits until the background run of jobID has ended its row
// and returns the final status.
func waitForJobEnd(t *testing.T, pool *pgxpool.Pool, jobID string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var status string
		if err := pool.QueryRow(context.Background(),
			`SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
			t.Fatalf("read job %s: %v", jobID, err)
		}
		if status != "running" {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s is still running; nothing ended it", jobID)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
