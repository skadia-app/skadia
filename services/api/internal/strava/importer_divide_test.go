package strava

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// threeRows are the activities of the recording, in another order and with a
// break before the last one.
func (i *trimImport) threeRows() string {
	return i.row(103, "Third", "copy.gpx", 14*time.Minute, 20*time.Minute) +
		i.row(101, "First", "ride.gpx", 0, 5*time.Minute) + i.row(102, "Second", "ride.gpx", 5*time.Minute, 12*time.Minute)
}

// threeRowsWithGear returns the CSV with the gear of the second activity.
func (i *trimImport) threeRowsWithGear(gear string) string {
	lines := strings.Split(strings.TrimSuffix(exportHeader+i.threeRows(), "\n"), "\n")
	for n, value := range []string{"Activity Gear", "", "", gear} {
		lines[n] += "," + value + "\n"
	}
	return strings.Join(lines, "")
}

// The first point of the file has no distance yet.
var threeActivities = []string{
	"strava 101, 300 s from 0 s, 970 m, +28 -0, hr 133/171, 432 kcal, load 21, edited t, 31 of 121 points, edits split,split",
	"strava 102, 420 s from 300 s, 1400 m, +40 -0, hr 133/171, 432 kcal, load 21, edited t, 43 of 55 points, edits split,trim",
	"strava 103, 360 s from 840 s, 1200 m, +34 -0, hr 133/171, 432 kcal, load 21, edited t, 37 of 37 points, edits split",
}

func (i *trimImport) checkAll(step string, want ...string) {
	i.Helper()
	var got []string
	for _, a := range i.stored() {
		got = append(got, a.State)
	}
	if !slices.Equal(got, want) {
		i.Errorf("%s:\n%s\nwant\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (i *trimImport) exec(sql string, args ...any) {
	i.Helper()
	if _, err := i.db.Pool.Exec(i.Context(), sql, args...); err != nil {
		i.Fatal(err)
	}
}

func (i *trimImport) titles() (titles string) {
	i.Helper()
	if err := i.db.Pool.QueryRow(i.Context(), `SELECT string_agg(COALESCE(title, '-'), ',' ORDER BY started_at) FROM activities WHERE user_id = $1`, i.user).Scan(&titles); err != nil {
		i.Fatal(err)
	}
	return titles
}

// Each row gets an activity with its own details, and another import finds all
// of them again.
func TestImportDividesARecording(t *testing.T) {
	i := newTrimImport(t)
	if result := i.run(i.threeRows()); result.Imported != 3 || result.Skipped != 0 || len(result.Review) != 0 {
		t.Errorf("import = %+v", result)
	}
	i.checkAll("first import", threeActivities...)
	if titles := i.titles(); titles != "First,Second,Third" {
		t.Errorf("titles = %s", titles)
	}
	if history := i.history(); history != "completed, completed, completed" {
		t.Errorf("history = %s", history)
	}
	for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
		result := i.runWith(i.threeRows(), importer.ImportOptions{ConflictStrategy: strategy}, trackGPX("synthetic", planStart, 121))
		if result.Imported != 0 || result.Skipped != 3 || len(result.Review) != 0 {
			t.Errorf("%s = %+v", strategy, result)
		}
		i.checkAll(string(strategy), threeActivities...)
	}
}

// The first activity decides for all of them.
func TestDateFilterOfADividedRecording(t *testing.T) {
	track := trackGPX("synthetic", planStart, 121)
	i := newTrimImport(t)
	from := importer.ImportOptions{DateFrom: new(planStart.Add(time.Minute))}
	if result := i.runWith(i.threeRows(), from, track); result.Imported != 0 || result.Skipped != 3 || len(i.stored()) != 0 {
		t.Errorf("first one filtered: %+v", result)
	}
	to := importer.ImportOptions{DateUntil: new(planStart.Add(time.Minute))}
	if result := i.runWith(i.threeRows(), to, track); result.Imported != 3 {
		t.Errorf("others filtered: %+v", result)
	}
	i.checkAll("others filtered", threeActivities...)
}

// A recording that was imported as a whole stays that way.
func TestImportDoesNotDivideAStoredRecording(t *testing.T) {
	i := newTrimImport(t)
	i.run(i.row(101, "First", "ride.gpx", 0, 20*time.Minute))
	before := i.stored()
	i.exec(`DELETE FROM import_log WHERE user_id = $1`, i.user)
	result := i.run(i.threeRows())
	if result.Imported != 0 || result.Skipped != 3 || len(result.Review) != 0 {
		t.Errorf("import = %+v", result)
	}
	if after := i.stored(); !slices.Equal(after, before) {
		t.Errorf("activities = %+v, want %+v", after, before)
	}
	if history := i.history(); history != "completed, skipped shared_recording, skipped shared_recording" && history != "skipped duplicate, skipped shared_recording, skipped shared_recording" {
		t.Errorf("history = %s", history)
	}
}

// If only the activity of one row is there, the import neither adds the whole
// recording next to it nor gives it to that activity. Its sport follows the row,
// wherever that stands, unless the row lists another time.
func TestImportNextToAnActivityOfTheRecording(t *testing.T) {
	for _, held := range []struct {
		id       int
		from, to time.Duration
		file     string
	}{
		{101, 0, 5 * time.Minute, ""}, {102, 5 * time.Minute, 12 * time.Minute, ""},
		{102, 5 * time.Minute, 12 * time.Minute, "own.gpx"}, {101, 0, 20 * time.Minute, ""},
	} {
		for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
			t.Run(fmt.Sprintf("%d until %s, %q, %s", held.id, held.to, held.file, strategy), func(t *testing.T) {
				i := newTrimImport(t)
				known := strings.Replace(i.row(held.id, "Known", held.file, held.from, held.to), ",Ride,", ",Hike,", 1)
				other := held.to == 20*time.Minute
				if other {
					known = strings.Replace(known, ",432,21", ",,", 1)
				}
				source := writeTestStravaExport(t, exportHeader+known, "", map[string]string{"own.gpx": trackGPX("own", planStart.Add(held.from), 43)})
				if _, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc}); err != nil {
					t.Fatal(err)
				}
				before := i.stored()
				i.exec(`DELETE FROM import_log WHERE user_id = $1`, i.user)
				result := i.runWith(i.threeRows(), importer.ImportOptions{ConflictStrategy: strategy}, trackGPX("synthetic", planStart, 121))
				if result.Imported != 0 || result.Skipped != 3 || len(result.Review) != 0 {
					t.Errorf("import = %+v", result)
				}
				if after := i.stored(); len(before) != 1 || !slices.Equal(after, before) {
					t.Errorf("activities = %+v, want %+v", after, before)
				}
				if history := i.history(); strings.Count(history, "shared_recording") != map[bool]int{false: 2, true: 3}[other] {
					t.Errorf("history = %s", history)
				}
				var sport string
				want := map[bool]string{true: "hiking", false: "cycling"}[other || strategy == importer.StrategySkip]
				if err := i.db.Pool.QueryRow(t.Context(), `SELECT sport_type FROM activities WHERE id = $1`, before[0].ID).Scan(&sport); err != nil || sport != want {
					t.Errorf("sport = %s, want %s, %v", sport, want, err)
				}
				var linked int
				if err := i.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM import_log WHERE user_id = $1 AND activity_id = $2`, i.user, before[0].ID).Scan(&linked); err != nil || linked != 3 {
					t.Errorf("%d rows of the history name the activity, %v", linked, err)
				}
			})
		}
	}
}

// The import of such an activity is finished if it was interrupted, but not with
// the values of another time.
func TestImportNextToAnUnfinishedActivity(t *testing.T) {
	for name, tc := range map[string]struct {
		to     time.Duration
		moving int // the row names none
	}{"same time": {5 * time.Minute, 0}, "other time": {20 * time.Minute, 240}} {
		t.Run(name, func(t *testing.T) {
			i := newTrimImport(t)
			i.run(i.row(101, "Known", "", 0, tc.to))
			i.exec(`UPDATE activities SET import_pending_hash = file_hash, moving_time_s = 240 WHERE user_id = $1`, i.user)
			before := i.stored()
			i.run(i.threeRows())
			if after := i.stored(); len(before) != 1 || !slices.Equal(after, before) {
				t.Errorf("activities = %+v, want %+v", after, before)
			}
			var moving int
			var pending bool
			if err := i.db.Pool.QueryRow(t.Context(), `SELECT COALESCE(moving_time_s, 0), import_pending_hash IS NOT NULL FROM activities WHERE user_id = $1`, i.user).Scan(&moving, &pending); err != nil {
				t.Fatal(err)
			}
			if pending != (name == "other time") || moving != tc.moving {
				t.Errorf("unfinished %v, moving time %d s", pending, moving)
			}
		})
	}
}

// The first and the last part begin and end with the recording, not with its
// points. Their rows still tell the calories and the load.
func TestDividedRecordingWithOtherTimesInItsHeader(t *testing.T) {
	const m = time.Minute
	i := newTrimImport(t)
	rows := i.row(101, "First", "ride.fit", 0, 10*m) + i.row(102, "Second", "ride.fit", 10*m, 20*m)
	i.runWith(rows, importer.ImportOptions{}, string(recordedFIT(t, planStart.Add(-2*m), planStart.Add(22*m))))
	i.checkAll("import",
		"strava 101, 720 s from -120 s, 3000 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 121 points, edits split",
		"strava 102, 720 s from 600 s, 3000 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 61 points, edits split")
}

// If the gear of one row cannot be looked up, no part is created without the
// details of its row. The next import creates all of them.
func TestDividedImportWithAFailedLookup(t *testing.T) {
	i := newTrimImport(t)
	run := func(gear string) *ImportResult {
		t.Helper()
		track := trackGPX("synthetic", planStart, 121)
		source := writeTestStravaExport(t, i.threeRowsWithGear(gear), "", map[string]string{"ride.gpx": track, "copy.gpx": track})
		result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	// A NUL character reaches the database, which rejects it.
	if result := run("\x00"); result.Imported != 0 || len(result.Errors) != 3 || len(i.stored()) != 0 {
		t.Errorf("failed lookup: %+v", result)
	}
	if result := run(""); result.Imported != 3 || len(result.Errors) != 0 {
		t.Errorf("next import: %+v", result)
	}
	i.checkAll("next import", threeActivities...)
}

// Every part has the text and the gear of its own row.
func TestDividedImportDescribesEachPart(t *testing.T) {
	i := newTrimImport(t)
	for _, name := range []string{"Alpha", "Beta"} {
		i.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, $2, 'bike', 'bike')`, i.user, name)
	}
	with := func(row, gear, text string) string {
		return strings.TrimSuffix(row, "\n") + "," + gear + "," + text + "\n"
	}
	csv := with(exportHeader, "Activity Gear", "Activity Description") +
		with(i.row(101, "First", "ride.gpx", 0, 5*time.Minute), "Alpha", "Morning") +
		with(i.row(102, "Second", "ride.gpx", 5*time.Minute, 12*time.Minute), "Beta", "") +
		with(i.row(103, "Third", "ride.gpx", 12*time.Minute, 20*time.Minute), "Unknown", "Evening")
	for round, want := range []int{3, 0} {
		source := writeTestStravaExport(t, csv, "", map[string]string{"ride.gpx": trackGPX("synthetic", planStart, 121)})
		result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc})
		if err != nil || result.Imported != want || len(result.Errors) != 0 {
			t.Fatalf("round %d: %+v, %v", round+1, result, err)
		}
		if round == 0 && (len(result.Review) != 1 || result.Review[0].Reason != importutil.ReviewActivityGear || result.Review[0].Names[0] != "Third") {
			t.Errorf("review = %+v", result.Review)
		}
		var got string
		if err := i.db.Pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws(' ', a.title, a.description,
				(SELECT string_agg(g.name, '+') FROM activity_gear_assignments s JOIN gear g ON g.id = s.gear_id WHERE s.activity_id = a.id)), ', ' ORDER BY a.started_at)
			FROM activities a WHERE a.user_id = $1`, i.user).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "First Morning Alpha, Second Beta, Third Evening" {
			t.Errorf("round %d: %s", round+1, got)
		}
	}
}

// An ID that belongs to an activity at another time stays there.
func TestDividedImportWithATakenID(t *testing.T) {
	i := newTrimImport(t)
	i.run(i.row(102, "Other day", "", 48*time.Hour, 49*time.Hour))
	i.exec(`DELETE FROM import_log WHERE user_id = $1`, i.user)
	result := i.run(i.threeRows())
	if result.Imported != 3 || len(result.Review) != 1 || result.Review[0].Reason != importutil.ReviewIDTaken || result.Review[0].Names[0] != "Second" {
		t.Errorf("import = %+v", result)
	}
	if history := i.history(); strings.Count(history, "completed") != 3 {
		t.Errorf("history = %s", history)
	}
	i.checkAll("import", threeActivities[0], strings.Replace(threeActivities[1], "strava 102", "strava ", 1), threeActivities[2],
		i.stored()[3].State)
}

// The file is stored once. If a part fails, its row and the one of the first
// part say so, and the next import completes both.
func TestDividedImportWithAFailedPart(t *testing.T) {
	i := newTrimImport(t)
	dir := t.TempDir()
	files := shadowfs.NewUnifiedShadowFS(i.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 50<<20, "", "", "")
	i.svc.ShadowFS = files
	fn := "fail_part_" + i.user[:8]
	i.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF EXISTS (SELECT 1 FROM activities WHERE id = NEW.activity_id AND user_id = '` + i.user + `'::uuid AND strava_activity_id = 102)
		THEN RAISE EXCEPTION 'injected failure'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_tracks FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	remove := func() { i.exec(`DROP TRIGGER ` + fn + ` ON activity_tracks; DROP FUNCTION ` + fn + `()`) }
	run := func() *ImportResult {
		t.Helper()
		track := trackGPX("synthetic", planStart, 121)
		source := writeTestStravaExport(t, i.threeRowsWithGear("Unknown"), "", map[string]string{"ride.gpx": track, "copy.gpx": track})
		result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc, ShadowFS: files})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := run()
	remove()
	unknownGear := func(result *ImportResult) bool {
		return len(result.Review) == 1 && result.Review[0].Reason == importutil.ReviewActivityGear && result.Review[0].Names[0] == "Second"
	}
	if first.Imported != 1 || len(first.Errors) != 2 || !unknownGear(first) {
		t.Errorf("interrupted import = %+v", first)
	}
	if again := run(); again.Imported != 2 || again.Skipped != 1 || len(again.Errors) != 0 || !unknownGear(again) {
		t.Errorf("next import = %+v", again)
	}
	i.checkAll("next import", threeActivities...)
	var stored, linked, pending, named int
	if err := i.db.Pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM user_files WHERE user_id = $1 AND file_type = 'activity' AND content_type = 'application/xml'),
			count(a.file_id), count(a.import_pending_hash),
			(SELECT count(*) FROM activity_edits e JOIN activities f ON f.user_id = e.user_id AND f.file_id::text = e.edit_data->>'source_file_id' WHERE e.user_id = $1)
		FROM activities a WHERE a.user_id = $1`, i.user).Scan(&stored, &linked, &pending, &named); err != nil {
		t.Fatal(err)
	}
	if stored != 1 || linked != 1 || pending != 0 || named != 2 {
		t.Errorf("%d files, %d linked, %d unfinished, %d parts name it", stored, linked, pending, named)
	}
}
