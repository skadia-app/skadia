package strava

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestMatchLegs(t *testing.T) {
	at := func(s int) time.Time { return planStart.Add(time.Duration(s) * time.Second) }
	var id int64
	row := func(from, to int) exportRow {
		id++
		return exportRow{index: int(id), id: id, start: at(from), elapsed: at(to).Sub(at(from))}
	}
	without := func(r exportRow, change func(*exportRow)) exportRow {
		change(&r)
		return r
	}
	long := [][2]int{{0, 600}, {650, 1800}, {1840, 2400}}
	twin := row(0, 600)
	for _, tc := range []struct {
		name string
		legs [][2]int
		rows []exportRow
		want []int
	}{
		{"one row for each leg", long, []exportRow{row(0, 600), row(650, 1800), row(1841, 2400)}, []int{0, 1, 2}},
		{"start off by less than a minute", long, []exportRow{row(20, 600), row(700, 1800), row(1840, 2400)}, []int{0, 1, 2}},
		{"legs that follow each other quickly", [][2]int{{0, 30}, {40, 70}, {80, 110}}, []exportRow{row(0, 30), row(40, 70), row(81, 110)}, []int{0, 1, 2}},
		{"no row for a leg", long, []exportRow{row(0, 600), row(1840, 2400)}, []int{0, -1, 1}},
		{"last row cut at its start", long, []exportRow{row(0, 600), row(900, 1800), row(1840, 2400)}, []int{0, 1, 2}},
		{"two rows cut at their start", long, []exportRow{row(200, 600), row(900, 1800), row(1840, 2400)}, []int{-1, -1, 2}},
		{"two rows for a leg", long, []exportRow{row(0, 600), row(3, 600), row(650, 1800)}, []int{-1, 2, -1}},
		{"row for the whole recording", long, []exportRow{row(0, 2400), row(650, 1800)}, []int{-1, 1, -1}},
		{"leg almost as long as the recording", [][2]int{{0, 1200}, {1205, 1225}}, []exportRow{row(0, 1200), row(1205, 1225)}, []int{0, 1}},
		{"last leg almost as long as the recording", [][2]int{{0, 20}, {25, 1200}}, []exportRow{row(0, 20), row(25, 1200)}, []int{0, 1}},
		{"single row", long, []exportRow{row(0, 600)}, []int{-1, -1, -1}},
		{"same ID", long, []exportRow{twin, without(twin, func(r *exportRow) { r.index, r.start = 99, at(650) }), row(1840, 2400)}, []int{-1, -1, 2}},
		{"no ID or start", long, []exportRow{
			without(row(0, 600), func(r *exportRow) { r.id = 0 }), row(650, 1800),
			without(row(1840, 2400), func(r *exportRow) { r.start = time.Time{} }),
		}, []int{-1, 1, -1}},
	} {
		sessions := make([]*model.ActivityData, len(tc.legs))
		for i, leg := range tc.legs {
			sessions[i] = &model.ActivityData{StartedAt: at(leg[0]), EndedAt: at(leg[1])}
		}
		if got := matchLegs(tc.rows, sessions); !slices.Equal(got, tc.want) {
			t.Errorf("%s: rows of the legs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// legsImport imports a recording of 40 minutes: a swim of 10 minutes, a ride
// of 20 after 30 seconds and a run for the rest.
type legsImport struct {
	*testing.T
	db   *database.DB
	fs   shadowfs.ShadowFS
	svc  *importer.Service
	user string

	options importer.ImportOptions
	serial  uint32 // of the device, another one makes another file
}

func newLegsImport(t *testing.T) *legsImport {
	t.Helper()
	db := &database.DB{Pool: testdb.Open(t)}
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	t.Cleanup(svc.Close)
	return &legsImport{T: t, db: db, fs: fs, svc: svc, user: insertStravaTestUser(t, db)}
}

func (i *legsImport) exec(sql string, args ...any) {
	i.Helper()
	if _, err := i.db.Pool.Exec(i.Context(), sql, append([]any{i.user}, args...)...); err != nil {
		i.Fatal(err)
	}
}

func (i *legsImport) text(sql string) (value string) {
	i.Helper()
	if err := i.db.Pool.QueryRow(i.Context(), sql, i.user).Scan(&value); err != nil {
		i.Fatal(err)
	}
	return value
}

func legRow(id int, name, sport, commute, gear string, from, to int, media string) string {
	return fmt.Sprintf("%d,\"%s\",%s,About %s,%s,%s,%s,brick.fit,%d,%s\n", id,
		planStart.Add(time.Duration(from)*time.Second).Format("02.01.2006, 15:04:05"), name, name, sport, commute, gear, to-from, media)
}

func (i *legsImport) run(strategy importer.ConflictStrategy, rows ...string) *ImportResult {
	i.Helper()
	files := map[string]string{"brick.fit": string(legsFIT(i.T, i.serial))}
	media := "Media Filename,Media Caption\n"
	for n, name := range []string{"swim", "ride", "run", "own", "sorted"} {
		files["media/"+name+".jpg"] = photo(i.T, n)
		media += "media/" + name + ".jpg,\n"
	}
	files["media.csv"] = media
	source := writeTestStravaExport(i.T, "Activity ID,Activity Date,Activity Name,Activity Description,Activity Type,Commute,Activity Gear,Filename,Elapsed Time,Media\n"+
		strings.Join(rows, ""), "", files)
	params := ImportParams{Source: source, DB: i.db, UserID: i.user, ImportService: i.svc, ShadowFS: i.fs, Options: i.options}
	params.Options.ConflictStrategy = strategy
	result, err := (&ActivitiesImporter{}).Import(i.Context(), params)
	if err != nil || len(result.Errors) != 0 {
		i.Fatalf("import = %+v, %v", result, err)
	}
	if photos, err := (&MediaImporter{}).Import(i.Context(), params); err != nil || len(photos.Errors) != 0 {
		i.Fatalf("photos = %+v, %v", photos, err)
	}
	return result
}

// stored describes the recording and its legs.
func (i *legsImport) stored() string {
	i.Helper()
	rows, err := i.db.Pool.Query(i.Context(), `
		SELECT concat_ws(' ', a.sport_type, COALESCE(a.strava_activity_id::text, '-'), a.title, COALESCE(a.description, '-'),
			extract(epoch FROM a.started_at - $2)::int || '+' || a.elapsed_time_s,
			CASE WHEN a.is_commute THEN 'commute' END, CASE WHEN a.has_edits THEN 'trimmed' END,
			(SELECT string_agg(g.name, ',') FROM activity_gear_assignments ag JOIN gear g ON g.id = ag.gear_id WHERE ag.activity_id = a.id),
			(SELECT string_agg(split_part(original_filename, '.', 1), ',' ORDER BY original_filename) FROM activity_photos WHERE activity_id = a.id))
		FROM activities a WHERE a.user_id = $1 AND a.file_hash IS NOT NULL ORDER BY a.parent_id NULLS FIRST, a.started_at`, i.user, planStart)
	if err != nil {
		i.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		i.Fatal(err)
	}
	return strings.Join(all, "\n")
}

func (i *legsImport) check(step, want string) {
	i.Helper()
	if got := i.stored(); got != want {
		i.Errorf("%s:\n%s\nwant\n%s", step, got, want)
	}
}

func TestRowsStandForTheLegsOfARecording(t *testing.T) {
	i := newLegsImport(t)
	i.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Tourer', 'bike', 'bike'), ($1, 'Racer', 'shoes', 'shoes')`)
	// The run was cut by five minutes at its end.
	rows := []string{
		legRow(503, "Third", "Run", "false", "Racer", 1840, 2100, "media/run.jpg"),
		legRow(501, "First", "Swim", "false", "", 0, 600, "media/swim.jpg"),
		legRow(502, "Second", "Ride", "true", "Tourer", 630, 1830, "media/ride.jpg"),
	}
	const want = `multisport - Multisport - 0+2100
swimming 501 First About First 0+600 swim
cycling 502 Second About Second 630+1200 commute Tourer ride
running 503 Third About Third 1840+260 trimmed Racer run`
	if result := i.run(importer.StrategyEnrichMissing, rows...); result.Imported != 3 || result.Skipped != 0 || len(result.Review) != 0 {
		t.Errorf("first import = %+v, want three new activities", result)
	}
	i.check("first import", want)
	for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
		if result := i.run(strategy, rows...); result.Imported != 0 || result.Updated != 0 || result.Skipped != 3 || len(result.Review) != 0 {
			t.Errorf("import with %s = %+v, want nothing new", strategy, result)
		}
		i.check(string(strategy), want)
	}
	// Another file of the recording is no reason to call its legs shared.
	i.serial = 2
	i.exec(`DELETE FROM import_log WHERE user_id = $1`)
	if result := i.run(importer.StrategySkip, rows...); result.Imported != 0 || result.Skipped != 3 {
		t.Errorf("import of another file = %+v, want nothing new", result)
	}
	i.check("another file", want)
	if got := i.history(); got != "skipped duplicate, skipped duplicate, skipped duplicate" {
		t.Errorf("history of another file = %s", got)
	}
}

// history returns what the import history says about each activity of the
// export, by start.
func (i *legsImport) history() string {
	i.Helper()
	return i.text(`SELECT string_agg(concat_ws(' ', status, skip_reason, error_msg), ', ' ORDER BY created_at) FROM import_log WHERE user_id = $1 AND import_type = 'activity'`)
}

// Earlier versions linked the recording to its first row and gave it all photos.
func TestLegsTakeIDAndPhotosFromAnEarlierImport(t *testing.T) {
	i := newLegsImport(t)
	rows := []string{
		legRow(501, "First", "Swim", "false", "", 0, 600, "media/swim.jpg|media/own.jpg"),
		legRow(502, "Second", "Ride", "true", "", 630, 1830, "media/ride.jpg|media/sorted.jpg"),
		legRow(503, "Third", "Run", "false", "", 1840, 2400, "media/run.jpg"),
	}
	i.run(importer.StrategyEnrichMissing, rows...)
	i.exec(`UPDATE activity_photos SET activity_id = (SELECT id FROM activities WHERE user_id = $1 AND parent_id IS NULL),
		original_filename = CASE original_filename WHEN 'own.jpg' THEN 'beach.jpg' ELSE original_filename END WHERE user_id = $1`)
	// Photos without a link came to a leg by their time.
	i.exec(`UPDATE activity_photos SET activity_id = (SELECT id FROM activities WHERE user_id = $1 AND sport_type = 'running') WHERE user_id = $1 AND original_filename = 'ride.jpg'`)
	i.exec(`UPDATE activities SET strava_activity_id = NULL, title = CASE WHEN parent_id IS NULL THEN title END, description = NULL, is_commute = false WHERE user_id = $1`)
	i.exec(`UPDATE activities SET strava_activity_id = 501 WHERE user_id = $1 AND parent_id IS NULL`)
	i.exec(`INSERT INTO import_queue (user_id, queue_type, status, original_filename, content_type) VALUES ($1, 'image_no_match', 'resolved', 'sorted.jpg', 'image/jpeg')`)

	if result := i.run(importer.StrategyEnrichMissing, rows...); result.Imported != 0 || result.Skipped != 3 {
		t.Errorf("import = %+v, want nothing new", result)
	}
	// The uploaded photo and the one assigned in the queue stay.
	i.check("next import", `multisport - Multisport - 0+2400 beach,sorted
swimming 501 First About First 0+600 swim
cycling 502 Second About Second 630+1200 commute ride
running 503 Third About Third 1840+560 run`)
}

func TestLegsWithoutARowOfTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rows            []string
		imported        int
		stored, history string
		repeated        string // history of the second import
		review          []importutil.ReviewNote
	}{
		{
			"ID of another activity",
			[]string{
				legRow(501, "First", "Swim", "false", "", 0, 600, ""), legRow(900, "Second", "Ride", "false", "", 630, 1830, ""),
				legRow(503, "Third", "Run", "false", "", 1840, 2400, ""),
			},
			3,
			`multisport - Multisport - 0+2400
swimming 501 First About First 0+600
cycling - Second About Second 630+1200
running 503 Third About Third 1840+560`,
			"completed, completed activity id taken, completed",
			"skipped duplicate, completed activity id taken, skipped duplicate",
			[]importutil.ReviewNote{{Reason: importutil.ReviewIDTaken, Count: 1, Names: []string{"Second"}}},
		},
		{
			"two rows for a leg",
			[]string{
				legRow(501, "First", "Swim", "false", "", 0, 600, ""), legRow(504, "Copy", "Swim", "false", "", 3, 600, ""),
				legRow(503, "Third", "Run", "false", "", 1840, 2400, ""),
			},
			1,
			`multisport - Multisport - 0+2400
swimming - - 0+600
cycling - - 630+1200
running 503 Third About Third 1840+560`,
			"skipped shared_recording, skipped shared_recording, completed",
			"skipped shared_recording, skipped shared_recording, skipped duplicate",
			[]importutil.ReviewNote{{Reason: importutil.ReviewSameRecording, Count: 2, Names: []string{"First", "Copy"}}},
		},
		{
			"period that does not fit",
			[]string{legRow(501, "First", "Swim", "false", "", 50, 700, ""), legRow(502, "Second", "Ride", "false", "", 630, 1830, "")},
			2,
			`multisport - Multisport - 0+2400
swimming 501 First About First 0+600
cycling 502 Second About Second 630+1200
running - - 1840+560`,
			"completed recording not trimmed, completed",
			"skipped duplicate, skipped duplicate",
			[]importutil.ReviewNote{{Reason: importutil.ReviewNotTrimmed, Count: 1, Names: []string{"First"}}},
		},
		{
			"no row fits a leg",
			[]string{legRow(501, "First", "Swim", "false", "", 200, 600, ""), legRow(502, "Second", "Ride", "false", "", 900, 1830, "")},
			1,
			`multisport 501 Multisport - 0+2400
swimming - - 0+600
cycling - - 630+1200
running - - 1840+560`,
			"completed, skipped shared_recording",
			"skipped duplicate, skipped shared_recording",
			[]importutil.ReviewNote{{Reason: importutil.ReviewSameRecording, Count: 1, Names: []string{"Second"}}},
		},
		{
			"another row for the whole recording",
			[]string{legRow(600, "All", "Triathlon", "false", "", 0, 2400, ""), legRow(502, "Second", "Ride", "false", "", 630, 1830, "")},
			2,
			`multisport 600 All About All 0+2400
swimming - - 0+600
cycling 502 Second About Second 630+1200
running - - 1840+560`,
			"completed, completed",
			"skipped duplicate, skipped duplicate",
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newLegsImport(t)
			i.exec(`INSERT INTO activities (user_id, sport_type, started_at, strava_activity_id) VALUES ($1, 'cycling', '2020-01-01', 900)`)
			result := i.run(importer.StrategyEnrichMissing, tc.rows...)
			if result.Imported != tc.imported || result.Imported+result.Skipped != len(tc.rows) || fmt.Sprint(result.Review) != fmt.Sprint(tc.review) {
				t.Errorf("import = %+v, want %d new and %v", result, tc.imported, tc.review)
			}
			i.check("import", tc.stored)
			if again := i.run(importer.StrategyEnrichMissing, tc.rows...); again.Imported != 0 || len(again.Review) != 0 {
				t.Errorf("second import = %+v, want nothing new", again)
			}
			i.check("second import", tc.stored)
			if got, want := i.history(), tc.history+", "+tc.repeated; got != want {
				t.Errorf("history = %s, want %s", got, want)
			}
		})
	}
}

// The first activity of a recording decides if it lies in the chosen period.
func TestPeriodOfRecordingsWithLegs(t *testing.T) {
	rows := []string{
		legRow(501, "First", "Swim", "false", "", 0, 600, ""), legRow(502, "Second", "Ride", "false", "", 630, 1830, ""),
		legRow(503, "Third", "Run", "false", "", 1840, 2400, ""),
	}
	i := newLegsImport(t)
	after, before := planStart.Add(time.Minute), planStart.Add(time.Minute)
	i.options.DateFrom = &after
	if result := i.run(importer.StrategyEnrichMissing, rows...); result.Imported != 0 || result.Skipped != 3 || i.stored() != "" {
		t.Errorf("recording that began before the period: %+v\n%s", result, i.stored())
	}
	i.options = importer.ImportOptions{DateUntil: &before}
	if result := i.run(importer.StrategyEnrichMissing, rows...); result.Imported != 3 {
		t.Errorf("recording that ended after the period: %+v", result)
	}
}

func legsFIT(t *testing.T, serial uint32) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type, fileID.TimeCreated = typedef.FileActivity, planStart
	fileID.SerialNumber = serial
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for _, leg := range []struct {
		sport    typedef.Sport
		from, to int
	}{{typedef.SportSwimming, 0, 600}, {typedef.SportCycling, 630, 1830}, {typedef.SportRunning, 1840, 2400}} {
		for s := leg.from; s <= leg.to; s += 10 {
			r := mesgdef.NewRecord(nil)
			r.Timestamp = planStart.Add(time.Duration(s) * time.Second)
			r.Distance = uint32((s - leg.from) * 300)
			msgs = append(msgs, r.ToMesg(nil))
		}
		seconds := uint32(leg.to - leg.from)
		session := mesgdef.NewSession(nil)
		session.Sport = leg.sport
		session.StartTime, session.Timestamp = planStart.Add(time.Duration(leg.from)*time.Second), planStart.Add(time.Duration(leg.to)*time.Second)
		session.TotalElapsedTime, session.TotalTimerTime = seconds*1000, seconds*1000
		session.TotalDistance = seconds * 300
		msgs = append(msgs, session.ToMesg(nil))
	}
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// photo returns a picture that does not resemble those with another n.
func photo(t *testing.T, n int) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	for x := range 64 {
		for y := range 64 {
			img.SetGray(x, y, color.Gray{Y: uint8((x*x*(n+1)*7 + y*y*(5-n)*11 + x*y*n*13) % 256)})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestReplacedRecordingCountsLegsOnce(t *testing.T) {
	i := newLegsImport(t)
	// The export has rows for the recording and just one of its three legs.
	rows := []string{legRow(600, "All", "Triathlon", "false", "", 0, 2400, ""), legRow(502, "Second", "Ride", "false", "", 630, 1830, "")}
	i.run(importer.StrategyEnrichMissing, rows...)
	i.serial = 2
	if got := i.run(importer.StrategyReplaceAll, rows...); got.Updated != 3 || got.Skipped != 0 || got.Imported != 0 {
		t.Errorf("replacement = %+v, want only three updated legs", got)
	}
}
