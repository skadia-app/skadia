package garmin

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

const (
	rideID  = 970001
	brickID = 970002
)

func (a *deletedArchive) fetch(id int64, file []byte, wanted time.Time) (activityID string, created bool, err error) {
	a.t.Helper()
	return RecordingImporter{DB: a.db, Service: a.svc, ReadTime: time.Minute}.Import(a.ctx, a.user,
		Recording{ActivityID: id, TypeKey: "road_biking", Name: "recording.fit", Data: file, WantedSince: wanted})
}

// rows returns everything stored about the activities but the time of the last
// change.
func (a *deletedArchive) rows() (all string) {
	a.t.Helper()
	if err := a.owner.QueryRow(a.t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(a) - 'updated_at' ORDER BY id), '[]')::text FROM activities a WHERE user_id = $1`,
		a.user).Scan(&all); err != nil {
		a.t.Fatal(err)
	}
	return all
}

func (a *deletedArchive) id(hash string) (id string) {
	a.t.Helper()
	if err := a.owner.QueryRow(a.t.Context(), `SELECT id::text FROM activities WHERE user_id = $1 AND file_hash = $2`, a.user, hash).Scan(&id); err != nil {
		a.t.Fatal(err)
	}
	return id
}

func TestRecordingImport_New(t *testing.T) {
	a := newDeletedArchive(t)
	ride, created, err := a.fetch(rideID, a.rideFile, time.Time{})
	if err != nil || !created || ride != a.id(a.single) {
		t.Fatalf("ride: %q, %t, %v", ride, created, err)
	}
	brick, created, err := a.fetch(brickID, a.brickFile, time.Time{})
	if err != nil || !created || brick != a.id(a.multi) {
		t.Fatalf("multisport: %q, %t, %v", brick, created, err)
	}
	var garminID int64
	var subType, source, title string
	if err := a.owner.QueryRow(t.Context(), `SELECT garmin_activity_id, sub_type, source, COALESCE(title, '') FROM activities WHERE id = $1`, ride).
		Scan(&garminID, &subType, &source, &title); err != nil || garminID != rideID || subType != "road" || source != "Garmin" {
		t.Errorf("ride stored with %d, %q, %q, %q, %v", garminID, subType, source, title, err)
	}
	var history int
	if err := a.owner.QueryRow(t.Context(), `SELECT count(*) FROM import_log WHERE user_id = $1 AND source_platform = 'garmin' AND status = 'completed' AND metadata->>'started_at' IS NOT NULL`, a.user).
		Scan(&history); err != nil || history != 2 {
		t.Errorf("%d entries in the history, %v", history, err)
	}
	before := a.rows()
	for id, file := range map[int64][]byte{rideID: a.rideFile, brickID: a.brickFile} {
		if again, created, err := a.fetch(id, file, time.Time{}); err != nil || created || again != map[int64]string{rideID: ride, brickID: brick}[id] {
			t.Errorf("again: %q, %t, %v", again, created, err)
		}
	}
	if after := a.rows(); after != before {
		t.Errorf("the second import changed\n%s\nto\n%s", before, after)
	}
}

// What the account changed or removed stays that way.
func TestRecordingImport_KeepsExisting(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"edited", `UPDATE activities SET title = 'Mine', sport_type = 'running', description = NULL, distance_m = 1, garmin_activity_id = NULL WHERE user_id = $1 AND parent_id IS NULL`},
		{"waiting for another file", `UPDATE activities SET import_pending_hash = 'other' WHERE user_id = $1 AND parent_id IS NULL`},
		{"without a leg", `DELETE FROM activities WHERE user_id = $1 AND parent_id IS NOT NULL AND sport_type = 'running'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newDeletedArchive(t)
			a.run(importer.ImportOptions{})
			a.exec(tc.change, a.user)
			before := a.rows()
			for hash, file := range map[string][]byte{a.single: a.rideFile, a.multi: a.brickFile} {
				if got, created, err := a.fetch(1, file, time.Now()); err != nil || created || got != a.id(hash) {
					t.Errorf("%q, %t, %v", got, created, err)
				}
			}
			if after := a.rows(); after != before {
				t.Errorf("changed\n%s\nto\n%s", before, after)
			}
		})
	}
}

func TestRecordingImport_CompletesInterrupted(t *testing.T) {
	a := newDeletedArchive(t)
	a.run(importer.ImportOptions{})
	a.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1 AND parent_id IS NULL`, a.user)
	a.exec(`DELETE FROM activities WHERE user_id = $1 AND file_hash = $2`, a.user, a.legID)
	for hash, file := range map[string][]byte{a.single: a.rideFile, a.multi: a.brickFile} {
		if got, _, err := a.fetch(1, file, time.Time{}); err != nil || got != a.id(hash) {
			t.Errorf("%q, %v", got, err)
		}
	}
	if count, pending := a.stored(); count != 4 || pending != 0 {
		t.Errorf("%d activities, %d unfinished", count, pending)
	}
}

func TestRecordingImport_Deleted(t *testing.T) {
	split := func(a *deletedArchive) {
		part := uuid.NewString()
		a.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3)`, part, a.user, a.split)
		a.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
			VALUES ($1, $2, $3, jsonb_build_object('part', 2, 'source_hash', $4::text, 'split_at', $5::timestamptz))`, part, a.user, editor.AuditEditSplit, a.single, a.split)
		a.remove(a.single)
	}
	for _, tc := range []struct {
		name   string
		multi  bool
		change func(a *deletedArchive)
		// refused is the error without a wish, kept that with a later one.
		refused, kept error
	}{
		{"single", false, func(a *deletedArchive) { a.remove(a.single) }, importer.ErrDeletedRecording, nil},
		{"first part of a split activity", false, split, importer.ErrDeletedRecording, nil},
		{"multisport with its legs", true, func(a *deletedArchive) {
			a.remove(a.multi, importer.MultisportSessionHash(a.multi, 0), a.legID)
		}, importer.ErrDeletedRecording, nil},
		{"multisport without its legs", true, func(a *deletedArchive) { a.remove(a.multi) }, importer.ErrLegsKept, importer.ErrLegsKept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newDeletedArchive(t)
			a.run(importer.ImportOptions{})
			var before, after time.Time
			now := func(at *time.Time) {
				if err := a.owner.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(at); err != nil {
					t.Fatal(err)
				}
			}
			now(&before)
			tc.change(a)
			now(&after)
			id, file := int64(rideID), a.rideFile
			if tc.multi {
				id, file = brickID, a.brickFile
			}
			for _, wanted := range []time.Time{{}, before} {
				if _, created, err := a.fetch(id, file, wanted); created || !errors.Is(err, tc.refused) {
					t.Errorf("wanted since %v: %t, %v", wanted, created, err)
				}
			}
			if _, created, err := a.fetch(id, file, after); created != (tc.kept == nil) || !errors.Is(err, tc.kept) {
				t.Errorf("wanted after the deletion: %t, %v", created, err)
			}
		})
	}
}

func TestRecordingImport_Unreadable(t *testing.T) {
	for name, content := range map[string]string{"a.fit": "no recording", "a.gpx": "<gpx></gpx>", "a.txt": "text"} {
		_, _, err := RecordingImporter{ReadTime: time.Minute}.Import(t.Context(), "", Recording{Name: name, Data: []byte(content)})
		if !errors.Is(err, importutil.ErrUnreadable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	file := encodeSyntheticMultisportFIT(t, time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC))
	for range 1000 {
		if _, _, err := (RecordingImporter{}).read(t.Context(), Recording{Name: "a.fit", Data: file}); errors.Is(err, importutil.ErrReadingTooLong) {
			return
		}
	}
	t.Error("reading never ended at its limit")
}
