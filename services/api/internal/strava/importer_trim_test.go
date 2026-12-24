package strava

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

type trimImport struct {
	*testing.T
	db   *database.DB
	user string
	svc  *importer.Service
}

func newTrimImport(t *testing.T) *trimImport {
	t.Helper()
	db := &database.DB{Pool: testdb.Open(t)}
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	return &trimImport{T: t, db: db, user: insertStravaTestUser(t, db), svc: svc}
}

// run imports the rows with a recording of 20 minutes, 121 points with 1 m of
// ascent each, under two names.
func (i *trimImport) run(rows string) *ImportResult {
	i.Helper()
	return i.runWith(rows, importer.ImportOptions{}, trackGPX("synthetic", planStart, 121))
}

func (i *trimImport) runWith(rows string, options importer.ImportOptions, file string) *ImportResult {
	i.Helper()
	source := writeTestStravaExport(i.T, "Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time,Distance,Distance,"+
		"Elevation Gain,Elevation Loss,Average Speed,Average Heart Rate,Max Heart Rate,Max Heart Rate,Calories,Training Load\n"+rows, "",
		map[string]string{"ride.gpx": file, "copy.gpx": file, "ride.fit": file})
	result, err := (&ActivitiesImporter{}).Import(i.Context(), ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc,
		Options: options})
	if err != nil || len(result.Errors) != 0 {
		i.Fatalf("import = %+v, %v", result, err)
	}
	return result
}

// history returns what the import history says about each row, oldest first.
func (i *trimImport) history() (entries string) {
	i.Helper()
	if err := i.db.Pool.QueryRow(i.Context(), `SELECT string_agg(concat_ws(' ', status, skip_reason, error_msg), ', ' ORDER BY created_at)
		FROM import_log WHERE user_id = $1`, i.user).Scan(&entries); err != nil {
		i.Fatal(err)
	}
	return entries
}

func (i *trimImport) row(id int, name, file string, from, to time.Duration) string {
	return fmt.Sprintf("%d,\"%s\",Ride,%s,%s,%d,9.9,9900,777,555,9.5,133,170,171,432,21\n", id, planStart.Add(from).Format("02.01.2006, 15:04:05"), name, file, int((to-from)/time.Second))
}

// stored describes the only activity of the account.
func (i *trimImport) stored() (id, state string) {
	i.Helper()
	rows, err := i.db.Pool.Query(i.Context(), `
		SELECT id, format('strava %s, %s s from %s s, %s m, +%s -%s, hr %s/%s, %s kcal, load %s, edited %s, %s of %s points, edits %s',
			strava_activity_id, elapsed_time_s, extract(epoch FROM started_at - $2)::int, round(distance_m::numeric, -1), round(elevation_gain_m), round(elevation_loss_m),
			avg_heart_rate, max_heart_rate, total_calories, tss, has_edits,
			(SELECT point_count FROM activity_tracks WHERE activity_id = a.id), (SELECT count(*) FROM activity_streams WHERE activity_id = a.id),
			(SELECT string_agg(edit_type, ',') FROM activity_edits WHERE activity_id = a.id))
		FROM activities a WHERE user_id = $1`, i.user, planStart)
	if err != nil {
		i.Fatal(err)
	}
	type activity struct{ ID, State string }
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[activity])
	if err != nil || len(all) != 1 {
		i.Fatalf("activities = %+v, %v", all, err)
	}
	return all[0].ID, all[0].State
}

func (i *trimImport) check(step, want string) string {
	i.Helper()
	id, got := i.stored()
	if got != want {
		i.Errorf("%s:\n%s, want\n%s", step, got, want)
	}
	return id
}

// The points name the values of the part. Only what they cannot know comes from
// the row, and discarding the trim shows the values of the recording.
func TestImportTrimsToTheActivityOfTheExport(t *testing.T) {
	i := newTrimImport(t)
	row := i.row(101, "Cut", "ride.gpx", 5*time.Minute, 15*time.Minute)
	const cut = "strava 101, 600 s from 300 s, 2000 m, +58 -0, hr 133/171, 432 kcal, load 21, edited t, 61 of 121 points, edits trim"
	if result := i.run(row); result.Imported != 1 || len(result.Review) != 0 {
		t.Errorf("import = %+v", result)
	}
	id := i.check("first import", cut)
	if result := i.run(row); result.Imported != 0 || result.Skipped != 1 || len(result.Review) != 0 {
		t.Errorf("second import = %+v", result)
	}
	i.check("second import", cut)

	if err := i.db.WithActivityStreamsLock(t.Context(), id, func(tx pgx.Tx) error {
		_, _, err := activityedit.DiscardTrimsTx(t.Context(), i.db, tx, id, i.user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const whole = "strava 101, 1200 s from 0 s, 4010 m, +118 -, hr /,  kcal, load , edited t, 121 of 121 points, edits "
	i.check("discarded", whole)
	i.run(row)
	i.check("imported after discarding", whole)
}

// A device can start before its first point and stop after the last one, or
// write points after it was stopped. The export knows neither.
func TestTrimmedRecordingWithOtherTimesInItsHeader(t *testing.T) {
	const m = time.Minute
	for name, tc := range map[string]struct {
		from, to time.Duration
		want     string
	}{
		"whole": {0, 20 * m, "strava 101, 1440 s from -120 s, 9900 m, +777 -555, hr 133/171, 432 kcal, load 21, edited f,  of 121 points, edits "},
		"start": {5 * m, 20 * m, "strava 101, 900 s from 300 s, 4500 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 121 points, edits trim"},
		"end":   {0, 15 * m, "strava 101, 900 s from 0 s, 4500 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 121 points, edits trim"},

		"stopped, whole":            {0, 15 * m, "strava 101, 900 s from 0 s, 9900 m, +777 -555, hr 133/171, 432 kcal, load 21, edited f,  of 121 points, edits "},
		"stopped, start":            {5 * m, 15 * m, "strava 101, 600 s from 300 s, 3000 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 121 points, edits trim"},
		"stopped, start, all after": {5 * m, 20 * m, "strava 101, 600 s from 300 s, 3000 m, + -, hr 133/171, 432 kcal, load 21, edited t,  of 121 points, edits trim"},
	} {
		t.Run(name, func(t *testing.T) {
			file := recordedFIT(t, planStart.Add(-2*m), planStart.Add(22*m))
			if strings.HasPrefix(name, "stopped") {
				file = recordedFIT(t, planStart, planStart.Add(15*m))
			}
			i := newTrimImport(t)
			i.runWith(i.row(101, "Cut", "ride.fit", tc.from, tc.to), importer.ImportOptions{}, string(file))
			i.check(name, tc.want)
		})
	}
}

// An activity from an earlier import keeps its period. Its totals were those
// of the part, which only replacing them corrects.
func TestImportOfAStoredActivityTheExportTrims(t *testing.T) {
	for strategy, want := range map[importer.ConflictStrategy]string{
		importer.StrategySkip:          "9900 m, +777 -555, hr 133/171, 432 kcal, load 21",
		importer.StrategyEnrichMissing: "9900 m, +777 -555, hr 133/171, 432 kcal, load 21",
		importer.StrategyReplaceAll:    "4010 m, +118 -, hr /,  kcal, load ",
	} {
		t.Run(string(strategy), func(t *testing.T) {
			i := newTrimImport(t)
			i.run(i.row(101, "Cut", "ride.gpx", 0, 20*time.Minute))
			result := i.runWith(i.row(101, "Cut", "ride.gpx", 5*time.Minute, 15*time.Minute), importer.ImportOptions{ConflictStrategy: strategy}, trackGPX("synthetic", planStart, 121))
			if len(result.Review) != 0 {
				t.Errorf("review = %+v", result.Review)
			}
			i.check("imported again", "strava 101, 1200 s from 0 s, "+want+", edited f, 121 of 121 points, edits ")
		})
	}
}

func TestImportKeepsRecordingItCannotTrim(t *testing.T) {
	i := newTrimImport(t)
	row := i.row(101, "Beyond", "ride.gpx", 5*time.Minute, 25*time.Minute)
	result := i.run(row)
	if len(result.Review) != 1 || result.Review[0].Reason != importutil.ReviewNotTrimmed || result.Review[0].Names[0] != "Beyond" {
		t.Errorf("review = %+v", result.Review)
	}
	const whole = "strava 101, 1200 s from 0 s, 4010 m, +118 -, hr /,  kcal, load , edited f, 121 of 121 points, edits "
	i.check("first import", whole)
	if got := i.history(); got != "completed recording not trimmed" {
		t.Errorf("history = %s", got)
	}
	if result := i.run(row); len(result.Review) != 0 {
		t.Errorf("told again: %+v", result.Review)
	}
	i.check("second import", whole)
}

func TestImportOfRowsThatShareARecording(t *testing.T) {
	for name, tc := range map[string]struct {
		end    time.Duration // of the first row
		review bool
	}{
		"consecutive": {10 * time.Minute, false},
		"overlapping": {12 * time.Minute, true},
	} {
		t.Run(name, func(t *testing.T) {
			i := newTrimImport(t)
			rows := i.row(102, "Second", "copy.gpx", 10*time.Minute, 20*time.Minute) + i.row(101, "First", "ride.gpx", 0, tc.end)
			result := i.run(rows)
			if result.Imported != 1 || result.Skipped != 1 || (len(result.Review) != 0) != tc.review {
				t.Errorf("import = %+v", result)
			}
			if tc.review && (result.Review[0].Reason != importutil.ReviewSameRecording || result.Review[0].Count != 1 || result.Review[0].Names[0] != "Second") {
				t.Errorf("review = %+v", result.Review)
			}
			i.check("first import", "strava 101, 1200 s from 0 s, 4010 m, +118 -, hr /,  kcal, load , edited f, 121 of 121 points, edits ")
			if got := i.history(); got != "completed, skipped shared_recording" {
				t.Errorf("history = %s", got)
			}
			if result := i.run(rows); result.Skipped != 2 || len(result.Review) != 0 {
				t.Errorf("second import = %+v", result)
			}
		})
	}
}

// Rows that are not imported themselves are named as well.
func TestImportNamesEveryRowOfTheRecording(t *testing.T) {
	i := newTrimImport(t)
	undated := strings.Replace(i.row(103, "Undated", "ride.gpx", 0, time.Minute), "\""+planStart.Format("02.01.2006, 15:04:05")+"\"", "no date", 1)
	rows := undated + i.row(102, "Filtered", "copy.gpx", 10*time.Minute, 20*time.Minute) + i.row(101, "First", "ride.gpx", 0, 10*time.Minute)
	result := i.runWith(rows, importer.ImportOptions{DateTo: new(planStart.Add(time.Minute))}, trackGPX("synthetic", planStart, 121))
	if result.Imported != 1 || len(result.Review) != 1 || result.Review[0].Count != 2 || !slices.Equal(result.Review[0].Names, []string{"Filtered", "Undated"}) {
		t.Errorf("import = %+v", result)
	}
}

// A row that completes an unfinished import says so, whichever row began it.
// Only the activity itself has something to check.
func TestImportCompletedByAnotherRow(t *testing.T) {
	i := newTrimImport(t)
	rows := i.row(101, "First", "ride.gpx", 0, 12*time.Minute) + i.row(102, "Second", "copy.gpx", 10*time.Minute, 20*time.Minute)
	track := trackGPX("synthetic", planStart, 121)
	interrupt := func() {
		if _, err := i.db.Pool.Exec(t.Context(), `UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
		if _, err := i.db.Pool.Exec(t.Context(), `DELETE FROM import_log WHERE user_id = $1`, i.user); err != nil {
			t.Fatal(err)
		}
	}
	i.run(rows)
	interrupt()
	result := i.runWith(rows, importer.ImportOptions{DateFrom: new(planStart.Add(5 * time.Minute))}, track)
	if len(result.Review) != 0 || i.history() != "skipped date_filtered, completed" {
		t.Errorf("completed by the second: %+v, %s", result, i.history())
	}
	interrupt()
	result = i.run(rows)
	if len(result.Review) != 1 || result.Review[0].Names[0] != "Second" || i.history() != "completed, skipped shared_recording" {
		t.Errorf("completed by the first: %+v, %s", result, i.history())
	}
}

// recordedFIT has a point with 50 m more every ten seconds for 20 minutes from
// planStart. Its session lasts from begin to end, when the timer stopped.
func recordedFIT(t *testing.T, begin, end time.Time) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.TimeCreated = begin
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for n := range uint32(121) {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = planStart.Add(time.Duration(n) * 10 * time.Second)
		r.Distance = n * 5000
		msgs = append(msgs, r.ToMesg(nil))
	}
	stop := mesgdef.NewEvent(nil)
	stop.Timestamp = end
	stop.Event, stop.EventType = typedef.EventTimer, typedef.EventTypeStopAll
	msgs = append(msgs, stop.ToMesg(nil))
	session := mesgdef.NewSession(nil)
	session.Sport = typedef.SportCycling
	session.StartTime, session.Timestamp = begin, end
	session.TotalElapsedTime = uint32(end.Sub(begin).Milliseconds())
	session.TotalTimerTime = session.TotalElapsedTime
	session.TotalDistance = 600000
	session.TotalCalories = 900
	activity := mesgdef.NewActivity(nil)
	activity.Timestamp, activity.NumSessions = end, 1
	msgs = append(msgs, session.ToMesg(nil), activity.ToMesg(nil))
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
