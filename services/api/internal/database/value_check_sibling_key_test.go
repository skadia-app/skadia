package database

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// vskSpec describes a synthetic recording group: every member gets the
// same window, timer events, lifts and stream rows.
type vskSpec struct {
	members   int // group members; the first is the checked activity
	windowS   int // activity window length in seconds
	events    int // timer events, alternating stop/start every 60 s from second 100
	lifts     int // non-rejected lifts of 120 s, every 300 s from liftFromS
	liftFromS int
	streamN   int // stream rows one second apart from the window start (0: none)
}

// vskGroup inserts a user and a recording group after spec and returns the
// user id and the member ids (the checked activity first).
func vskGroup(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, spec vskSpec) (string, []string) {
	tb.Helper()
	var userID string
	username := "value-sibling-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		tb.Fatalf("insert user: %v", err)
	}
	tb.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	start := vcBase
	end := start.Add(time.Duration(spec.windowS) * time.Second)
	ids := make([]string, spec.members)
	for i := range spec.members {
		var dev string
		if err := pool.QueryRow(ctx, `
			INSERT INTO devices (user_id, type) VALUES ($1, 'recorder') RETURNING id`, userID).Scan(&dev); err != nil {
			tb.Fatalf("insert device: %v", err)
		}
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, recording_device_id)
			VALUES ($1, 'running', $2, $3, $4, $5) RETURNING id`,
			userID, start, end, int32(spec.windowS), dev).Scan(&ids[i]); err != nil {
			tb.Fatalf("insert activity: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_events (activity_id, timestamp, event, event_type)
			SELECT $1, $2::timestamptz + make_interval(secs => 100 + g * 60), 0,
			       CASE WHEN g % 2 = 0 THEN 4 ELSE 0 END
			FROM generate_series(0, $3 - 1) g`, ids[i], start, spec.events); err != nil {
			tb.Fatalf("insert events: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m)
			SELECT $1, $2::timestamptz + make_interval(secs => $4 + g * 300),
			       $2::timestamptz + make_interval(secs => $4 + g * 300 + 120), 120, 50
			FROM generate_series(0, $3 - 1) g`, ids[i], start, spec.lifts, spec.liftFromS); err != nil {
			tb.Fatalf("insert lifts: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (time, activity_id, lat, lng, altitude_m, speed_ms, distance_m, gps_accuracy_m)
			SELECT $2::timestamptz + make_interval(secs => g), $1,
			       $3 + g * 0.0001, $4 + $5 * 0.0001, 100 + g % 50, 3.0, g * 11.0, 4
			FROM generate_series(0, $6 - 1) g`,
			ids[i], start, vcTestLat, vcTestLng, i, spec.streamN); err != nil {
			tb.Fatalf("insert stream: %v", err)
		}
	}
	var groupID string
	if err := pool.QueryRow(ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, userID).Scan(&groupID); err != nil {
		tb.Fatalf("insert group: %v", err)
	}
	// One statement: a group with fewer than two members is dissolved by
	// trigger.
	if _, err := pool.Exec(ctx, `
		INSERT INTO recording_group_members (group_id, activity_id, is_fused)
		SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, ids); err != nil {
		tb.Fatalf("insert members: %v", err)
	}
	return userID, ids
}

// BenchmarkValueCheckKeyTx4Siblings measures the key load of an activity
// whose recording group has four more members, each with 20 timer events
// and 5 lifts. The key is what every cached read and every bulk re-check
// loads first, so the sibling window context must stay within one
// statement.
//
//	scripts/test_db.sh run -- go test ./internal/database/ -run '^$' -bench ValueCheckKeyTx4Siblings -count 10
func BenchmarkValueCheckKeyTx4Siblings(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	_, ids := vskGroup(b, ctx, pool, vskSpec{members: 5, windowS: 3600, events: 20, lifts: 5, liftFromS: 2000})
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		b.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	for b.Loop() {
		if _, err := ValueCheckKeyTx(ctx, tx, ids[0], valuecheck.FileValues{}, false); err != nil {
			b.Fatalf("ValueCheckKeyTx: %v", err)
		}
	}
}

// vskCountingTx records the SQL of every statement sent through it.
type vskCountingTx struct {
	pgx.Tx
	sql []string
}

func (c *vskCountingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.sql = append(c.sql, sql)
	return c.Tx.Query(ctx, sql, args...)
}

func (c *vskCountingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.sql = append(c.sql, sql)
	return c.Tx.QueryRow(ctx, sql, args...)
}

func (c *vskCountingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.sql = append(c.sql, sql)
	return c.Tx.Exec(ctx, sql, args...)
}

func (c *vskCountingTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, qq := range b.QueuedQueries {
		c.sql = append(c.sql, qq.SQL)
	}
	return c.Tx.SendBatch(ctx, b)
}

// touching counts the recorded statements that mention table.
func (c *vskCountingTx) touching(table string) int {
	n := 0
	for _, s := range c.sql {
		if strings.Contains(s, table) {
			n++
		}
	}
	return n
}

func vskReadTx(t *testing.T, ctx context.Context, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func vskSibling(t *testing.T, k ValueCheckKey, id string) ValueCheckSiblingKey {
	t.Helper()
	for _, s := range k.Siblings {
		if s.ActivityID == id {
			return s
		}
	}
	t.Fatalf("sibling %s not in key %+v", id, k.Siblings)
	return ValueCheckSiblingKey{}
}

func vskLiftID(t *testing.T, ctx context.Context, pool *pgxpool.Pool, activityID string, startS int) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		SELECT id::text FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`,
		activityID, vcAt(startS)).Scan(&id); err != nil {
		t.Fatalf("lift at %d: %v", startS, err)
	}
	return id
}

// A sibling's lift review, a new timer pause and a trim each change the
// key of the checked activity; unchanged state keeps it.
func TestValueCheckKey_SiblingWindowContext(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	userID, ids := vskGroup(t, ctx, pool, vskSpec{members: 3, windowS: 1800, events: 4, lifts: 2, liftFromS: 600, streamN: 1800})
	own, sibA, sibB := ids[0], ids[1], ids[2]
	file := valuecheck.FileValues{DistanceM: new(float64(19000))}

	_, k := vcLoad(t, ctx, pool, own, file, false)
	if len(k.Siblings) != 2 {
		t.Fatalf("siblings = %d, want 2", len(k.Siblings))
	}
	wantPaused := []valuecheck.TimeRange{{Start: vcAt(100), End: vcAt(160)}, {Start: vcAt(220), End: vcAt(280)}}
	wantLifts := []valuecheck.TimeRange{{Start: vcAt(600), End: vcAt(720)}, {Start: vcAt(900), End: vcAt(1020)}}
	for _, s := range k.Siblings {
		if !vcRangesEqual(s.Paused, wantPaused) || !vcRangesEqual(s.Lifts, wantLifts) || s.WindowEdited {
			t.Fatalf("sibling %s context: paused %v lifts %v edited %t", s.ActivityID, s.Paused, s.Lifts, s.WindowEdited)
		}
	}
	// The own window context is the same shape as the siblings'.
	if !vcRangesEqual(k.Paused, wantPaused) || !vcRangesEqual(k.Lifts, wantLifts) {
		t.Fatalf("own context: paused %v lifts %v", k.Paused, k.Lifts)
	}
	h0 := k.Hash()

	step := func(name string, change func(), wantChanged bool) ValueCheckKey {
		t.Helper()
		before := k.Hash()
		change()
		_, next := vcLoad(t, ctx, pool, own, file, false)
		if changed := next.Hash() != before; changed != wantChanged {
			t.Fatalf("%s: hash changed = %t, want %t", name, changed, wantChanged)
		}
		if next.StreamsRev != k.StreamsRev || !next.Start.Equal(k.Start) || !next.End.Equal(k.End) {
			t.Fatalf("%s: own key moved: %+v", name, next)
		}
		k = next
		return next
	}

	step("unchanged sibling", func() {}, false)

	liftA := vskLiftID(t, ctx, pool, sibA, 600)
	step("sibling lift reject", func() {
		if err := db.RejectLiftCandidate(ctx, userID, liftA, sibA); err != nil {
			t.Fatalf("reject: %v", err)
		}
	}, true)
	if got := vskSibling(t, k, sibA).Lifts; !vcRangesEqual(got, wantLifts[1:]) {
		t.Fatalf("lifts after reject = %v", got)
	}

	step("sibling lift restore", func() {
		if _, _, err := db.RestoreLiftCandidate(ctx, userID, liftA); err != nil {
			t.Fatalf("restore: %v", err)
		}
	}, true)
	if k.Hash() != h0 {
		t.Fatalf("restored state does not give the first hash back")
	}

	// A ride of several lifts stays a lift as a whole while one of them is not
	// rejected.
	oneRide := uuid.NewString()
	step("sibling lifts of one ride, one rejected", func() {
		if _, err := pool.Exec(ctx, `UPDATE activity_lift_candidates SET segment_effort_id = $2 WHERE activity_id = $1`, sibA, oneRide); err != nil {
			t.Fatalf("link: %v", err)
		}
		if err := db.RejectLiftCandidate(ctx, userID, liftA, sibA); err != nil {
			t.Fatalf("reject: %v", err)
		}
	}, false)
	step("sibling lifts of one ride, all rejected", func() {
		if err := db.RejectLiftCandidate(ctx, userID, vskLiftID(t, ctx, pool, sibA, 900), sibA); err != nil {
			t.Fatalf("reject: %v", err)
		}
	}, true)
	if got := vskSibling(t, k, sibA).Lifts; len(got) != 0 {
		t.Fatalf("lifts after rejecting the whole ride = %v", got)
	}

	// The check reads every lift that is not rejected; confirming one does
	// not change its input.
	step("sibling lift confirm", func() {
		if err := db.ConfirmLiftCandidate(ctx, userID, vskLiftID(t, ctx, pool, sibB, 900), sibB); err != nil {
			t.Fatalf("confirm: %v", err)
		}
	}, false)

	step("sibling pause added", func() {
		for _, e := range []struct{ s, typ int }{{1500, 1}, {1560, 0}} {
			if _, err := pool.Exec(ctx, `
				INSERT INTO activity_events (activity_id, timestamp, event, event_type)
				VALUES ($1, $2, 0, $3)`, sibB, vcAt(e.s), e.typ); err != nil {
				t.Fatalf("insert event: %v", err)
			}
		}
	}, true)
	if got := vskSibling(t, k, sibB).Paused; !vcRangesEqual(got, append(wantPaused[:2:2], valuecheck.TimeRange{Start: vcAt(1500), End: vcAt(1560)})) {
		t.Fatalf("paused after the new pause = %v", got)
	}

	// A non-timer event is not part of the input.
	step("sibling non-timer event", func() {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_events (activity_id, timestamp, event, event_type)
			VALUES ($1, $2, 9, 1)`, sibB, vcAt(1600)); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}, false)

	step("sibling trim", func() {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_edits (activity_id, user_id, edit_type) VALUES ($1, $2, 'trim')`, sibA, userID); err != nil {
			t.Fatalf("insert edit: %v", err)
		}
	}, true)
	if !vskSibling(t, k, sibA).WindowEdited || vskSibling(t, k, sibB).WindowEdited || k.WindowEdited {
		t.Fatalf("window edited flags: %+v own %t", k.Siblings, k.WindowEdited)
	}

	step("unchanged again", func() {}, false)
}

// vskSiblingsPerSiblingReads summarises the siblings the way the loader did
// before their window context moved into the sibling key query: three
// reads per sibling (loadValueCheckWindowContext).
func vskSiblingsPerSiblingReads(t *testing.T, ctx context.Context, q Querier, keys []ValueCheckSiblingKey) []valuecheck.Sibling {
	t.Helper()
	var out []valuecheck.Sibling
	for _, sk := range keys {
		points, err := loadValueCheckStream(ctx, q, sk.ActivityID, sk.pointCount)
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		if len(points) == 0 {
			continue
		}
		paused, lifts, edited, err := loadValueCheckWindowContext(ctx, q, sk.ActivityID, sk.EndedAt)
		if err != nil {
			t.Fatalf("window context: %v", err)
		}
		sin := valuecheck.Input{
			Points: points, Start: sk.StartedAt, End: sk.EndedAt,
			Paused: paused, Lifts: lifts, WindowEdited: edited,
		}
		file := valuecheck.FileValues{ElevationGainM: sk.FileGainM, ElevationLossM: sk.FileLossM}
		out = append(out, valuecheck.SummariseSibling(sk.ActivityID, sin, sk.RecordingDeviceID, sk.AltitudeIsDEM, file))
	}
	return out
}

// The sibling summaries and the check result from the folded window
// context equal those from the per-sibling reads, with and without pauses
// and lifts.
func TestLoadValueCheckInput_SiblingContextMatchesPerSiblingReads(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	cases := []struct {
		name string
		spec vskSpec
		trim bool
	}{
		{"without pauses and lifts", vskSpec{members: 3, windowS: 1800, streamN: 1800}, false},
		{"with pauses, lifts and a trim", vskSpec{members: 3, windowS: 1800, events: 6, lifts: 2, liftFromS: 600, streamN: 1800}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			userID, ids := vskGroup(t, ctx, pool, c.spec)
			if c.trim {
				if _, err := pool.Exec(ctx, `
					INSERT INTO activity_edits (activity_id, user_id, edit_type) VALUES ($1, $2, 'trim')`, ids[2], userID); err != nil {
					t.Fatalf("insert edit: %v", err)
				}
			}
			for _, file := range []valuecheck.FileValues{
				{DistanceM: new(float64(19800)), ElevationGainM: new(float64(400)), ElevationLossM: new(float64(400)), MovingTimeS: new(float64(1700))},
				{DistanceM: new(float64(8000))},
			} {
				tx := vskReadTx(t, ctx, pool)
				ci, k, err := LoadValueCheckInputTx(ctx, tx, ids[0], file, false)
				if err != nil {
					t.Fatalf("LoadValueCheckInputTx: %v", err)
				}
				if len(ci.Siblings) != 2 {
					t.Fatalf("siblings = %d, want 2", len(ci.Siblings))
				}
				want := vskSiblingsPerSiblingReads(t, ctx, tx, k.Siblings)
				if !reflect.DeepEqual(ci.Siblings, want) {
					t.Fatalf("sibling summaries differ:\n got %+v\nwant %+v", ci.Siblings, want)
				}
				got := valuecheck.Check(ci)
				before := ci
				before.Siblings = want
				if wantRes := valuecheck.Check(before); !reflect.DeepEqual(got, wantRes) {
					t.Fatalf("check result differs:\n got %+v\nwant %+v", got, wantRes)
				}
			}
		})
	}
}

// The key of an activity with four siblings costs the same five statements
// as before the siblings carried their window context (activity, three own
// window reads, one sibling query); a cache miss reads each sibling's
// stream but no longer its window context.
func TestValueCheckKeyTx_StatementBudget(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	_, ids := vskGroup(t, ctx, pool, vskSpec{members: 5, windowS: 600, events: 20, lifts: 5, liftFromS: 100, streamN: 300})

	ctr := &vskCountingTx{Tx: vskReadTx(t, ctx, pool)}
	k, err := ValueCheckKeyTx(ctx, ctr, ids[0], valuecheck.FileValues{}, false)
	if err != nil {
		t.Fatalf("ValueCheckKeyTx: %v", err)
	}
	if len(k.Siblings) != 4 {
		t.Fatalf("siblings = %d, want 4", len(k.Siblings))
	}
	for _, s := range k.Siblings {
		if len(s.Paused) != 10 || len(s.Lifts) != 5 {
			t.Fatalf("sibling %s: %d pauses, %d lifts, want 10 and 5", s.ActivityID, len(s.Paused), len(s.Lifts))
		}
	}
	if len(ctr.sql) != 5 {
		t.Fatalf("ValueCheckKeyTx ran %d statements, want 5: %q", len(ctr.sql), ctr.sql)
	}

	ctr = &vskCountingTx{Tx: vskReadTx(t, ctx, pool)}
	ci, _, err := LoadValueCheckInputTx(ctx, ctr, ids[0], valuecheck.FileValues{}, false)
	if err != nil {
		t.Fatalf("LoadValueCheckInputTx: %v", err)
	}
	if len(ci.Siblings) != 4 {
		t.Fatalf("loaded siblings = %d, want 4", len(ci.Siblings))
	}
	// Own window read plus the sibling key query; nothing per sibling.
	for _, table := range []string{"activity_events", "activity_lift_candidates", "activity_edits"} {
		if n := ctr.touching(table); n != 2 {
			t.Errorf("full load ran %d statements on %s, want 2", n, table)
		}
	}
}
