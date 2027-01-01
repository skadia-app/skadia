package database

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// deletedFixture deletes through the program's connections. owner prepares and
// inspects.
type deletedFixture struct {
	*DB
	t     *testing.T
	owner *pgxpool.Pool
}

func withDeletedRecordings(t *testing.T, run func(t *testing.T, f deletedFixture)) {
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			pool, sw := strict.OpenProbe(t, mode, nil)
			run(t, deletedFixture{DB: &DB{Pool: pool, Accounts: sw}, t: t, owner: testdb.Open(t)})
		})
	}
}

func (f deletedFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f deletedFixture) account() string {
	f.t.Helper()
	return vcUser(f.t, f.t.Context(), f.owner)
}

var deletedDay = time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)

// recording is an activity of 30 minutes that begins at hour. An empty hash and
// the ID 0 are stored as missing.
func (f deletedFixture) recording(user, parent, hash string, garminID int64, hour int) string {
	f.t.Helper()
	id, start := uuid.NewString(), deletedDay.Add(time.Duration(hour)*time.Hour)
	f.exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, file_hash, garmin_activity_id, started_at, ended_at, elapsed_time_s)
		VALUES ($1, $2, NULLIF($3, '')::uuid, 'cycling', NULLIF($4, ''), NULLIF($5, 0::bigint), $6, $7, 1800)`,
		id, user, parent, hash, garminID, start, start.Add(30*time.Minute))
	return id
}

func (f deletedFixture) remove(user string, ids ...string) {
	f.t.Helper()
	if n, err := f.DeleteActivities(dbaccount.As(f.t.Context(), user), user, ids); err != nil || n != int64(len(ids)) {
		f.t.Fatalf("deleted %d of %d: %v", n, len(ids), err)
	}
}

// want compares the marks of the account: hashes, IDs as "#id" and times as
// "start-end".
func (f deletedFixture) want(step, user string, marks ...string) {
	f.t.Helper()
	rows, err := f.owner.Query(f.t.Context(), `SELECT COALESCE(file_hash, '#' || garmin_activity_id,
			to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI') || '-' || to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI'))
		FROM deleted_recordings WHERE user_id = $1`, user)
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(marks)
	if !slices.Equal(got, marks) {
		f.t.Errorf("%s: remembered %q, want %q", step, got, marks)
	}
}

func TestDeletedRecordingsAreRemembered(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for _, tc := range []struct {
			name   string
			remove func(user string) []string
			want   []string
		}{
			{"everything known", func(u string) []string { return []string{f.recording(u, "", "a", 11, 0)} },
				[]string{"a", "#11", "08:00-08:30"}},
			{"without an ID", func(u string) []string { return []string{f.recording(u, "", "a", 0, 0)} },
				[]string{"a", "08:00-08:30"}},
			{"without a file", func(u string) []string { return []string{f.recording(u, "", "", 11, 0)} },
				[]string{"#11"}},
			{"entered by hand", func(u string) []string { return []string{f.recording(u, "", "", 0, 0)} }, nil},
			{"several", func(u string) []string {
				return []string{f.recording(u, "", "a", 11, 0), f.recording(u, "", "b", 0, 1)}
			}, []string{"a", "#11", "08:00-08:30", "b", "09:00-09:30"}},
			{"multisport activity with its legs", func(u string) []string {
				whole := f.recording(u, "", "a", 11, 0)
				return []string{whole, f.recording(u, whole, "b", 0, 1)}
			}, []string{"a", "#11", "08:00-08:30", "b", "09:00-09:30"}},
			{"multisport activity without its legs", func(u string) []string {
				whole := f.recording(u, "", "a", 11, 0)
				f.recording(u, whole, "b", 0, 1)
				return []string{whole}
			}, []string{"a", "#11", "08:00-08:30"}},
			{"one leg", func(u string) []string {
				return []string{f.recording(u, f.recording(u, "", "a", 11, 0), "b", 0, 1)}
			}, []string{"b", "09:00-09:30"}},
			{"end from the elapsed time", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				f.exec(`UPDATE activities SET ended_at = NULL WHERE id = $1`, id)
				return []string{id}
			}, []string{"a", "08:00-08:30"}},
			{"unknown end", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				f.exec(`UPDATE activities SET ended_at = NULL, elapsed_time_s = NULL WHERE id = $1`, id)
				return []string{id}
			}, []string{"a"}},
			// Old rows can repeat the start as end although they have a duration.
			{"end repeats the start", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				f.exec(`UPDATE activities SET ended_at = started_at WHERE id = $1`, id)
				return []string{id}
			}, []string{"a", "08:00-08:30"}},
			{"trimmed", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				if err := (&DB{Pool: f.owner}).InsertStreams(t.Context(), id, []model.StreamPoint{
					{Time: deletedDay.Add(-10 * time.Minute), HeartRate: new(int16(120))},
					{Time: deletedDay.Add(time.Hour), HeartRate: new(int16(130))},
				}); err != nil {
					t.Fatal(err)
				}
				f.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}')`, id, u, editor.AuditEditTrim)
				return []string{id}
			}, []string{"a", "07:50-09:00"}},
			{"trimmed, with the stored range of the points", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				if err := InitNewActivityStreamTimeRangeTx(t.Context(), f.owner, id); err != nil {
					t.Fatal(err)
				}
				if err := (&DB{Pool: f.owner}).InsertStreams(t.Context(), id, []model.StreamPoint{
					{Time: deletedDay.Add(-10 * time.Minute), HeartRate: new(int16(120))},
					{Time: deletedDay.Add(time.Hour), HeartRate: new(int16(130))},
				}); err != nil {
					t.Fatal(err)
				}
				f.wantStreamRange(id, true)
				f.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}')`, id, u, editor.AuditEditTrim)
				return []string{id}
			}, []string{"a", "07:50-09:00"}},
			{"trimmed without points", func(u string) []string {
				id := f.recording(u, "", "a", 0, 0)
				f.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}')`, id, u, editor.AuditEditTrim)
				return []string{id}
			}, []string{"a"}},
		} {
			user := f.account()
			f.remove(user, tc.remove(user)...)
			f.want(tc.name, user, tc.want...)
		}
	})
}

// Every mark stays on its own when a file and an ID come back in another
// combination, and a repeated one keeps the newest time.
func TestDeletedRecordingsKeepEveryMark(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		deletedAt := func() (at time.Time) {
			t.Helper()
			if err := f.owner.QueryRow(t.Context(), `SELECT deleted_at FROM deleted_recordings WHERE user_id = $1 AND file_hash = 'a'`, user).Scan(&at); err != nil {
				t.Fatal(err)
			}
			return at
		}
		f.remove(user, f.recording(user, "", "a", 11, 0))
		first := deletedAt()
		f.remove(user, f.recording(user, "", "b", 12, 0))
		f.remove(user, f.recording(user, "", "a", 12, 0))
		f.want("swapped", user, "a", "b", "#11", "#12", "08:00-08:30")
		if again := deletedAt(); !again.After(first) {
			t.Errorf("deleted again at %v, remembered %v", first, again)
		}
		later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		f.exec(`UPDATE deleted_recordings SET deleted_at = $2 WHERE user_id = $1`, user, later)
		f.remove(user, f.recording(user, "", "a", 0, 0))
		if got := deletedAt(); !got.Equal(later) {
			t.Errorf("the time went back from %v to %v", later, got)
		}
	})
}

func TestDeletedRecordingsBelongToTheirAccount(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		first, second := f.account(), f.account()
		mine, theirs := f.recording(first, "", "a", 11, 0), f.recording(second, "", "a", 11, 0)
		if n, err := f.DeleteActivities(dbaccount.As(t.Context(), first), first, []string{mine, theirs}); err != nil || n != 1 {
			t.Fatalf("deleted %d: %v", n, err)
		}
		f.want("own", first, "a", "#11", "08:00-08:30")
		f.want("not deleted", second)
		f.remove(second, theirs)
		f.want("both", second, "a", "#11", "08:00-08:30")
		if !f.Accounts.Enabled() {
			return
		}
		// Without a filter, the binding alone keeps the accounts apart.
		var visible int
		if err := f.Pool.QueryRow(dbaccount.As(t.Context(), first), `SELECT count(*) FROM deleted_recordings`).Scan(&visible); err != nil || visible != 3 {
			t.Errorf("visible marks = %d (%v), want the 3 of the account", visible, err)
		}
	})
}

// Neither half happens without the other.
func TestDeletionAndMarksShareOneTransaction(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		ctx := dbaccount.As(t.Context(), user)
		id := f.recording(user, "", "a", 11, 0)
		left := func(step string) {
			t.Helper()
			var activities int
			if err := f.owner.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE id = $1`, id).Scan(&activities); err != nil || activities != 1 {
				t.Errorf("%s: activities = %d (%v), want 1", step, activities, err)
			}
			f.want(step, user)
		}

		abort := errors.New("abort")
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			if _, err := deleteActivitiesTx(ctx, tx, user, []string{id}, nil); err != nil {
				t.Error(err)
			}
			return abort
		}); !errors.Is(err, abort) {
			t.Fatal(err)
		}
		left("deletion aborted")

		// A mark that the table refuses.
		refused := recordingMarks{starts: []time.Time{deletedDay}, ends: []time.Time{deletedDay.Add(-time.Hour)}}
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			if _, err := deleteActivitiesTx(ctx, tx, user, []string{id}, nil); err != nil {
				t.Error(err)
			}
			return rememberDeletedRecordingsTx(ctx, tx, user, refused)
		}); err == nil {
			t.Fatal("stored a time that ends before it begins")
		}
		left("mark refused")
	})
}

// Deletions that share activities, or only marks, finish without a deadlock.
func TestConcurrentDeletionsRememberOnce(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for _, tc := range []struct {
			name    string
			batches func(user string) [][]string
			want    []string
		}{
			{"same activities", func(u string) [][]string {
				a, b := f.recording(u, "", "a", 11, 0), f.recording(u, "", "b", 12, 1)
				return [][]string{{a, b}, {b, a}}
			}, []string{"a", "#11", "08:00-08:30", "b", "#12", "09:00-09:30"}},
			// Files and Garmin IDs are unique among the activities of an account,
			// but two devices can record at the same time.
			{"same times", func(u string) [][]string {
				return [][]string{
					{f.recording(u, "", "a", 0, 0), f.recording(u, "", "b", 0, 1)},
					{f.recording(u, "", "c", 0, 1), f.recording(u, "", "d", 0, 0)},
				}
			}, []string{"a", "b", "c", "d", "08:00-08:30", "09:00-09:30"}},
			{"marks already stored", func(u string) [][]string {
				f.remove(u, f.recording(u, "", "a", 11, 0), f.recording(u, "", "b", 12, 1))
				return [][]string{
					{f.recording(u, "", "a", 11, 0), f.recording(u, "", "c", 0, 1)},
					{f.recording(u, "", "b", 12, 1), f.recording(u, "", "d", 0, 0)},
				}
			}, []string{"a", "b", "c", "d", "#11", "#12", "08:00-08:30", "09:00-09:30"}},
		} {
			for range 10 {
				user := f.account()
				var wg sync.WaitGroup
				start := make(chan struct{})
				for _, ids := range tc.batches(user) {
					wg.Go(func() {
						<-start
						// One attempt, so that a deadlock is not retried away.
						ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), 20*time.Second)
						defer cancel()
						if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
							_, err := deleteActivitiesTx(ctx, tx, user, ids, nil)
							return err
						}); err != nil {
							t.Errorf("%s: %v", tc.name, err)
						}
					})
				}
				close(start)
				wg.Wait()
				f.want(tc.name, user, tc.want...)
			}
		}
	})
}
