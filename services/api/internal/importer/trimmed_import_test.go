package importer

import (
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

func (e *ivEnv) discardTrims(id string) {
	e.t.Helper()
	var change database.TotalsChange
	err := e.db.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) (err error) {
		_, change, err = activityedit.DiscardTrimsTx(e.ctx, e.db, tx, id, e.user)
		return err
	})
	if err != nil {
		e.t.Fatalf("discard trims: %v", err)
	}
	if err := e.db.AfterTotalsChange(e.ctx, change); err != nil {
		e.t.Fatalf("after discarding trims: %v", err)
	}
}

func (e *ivEnv) hasEdits(id string) (edited bool) {
	e.t.Helper()
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT has_edits FROM activities WHERE id = $1`, id).Scan(&edited); err != nil {
		e.t.Fatal(err)
	}
	return edited
}

// failCompletion rejects the last step of an import.
func (e *ivEnv) failCompletion() func() {
	e.t.Helper()
	fn := "fail_completion_" + e.user[:8]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN RAISE EXCEPTION 'injected completion failure'; END $$;
	CREATE TRIGGER ` + fn + ` BEFORE UPDATE ON activities FOR EACH ROW
	WHEN (OLD.user_id = '` + e.user + `'::uuid AND OLD.import_pending_hash IS NOT NULL AND NEW.import_pending_hash IS NULL)
	EXECUTE FUNCTION ` + fn + `()`)
	remove := sync.OnceFunc(func() {
		e.exec(`DROP TRIGGER ` + fn + ` ON activities; DROP FUNCTION ` + fn + `()`)
	})
	e.t.Cleanup(remove)
	return remove
}

var importedTrim = ImportMetadata{SourcePlatform: "strava", StravaActivityID: 815, Trim: &editor.Window{From: &editedFrom, To: &editedTo}}

// An activity that is trimmed when it is imported equals one the user trims
// afterwards, except that nothing tells its heart rate, calories, load, highest
// point and zones: those of the whole recording stay after a trim by hand
// (editedActivity removes them). After discarding the trim it equals an import
// without one, except for the zones the device has recorded. All of this holds
// after an interruption at any step that another source finishes.
func TestTrimmedImportEqualsATrimByHand(t *testing.T) {
	interruptions := map[string]func(*ivEnv) func(){
		"none":              nil,
		"after the insert":  nil,
		"in the track":      func(e *ivEnv) func() { return e.failTrackAt(editedFrom) },
		"in the completion": (*ivEnv).failCompletion,
	}
	resumptions := map[string]ImportMetadata{
		"same export": {SourcePlatform: "strava", StravaActivityID: 815, ConflictStrategy: StrategySkip, Trim: importedTrim.Trim},
		"file":        {SourcePlatform: "webui", ConflictStrategy: StrategyEnrichMissing},
		"garmin":      {SourcePlatform: "garmin", GarminActivityID: 4711, ConflictStrategy: StrategyReplaceAll},
	}
	byHand := newIVEnv(t)
	trimmed := byHand.editedState(byHand.editedActivity())
	untrimmed := newIVEnv(t)
	untrimmed.setSwitch(false)
	wholeID, _ := untrimmed.importNew(untrimmed.wholeRecording("recording"), "")
	untrimmed.exec(`DELETE FROM activity_time_in_zone WHERE activity_id = $1`, wholeID)
	whole := untrimmed.editedState(wholeID)

	for interruption, inject := range interruptions {
		for source, resume := range resumptions {
			if interruption == "none" && source != "file" {
				continue
			}
			t.Run(interruption+"/"+source, func(t *testing.T) {
				e := newIVEnv(t)
				e.setSwitch(false)
				run := func(meta ImportMetadata, process bool) (string, error) {
					t.Helper()
					data := e.wholeRecording("recording")
					res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
					if err != nil {
						t.Fatal(err)
					}
					if !process || !res.ShouldPostProcess() {
						return res.ActivityID, nil
					}
					return res.ActivityID, e.svc.PostProcess(e.ctx, e.user, res.ActivityID, data, "", "fit", "hike.fit", res.Origin())
				}
				remove := func() {}
				if inject != nil {
					remove = inject(e)
				}
				id, err := run(importedTrim, interruption != "after the insert")
				if (err != nil) != (inject != nil) || err != nil && !strings.Contains(err.Error(), "injected") {
					t.Fatalf("first import: %v", err)
				}
				remove()
				a, err := e.db.GetActivity(e.ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if !e.hasEdits(id) || !a.StartedAt.Equal(editedFrom) || a.EndedAt == nil || !a.EndedAt.Equal(editedTo) || a.DistanceM == nil || *a.DistanceM > 5000 {
					t.Errorf("before the import is finished: edited %v, %v to %v, %v m", e.hasEdits(id), a.StartedAt, a.EndedAt, a.DistanceM)
				}
				var outside int
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_tracks t JOIN activities a ON a.id = t.activity_id
					WHERE a.id = $1 AND t.point_count > a.elapsed_time_s / 5 + 1`, id).Scan(&outside); err != nil || outside != 0 {
					t.Errorf("the track shows the whole recording: %v", err)
				}
				if interruption != "none" {
					if a.ImportPendingHash == nil {
						t.Fatal("the import is not marked as unfinished")
					}
					if again, err := run(resume, true); err != nil || again != id {
						t.Fatalf("resumed import of %s, want %s: %v", again, id, err)
					}
				}
				if got := e.editedState(id); got != trimmed {
					t.Errorf("trimmed import:\n%s\n\nwant as by hand\n%s", got, trimmed)
				}
				e.discardTrims(id)
				if got := e.editedState(id); got != whole {
					t.Errorf("trim discarded:\n%s\n\nwant as without a trim\n%s", got, whole)
				}
			})
		}
	}
}

// The part a service shows is for new activities. One that is already there
// keeps the part the user sees.
func TestImportDoesNotTrimAStoredActivity(t *testing.T) {
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			id, _ := e.importNew(e.wholeRecording("recording"), "")
			before := e.editedState(id)
			meta := importedTrim
			meta.ConflictStrategy = strategy
			data := e.wholeRecording("recording")
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
			if err != nil || res.ActivityID != id {
				t.Fatalf("import = %+v, %v", res, err)
			}
			if res.ShouldPostProcess() {
				if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "hike.fit", res.Origin()); err != nil {
					t.Fatal(err)
				}
			}
			if after := e.editedState(id); after != before {
				t.Errorf("the import changed the activity:\n%s\n\nwant\n%s", after, before)
			}
			if e.hasEdits(id) {
				t.Error("the activity was edited")
			}
		})
	}
}

// A window around the whole recording is no trim, and a recording that cannot
// be trimmed is not stored at all.
func TestTrimmedImportAtTheEdges(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	from, to := ivStart.Add(-ivDurationS*1e9), ivStart.Add(2*ivDurationS*1e9)
	res, err := e.svc.ProcessActivity(e.ctx, e.user, e.wholeRecording("recording"), nil, ImportMetadata{Trim: &editor.Window{From: &from, To: &to}})
	if err != nil {
		t.Fatal(err)
	}
	var edits int
	a, err := e.db.GetActivity(e.ctx, res.ActivityID)
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_edits WHERE activity_id = $1`, res.ActivityID).Scan(&edits); err != nil {
		t.Fatal(err)
	}
	if err != nil || e.hasEdits(res.ActivityID) || edits != 0 || a.TotalCalories == nil {
		t.Errorf("whole recording: %+v with %d edits, %v", a, edits, err)
	}

	empty := editor.Window{From: &from, To: &from}
	if _, err := e.svc.ProcessActivity(e.ctx, e.user, e.wholeRecording("empty"), nil, ImportMetadata{Trim: &empty}); err == nil {
		t.Error("a recording without points in the window was imported")
	}
	if dup, err := e.db.CheckDuplicate(e.ctx, e.user, "empty"); err != nil || dup != nil {
		t.Errorf("a failed import left %v, %v", dup, err)
	}
}
