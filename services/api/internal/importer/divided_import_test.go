package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// The hike of these tests is divided at both times. The second activity ends
// before the third one begins.
var (
	secondFrom, secondTo = ivStart.Add(20 * time.Minute), ivStart.Add(35 * time.Minute)
	thirdFrom            = ivStart.Add(40 * time.Minute)
	dividedStarts        = []time.Time{ivStart, secondFrom, thirdFrom}
)

// dividedRecording adds what only the first part keeps and what all parts have.
func (e *ivEnv) dividedRecording() *model.ActivityData {
	data := e.wholeRecording("recording")
	data.Laps = []model.LapRecord{{ID: uuid.NewString(), StartTime: ivStart, EndTime: ivStart.Add(ivDurationS * time.Second), TotalElapsedTimeS: ivDurationS}}
	data.Sensors = []model.SensorRecord{{DeviceIndex: 1, SourceType: "antplus", Manufacturer: "Example"}}
	data.RecordingDevice = &model.DeviceUpsert{Type: "recorder", Manufacturer: "Example", ManufacturerID: 9001, ProductName: "Synthetic", ProductID: 7, SerialNumber: new(int64(4711)), SourceType: "local"}
	for _, minute := range []int{0, 25, 27, 60} {
		data.Events = append(data.Events, model.EventRecord{Timestamp: ivStart.Add(time.Duration(minute) * time.Minute), Event: 0, EventType: int16(minute % 2 * 4)})
	}
	return data
}

func (e *ivEnv) dividedParts() []DividedPart {
	cuts := activityedit.CutAt(secondFrom, thirdFrom)
	parts := make([]DividedPart, len(cuts))
	for i, cut := range cuts {
		data := e.dividedRecording()
		data.Title = fmt.Sprintf("Title %d", i+1)
		parts[i].Recording, parts[i].Cut, parts[i].StravaActivityID = data, cut, int64(101+i)
	}
	parts[1].Trim = &editor.Window{From: &secondFrom, To: &secondTo}
	return parts
}

var stravaDivides = ImportMetadata{SourcePlatform: "strava", ConflictStrategy: StrategyEnrichMissing, PreserveExistingSport: true}

func (e *ivEnv) divide(parts []DividedPart, meta ImportMetadata) *DividedResult {
	e.t.Helper()
	result, err := e.svc.ProcessDividedRecording(e.ctx, e.user, parts, "fit", "hike.fit", meta)
	if err != nil {
		e.t.Fatalf("divided import: %v", err)
	}
	return result
}

// divideNew imports the hike as three activities.
func (e *ivEnv) divideNew(meta ImportMetadata) (ids []string) {
	e.t.Helper()
	for i, part := range e.divide(e.dividedParts(), meta).Parts {
		if part.Err != nil || part.Status != "created" {
			e.t.Fatalf("part %d: %+v, %v", i+1, part.ActivityResult, part.Err)
		}
		ids = append(ids, part.ActivityID)
	}
	return ids
}

// storesFiles lets the environment keep originals and returns how to store that
// of the hike.
func (e *ivEnv) storesFiles() func(context.Context) (string, error) {
	dir := e.t.TempDir()
	files := shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 50<<20, "", "", "")
	e.svc.ShadowFS = files
	return func(ctx context.Context) (string, error) {
		rec, err := files.Put(ctx, shadowfs.FileEntry{
			UserID: e.user, FileType: "activity", ContentType: "application/octet-stream", FileName: "hike.fit", SizeBytes: 4, FileHash: "recording",
		}, bytes.NewReader([]byte("test")))
		return rec.ID, err
	}
}

func (e *ivEnv) activityIDs() []string {
	e.t.Helper()
	rows, err := e.db.Pool.Query(e.ctx, `SELECT id::text FROM activities WHERE user_id = $1 ORDER BY started_at, id`, e.user)
	if err != nil {
		e.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	return ids
}

// dividedState describes the activities of the hike without anything that
// differs from one import to the next.
func (e *ivEnv) dividedState(described bool) string {
	e.t.Helper()
	ids := e.activityIDs()
	names := []string{}
	for i, id := range ids {
		names = append(names, id, fmt.Sprintf("part-%d", i+1))
	}
	var out strings.Builder
	for i, id := range ids {
		fmt.Fprintf(&out, "== %d: %s\n", i+1, e.editedState(id))
		var laps, sensors int
		var events, edits, file, points, source string
		var edited, pending bool
		if err := e.db.Pool.QueryRow(e.ctx, `
			SELECT a.has_edits, a.import_pending_hash IS NOT NULL, COALESCE(a.file_id::text, ''),
				(SELECT count(*) FROM activity_laps l WHERE l.activity_id = a.id),
				(SELECT count(*) FROM activity_sensors s WHERE s.activity_id = a.id),
				COALESCE((SELECT md5(string_agg((to_jsonb(p) - 'activity_id')::text, '' ORDER BY p.time)) FROM activity_streams p WHERE p.activity_id = a.id), ''),
				concat_ws(', ', a.original_filename, a.original_file_format, (SELECT product_name FROM devices WHERE id = a.recording_device_id)),
				COALESCE((SELECT string_agg(to_char(v.timestamp AT TIME ZONE 'UTC', 'HH24:MI') || '/' || v.event_type, ' ' ORDER BY v.timestamp, v.event_type) FROM activity_events v WHERE v.activity_id = a.id), ''),
				COALESCE((SELECT string_agg(d.edit_type || ' ' || CASE d.edit_type WHEN 'trim' THEN tstzrange((d.edit_data->>'trim_start')::timestamptz, (d.edit_data->>'trim_end')::timestamptz)::text ELSE d.edit_data::text END, E'\n' ORDER BY d.edit_type, d.edit_data->>'split_at') FROM activity_edits d WHERE d.activity_id = a.id), '')
			FROM activities a WHERE a.id = $1`, id).Scan(&edited, &pending, &file, &laps, &sensors, &points, &source, &events, &edits); err != nil {
			e.t.Fatal(err)
		}
		if file != "" {
			edits = strings.ReplaceAll(edits, file, "file")
		}
		if i > 0 {
			var first *string
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT file_id::text FROM activities WHERE id = $1`, ids[0]).Scan(&first); err != nil {
				e.t.Fatal(err)
			}
			if first != nil {
				edits = strings.ReplaceAll(edits, *first, "file")
			}
		}
		fmt.Fprintf(&out, "edited %v, pending %v, file %v, laps %d, sensors %d, events %s, points %s, from %s\n%s\n", edited, pending, file != "", laps, sensors, events, points, source, edits)
		if described {
			a, err := e.db.GetActivity(e.ctx, id)
			if err != nil {
				e.t.Fatal(err)
			}
			title, stravaID := "-", int64(0)
			if a.Title != nil {
				title = *a.Title
			}
			if a.StravaActivityID != nil {
				stravaID = *a.StravaActivityID
			}
			fmt.Fprintf(&out, "%q, %d, %s, commute %v\n", title, stravaID, a.SportType, a.IsCommute)
		}
	}
	return strings.NewReplacer(names...).Replace(out.String())
}

// splitByHand splits an activity of the hike like the editor.
func (e *ivEnv) splitByHand(id string, at time.Time) (newID string) {
	e.t.Helper()
	newID = uuid.NewString()
	var changes [2]database.TotalsChange
	s := activityedit.Split{
		ActivityID: id, UserID: e.user, NewID: newID, At: at, AtText: at.Format(time.RFC3339),
		Timing: &database.RecordingTiming{
			SourceID: id, Identity: database.ReprocessOriginal{FileHash: "recording"}, Timing: editor.ParsedTiming(e.dividedRecording()),
		},
	}
	if err := e.db.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) (err error) {
		changes[0], changes[1], err = activityedit.SplitTx(e.ctx, e.db, tx, s)
		return err
	}); err != nil {
		e.t.Fatalf("split: %v", err)
	}
	for _, change := range changes {
		if err := e.db.AfterTotalsChange(e.ctx, change); err != nil {
			e.t.Fatal(err)
		}
	}
	return newID
}

// The parts of an import equal those of a recording that the user has split
// from its last part to its first. Nothing tells the heart rate, calories, load,
// highest point and zones of an imported part.
func TestDividedImportEqualsASplitByHand(t *testing.T) {
	byHand := newIVEnv(t)
	byHand.setSwitch(false)
	id, _ := byHand.importNew(byHand.dividedRecording(), "")
	byHand.splitByHand(id, thirdFrom)
	second := byHand.splitByHand(id, secondFrom)
	var change database.TotalsChange
	if err := byHand.db.WithActivityStreamsLock(byHand.ctx, second, func(tx pgx.Tx) (err error) {
		_, change, err = activityedit.RecordTrimTx(byHand.ctx, byHand.db, tx, activityedit.Trim{ActivityID: second, UserID: byHand.user, Start: &secondFrom, End: &secondTo})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := byHand.db.AfterTotalsChange(byHand.ctx, change); err != nil {
		t.Fatal(err)
	}
	byHand.exec(`UPDATE activities SET avg_heart_rate = NULL, max_heart_rate = NULL, total_calories = NULL, tss = NULL, max_elevation_m = NULL WHERE user_id = $1`, byHand.user)
	byHand.exec(`DELETE FROM activity_time_in_zone WHERE activity_id = $1`, id)

	e := newIVEnv(t)
	e.setSwitch(false)
	e.divideNew(stravaDivides)
	if got, want := e.dividedState(false), byHand.dividedState(false); got != want {
		t.Errorf("divided import:\n%s\n\nwant as by hand\n%s", got, want)
	}
}

// failEdit rejects the last statement of the transaction that creates the parts.
func (e *ivEnv) failEdit() func() {
	e.t.Helper()
	fn := "fail_edit_" + e.user[:8]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN RAISE EXCEPTION 'injected edit failure'; END $$;
	CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_edits FOR EACH ROW
	WHEN (NEW.user_id = '` + e.user + `'::uuid AND (NEW.edit_data->>'split_at')::timestamptz = '` + thirdFrom.Format(time.RFC3339) + `'::timestamptz AND NEW.edit_data->>'part' = '2')
	EXECUTE FUNCTION ` + fn + `()`)
	remove := sync.OnceFunc(func() { e.exec(`DROP TRIGGER ` + fn + ` ON activity_edits; DROP FUNCTION ` + fn + `()`) })
	e.t.Cleanup(remove)
	return remove
}

// An import that stops at any step is finished by the next one of the same file,
// whatever source it comes from, with the same result.
func TestDividedImportIsContinued(t *testing.T) {
	complete := newIVEnv(t)
	complete.setSwitch(false)
	meta := stravaDivides
	meta.StoreOriginal = complete.storesFiles()
	complete.divideNew(meta)
	want := complete.dividedState(true)

	trackOf := func(part int) func(*ivEnv) func() {
		return func(e *ivEnv) func() { return e.failTrackAt(dividedStarts[part]) }
	}
	interruptions := map[string]func(*ivEnv) func(){
		"after the insert": nil, "in the file": nil,
		"in the first part": trackOf(0), "in the second part": trackOf(1), "in the third part": trackOf(2),
		"in the completion": (*ivEnv).failCompletion,
	}
	// other imports the whole recording like a source that does not divide it.
	other := func(meta ImportMetadata) func(*ivEnv, func(context.Context) (string, error)) error {
		return func(e *ivEnv, store func(context.Context) (string, error)) error {
			data := e.dividedRecording()
			data.Title = "The whole hike"
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
			if err != nil || !res.ShouldPostProcess() {
				return err
			}
			fileID := ""
			if res.ResumeStorage || meta.ConflictStrategy == StrategyReplaceAll {
				if fileID, err = store(e.ctx); err != nil {
					return err
				}
			}
			return e.svc.PostProcess(e.ctx, e.user, res.ActivityID, data, fileID, "fit", "hike.fit", res.Origin())
		}
	}
	resumptions := map[string]func(*ivEnv, func(context.Context) (string, error)) error{
		"same export": func(e *ivEnv, store func(context.Context) (string, error)) error {
			meta := stravaDivides
			meta.StoreOriginal = store
			for i, part := range e.divide(e.dividedParts(), meta).Parts {
				if part.Err != nil || part.ActivityResult == nil || part.Status == "created" {
					return fmt.Errorf("part %d: %+v, %w", i+1, part.ActivityResult, part.Err)
				}
			}
			return nil
		},
		"file":   other(ImportMetadata{SourcePlatform: "webui", ConflictStrategy: StrategySkip}),
		"garmin": other(ImportMetadata{SourcePlatform: "garmin", GarminActivityID: 4711, ConflictStrategy: StrategyReplaceAll}),
	}
	for interruption, inject := range interruptions {
		for source, resume := range resumptions {
			t.Run(interruption+"/"+source, func(t *testing.T) {
				e := newIVEnv(t)
				e.setSwitch(false)
				store := e.storesFiles()
				meta := stravaDivides
				meta.StoreOriginal = store
				if interruption == "in the file" {
					meta.StoreOriginal = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
				}
				remove := func() {}
				if inject != nil {
					remove = inject(e)
				}
				if interruption == "after the insert" {
					parts := e.dividedParts()
					if _, err := e.svc.insertParts(e.ctx, e.user, parts); err != nil {
						t.Fatal(err)
					}
				} else if result, err := e.svc.ProcessDividedRecording(e.ctx, e.user, e.dividedParts(), "fit", "hike.fit", meta); err == nil {
					failed := 0
					for _, part := range result.Parts {
						if part.Err != nil {
							failed++
						}
					}
					if failed == 0 {
						t.Fatal("the import was not interrupted")
					}
				}
				remove()
				ids := e.activityIDs()
				if len(ids) != 3 {
					t.Fatalf("%d activities after the interruption", len(ids))
				}
				for i, id := range ids {
					a, err := e.db.GetActivity(e.ctx, id)
					if err != nil || !a.StartedAt.Equal(dividedStarts[i]) || a.Title == nil || *a.Title != fmt.Sprintf("Title %d", i+1) {
						t.Errorf("part %d after the interruption: %+v, %v", i+1, a, err)
					}
				}
				if err := resume(e, store); err != nil {
					t.Fatalf("resumed import: %v", err)
				}
				if got := e.dividedState(true); got != want {
					t.Errorf("resumed import:\n%s\n\nwant\n%s", got, want)
				}
			})
		}
	}

	t.Run("in the insert", func(t *testing.T) {
		e := newIVEnv(t)
		remove := e.failEdit()
		if _, err := e.svc.ProcessDividedRecording(e.ctx, e.user, e.dividedParts(), "fit", "hike.fit", stravaDivides); err == nil || len(e.activityIDs()) != 0 {
			t.Fatalf("interrupted import left %v, %v", e.activityIDs(), err)
		}
		remove()
		if e.divideNew(stravaDivides); len(e.activityIDs()) != 3 {
			t.Error("the next import did not start over")
		}
	})
}

// A repeated import finds each part again and changes none of them.
func TestRepeatedDividedImport(t *testing.T) {
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			meta := stravaDivides
			meta.StoreOriginal = e.storesFiles()
			ids := e.divideNew(meta)
			before := e.dividedState(true)
			meta.ConflictStrategy = strategy
			parts := e.dividedParts()
			slices.Reverse(parts[1:])
			for i, part := range e.divide(parts, meta).Parts {
				want := ids[[]int{0, 2, 1}[i]]
				if part.Err != nil || part.ActivityResult == nil || part.ActivityID != want || part.EditsKept || part.StartedOrResumed() {
					t.Errorf("row %d: %+v, %v", i+1, part.ActivityResult, part.Err)
				}
			}
			if after := e.dividedState(true); after != before {
				t.Errorf("the import changed the parts:\n%s\n\nwant\n%s", after, before)
			}
		})
	}
}

// Each part gets the values that the service lists for it, never those of the
// recording or of another part.
func TestDividedImportListsTheValuesOfEachPart(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	parts := func() []DividedPart {
		parts := e.dividedParts()
		parts[1].Recording.Reported = &model.ReportedValues{StartedAt: secondFrom, ElapsedTimeS: 900, TotalCalories: 222}
		parts[2].Recording.Reported = &model.ReportedValues{StartedAt: thirdFrom, ElapsedTimeS: 1200, TotalCalories: 333}
		parts[1].Recording.SportType, parts[1].Recording.IsCommute = "running", true
		return parts
	}
	check := func() {
		t.Helper()
		for i, id := range e.activityIDs() {
			a, err := e.db.GetActivity(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			calories := 0
			if a.TotalCalories != nil {
				calories = *a.TotalCalories
			}
			var tagged bool
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1)`, id).Scan(&tagged); err != nil {
				t.Fatal(err)
			}
			if want := []int{0, 222, 333}[i]; calories != want || a.IsCommute != (i == 1) || tagged != (i == 1) || (a.SportType == "running") != (i == 1) {
				t.Errorf("part %d: %d kcal, want %d, commute %v, tagged %v, %s", i+1, calories, want, a.IsCommute, tagged, a.SportType)
			}
		}
	}
	e.divide(parts(), stravaDivides)
	check()
	e.divide(parts(), stravaDivides)
	check()
}

// Only a recording that is not stored in any other way is divided.
func TestKnownRecordingIsNotDivided(t *testing.T) {
	stored := map[string]struct {
		store  func(*ivEnv) string
		heldBy int64 // the ID of the stored activity if only that is known
	}{
		"the file": {store: func(e *ivEnv) string { id, _ := e.importNew(e.dividedRecording(), ""); return id }},
		"another file": {store: func(e *ivEnv) string {
			data := e.dividedRecording()
			data.FileHash = "another"
			id, _ := e.importNew(data, "")
			return id
		}},
		"the second activity": {heldBy: 102, store: func(e *ivEnv) string {
			id, _ := e.importNew(&model.ActivityData{FileHash: "summary", SportType: "hiking", StartedAt: secondFrom.Add(time.Minute), ElapsedTimeS: 600, EndedAt: secondFrom.Add(11 * time.Minute)}, "")
			e.exec(`UPDATE activities SET strava_activity_id = 102 WHERE id = $1`, id)
			return id
		}},
	}
	for name, known := range stored {
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			id := known.store(e)
			result := e.divide(e.dividedParts(), stravaDivides)
			if result.Parts != nil || result.HeldBy[known.heldBy].ID != map[bool]string{true: id}[known.heldBy != 0] {
				t.Errorf("result %+v", result)
			}
			if ids := e.activityIDs(); len(ids) != 1 || ids[0] != id {
				t.Errorf("activities %v, want only %s", ids, id)
			}
		})
	}
}

// An ID that an activity at another time has stays there.
func TestDividedImportLeavesTakenIDs(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	for i, stravaID := range []int64{101, 103} {
		start := ivStart.AddDate(0, 0, i+1)
		holder, _ := e.importNew(&model.ActivityData{FileHash: fmt.Sprint("holder", i), SportType: "hiking", StartedAt: start, ElapsedTimeS: 600, EndedAt: start.Add(10 * time.Minute)}, "")
		e.exec(`UPDATE activities SET strava_activity_id = $2 WHERE id = $1`, holder, stravaID)
	}
	for round := range 2 {
		for i, part := range e.divide(e.dividedParts(), stravaDivides).Parts {
			if round == 1 && i == 2 {
				if part.ActivityResult != nil {
					t.Error("a finished part without an ID was recognized")
				}
				continue
			}
			if part.Err != nil || part.ActivityResult == nil || part.IDTaken != (round == 0 && i != 1) {
				t.Errorf("round %d, part %d: %+v, %v", round+1, i+1, part.ActivityResult, part.Err)
			}
		}
	}
	if ids := e.activityIDs(); len(ids) != 5 {
		t.Errorf("%d activities, want 5", len(ids))
	}
}

// Deleted parts do not come back while another one is there.
func TestDeletedPartsOfADividedImport(t *testing.T) {
	for _, unfinished := range []bool{false, true} {
		for deleted := range 3 {
			t.Run(fmt.Sprintf("part %d, unfinished %v", deleted+1, unfinished), func(t *testing.T) {
				e := newIVEnv(t)
				e.setSwitch(false)
				if unfinished {
					if _, err := e.svc.insertParts(e.ctx, e.user, e.dividedParts()); err != nil {
						t.Fatal(err)
					}
				} else {
					e.divideNew(stravaDivides)
				}
				ids := e.activityIDs()
				e.exec(`DELETE FROM activities WHERE id = $1`, ids[deleted])
				for i, part := range e.divide(e.dividedParts(), stravaDivides).Parts {
					if part.Err != nil || (part.ActivityResult == nil) != (i == deleted) {
						t.Errorf("part %d: %+v, %v", i+1, part.ActivityResult, part.Err)
					}
				}
				left := e.activityIDs()
				if want := slices.Delete(slices.Clone(ids), deleted, deleted+1); !slices.Equal(left, want) {
					t.Fatalf("activities %v, want %v", left, want)
				}
				for _, id := range left {
					if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.ImportPendingHash != nil {
						t.Errorf("activity %s is unfinished: %v", id, err)
					}
				}
				// The file itself brings back only the whole recording.
				again, status := e.importNew(e.dividedRecording(), StrategySkip)
				if created := status == "created"; created != (deleted == 0) || slices.Contains(left, again) == created {
					t.Errorf("import of the file: %s %s", status, again)
				}
			})
		}
	}
}

// Two imports at the same time create the parts once.
func TestConcurrentDividedImports(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	var wg sync.WaitGroup
	results, errs := make([]*DividedResult, 3), make([]error, 3)
	for i := range results {
		parts := e.dividedParts()
		wg.Go(func() {
			results[i], errs[i] = e.svc.ProcessDividedRecording(e.ctx, e.user, parts, "fit", "hike.fit", stravaDivides)
		})
	}
	wg.Wait()
	created := 0
	for i, result := range results {
		if errs[i] != nil || len(result.Parts) != 3 {
			t.Fatalf("import %d: %+v, %v", i+1, result, errs[i])
		}
		for n, part := range result.Parts {
			if part.Err != nil || part.ActivityResult == nil {
				t.Errorf("import %d, part %d: %v", i+1, n+1, part.Err)
			} else if part.Status == "created" {
				created++
			}
		}
	}
	if ids := e.activityIDs(); len(ids) != 3 || created != 3 {
		t.Errorf("%d activities, %d reported as created, want 3", len(ids), created)
	}
	for _, id := range e.activityIDs() {
		if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.ImportPendingHash != nil {
			t.Errorf("activity %s is unfinished: %v", id, err)
		}
	}
}

// Storing the file again names it in the records of every part.
func TestPartsFollowTheFileOfTheirRecording(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	store := e.storesFiles()
	ids := e.divideNew(stravaDivides)
	fileID, err := store(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.LinkActivityOriginalFile(e.ctx, ids[0], fileID, "fit", "hike.fit"); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[1:] {
		var raw []byte
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT edit_data FROM activity_edits WHERE activity_id = $1 AND edit_data->>'part' = '2'`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var record editor.SplitRecord
		if err := json.Unmarshal(raw, &record); err != nil || record.SourceFileID == nil || *record.SourceFileID != fileID {
			t.Errorf("record %s, want file %s: %v", raw, fileID, err)
		}
	}
}

// A rule sees each part as an activity of its own: with its sport, its time and
// its totals, once.
func TestRulesOfADividedImport(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	e.exec(`INSERT INTO automation_rules (user_id,name,trigger_event,is_active,conditions,actions) VALUES
		($1,'Sport','on_import',true,'[{"field":"sport_type","op":"eq","value":"running"}]','[{"action":"set_intensity","params":{"intensity":"locker"}}]'),
		($1,'Short','on_import',true,'[{"field":"elapsed_time_s","op":"lt","value":1000}]','[{"action":"notify","params":{"template":"short"}}]')`, e.user)
	parts := e.dividedParts()
	parts[2].Recording.SportType = "running"
	for range 2 {
		e.divide(parts, stravaDivides)
		var easy, visibilities int
		var short int
		if err := e.db.Pool.QueryRow(e.ctx, `
			SELECT count(*) FILTER (WHERE intensity = 'locker' AND started_at = $2) * 10 + count(*) FILTER (WHERE intensity = 'locker'),
				count(DISTINCT visibility), (SELECT count(*) FROM notifications WHERE user_id = $1 AND category = 'rule')
			FROM activities WHERE user_id = $1`, e.user, thirdFrom).Scan(&easy, &visibilities, &short); err != nil {
			t.Fatal(err)
		}
		if easy != 11 || visibilities != 1 || short != 1 {
			t.Errorf("sport rule %d, %d kinds of visibility, %d notifications", easy, visibilities, short)
		}
	}
}

// A part that was trimmed shows all of itself when the trim is discarded, but
// nothing of the next one. The break adds nothing to the calories of its row.
func TestDiscardingTheTrimOfAPart(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	parts := e.dividedParts()
	parts[1].Recording.Reported = &model.ReportedValues{StartedAt: secondFrom, ElapsedTimeS: 900, TotalCalories: 222}
	id := e.divide(parts, stravaDivides).Parts[1].ActivityID
	check := func(step string, end time.Time, points int) {
		t.Helper()
		a, err := e.db.GetActivity(e.ctx, id)
		if err != nil || !a.StartedAt.Equal(secondFrom) || a.EndedAt == nil || !a.EndedAt.Equal(end) || a.TotalCalories == nil || *a.TotalCalories != 222 {
			t.Errorf("%s: activity %+v, %v", step, a, err)
		}
		e.checkTrack(id, points)
	}
	check("imported", secondTo, 181)
	e.discardTrims(id)
	check("discarded", thirdFrom, 241)
}

// A track with more points than the stream is divided at the same moments.
func TestDividedImportOfADenseTrack(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	parts := e.dividedParts()
	points := ivPoints(ivStart) // one per second
	var dense []model.TrackPoint
	for i, at := range points {
		if i > 0 {
			last := points[i-1]
			dense = append(dense, model.TrackPoint{Lat: (*last.Lat + *at.Lat) / 2, Lng: (*last.Lng + *at.Lng) / 2})
		}
		dense = append(dense, model.TrackPoint{Lat: *at.Lat, Lng: *at.Lng})
	}
	for _, p := range parts {
		p.Recording.Streams, p.Recording.TrackPoints, p.Recording.HasHighRateTrack = points, dense, true
	}
	for round := range 2 {
		for i, part := range e.divide(parts, stravaDivides).Parts {
			if part.Err != nil {
				t.Fatal(part.Err)
			}
			var dense bool
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT is_high_rate FROM activity_tracks WHERE activity_id = $1`, part.ActivityID).Scan(&dense); err != nil || !dense {
				t.Errorf("round %d, part %d: dense %v, %v", round+1, i+1, dense, err)
			}
			e.checkTrack(part.ActivityID, []int{2401, 1801, 2401}[i])
		}
	}
}

// Each part gets its own gear. An import that only knows the recording as a
// whole assigns the gear to every part that it finishes.
func TestGearOfADividedImport(t *testing.T) {
	setup := func(t *testing.T) (e *ivEnv, gear []string) {
		e = newIVEnv(t)
		e.setSwitch(false)
		for i := range 3 {
			gear = append(gear, uuid.NewString())
			e.exec(`INSERT INTO gear(id, user_id, name, type, scope) VALUES ($1, $2, $3, 'shoes', 'shoes')`, gear[i], e.user, fmt.Sprintf("Shoes %d", i+1))
		}
		return e, gear
	}
	check := func(e *ivEnv, want ...string) {
		e.t.Helper()
		for i, id := range e.activityIDs() {
			rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
			if err != nil || len(rows) != 1 || rows[0].GearID != want[i] {
				e.t.Errorf("part %d: %+v, want %s, %v", i+1, rows, want[i], err)
			}
		}
	}
	t.Run("of each part", func(t *testing.T) {
		e, gear := setup(t)
		for range 2 {
			parts := e.dividedParts()
			for i := range parts {
				parts[i].Recording.ImportGearIDs = gear[i : i+1]
			}
			e.divide(parts, stravaDivides)
			check(e, gear...)
		}
	})
	t.Run("of the recording", func(t *testing.T) {
		e, gear := setup(t)
		if _, err := e.svc.insertParts(e.ctx, e.user, e.dividedParts()); err != nil {
			t.Fatal(err)
		}
		data := e.dividedRecording()
		data.ImportGearIDs = gear[:1]
		e.importNew(data, StrategyEnrichMissing)
		check(e, gear[0], gear[0], gear[0])
	})
}
