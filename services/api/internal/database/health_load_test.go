package database

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// loadFixture is an account in Berlin with activities around 2026-06-15.
type loadFixture struct {
	t          *testing.T
	ctx        context.Context
	seed, db   *DB
	user       string
	activities map[string]string // ID to name
}

func newLoadFixture(t *testing.T) *loadFixture {
	t.Helper()
	f := &loadFixture{t: t, seed: &DB{Pool: testdb.Open(t)}, db: strictDB(t), activities: map[string]string{}}
	f.user = insertHealthTestUser(t, f.seed, "Europe/Berlin")
	f.ctx = dbaccount.As(t.Context(), f.user)
	t.Cleanup(func() { f.exec(`DELETE FROM background_jobs WHERE user_id = $1`, f.user) })
	return f
}

func (f *loadFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.seed.Pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *loadFixture) activity(name, start, zone string) string {
	f.t.Helper()
	id := insertHealthTestActivity(f.t, f.seed, f.user, hrvTime(f.t, start))
	f.exec(`UPDATE activities SET timezone = NULLIF($2, '') WHERE id = $1`, id, zone)
	f.activities[id] = name
	return id
}

// queued returns the names of the queued activities and empties the queue.
func (f *loadFixture) queued() []string {
	f.t.Helper()
	rows, err := f.seed.Pool.Query(f.t.Context(), `DELETE FROM activity_derived_recompute_queue WHERE user_id = $1 RETURNING activity_id::text`, f.user)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			f.t.Fatal(err)
		}
		names = append(names, f.activities[id])
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// requests returns the revisions of the recomputes of the whole account.
func (f *loadFixture) requests() []string {
	f.t.Helper()
	var found []string
	if err := f.seed.Pool.QueryRow(f.t.Context(), `SELECT COALESCE(array_agg(run_params->>'revision'), '{}') FROM background_jobs
		WHERE user_id = $1 AND job_type = $2`, f.user, JobTypeLoadRecompute).Scan(&found); err != nil {
		f.t.Fatal(err)
	}
	return found
}

// pulse is a resting pulse of a day. Zero leaves a value out.
type pulse struct {
	source      string
	daily, mean int
	state       string
	provisional bool
}

func (p pulse) record(user, day string) *model.HealthDailySummary {
	s := &model.HealthDailySummary{UserID: user, CalendarDate: day, SourceType: p.source, TotalSteps: new(1000), Origin: model.HealthOrigin{ExportState: p.state}}
	if p.daily != 0 {
		s.RestingHeartRate = &p.daily
	}
	if p.mean != 0 {
		s.RestingHeartRate7dAvg = &p.mean
	}
	if p.provisional {
		s.Origin.Provisional = []string{"resting_heart_rate", "resting_heart_rate_7d_avg"}
	}
	return s
}

// Each step is a write for the same past day.
func TestRestingPulseQueuesTheLoadOfItsDay(t *testing.T) {
	const day = "2026-06-15"
	type step struct {
		name   string
		pulse  pulse
		queues bool
	}
	for name, steps := range map[string][]step{
		"platform": {
			{"first value, still provisional", pulse{"garmin", 50, 0, "2026-06-15T20:00:00", true}, true},
			{"the same again", pulse{"garmin", 50, 0, "2026-06-15T20:00:00", true}, false},
			{"final with the same value", pulse{"garmin", 50, 0, "2026-06-16", false}, false},
			{"final and read again", pulse{"garmin", 50, 0, "2026-06-17T08:00:00", false}, false},
			{"corrected", pulse{"garmin", 48, 0, "2026-06-18T08:00:00", false}, true},
			{"an older state", pulse{"garmin", 50, 0, "2026-06-16", false}, false},
			{"a device file", pulse{"garmin_fit", 61, 0, "", false}, false},
			{"no pulse", pulse{"garmin", 0, 0, "2026-06-19", false}, false},
			{"a mean that is not read", pulse{"garmin", 0, 52, "2026-06-19", false}, false},
			{"confirmed by a person", pulse{"manual_override", 45, 0, "", false}, true},
			{"confirmed again", pulse{"manual_override", 45, 0, "", false}, false},
			{"lost to the confirmed one", pulse{"garmin", 47, 0, "2026-06-20", false}, false},
		},
		"device, then platform": {
			{"device", pulse{"garmin_fit", 52, 0, "", false}, true},
			{"provisional", pulse{"garmin", 50, 0, "2026-06-15", true}, false},
			{"final with the value of the device", pulse{"garmin", 52, 0, "2026-06-16", false}, false},
			{"final with another value", pulse{"garmin", 51, 0, "2026-06-17", false}, true},
		},
		"only a mean": {
			{"mean", pulse{"garmin", 0, 55, "2026-06-16", false}, true},
			{"another mean", pulse{"garmin", 0, 54, "2026-06-17", false}, true},
			{"daily value with the number of the mean", pulse{"garmin", 54, 0, "2026-06-18", false}, true},
			{"mean behind the daily value", pulse{"garmin", 0, 60, "2026-06-19", false}, false},
		},
		"entry by hand": {
			{"first", pulse{"manual", 58, 0, "", false}, true},
			{"other value", pulse{"manual", 57, 0, "", false}, true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLoadFixture(t)
			f.activity("noon", "2026-06-15T10:00:00Z", "")
			f.activity("after midnight in Berlin", "2026-06-14T22:30:00Z", "")
			f.activity("evening in New York", "2026-06-16T02:00:00Z", "America/New_York")
			f.activity("unknown zone", "2026-06-15T09:00:00Z", "Nowhere/Town")
			f.activity("next day in Tokyo", "2026-06-15T16:00:00Z", "Asia/Tokyo")
			f.activity("day before", "2026-06-14T12:00:00Z", "")
			ofDay := []string{"after midnight in Berlin", "evening in New York", "noon", "unknown zone"}
			for _, s := range steps {
				if err := f.db.UpsertHealthDailySummary(f.ctx, s.pulse.record(f.user, day)); err != nil {
					t.Fatalf("%s: %v", s.name, err)
				}
				var want []string
				if s.queues {
					want = ofDay
				}
				if got := f.queued(); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: queued %q, want %q", s.name, got, want)
				}
			}
			if got := f.requests(); len(got) != 0 {
				t.Errorf("the whole account is recomputed: %q", got)
			}
		})
	}
}

// A value stored before sources were recorded counts like any other.
func TestRestingPulseWithoutARecordedSource(t *testing.T) {
	f := newLoadFixture(t)
	f.activity("noon", "2026-06-15T10:00:00Z", "")
	f.exec(`INSERT INTO health_daily_summary(user_id, calendar_date, source_type, resting_heart_rate) VALUES($1, '2026-06-15', 'garmin', 50)`, f.user)
	for _, daily := range []int{50, 51} {
		if err := f.db.UpsertHealthDailySummary(f.ctx, pulse{source: "garmin", daily: daily, state: "2026-06-16"}.record(f.user, "2026-06-15")); err != nil {
			t.Fatal(err)
		}
		if got := f.queued(); (len(got) == 1) != (daily == 51) {
			t.Errorf("%d: queued %q", daily, got)
		}
	}
}

// The load of the running day follows every change like that of any other day,
// whatever its source, and its end changes nothing.
func TestRestingPulseOfTheRunningDay(t *testing.T) {
	for _, zone := range []string{"Pacific/Kiritimati", "Etc/GMT+12"} {
		f := newLoadFixture(t)
		f.exec(`UPDATE users SET timezone = $2 WHERE id = $1`, f.user, zone)
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().In(loc)
		noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, loc)
		f.activity("today", noon.Format(time.RFC3339), "")
		f.activity("yesterday", noon.AddDate(0, 0, -1).Format(time.RFC3339), "")
		today, tomorrow := noon.Format(time.DateOnly), noon.AddDate(0, 0, 1).Format(time.DateOnly)
		write := func(p pulse) {
			t.Helper()
			if err := f.db.UpsertHealthDailySummary(f.ctx, p.record(f.user, today)); err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range []struct {
			name   string
			pulse  pulse
			queues bool
		}{
			{"platform", pulse{"garmin", 50, 0, today + "T09:00:00", true}, true},
			{"device", pulse{"garmin_fit", 52, 0, "", false}, true},
			{"device again", pulse{"garmin_fit", 52, 0, "", false}, false},
			{"over with the same value", pulse{"garmin", 52, 0, tomorrow + "T08:00:00", false}, false},
			{"by hand", pulse{"manual_override", 47, 0, "", false}, true},
			{"platform behind it", pulse{"garmin", 51, 0, tomorrow + "T09:00:00", false}, false},
		} {
			write(s.pulse)
			var want []string
			if s.queues {
				want = []string{"today"}
			}
			if got := f.queued(); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: queued %q, want %q", zone, s.name, got, want)
			}
		}
		// Several changes are one recompute.
		for daily := 41; daily < 45; daily++ {
			write(pulse{source: "manual_override", daily: daily})
		}
		if got := f.queued(); !reflect.DeepEqual(got, []string{"today"}) {
			t.Errorf("%s: queued %q after several changes", zone, got)
		}
	}
}

// A run over many days recomputes the account once instead of each activity.
func TestCollectedLoadChanges(t *testing.T) {
	f := newLoadFixture(t)
	f.activity("noon", "2026-06-15T10:00:00Z", "")
	days := []string{"2026-06-13", "2026-06-14", "2026-06-15"}
	run := func(daily int, fail error) {
		t.Helper()
		var first []string
		err := f.db.CollectLoadChanges(f.ctx, f.user, func(ctx context.Context) error {
			for _, day := range days {
				if err := f.db.UpsertHealthDailySummary(ctx, pulse{source: "garmin", daily: daily, state: "2026-06-20"}.record(f.user, day)); err != nil {
					return err
				}
				if first == nil {
					first = f.requests()
				} else if now := f.requests(); !reflect.DeepEqual(now, first) {
					t.Errorf("another request with every day: %q, %q", first, now)
				}
			}
			return fail
		})
		if !errors.Is(err, fail) {
			t.Fatalf("error = %v, want %v", err, fail)
		}
	}
	run(50, nil)
	if got := f.requests(); len(got) != 1 || f.queued() != nil {
		t.Fatalf("requests %q, want one and no single activities", got)
	}
	f.exec(`DELETE FROM background_jobs WHERE user_id = $1`, f.user)
	run(50, nil)
	if got := f.requests(); len(got) != 0 {
		t.Errorf("nothing changed, but requests %q", got)
	}
	run(51, errors.New("import stopped"))
	if got := f.requests(); len(got) != 1 {
		t.Errorf("requests after a stopped import: %q, want one", got)
	}
}

// The removal of an account locks its activities and then the account.
func TestRestingPulseWaitsForAnAccountRemoval(t *testing.T) {
	f := newLoadFixture(t)
	id := f.activity("noon", "2026-06-15T10:00:00Z", "")
	tx, err := f.seed.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // committed below
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- f.db.UpsertHealthDailySummary(f.ctx, pulse{source: "garmin_fit", daily: 50}.record(f.user, "2026-06-15"))
	}()
	pid := int32(tx.Conn().PgConn().PID())
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var blocked bool
		if err := f.seed.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write did not wait for the activity")
		}
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout = '5s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, f.user); err != nil {
		t.Fatalf("the waiting write holds the account: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := f.queued(); !reflect.DeepEqual(got, []string{"noon"}) {
		t.Errorf("queued %q", got)
	}
}
