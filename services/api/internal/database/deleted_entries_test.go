package database

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// entry is a recording that also has IDs at other services.
func (f deletedFixture) entry(user, hash string, komoot, strava int64, hour int) string {
	f.t.Helper()
	id := f.recording(user, "", hash, 0, hour)
	f.exec(`UPDATE activities SET komoot_tour_id = NULLIF($2, 0::bigint), strava_activity_id = NULLIF($3, 0::bigint) WHERE id = $1`, id, komoot, strava)
	return id
}

// deleted lists the entries an import leaves out and counts the new ones.
func (f deletedFixture) deleted(step, user string, kind EntryKind, ids []int64, want []int64, wantNew int) {
	f.t.Helper()
	entries := make([]ListedEntry, len(ids))
	for i, id := range ids {
		entries[i].ID = id
	}
	f.listed(step, user, kind, entries, want, wantNew)
}

func (f deletedFixture) listed(step, user string, kind EntryKind, entries []ListedEntry, want []int64, wantNew int) {
	f.t.Helper()
	ctx := dbaccount.As(f.t.Context(), user)
	got, err := f.DeletedEntries(ctx, user, kind, entries)
	if left := slices.Sorted(maps.Keys(got)); err != nil || !slices.Equal(left, want) {
		f.t.Errorf("%s: deleted %s = %v, %v, want %v", step, kind, left, err, want)
	}
	if fresh, err := f.CountNewEntries(ctx, user, kind, entries); err != nil || fresh != wantNew {
		f.t.Errorf("%s: new %s = %d, %v, want %d", step, kind, fresh, err, wantNew)
	}
}

func TestDeletedEntriesAreRemembered(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		whole := f.entry(user, "a", 21, 31, 0)
		leg := f.recording(user, whole, "b", 0, 0)
		f.exec(`UPDATE activities SET strava_activity_id = 32 WHERE id = $1`, leg)
		f.remove(user, leg)
		f.want("leg", user, "b", "strava_activity:32", "08:00-08:30")
		f.remove(user, whole, f.entry(user, "", 22, 0, 1))
		f.want("several", user, "a", "b", "strava_activity:31", "strava_activity:32", "komoot_tour:21", "komoot_tour:22", "08:00-08:30")
		// The same number is another entry at each service.
		f.deleted("tours", user, KomootTour, []int64{21, 22, 23, 31}, []int64{21, 22}, 2)
		f.deleted("activities", user, StravaEntry, []int64{21, 31, 32}, []int64{31, 32}, 1)
		f.deleted("routes", user, KomootRoute, []int64{21}, nil, 1)
		f.deleted("none", user, KomootTour, nil, nil, 0)

		other := f.account()
		f.deleted("other account", other, KomootTour, []int64{21}, nil, 1)

		// An activity that was linked since counts, even if its import is not finished.
		held := f.entry(user, "c", 21, 31, 2)
		f.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE id = $1`, held)
		f.deleted("held", user, KomootTour, []int64{21, 22}, []int64{22}, 0)
		f.deleted("held", user, StravaEntry, []int64{31, 32}, []int64{32}, 0)
		f.remove(user, held)
		f.deleted("deleted again", user, KomootTour, []int64{21, 22}, []int64{21, 22}, 0)
	})
}

// A deletion counts until the same recording can be there again.
func TestDeletedEntryWhoseRecordingCanBeBack(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		period := func(hour int) ListedEntry {
			start := deletedDay.Add(time.Duration(hour) * time.Hour)
			return ListedEntry{ID: 21, Start: start, End: start.Add(20 * time.Minute)}
		}
		archived := `UPDATE activities SET created_at = now() - interval '1 year' WHERE id = $1`
		for _, tc := range []struct {
			name, hash string
			hour       int
			change     string // of the activity that is there afterwards
			entry      ListedEntry
			back       bool
		}{
			{"uploaded again", "a", 0, "", period(0), true},
			{"from another file", "b", 0, "", period(0), true},
			{"without a stored end", "b", 0, `UPDATE activities SET ended_at = NULL, elapsed_time_s = NULL WHERE id = $1`, period(0), true},
			{"restored from an archive", "a", 0, archived, period(0), true},
			{"kept from before", "b", 0, archived, period(0), false},
			{"of another time", "b", 1, "", period(0), false},
			{"without a period", "a", 0, "", ListedEntry{ID: 21}, false},
		} {
			user := f.account()
			f.remove(user, f.entry(user, "a", 21, 0, 0))
			f.listed(tc.name+", deleted", user, KomootTour, []ListedEntry{period(0)}, []int64{21}, 0)
			id := f.recording(user, "", tc.hash, 0, tc.hour)
			if tc.change != "" {
				f.exec(tc.change, id)
			}
			want, fresh := []int64{21}, 0
			if tc.back {
				want, fresh = nil, 1
			}
			f.listed(tc.name, user, KomootTour, []ListedEntry{tc.entry}, want, fresh)
			// An import found out that it is another recording.
			if err := f.RememberDeletedEntries(dbaccount.As(t.Context(), user), user, ImportedRecording{KomootTourID: 21}); err != nil {
				t.Fatal(err)
			}
			f.listed(tc.name+", another recording", user, KomootTour, []ListedEntry{period(0)}, []int64{21}, 0)
			f.remove(user, id)
			f.listed(tc.name+", deleted again", user, KomootTour, []ListedEntry{period(0)}, []int64{21}, 0)
		}
	})
}

// Undoing a fusion deletes its result, but the recordings stay.
func TestRevertedFusionRemembersNoEntries(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for _, tc := range []struct {
			reverted bool
			want     []string
		}{{true, []string{"08:00-08:30", "a"}}, {false, []string{"08:00-08:30", "a", "komoot_tour:21"}}} {
			user := f.account()
			ctx := dbaccount.As(t.Context(), user)
			id := f.entry(user, "a", 21, 0, 0)
			if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
				marks, err := recordingMarksTx(ctx, tx, user, []string{id})
				if err != nil {
					return err
				}
				return rememberDeletedActivitiesTx(ctx, tx, user, []string{id}, marks, tc.reverted)
			}); err != nil {
				t.Fatal(err)
			}
			f.want("fusion", user, tc.want...)
		}
	})
}

func TestEntriesOfADeletedRecording(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		ctx := dbaccount.As(t.Context(), user)
		r := ImportedRecording{FileHash: "new", KomootTourID: 21, StravaActivityIDs: []int64{31, 32}}
		check := func(step string, want bool) {
			t.Helper()
			if got, err := f.IsDeletedRecording(ctx, user, r); err != nil || got != want {
				t.Errorf("%s: deleted = %t, %v, want %t", step, got, err, want)
			}
		}
		check("unknown", false)
		f.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, 'strava_activity:32')`, other)
		check("deleted by another account", false)
		f.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, 'komoot_route:21')`, user)
		check("planned tour", false)
		f.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, 'strava_activity:32')`, user)
		check("one of its entries", true)

		for range 2 { // remembered once
			if err := f.RememberDeletedEntries(ctx, user, r); err != nil {
				t.Fatal(err)
			}
		}
		f.want("remembered", user, "komoot_route:21", "komoot_tour:21", "strava_activity:31", "strava_activity:32")
		f.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, 'new')`, user)
		if err := f.ForgetDeletedEntries(ctx, user, r); err != nil {
			t.Fatal(err)
		}
		f.want("forgotten", user, "komoot_route:21", "new")
		f.want("of the other account", other, "strava_activity:32")
		if err := errors.Join(f.RememberDeletedEntries(ctx, user, ImportedRecording{FileHash: "x"}), f.ForgetDeletedEntries(ctx, user, ImportedRecording{FileHash: "new"})); err != nil {
			t.Fatal(err)
		}
		f.want("without entries", user, "komoot_route:21", "new")

		// Only one of the activities with this recording was deleted.
		f.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, 'strava_activity:31')`, user)
		r.Shared = true
		if err := f.RememberDeletedEntries(ctx, user, r); err != nil {
			t.Fatal(err)
		}
		f.want("shared", user, "komoot_route:21", "new", "strava_activity:31")

		r = ImportedRecording{FileHash: "copy", StravaActivityIDs: []int64{33}, Start: deletedDay, End: deletedDay.Add(30 * time.Minute)}
		f.remove(user, f.recording(user, "", "original", 0, 0))
		check("another file with the same times", true)
		r.End = r.End.Add(6 * time.Second)
		check("longer", false)
		r.Start, r.End = r.Start.Add(3*time.Second), r.End.Add(-3*time.Second)
		check("later", false)
		r.Start, r.End = time.Time{}, time.Time{}
		check("without times", false)
	})
}

// During an upgrade a server of an earlier version deletes activities next to
// the marks it does not know, with the statement and the key of its version.
func TestEarlierVersionDeletesNextToEntries(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user := f.account()
		f.remove(user, f.entry(user, "a", 21, 31, 0))
		for range 2 {
			if _, err := f.Pool.Exec(dbaccount.As(t.Context(), user), `
				INSERT INTO deleted_recordings (user_id, file_hash, garmin_activity_id, started_at, ended_at)
				VALUES ($1, 'a', NULL, NULL, NULL), ($1, 'b', NULL, NULL, NULL), ($1, NULL, 11, NULL, NULL)
				ON CONFLICT (user_id, file_hash, garmin_activity_id, started_at, ended_at)
				DO UPDATE SET deleted_at = GREATEST(deleted_recordings.deleted_at, EXCLUDED.deleted_at)`, user); err != nil {
				t.Fatal(err)
			}
		}
		f.want("both versions", user, "a", "b", "#11", "komoot_tour:21", "strava_activity:31", "08:00-08:30")
	})
}
