package database

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f deletedFixture) connect(user string, since time.Time) *GarminConnection {
	f.t.Helper()
	ctx := dbaccount.As(f.t.Context(), user)
	if err := f.CreateGarminConnection(ctx, user, GarminConnection{EncryptedKey: "sealed", Since: since}, false); err != nil {
		f.t.Fatal(err)
	}
	c, err := f.GetGarminConnection(ctx, user)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// wantStreamRange checks that the stored time range of the points is usable, so
// that a test covers the way it means to.
func (f deletedFixture) wantStreamRange(id string, want bool) {
	f.t.Helper()
	var valid bool
	if err := f.owner.QueryRow(f.t.Context(), `SELECT COALESCE(stream_time_rev = streams_rev, false) AND stream_time_min IS NOT NULL
		FROM activities WHERE id = $1`, id).Scan(&valid); err != nil || valid != want {
		f.t.Fatalf("stored time range valid: %v (%v), want %v", valid, err, want)
	}
}

// entries returns what is stored about Garmin's list, as "id activity" or
// "id wanted".
func (f deletedFixture) entries(user string) []string {
	f.t.Helper()
	rows, err := f.owner.Query(f.t.Context(), `SELECT concat_ws(' ', garmin_activity_id, activity_id, CASE WHEN wanted_since IS NOT NULL THEN 'wanted' END)
		FROM garmin_entries WHERE user_id = $1 ORDER BY garmin_activity_id`, user)
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f deletedFixture) wantEntries(step, user string, want ...string) {
	f.t.Helper()
	if got := f.entries(user); !slices.Equal(got, want) {
		f.t.Errorf("%s: entries %q, want %q", step, got, want)
	}
}

var garminDay = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

func TestGarminConnectionSettings(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		ctx := dbaccount.As(t.Context(), user)
		if _, err := f.GetGarminConnection(ctx, user); !errors.Is(err, ErrGarminNotConnected) {
			t.Errorf("without a connection: %v", err)
		}
		first := f.connect(user, garminDay)
		if first.Confirmed || first.Paused || first.IntervalMinutes != 60 || !first.Since.Equal(garminDay) || first.EarlierSince != nil {
			t.Errorf("new connection: %+v", first)
		}
		if err := f.CreateGarminConnection(ctx, user, GarminConnection{EncryptedKey: "other", Since: garminDay}, false); !errors.Is(err, ErrGarminConnected) {
			t.Errorf("second connection: %v", err)
		}
		f.connect(other, garminDay)

		change := func(day time.Time) *GarminConnection {
			t.Helper()
			c, err := f.UpdateGarminConnection(ctx, user, func(c *GarminConnection) error { c.ChangeSince(day); return nil })
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		earlier, later := garminDay.AddDate(0, -1, 0), garminDay.AddDate(0, 1, 0)
		if c := change(earlier); !c.Since.Equal(earlier) || c.EarlierSince != nil {
			t.Errorf("earlier before the first selection: %+v", c)
		}
		if c, err := f.ConfirmGarminSelection(ctx, user, first.ID, earlier, nil, nil); err != nil || !c.Confirmed {
			t.Errorf("confirmed: %+v, %v", c, err)
		}
		if c := change(time.Time{}); !c.Since.Equal(earlier) || !c.ListedSince().IsZero() || !c.Confirmed {
			t.Errorf("all after the selection: %+v", c)
		}
		if _, err := f.ConfirmGarminSelection(ctx, user, first.ID, earlier, nil, []int64{1}); !errors.Is(err, ErrGarminOutdated) {
			t.Errorf("selection for the period before: %v", err)
		}
		f.wantEntries("selection for the period before", user)
		if c := change(later); !c.Since.Equal(later) || c.EarlierSince != nil {
			t.Errorf("later drops the wish: %+v", c)
		}
		change(time.Time{})
		if c, err := f.ConfirmGarminSelection(ctx, user, first.ID, time.Time{}, nil, nil); err != nil || !c.Since.IsZero() || c.EarlierSince != nil {
			t.Errorf("all confirmed: %+v, %v", c, err)
		}

		for _, step := range []struct {
			connection string
			stated     time.Duration
		}{{first.ID, time.Hour}, {first.ID, time.Minute}, {"00000000-0000-4000-8000-000000000001", 2 * time.Hour}} {
			if until, err := f.ThrottleGarmin(ctx, user, step.connection, step.stated); err != nil || time.Until(until) < step.stated-time.Minute {
				t.Fatalf("throttled until %v, %v", until, err)
			}
		}
		if c, err := f.GetGarminConnection(ctx, user); err != nil || c.ThrottledUntil == nil || (time.Until(*c.ThrottledUntil)-time.Hour).Abs() > time.Minute {
			t.Errorf("throttled: %+v, %v, want for an hour", c, err)
		}

		// Another connection is not the one that the list was read for.
		if err := f.DeleteGarminConnection(ctx, user); err != nil {
			t.Fatal(err)
		}
		again := f.connect(user, time.Time{})
		if again.ID == first.ID || again.ThrottledUntil != nil {
			t.Errorf("connected again: %+v", again)
		}
		if _, err := f.SaveGarminFindings(ctx, user, GarminFindings{ConnectionID: first.ID}); !errors.Is(err, ErrGarminOutdated) {
			t.Errorf("findings for the connection before: %v", err)
		}
		if _, err := f.GetGarminConnection(dbaccount.As(t.Context(), other), other); err != nil {
			t.Errorf("connection of the other account: %v", err)
		}
	})
}

func TestGarminFindingsAndSelection(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		ctx := dbaccount.As(t.Context(), user)
		c := f.connect(user, garminDay)
		kept, gone := f.recording(user, "", "a", 0, 0), f.recording(user, "", "b", 0, 1)
		f.remove(user, gone)

		// The activity of 12 was deleted after the list was compared.
		found, err := f.SaveGarminFindings(ctx, user, GarminFindings{
			ConnectionID: c.ID, Since: garminDay, OwnerID: new(int64(5)),
			Linked: map[int64]string{11: kept, 12: gone}, Deleted: []int64{13}, Counts: GarminCounts{Missing: 1},
		})
		if err != nil || found.OwnerID == nil || *found.OwnerID != 5 || found.Confirmed {
			t.Fatalf("findings: %+v, %v", found, err)
		}
		f.wantEntries("findings", user, "11 "+kept)
		f.want("findings", user, "b", "09:00-09:30", "#12", "#13")

		// The last decision about an entry counts.
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, []int64{21, 22}, []int64{13}); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("selection", user, "11 "+kept, "13 wanted")
		f.want("selection", user, "b", "09:00-09:30", "#12", "#21", "#22")
		if c, err = f.SaveGarminFindings(ctx, user, GarminFindings{ConnectionID: c.ID, Since: garminDay, OwnerID: new(int64(6)), Deleted: []int64{13}}); err != nil || *c.OwnerID != 5 {
			t.Fatalf("wanted meanwhile: %+v, %v", c, err)
		}
		f.wantEntries("wanted meanwhile", user, "11 "+kept, "13 wanted")
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, []int64{13}, []int64{21}); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("decided the other way", user, "11 "+kept, "21 wanted")
		f.want("decided the other way", user, "b", "09:00-09:30", "#12", "#13", "#22")

		// Links and deletions outlive the connection, wishes do not.
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, nil, []int64{11}); err != nil {
			t.Fatal(err)
		}
		if err := f.DeleteGarminConnection(ctx, user); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("disconnected", user, "11 "+kept)
		f.want("disconnected", user, "b", "09:00-09:30", "#12", "#13", "#22")

		// Deleting the activity turns its entry into a remembered deletion.
		f.remove(user, kept)
		f.wantEntries("deleted", user)
		f.want("deleted", user, "a", "b", "08:00-08:30", "09:00-09:30", "#11", "#12", "#13", "#22")
	})
}

// A wish ends when an activity with this ID is deleted.
func TestDeletionEndsGarminWish(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		for _, u := range []string{user, other} {
			c := f.connect(u, garminDay)
			if _, err := f.ConfirmGarminSelection(dbaccount.As(t.Context(), u), u, c.ID, garminDay, nil, []int64{11}); err != nil {
				t.Fatal(err)
			}
		}
		f.remove(user, f.recording(user, "", "a", 11, 0))
		f.wantEntries("deleted", user)
		f.want("deleted", user, "a", "#11", "08:00-08:30")
		f.wantEntries("other account", other, "11 wanted")
	})
}

// A selection can be older than the activity of an entry.
func TestGarminSelectionKeepsPresentEntries(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		ctx := dbaccount.As(t.Context(), user)
		c := f.connect(user, garminDay)
		linked, unfinished := f.recording(user, "", "a", 0, 0), f.recording(user, "", "b", 12, 1)
		f.recording(user, "", "c", 13, 2)
		f.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE id = $1`, unfinished)
		if _, err := f.SaveGarminFindings(ctx, user, GarminFindings{ConnectionID: c.ID, Since: garminDay, Linked: map[int64]string{11: linked}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, []int64{11, 12, 13}, nil); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("left out", user, "11 "+linked)
		f.want("left out", user, "#12")
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, nil, []int64{11, 12, 13}); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("chosen", user, "11 "+linked, "12 wanted")
		f.want("chosen", user)
	})
}

// Deleting an activity that nothing but its times connects with a wanted entry
// is the later decision, also while a comparison runs.
func TestGarminWishEndsWithDeletedActivity(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		ctx := dbaccount.As(t.Context(), user)
		c := f.connect(user, garminDay)
		wish := func(ids ...int64) {
			t.Helper()
			if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, nil, ids); err != nil {
				t.Fatal(err)
			}
		}
		wish(11, 12, 13)
		known, err := f.GetGarminKnown(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		gone := f.recording(user, "", "a", 0, 0)
		f.remove(user, gone)
		wish(13) // chosen again after the comparison has read
		if _, err := f.SaveGarminFindings(ctx, user, GarminFindings{
			ConnectionID: c.ID, Since: garminDay, Linked: map[int64]string{11: gone}, Deleted: []int64{12, 13}, Wanted: known.Wanted,
		}); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("compared", user, "13 wanted")
		f.want("compared", user, "a", "08:00-08:30", "#11", "#12")
	})
}

// Undoing a merge deletes its result, but none of the recordings.
func TestRevertedFusionKeepsGarminEntriesUnskipped(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		ctx := dbaccount.As(t.Context(), user)
		c := f.connect(user, garminDay)
		result, source := f.recording(user, "", "", 0, 0), f.recording(user, "", "a", 11, 0)
		if _, err := f.SaveGarminFindings(ctx, user, GarminFindings{ConnectionID: c.ID, Since: garminDay, Linked: map[int64]string{12: result, 13: source}}); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			_, err := DeleteRevertedFusionTx(ctx, tx, user, result, []string{source})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		f.wantEntries("undone", user, "13 "+source)
		f.want("undone", user)
	})
}

func TestGetGarminKnown(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		ctx := dbaccount.As(t.Context(), user)
		c := f.connect(user, garminDay)
		at := func(minutes int) time.Time { return deletedDay.Add(time.Duration(minutes) * time.Minute) }

		whole := f.recording(user, "", "whole", 11, 0)
		noFile := f.recording(user, "", "", 0, 1)
		pending, waiting := f.recording(user, "", "pending", 12, 2), f.recording(user, "", "waiting", 0, 3)
		f.exec(`UPDATE activities SET import_pending_hash = CASE id WHEN $1 THEN file_hash ELSE 'another file' END WHERE id IN ($1, $2)`, pending, waiting)
		trimmed, stale := f.recording(user, "", "trimmed", 0, 4), f.recording(user, "", "stale", 0, 5)
		// The stored range of the points is valid for one and missing for the other.
		if err := InitNewActivityStreamTimeRangeTx(t.Context(), f.owner, trimmed); err != nil {
			t.Fatal(err)
		}
		for id, hour := range map[string]int{trimmed: 4, stale: 5} {
			if err := (&DB{Pool: f.owner}).InsertStreams(t.Context(), id, []model.StreamPoint{
				{Time: at(hour*60 - 10), HeartRate: new(int16(120))}, {Time: at(hour*60 + 40), HeartRate: new(int16(130))},
			}); err != nil {
				t.Fatal(err)
			}
			f.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}')`, id, user, editor.AuditEditTrim)
		}
		f.exec(`UPDATE activities SET stream_time_rev = NULL WHERE id = $1`, stale)
		f.wantStreamRange(trimmed, true)
		f.wantStreamRange(stale, false)
		f.recording(other, "", "foreign", 99, 0)
		f.remove(user, f.recording(user, "", "gone", 13, 6))
		if _, err := f.SaveGarminFindings(ctx, user, GarminFindings{ConnectionID: c.ID, Since: garminDay, Linked: map[int64]string{21: noFile}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, []int64{22}, []int64{23}); err != nil {
			t.Fatal(err)
		}

		known, err := f.GetGarminKnown(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]StoredRecording{
			whole:   {GarminID: 11, Start: at(0), End: at(30)},
			noFile:  {},
			pending: {GarminID: 12, Unfinished: true, Start: at(120), End: at(150)},
			waiting: {Start: at(180), End: at(210)},
			trimmed: {Start: at(230), End: at(280)},
			stale:   {Start: at(290), End: at(340)},
		}
		for _, r := range known.Recordings {
			w, ok := want[r.ActivityID]
			delete(want, r.ActivityID)
			if !ok || r.GarminID != w.GarminID || r.Unfinished != w.Unfinished || !r.Start.Equal(w.Start) || !r.End.Equal(w.End) {
				t.Errorf("got %+v, want %+v", r, w)
			}
		}
		if len(want) > 0 {
			t.Errorf("not listed: %v", want)
		}
		if !maps.Equal(known.Linked, map[int64]string{21: noFile}) || len(known.Wanted) != 1 || time.Since(known.Wanted[23]).Abs() > time.Hour {
			t.Errorf("linked %v, wanted %v", known.Linked, known.Wanted)
		}
		if !maps.Equal(known.Deleted, map[int64]bool{13: true, 22: true}) || len(known.DeletedTimes) != 1 || !known.DeletedTimes[0].Start.Equal(at(360)) || time.Since(known.DeletedTimes[0].DeletedAt).Abs() > time.Hour {
			t.Errorf("deleted %v and %v", known.Deleted, known.DeletedTimes)
		}
	})
}

// Whatever comes first, a deleted activity ends as deleted, and no one waits
// for ever.
func TestGarminDecisionsDuringDeletion(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for round := range 15 {
			user := f.account()
			c := f.connect(user, garminDay)
			ids, linked := make([]string, 6), map[int64]string{}
			for i := range ids {
				// The later ones have the Garmin ID themselves.
				garminID := int64(0)
				if i >= 3 {
					garminID = int64(50 + i)
				}
				ids[i] = f.recording(user, "", "hash "+strconv.Itoa(i), garminID, i)
				linked[int64(20-i)] = ids[i]
			}
			// Unfinished ones do not count as present, so only the lock on the
			// connection keeps their deletion and the selection apart.
			f.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE id = ANY($1)`, ids[4:])
			findings := GarminFindings{ConnectionID: c.ID, Since: garminDay, Linked: linked, Deleted: []int64{7, 3}}
			if round%2 == 0 { // the entries are there already
				if _, err := f.SaveGarminFindings(dbaccount.As(t.Context(), user), user, findings); err != nil {
					t.Fatal(err)
				}
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			for _, act := range []func(context.Context) error{
				func(ctx context.Context) error {
					return pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
						_, err := deleteActivitiesTx(ctx, tx, user, ids, nil)
						return err
					})
				},
				func(ctx context.Context) error {
					_, err := f.SaveGarminFindings(ctx, user, findings)
					return err
				},
				func(ctx context.Context) error {
					_, err := f.ConfirmGarminSelection(ctx, user, c.ID, garminDay, []int64{18, 3, 53, 30}, []int64{7, 54, 40, 55})
					return err
				},
			} {
				wg.Go(func() {
					<-start
					ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), 20*time.Second)
					defer cancel()
					if err := act(ctx); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			wg.Wait()
			// These are deleted or wanted, depending on what came last, but not both.
			known, err := f.GetGarminKnown(dbaccount.As(t.Context(), user), user)
			if err != nil {
				t.Fatal(err)
			}
			wanted := func(id int64) bool { return !known.Wanted[id].IsZero() }
			if len(known.Linked) > 0 || !wanted(40) || wanted(7) == known.Deleted[7] || wanted(54) == known.Deleted[54] || wanted(55) == known.Deleted[55] {
				t.Errorf("linked %v, wanted %v, deleted %v", known.Linked, known.Wanted, known.Deleted)
			}
			for _, id := range []int64{3, 15, 16, 17, 18, 19, 20, 30, 53} {
				if !known.Deleted[id] || wanted(id) {
					t.Errorf("%d: deleted %v, wanted %v", id, known.Deleted[id], wanted(id))
				}
			}
		}
	})
}

// Without a condition on the account, the database shows it only its own rows.
func TestGarminTablesBelongToTheirAccount(t *testing.T) {
	pool, sw := strict.Open(t)
	f := deletedFixture{DB: &DB{Pool: pool, Accounts: sw}, t: t, owner: testdb.Open(t)}
	user, other := f.account(), f.account()
	for _, u := range []string{user, other} {
		c := f.connect(u, garminDay)
		if _, err := f.ConfirmGarminSelection(dbaccount.As(t.Context(), u), u, c.ID, garminDay, nil, []int64{11}); err != nil {
			t.Fatal(err)
		}
	}
	var connections, entries int
	if err := f.Pool.QueryRow(dbaccount.As(t.Context(), user), `SELECT (SELECT count(*) FROM garmin_connections), (SELECT count(*) FROM garmin_entries)`).Scan(&connections, &entries); err != nil || connections != 1 || entries != 1 {
		t.Errorf("the account sees %d connections and %d entries (%v), want its own", connections, entries, err)
	}
}
