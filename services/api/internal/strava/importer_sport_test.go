package strava

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// failingOnce refuses the first original.
type failingOnce struct {
	shadowfs.ShadowFS
	failed *bool
}

func (f failingOnce) Put(ctx context.Context, entry shadowfs.FileEntry, r io.Reader) (shadowfs.FileRecord, error) {
	if entry.FileType == "activity" && !*f.failed {
		*f.failed = true
		return shadowfs.FileRecord{}, errors.New("storage unavailable")
	}
	return f.ShadowFS.Put(ctx, entry, r)
}

type sportImport struct {
	*testing.T
	db   *database.DB
	fs   shadowfs.ShadowFS
	user string
}

func newSportImport(t *testing.T) *sportImport {
	db := &database.DB{Pool: testdb.Open(t)}
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	return &sportImport{T: t, db: db, fs: fs, user: insertStravaTestUser(t, db)}
}

var sportImportStart = time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)

// strava imports one export row per activity type, all with the same file.
func (i *sportImport) strava(file []byte, strategy importer.ConflictStrategy, activityTypes ...string) *ImportResult {
	i.Helper()
	csv := "Activity ID,Activity Date,Activity Type,Activity Description,Commute,Filename,Elapsed Time,Tag\n"
	for n, activityType := range activityTypes {
		csv += string(rune('1'+n)) + `01,"Aug 10, 2025, 7:00:00 AM",` + activityType + ",Synthetic text,true,401.fit,30,offroad|riding\n"
	}
	dir := i.TempDir()
	for name, content := range map[string][]byte{"activities.csv": []byte(csv), "401.fit": file} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			i.Fatal(err)
		}
	}
	svc := importer.NewService(i.db, i.fs, nil)
	defer svc.Close()
	result, err := (&ActivitiesImporter{}).Import(i.Context(), ImportParams{
		Source: NewDirSource(dir), DB: i.db, UserID: i.user, ImportService: svc, ShadowFS: i.fs,
		Options: importer.ImportOptions{ConflictStrategy: strategy},
	})
	if err != nil {
		i.Fatal(err)
	}
	return result
}

// other imports the file as another service that reports a sport.
func (i *sportImport) other(file []byte, strategy importer.ConflictStrategy, reported string) {
	i.Helper()
	sessions, err := fitimport.ParseMultiSessionFIT(file, "synthetic.fit")
	if err != nil || len(sessions) != 1 {
		i.Fatalf("parse: %d sessions, %v", len(sessions), err)
	}
	data := sessions[0]
	data.FileFormat = "fit"
	platform := &importer.PlatformSport{Source: "garmin", Reported: importer.SportSnapshot{Sport: reported}}
	platform.Apply(data)
	svc := importer.NewService(i.db, i.fs, nil)
	defer svc.Close()
	result, err := svc.ProcessActivity(i.Context(), i.user, data, file, importer.ImportMetadata{
		GarminActivityID: 9001, SourcePlatform: "garmin", ConflictStrategy: strategy, PreserveExistingSport: true, PlatformSport: platform,
	})
	if err != nil {
		i.Fatal(err)
	}
	if result.ShouldPostProcess() {
		if err := svc.PostProcess(i.Context(), i.user, result.ActivityID, data, "", "fit", "synthetic.fit", result.Origin()); err != nil {
			i.Fatal(err)
		}
	}
}

func (i *sportImport) activity() *model.Activity {
	i.Helper()
	var id string
	if err := i.db.Pool.QueryRow(i.Context(), `SELECT id::text FROM activities WHERE user_id = $1`, i.user).Scan(&id); err != nil {
		i.Fatal(err)
	}
	a, err := i.db.GetActivity(i.Context(), id)
	if err != nil {
		i.Fatal(err)
	}
	return a
}

// check compares the sport, the sport edits are compared with and the open
// question as "platform reported/recorded".
func (i *sportImport) check(when, wantSport, wantReference, wantQuestion string) {
	i.Helper()
	a := i.activity()
	var reference, question string
	if err := i.db.Pool.QueryRow(i.Context(), `SELECT COALESCE(parsed_sport_type, ''),
		COALESCE((SELECT string_agg(concat(q.metadata->>'platform_source', ' ', q.metadata->>'platform_sport', '/', q.metadata->>'file_sport'), ',')
			FROM import_queue q WHERE q.user_id = a.user_id AND q.status = 'pending'), '')
		FROM activities a WHERE id = $1`, a.ID).Scan(&reference, &question); err != nil {
		i.Fatal(err)
	}
	if a.SportType != wantSport || reference != wantReference || question != wantQuestion || a.SportConflictPending != (question != "") {
		i.Fatalf("%s: sport %s, reference %s, question %q, pending %v; want %s, %s, %q",
			when, a.SportType, reference, question, a.SportConflictPending, wantSport, wantReference, wantQuestion)
	}
}

const (
	enrich  = importer.StrategyEnrichMissing
	replace = importer.StrategyReplaceAll
)

func TestStravaSportWinsAndStays(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	const question = "strava hiking/cycling"
	t.Run("new activity", func(t *testing.T) {
		i := newSportImport(t)
		if r := i.strava(ride, enrich, "Hike"); r.Imported != 1 || len(r.Errors) != 0 {
			t.Fatalf("import = %+v", r)
		}
		i.check("first import", "hiking", "cycling", question)
		for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, enrich, replace} {
			i.strava(ride, strategy, "Hike")
			i.check("strava "+string(strategy), "hiking", "cycling", question)
			i.other(ride, strategy, "cycling")
			i.check("other service "+string(strategy), "hiking", "cycling", question)
		}
		// The activity type can change again until the question is answered.
		i.strava(ride, enrich, "Run")
		i.check("changed at the service", "running", "cycling", "strava running/cycling")
		// Nothing is left to ask once Strava agrees with the recording.
		for _, strategy := range []importer.ConflictStrategy{enrich, replace} {
			i.strava(ride, strategy, "Ride")
			i.check("withdrawn "+string(strategy), "cycling", "cycling", "")
			if i.activity().SportTypeIsManual {
				t.Fatal("a withdrawn correction still counts as chosen")
			}
			i.strava(ride, strategy, "Hike")
			i.check("corrected again "+string(strategy), "hiking", "cycling", question)
		}
	})
	t.Run("stored activity", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "running")
		i.check("other service", "cycling", "cycling", "garmin running/cycling")
		i.strava(ride, importer.StrategySkip, "Hike")
		i.check("skipped", "cycling", "cycling", "garmin running/cycling")
		i.strava(ride, enrich, "Hike")
		i.check("corrected", "hiking", "cycling", question)
		i.other(ride, replace, "running")
		i.check("other service again", "hiking", "cycling", question)
	})
	t.Run("replaced activity", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		i.strava(ride, replace, "Hike")
		i.check("replaced", "hiking", "cycling", question)
	})
	t.Run("recording added later", func(t *testing.T) {
		i := newSportImport(t)
		i.strava([]byte("unreadable"), enrich, "Hike")
		i.strava(ride, enrich, "Hike")
		i.check("recording added", "hiking", "cycling", question)
		if !i.activity().SportTypeIsManual {
			t.Fatal("reprocessing would bring the recorded sport back")
		}
	})
	t.Run("sport without a recording", func(t *testing.T) {
		i := newSportImport(t)
		i.strava([]byte("unreadable"), enrich, "Hike")
		i.check("summary only", "hiking", "hiking", "")
		var id string
		if err := i.db.Pool.QueryRow(t.Context(), `UPDATE activities SET garmin_activity_id = 9001 WHERE user_id = $1 RETURNING id::text`, i.user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		i.other(ride, enrich, "cycling")
		// The recording is the reference now, so parsing it again keeps hiking.
		i.check("recording added", "hiking", "cycling", "garmin cycling/hiking")
		if !i.activity().SportTypeIsManual {
			t.Fatal("reprocessing would bring the recorded sport back")
		}
	})
}

func TestAnsweredSportStays(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	for _, tc := range []struct {
		name, want string
		answer     *database.SportConflictResolution
	}{
		{"recorded sport chosen", "cycling", &database.SportConflictResolution{SportType: "cycling"}},
		{"question dismissed", "hiking", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newSportImport(t)
			i.strava(ride, enrich, "Hike")
			if _, err := i.db.ResolveSportConflict(t.Context(), i.activity().ID, i.user, tc.answer); err != nil {
				t.Fatal(err)
			}
			for _, strategy := range []importer.ConflictStrategy{enrich, replace} {
				i.strava(ride, strategy, "Hike")
				i.other(ride, strategy, "running")
				i.check(string(strategy), tc.want, "cycling", "")
			}
		})
	}
	t.Run("edited back to the recorded sport", func(t *testing.T) {
		i := newSportImport(t)
		i.strava(ride, enrich, "Hike")
		if _, err := i.db.UpdateActivity(t.Context(), i.activity().ID, i.user, &model.ActivityUpdate{SportType: new("cycling"), SubType: new("")}); err != nil {
			t.Fatal(err)
		}
		i.strava(ride, enrich, "Hike")
		i.strava(ride, replace, "Hike")
		i.strava(ride, enrich, "Run")
		i.other(ride, enrich, "running")
		i.check("imported again", "cycling", "cycling", "")
	})
	t.Run("chosen without closing the question", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "running")
		// Choosing the sport of a group used to leave the question open.
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'swimming', sport_type_is_manual = true WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		for _, strategy := range []importer.ConflictStrategy{enrich, replace} {
			i.strava(ride, strategy, "Hike")
			i.check("imported", "swimming", "cycling", "garmin running/cycling")
		}
	})
	t.Run("chosen before the import", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		if _, err := i.db.UpdateActivity(t.Context(), i.activity().ID, i.user, &model.ActivityUpdate{SportType: new("running"), SubType: new("")}); err != nil {
			t.Fatal(err)
		}
		i.strava(ride, enrich, "Hike")
		i.strava(ride, replace, "Hike")
		i.check("imported", "running", "cycling", "")
	})
}

func TestStravaSportWithoutContradiction(t *testing.T) {
	for _, tc := range []struct {
		name         string
		activityType string
		recorded     typedef.Sport
		want         string
	}{
		{"same sport without a segment group", "Tennis", typedef.SportTennis, "tennis"},
		{"broad activity type", "Workout", typedef.SportTennis, "tennis"},
		{"no recorded sport", "Hike", typedef.SportGeneric, "hiking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newSportImport(t)
			i.strava(recordingFIT(t, sportImportStart, tc.recorded, typedef.SubSportGeneric), enrich, tc.activityType)
			i.check("imported", tc.want, tc.want, "")
		})
	}
}

// An earlier report of the same service is not a second opinion.
func TestStravaChangesItsOwnReport(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	unspecified := recordingFIT(t, sportImportStart, typedef.SportGeneric, typedef.SubSportGeneric)
	subType := func(i *sportImport) string {
		if a := i.activity(); a.SubType != nil {
			return *a.SubType
		}
		return ""
	}
	for name, file := range map[string][]byte{"no recorded sport": unspecified, "no recording": []byte("unreadable")} {
		t.Run(name, func(t *testing.T) {
			i := newSportImport(t)
			i.strava(file, enrich, "Hike")
			i.strava(file, enrich, "Run")
			i.check("changed at the service", "running", "running", "")
			if i.activity().SportTypeIsManual {
				t.Fatal("the reported sport counts as chosen")
			}
		})
	}
	t.Run("subtype", func(t *testing.T) {
		i := newSportImport(t)
		i.strava(ride, enrich, "Mountain Bike Ride")
		if got := subType(i); got != "mountain" {
			t.Fatalf("subtype %q, want mountain", got)
		}
		i.strava(ride, enrich, "Gravel Ride")
		i.check("changed at the service", "cycling", "cycling", "")
		if got := subType(i); got != "gravel_cycling" {
			t.Fatalf("subtype %q, want gravel_cycling", got)
		}
		// Less detail is no reason to change it.
		i.strava(ride, enrich, "Ride")
		if got := subType(i); got != "gravel_cycling" {
			t.Fatalf("subtype %q after a broader report, want gravel_cycling", got)
		}
		// The same after a correction in between.
		i.strava(ride, enrich, "Hike")
		i.strava(ride, enrich, "Gravel Ride")
		i.check("withdrawn", "cycling", "cycling", "")
		if a := i.activity(); a.ParsedSubType == nil || *a.ParsedSubType != "gravel_cycling" {
			t.Fatalf("reference subtype %v, want gravel_cycling", a.ParsedSubType)
		}
		i.strava(ride, enrich, "Mountain Bike Ride")
		i.check("changed after the withdrawal", "cycling", "cycling", "")
		if got := subType(i); got != "mountain" {
			t.Fatalf("subtype %q, want mountain", got)
		}
	})
	t.Run("recording and other service agree", func(t *testing.T) {
		i := newSportImport(t)
		i.strava([]byte("unreadable"), enrich, "Hike")
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET garmin_activity_id = 9001 WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		i.other(ride, enrich, "cycling")
		i.check("recording added", "hiking", "cycling", "garmin cycling/hiking")
		i.strava(ride, enrich, "Ride")
		i.check("changed at the service", "cycling", "cycling", "")
		if i.activity().SportTypeIsManual {
			t.Fatal("the agreed sport counts as chosen")
		}
	})
	t.Run("third sport contradicts the recording", func(t *testing.T) {
		i := newSportImport(t)
		i.strava([]byte("unreadable"), enrich, "Hike")
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET garmin_activity_id = 9001 WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		i.other(ride, enrich, "cycling")
		i.strava(ride, enrich, "Run")
		i.check("changed at the service", "running", "cycling", "strava running/cycling")
		i.strava(ride, enrich, "Hike")
		i.check("changed back", "hiking", "cycling", "strava hiking/cycling")
		i.strava(ride, enrich, "Ride")
		i.check("agrees with the recording", "cycling", "cycling", "")
	})
}

func TestStravaSportIsComparedWithTheRecording(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	run := recordingFIT(t, sportImportStart, typedef.SportRunning, typedef.SubSportGeneric)
	// Activities with different sports are not matched by their time.
	link := func(i *sportImport) {
		if _, err := i.db.Pool.Exec(i.Context(), `UPDATE activities SET strava_activity_id = 101 WHERE user_id = $1`, i.user); err != nil {
			i.Fatal(err)
		}
	}
	t.Run("replacing recording agrees", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		link(i)
		i.strava(run, replace, "Run")
		i.check("replaced", "running", "running", "")
	})
	t.Run("replacing recording settles the question", func(t *testing.T) {
		i := newSportImport(t)
		i.strava(ride, enrich, "Run")
		i.check("corrected", "running", "cycling", "strava running/cycling")
		i.strava(run, replace, "Run")
		i.check("replaced", "running", "running", "")
	})
	t.Run("sport set by a rule", func(t *testing.T) {
		i := newSportImport(t)
		i.strava(ride, enrich, "Ride")
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'running', sub_type = NULL WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		i.strava(ride, enrich, "Ride")
		i.check("imported again", "cycling", "cycling", "strava cycling/running")
	})
	t.Run("another recording leaves the stored one", func(t *testing.T) {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		link(i)
		i.strava(run, enrich, "Run")
		i.check("enriched", "running", "cycling", "strava running/cycling")
	})
}

func TestOpenCorrectionKeepsChangedModifiers(t *testing.T) {
	i := newSportImport(t)
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	i.strava(ride, enrich, "Hike")
	// As by adding the system tag, which leaves the question open.
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET is_indoor = true WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ activityType, want, question string }{
		{"Hike", "hiking", "strava hiking/cycling"},
		{"Run", "running", "strava running/cycling"},
		{"Ride", "cycling", ""},
	} {
		for _, strategy := range []importer.ConflictStrategy{enrich, replace} {
			i.strava(ride, strategy, step.activityType)
			i.check(step.activityType+" "+string(strategy), step.want, "cycling", step.question)
			if !i.activity().IsIndoor {
				t.Fatalf("%s %s: the indoor flag of the user is gone", step.activityType, strategy)
			}
		}
	}
}

func TestPartsDoNotCorrectTheSharedRecording(t *testing.T) {
	i := newSportImport(t)
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	i.strava(ride, enrich, "Ride", "Hike")
	i.check("two rows", "cycling", "cycling", "")
	i.strava(ride, replace, "Hike", "Ride")
	i.check("other order", "cycling", "cycling", "")
}

func TestPartsDoNotCorrectWithoutARecording(t *testing.T) {
	i := newSportImport(t)
	i.other(rideFIT(t, sportImportStart, typedef.SubSportGeneric), enrich, "cycling")
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET strava_activity_id = 101 WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	i.strava([]byte("unreadable"), enrich, "Hike", "Ride")
	i.check("shared file unreadable", "cycling", "cycling", "")
}

func TestCorrectedSportChangesTheMovingTime(t *testing.T) {
	// The second half is too slow for a ride, but not for a hike.
	file := slowingFIT(t, sportImportStart, typedef.SportCycling, typedef.SubSportGeneric, 500)
	moving := func(i *sportImport) int {
		t.Helper()
		if a := i.activity(); a.MovingTimeS != nil {
			return int(*a.MovingTimeS)
		}
		return 0
	}
	ride, hike := newSportImport(t), newSportImport(t)
	ride.strava(file, enrich, "Ride")
	hike.strava(file, enrich, "Hike")
	asRide, asHike := moving(ride), moving(hike)
	if asRide >= asHike {
		t.Fatalf("moving time %d as a ride and %d as a hike, want a difference", asRide, asHike)
	}
	ride.strava(file, enrich, "Hike")
	if got := moving(ride); got != asHike {
		t.Fatalf("moving time %d after the correction, want %d", got, asHike)
	}
	ride.strava(file, enrich, "Ride")
	if got := moving(ride); got != asRide {
		t.Fatalf("moving time %d after the withdrawal, want %d", got, asRide)
	}
	// The values of another file are not touched.
	other := newSportImport(t)
	other.strava(file, enrich, "Ride")
	if _, err := other.db.Pool.Exec(t.Context(), `UPDATE activities SET file_hash = 'other' WHERE user_id = $1`, other.user); err != nil {
		t.Fatal(err)
	}
	other.strava(file, enrich, "Hike")
	other.check("another original", "hiking", "cycling", "strava hiking/cycling")
	if got := moving(other); got != asRide {
		t.Errorf("another original: moving time %d after the correction, want %d", got, asRide)
	}

	// A trimmed activity gets the time of its part, here the slow half.
	trimmed := newSportImport(t)
	trimmed.strava(file, enrich, "Ride")
	id, from, to := trimmed.activity().ID, sportImportStart.Add(15*time.Second), sportImportStart.Add(30*time.Second)
	if err := trimmed.db.WithActivityStreamsLock(t.Context(), id, func(tx pgx.Tx) error {
		_, _, err := activityedit.RecordTrimTx(t.Context(), trimmed.db, tx, activityedit.Trim{ActivityID: id, UserID: trimmed.user, Start: &from, End: &to})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	trimmed.strava(file, enrich, "Hike")
	trimmed.check("trimmed activity", "hiking", "cycling", "strava hiking/cycling")
	if got := moving(trimmed); got != 15 {
		t.Errorf("trimmed activity: moving time %d after the correction, want 15", got)
	}
	trimmed.strava(file, enrich, "Ride")
	if got := moving(trimmed); got != 0 {
		t.Errorf("trimmed activity: moving time %d after the withdrawal, want 0", got)
	}
}

// The sport and the moving time are written together, so a retry after an error
// finds neither or both.
func TestFailedCorrectionIsRepeated(t *testing.T) {
	file := slowingFIT(t, sportImportStart, typedef.SportCycling, typedef.SubSportGeneric, 500)
	i := newSportImport(t)
	i.strava(file, enrich, "Ride")
	before := i.activity()
	fn := "fail_totals_" + before.ID[:8]
	exec := func(q string) {
		t.Helper()
		if _, err := i.db.Pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	drop := func() { exec(`DROP FUNCTION IF EXISTS "` + fn + `"() CASCADE`) }
	t.Cleanup(drop)
	exec(`CREATE FUNCTION "` + fn + `"() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced totals failure'; END $$`)
	exec(`CREATE TRIGGER "` + fn + `" BEFORE INSERT OR UPDATE ON activity_value_decisions
		FOR EACH ROW WHEN (NEW.activity_id = '` + before.ID + `') EXECUTE FUNCTION "` + fn + `"()`)
	if r := i.strava(file, enrich, "Hike"); len(r.Errors) != 1 {
		t.Fatalf("import = %+v, want an error", r)
	}
	i.check("failed", "cycling", "cycling", "")
	drop()
	i.strava(file, enrich, "Hike")
	i.check("repeated", "hiking", "cycling", "strava hiking/cycling")
	if a := i.activity(); a.MovingTimeS == nil || *a.MovingTimeS <= *before.MovingTimeS {
		t.Fatalf("moving time %v after the correction, want more than %d", a.MovingTimeS, *before.MovingTimeS)
	}
}

func TestOtherActivityWithTheSameRecordingKeepsTheSport(t *testing.T) {
	i := newSportImport(t)
	file := recordingFIT(t, sportImportStart, typedef.SportGeneric, typedef.SubSportGeneric)
	i.strava(file, enrich, "Hike")
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET strava_activity_id = 999 WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	i.strava(file, enrich, "Run")
	i.check("other activity", "hiking", "hiking", "")
}

func TestInterruptedImportStillAsksAboutTheSport(t *testing.T) {
	i := newSportImport(t)
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	i.fs = failingOnce{i.fs, new(bool)}
	if r := i.strava(ride, importer.StrategySkip, "Hike"); len(r.Errors) != 1 {
		t.Fatalf("import = %+v, want a storage error", r)
	}
	// As if the process had ended right after the insert.
	if _, err := i.db.Pool.Exec(t.Context(), `DELETE FROM import_queue WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET sport_conflict_pending = false, sport_type_is_manual = false,
		parsed_sport_type = sport_type, parsed_sub_type = sub_type WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	if r := i.strava(ride, importer.StrategySkip, "Hike"); r.Imported != 1 || len(r.Errors) != 0 {
		t.Fatalf("retry = %+v", r)
	}
	i.check("retry", "hiking", "cycling", "strava hiking/cycling")
}

func TestStoredActivityGetsDescriptionAndCommute(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	state := func(i *sportImport) (string, bool) {
		a := i.activity()
		if a.Description == nil {
			return "", a.IsCommute
		}
		return *a.Description, a.IsCommute
	}
	for _, strategy := range []importer.ConflictStrategy{enrich, replace} {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		i.strava(ride, strategy, "Ride")
		if text, commute := state(i); text != "Synthetic text" || !commute {
			t.Fatalf("%s: description %q, commute %v", strategy, text, commute)
		}
		// Changes made afterwards stay.
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET description = 'Own text', is_commute = false WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		i.strava(ride, strategy, "Ride")
		if text, commute := state(i); text != "Own text" || commute {
			t.Fatalf("%s again: description %q, commute %v", strategy, text, commute)
		}
		// So does a description that has been cleared.
		if _, err := i.db.UpdateActivity(t.Context(), i.activity().ID, i.user, &model.ActivityUpdate{ClearDescription: new(true)}); err != nil {
			t.Fatal(err)
		}
		i.strava(ride, strategy, "Ride")
		if text, _ := state(i); text != "" {
			t.Fatalf("%s brought the cleared description back: %q", strategy, text)
		}
	}
}

func TestInterruptedImportOfAnotherServiceGetsRowMetadata(t *testing.T) {
	ride := rideFIT(t, sportImportStart, typedef.SubSportGeneric)
	for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, enrich, replace} {
		i := newSportImport(t)
		i.other(ride, enrich, "cycling")
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		if r := i.strava(ride, strategy, "Ride"); len(r.Errors) != 0 {
			t.Fatalf("%s: %+v", strategy, r)
		}
		a := i.activity()
		if a.ImportPendingHash != nil || a.StravaActivityID == nil || !a.IsCommute || a.Description == nil || *a.Description != "Synthetic text" {
			t.Fatalf("%s: pending %v, Strava ID %v, commute %v, description %v", strategy, a.ImportPendingHash, a.StravaActivityID, a.IsCommute, a.Description)
		}
	}
}

func TestStravaLinkAndCommutesAreStoredTogether(t *testing.T) {
	i := newSportImport(t)
	i.strava(multisportFIT(t, sportImportStart, 1), enrich, "Triathlon")
	var id, leg, legHash string
	if err := i.db.Pool.QueryRow(t.Context(), `WITH cleared AS (
			UPDATE activities SET strava_activity_id = NULL, is_commute = false WHERE user_id = $1 RETURNING id, parent_id, file_hash)
		SELECT parent_id::text, id::text, file_hash FROM cleared WHERE parent_id IS NOT NULL LIMIT 1`, i.user).Scan(&id, &leg, &legHash); err != nil {
		t.Fatal(err)
	}
	stravaID := int64(777)
	link := func(ctx context.Context) (bool, error) {
		flagged, _, err := i.db.BackfillRecordingIDs(ctx, id, &model.Activity{UserID: i.user, StravaActivityID: &stravaID}, legHash)
		return flagged, err
	}
	state := func() (linked bool, commutes int) {
		t.Helper()
		if err := i.db.Pool.QueryRow(t.Context(), `SELECT bool_or(strava_activity_id IS NOT NULL), count(*) FILTER (WHERE is_commute)
			FROM activities WHERE user_id = $1`, i.user).Scan(&linked, &commutes); err != nil {
			t.Fatal(err)
		}
		return linked, commutes
	}
	// The import ends while it waits for the leg.
	tx, err := i.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE`, leg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := link(ctx); err == nil {
		t.Fatal("the locked leg was flagged")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if linked, commutes := state(); linked || commutes != 0 {
		t.Fatalf("linked = %v with %d commutes, want neither", linked, commutes)
	}
	for _, want := range []bool{true, false} {
		if flagged, err := link(t.Context()); err != nil || flagged != want {
			t.Fatalf("flagged = %v, error %v, want %v", flagged, err, want)
		}
	}
	if linked, commutes := state(); !linked || commutes != 2 {
		t.Fatalf("linked = %v with %d commutes, want the recording and one leg", linked, commutes)
	}
}

func TestStoredRecordingGetsRowMetadata(t *testing.T) {
	file := multisportFIT(t, sportImportStart, 1)
	i := newSportImport(t)
	svc := importer.NewService(i.db, i.fs, nil)
	defer svc.Close()
	importOther := func(meta importer.ImportMetadata) *importer.MultisportResult {
		t.Helper()
		sessions, err := fitimport.ParseMultiSessionFIT(file, "synthetic.fit")
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(file)
		result, err := svc.ProcessMultisport(t.Context(), i.user, sessions, file, hex.EncodeToString(hash[:]), "fit", "synthetic.fit", meta)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	importOther(importer.ImportMetadata{SourcePlatform: "webui"})
	state := func() (described, commutes int) {
		t.Helper()
		if err := i.db.Pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE description = 'Synthetic text' AND parent_id IS NULL),
			count(*) FILTER (WHERE is_commute) FROM activities WHERE user_id = $1`, i.user).Scan(&described, &commutes); err != nil {
			t.Fatal(err)
		}
		return described, commutes
	}
	i.strava(file, importer.StrategySkip, "Triathlon")
	if described, commutes := state(); described != 0 || commutes != 0 {
		t.Fatalf("skipped recording changed: %d descriptions, %d commutes", described, commutes)
	}
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET strava_activity_id = NULL WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	i.strava(file, enrich, "Triathlon")
	if described, commutes := state(); described != 1 || commutes != 3 {
		t.Fatalf("%d descriptions, %d commutes; want the recording described and all three activities flagged", described, commutes)
	}
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET is_commute = false WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET description = '' WHERE user_id = $1 AND parent_id IS NULL`, i.user); err != nil {
		t.Fatal(err)
	}
	i.strava(file, enrich, "Triathlon")
	if described, commutes := state(); described != 0 || commutes != 0 {
		t.Fatalf("a repeated import brought back what was cleared: %d descriptions, %d commutes", described, commutes)
	}
}

func TestMergedRecordingGetsRowMetadata(t *testing.T) {
	file := multisportFIT(t, sportImportStart, 1)
	hash := sha256.Sum256(file)
	i := newSportImport(t)
	// Older versions stored a recording with several sports as one activity.
	if _, err := i.db.InsertActivity(t.Context(), i.user, &model.ActivityData{
		SportType: "cycling", StartedAt: sportImportStart, FileHash: hex.EncodeToString(hash[:]),
	}); err != nil {
		t.Fatal(err)
	}
	i.strava(file, importer.StrategySkip, "Triathlon")
	if a := i.activity(); a.Description != nil || a.IsCommute {
		t.Fatalf("skipped recording changed: %+v", a)
	}
	if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET strava_activity_id = NULL WHERE user_id = $1`, i.user); err != nil {
		t.Fatal(err)
	}
	i.strava(file, enrich, "Triathlon")
	if a := i.activity(); a.Description == nil || *a.Description != "Synthetic text" || !a.IsCommute || a.SportType != "cycling" {
		t.Fatalf("description %v, commute %v, sport %s", a.Description, a.IsCommute, a.SportType)
	}
}

func TestResumedRecordingCountsAsImported(t *testing.T) {
	i := newSportImport(t)
	file := multisportFIT(t, sportImportStart, 1)
	i.fs = failingOnce{i.fs, new(bool)}
	if r := i.strava(file, enrich, "Triathlon"); r.Imported != 0 || len(r.Errors) != 1 {
		t.Fatalf("import = %+v, want a storage error", r)
	}
	for n, imported := range []int{1, 0} {
		if r := i.strava(file, enrich, "Triathlon"); r.Imported != imported || r.Skipped != 1-imported || len(r.Errors) != 0 {
			t.Fatalf("retry %d = %+v, want %d imported", n+1, r, imported)
		}
	}
}

func TestUnsplitRecordingCompletesWithTakenID(t *testing.T) {
	for _, pending := range []bool{false, true} {
		i := newSportImport(t)
		svc := importer.NewService(i.db, i.fs, nil)
		defer svc.Close()
		file := twoSessionFIT(t, sportImportStart, 1, true)
		sum := sha256.Sum256(file)
		hash := hex.EncodeToString(sum[:])
		data := &model.ActivityData{SportType: "cycling", StartedAt: sportImportStart, FileHash: hash}
		if pending {
			data.ImportPendingHash = hash
		}
		original, err := i.db.InsertActivity(t.Context(), i.user, data)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := i.db.Pool.Exec(t.Context(), `INSERT INTO activities(user_id,file_hash,sport_type,started_at,strava_activity_id) VALUES($1,'another','running',now(),311)`, i.user); err != nil {
			t.Fatal(err)
		}
		sessions, err := fitimport.ParseMultiSessionFIT(file, "legs.fit")
		if err != nil {
			t.Fatal(err)
		}
		meta := importer.ImportMetadata{ConflictStrategy: importer.StrategyReplaceAll, StravaActivityID: 311, RecordingDescription: "Morning ride"}
		if pending {
			meta.ConflictStrategy = importer.StrategySkip
		}
		run := func(fs shadowfs.ShadowFS) (*importer.MultisportResult, error) {
			meta.SaveOriginal = importer.RecordingStore(fs, i.user, "legs.fit", hash, file, importer.MultisportActivitySchemaTagsInput("fit", "strava", sessions))
			return svc.ProcessMultisport(t.Context(), i.user, sessions, file, hash, "fit", "legs.fit", meta)
		}
		_, err = run(failingOnce{i.fs, new(bool)})
		if err == nil {
			t.Error("storage failure ignored")
		}
		old, err := i.db.GetActivity(t.Context(), original.ID)
		if err != nil || old.Description != nil || old.StravaActivityID != nil {
			t.Fatalf("changed before storage: %v", err)
		}
		res, err := run(i.fs)
		if err != nil || !res.IDTaken || !res.RecordingStored || !res.Unsplit || res.RecordingReplaced {
			t.Errorf("pending=%t: %+v %v", pending, res, err)
		}
		a, err := i.db.GetActivity(t.Context(), original.ID)
		if err != nil || a.ImportPendingHash != nil || a.Description == nil || *a.Description != "Morning ride" || a.StravaActivityID != nil {
			t.Errorf("missing description or wrong ID: %v", err)
		}
	}
}
