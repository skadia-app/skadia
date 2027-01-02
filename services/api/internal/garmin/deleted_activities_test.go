package garmin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// deletedArchive holds a ride and a multisport recording of a ride and a run.
// The import works through the program's connections, owner prepares and inspects.
type deletedArchive struct {
	t                    *testing.T
	ctx                  context.Context
	db                   *database.DB
	svc                  *importer.Service
	owner                *pgxpool.Pool
	user                 string
	src                  *DirSource
	single, multi, legID string    // hashes of the files and of the second leg
	split                time.Time // inside the ride
	rideFile, brickFile  []byte
}

func newDeletedArchive(t *testing.T) *deletedArchive {
	t.Helper()
	ownerDB, user := garminGearTestDB(t)
	pool, accounts := strict.Open(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	ride := encodeSyntheticSingleActivityFIT(t, start, typedef.SportCycling, typedef.SubSportGeneric)
	brick := encodeSyntheticMultisportFIT(t, start.AddDate(0, 0, 1))
	a := &deletedArchive{
		t: t, ctx: dbaccount.As(t.Context(), user), owner: ownerDB.Pool, user: user,
		db:     &database.DB{Pool: pool, Accounts: accounts},
		src:    identityArchive(t, []identityArchiveEntry{{"ride.fit", ride}, {"brick.fit", brick}}),
		single: recordingHash(ride), multi: recordingHash(brick), split: start.Add(90 * time.Second),
		rideFile: ride, brickFile: brick,
	}
	a.legID = importer.MultisportSessionHash(a.multi, 1)
	writeGarminCourseFixture(t, a.src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"),
		fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":970001,"startTimeGmt":%d},{"activityId":970002,"startTimeGmt":%d}]}]`,
			start.UnixMilli(), start.AddDate(0, 0, 1).UnixMilli()))
	a.svc = importer.NewService(a.db, nil, nil)
	a.svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(a.svc.Close)
	return a
}

func (a *deletedArchive) run(options importer.ImportOptions) *ImportResult {
	a.t.Helper()
	result, err := (&ActivitiesImporter{}).Import(a.ctx, ImportParams{Source: a.src, DB: a.db, UserID: a.user, ImportService: a.svc, Options: options})
	if err != nil || len(result.Errors) != 0 {
		a.t.Fatalf("import = %+v, %v", result, err)
	}
	return result
}

func (a *deletedArchive) exec(sql string, args ...any) {
	a.t.Helper()
	if _, err := a.owner.Exec(a.t.Context(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

// remove deletes the activities with these file hashes.
func (a *deletedArchive) remove(hashes ...string) {
	a.t.Helper()
	var ids []string
	if err := a.owner.QueryRow(a.t.Context(), `SELECT array_agg(id::text) FROM activities WHERE user_id = $1 AND file_hash = ANY($2)`,
		a.user, hashes).Scan(&ids); err != nil || len(ids) != len(hashes) {
		a.t.Fatalf("activities to delete = %v, %v", ids, err)
	}
	if n, err := a.db.DeleteActivities(a.ctx, a.user, ids); err != nil || int(n) != len(ids) {
		a.t.Fatalf("deleted %d of %d: %v", n, len(ids), err)
	}
}

func (a *deletedArchive) stored() (count, pending int) {
	a.t.Helper()
	if err := a.owner.QueryRow(a.t.Context(), `SELECT count(*), count(import_pending_hash) FROM activities WHERE user_id = $1`,
		a.user).Scan(&count, &pending); err != nil {
		a.t.Fatal(err)
	}
	return count, pending
}

// leftOut counts the deleted activities a result names, and the multisport
// activities it did not create because their legs were kept.
func leftOut(r *ImportResult) (deleted, legsKept int) {
	for _, note := range r.Review {
		switch note.Reason {
		case importutil.ReviewDeleted:
			deleted = note.Count
		case importutil.ReviewLegsKept:
			legsKept = note.Count
		}
	}
	return deleted, legsKept
}

func TestArchiveLeavesOutDeletedActivities(t *testing.T) {
	// A complete import stores four activities: the ride, and the multisport
	// activity with two legs.
	for _, tc := range []struct {
		name          string
		change        func(a *deletedArchive)
		left          int // activities stored afterwards
		deleted, kept int // what the result names, see leftOut
		restored      int // activities after an import that includes deleted ones
	}{
		{"single", func(a *deletedArchive) { a.remove(a.single) }, 3, 1, 0, 4},
		{"known by its Garmin ID only", func(a *deletedArchive) {
			a.remove(a.single)
			a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1 AND garmin_activity_id IS NULL`, a.user)
		}, 3, 1, 0, 4},
		{"multisport with its legs", func(a *deletedArchive) {
			a.remove(a.multi, importer.MultisportSessionHash(a.multi, 0), a.legID)
		}, 1, 1, 0, 4},
		// Its legs are activities of their own now, which no import puts back.
		{"multisport without its legs", func(a *deletedArchive) { a.remove(a.multi) }, 3, 0, 1, 3},
		{"multisport without its legs, not remembered", func(a *deletedArchive) {
			a.remove(a.multi)
			a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, a.user)
		}, 3, 0, 1, 3},
		{"multisport, not remembered, and later its legs", func(a *deletedArchive) {
			a.remove(a.multi)
			a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, a.user)
			a.remove(importer.MultisportSessionHash(a.multi, 0), a.legID)
		}, 1, 1, 0, 4},
		{"multisport whose wanted import was interrupted", func(a *deletedArchive) {
			a.remove(a.multi, importer.MultisportSessionHash(a.multi, 0), a.legID)
			a.run(importer.ImportOptions{IncludeDeleted: true})
			a.exec(`DELETE FROM activities WHERE user_id = $1 AND parent_id IS NOT NULL`, a.user)
			a.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1 AND file_hash = $2`, a.user, a.multi)
		}, 4, 0, 0, 4},
		{"leg", func(a *deletedArchive) { a.remove(a.legID) }, 3, 1, 0, 4},
		{"leg, not remembered", func(a *deletedArchive) {
			a.remove(a.legID)
			a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, a.user)
		}, 3, 1, 0, 4},
		{"leg of an interrupted import", func(a *deletedArchive) {
			a.remove(a.legID)
			a.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1 AND file_hash = $2`, a.user, a.multi)
		}, 3, 1, 0, 4},
		{"first part of a split activity", func(a *deletedArchive) {
			part := uuid.NewString()
			a.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3)`, part, a.user, a.split)
			a.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
				VALUES ($1, $2, $3, jsonb_build_object('part', 2, 'source_hash', $4::text, 'split_at', $5::timestamptz))`, part, a.user, editor.AuditEditSplit, a.single, a.split)
			a.remove(a.single)
			a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, a.user)
		}, 4, 1, 0, 5},
		{"nothing", func(*deletedArchive) {}, 4, 0, 0, 4},
		{"never imported, not remembered", func(a *deletedArchive) {
			a.exec(`DELETE FROM activities WHERE user_id = $1 AND file_hash = $2`, a.user, a.single)
		}, 4, 0, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newDeletedArchive(t)
			a.run(importer.ImportOptions{})
			if count, pending := a.stored(); count != 4 || pending != 0 {
				t.Fatalf("first import stored %d activities, %d unfinished", count, pending)
			}
			tc.change(a)
			check := func(result *ImportResult, wantCount, wantDeleted int) {
				t.Helper()
				count, pending := a.stored()
				if deleted, kept := leftOut(result); count != wantCount || pending != 0 || deleted != wantDeleted || kept != tc.kept {
					t.Errorf("%d activities, %d unfinished, %d named as deleted, %d with kept legs; want %d, 0, %d, %d",
						count, pending, deleted, kept, wantCount, wantDeleted, tc.kept)
				}
			}
			check(a.run(importer.ImportOptions{}), tc.left, tc.deleted)
			again := a.run(importer.ImportOptions{})
			check(again, tc.left, tc.deleted)
			if again.Imported != 0 || again.Skipped != 2 {
				t.Errorf("second import created %d and skipped %d, want 0 and 2", again.Imported, again.Skipped)
			}
			// The history has one entry per recording and none for a leg.
			var history bool
			if err := a.owner.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM import_log WHERE user_id = $1 AND skip_reason = 'deleted' AND metadata ? 'started_at')`,
				a.user).Scan(&history); err != nil || history != (tc.deleted+tc.kept > 0 && !strings.HasPrefix(tc.name, "leg")) {
				t.Errorf("deletion in the history = %t, %v", history, err)
			}
			check(a.run(importer.ImportOptions{IncludeDeleted: true}), tc.restored, 0)
		})
	}
}

// What one account deleted is no reason to leave it out for another.
func TestArchiveIgnoresDeletionsOfOthers(t *testing.T) {
	a := newDeletedArchive(t)
	_, other := garminGearTestDB(t)
	a.exec(`INSERT INTO deleted_recordings (user_id, file_hash) VALUES ($1, $2)`, other, a.single)
	if result := a.run(importer.ImportOptions{}); result.Imported != 3 || len(result.Review) != 0 {
		t.Fatalf("import = %+v", result)
	}
}

// A deletion that arrives while the recording is being stored wins.
func TestDeletionDuringTheImportWins(t *testing.T) {
	a := newDeletedArchive(t)
	recording := func() *model.ActivityData {
		start := time.Date(2026, 6, 22, 8, 0, 0, 0, time.UTC)
		return &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600}
	}
	for _, tc := range []struct {
		skip bool
		left int
	}{{true, 0}, {false, 1}} {
		raw, deleted := fmt.Appendf(nil, "recording %t", tc.skip), false
		meta := importer.ImportMetadata{SkipDeleted: tc.skip, SaveOriginal: func(ctx context.Context, owner, _ string) (shadowfs.FileRecord, error) {
			if deleted {
				return shadowfs.FileRecord{}, nil
			}
			deleted = true
			if err := a.db.DeleteActivity(ctx, a.user, owner); err != nil {
				return shadowfs.FileRecord{}, err
			}
			return shadowfs.FileRecord{}, shadowfs.ErrOriginalOwnerGone
		}}
		_, err := a.svc.FinishActivity(a.ctx, a.user, recording(), raw, "gpx", "ride.gpx", meta)
		if errors.Is(err, importer.ErrDeletedRecording) != tc.skip {
			t.Errorf("skip %t: %v", tc.skip, err)
		}
		if count, _ := a.stored(); count != tc.left {
			t.Errorf("skip %t: %d activities left, want %d", tc.skip, count, tc.left)
		}
	}
}
