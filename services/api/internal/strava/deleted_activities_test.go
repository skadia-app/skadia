package strava

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// deletedExport imports through the program's connections. The trimImport
// prepares and inspects.
type deletedExport struct {
	*trimImport
	db  *database.DB
	ctx context.Context
}

func newDeletedExport(t *testing.T) *deletedExport {
	t.Helper()
	owner := &database.DB{Pool: testdb.Open(t)}
	user := insertStravaTestUser(t, owner)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	return &deletedExport{trimImport: &trimImport{T: t, db: owner, user: user, svc: svc}, db: db, ctx: dbaccount.As(t.Context(), user)}
}

// outcome is what an import did, with what its result tells the account.
type outcome struct {
	imported, skipped int
	review            string // "reason count", in the order of the result
}

func (e *deletedExport) load(step, rows string, files map[string]string, include bool, want outcome) {
	e.Helper()
	source := writeTestStravaExport(e.T, exportHeader+rows, "", files)
	result, err := (&ActivitiesImporter{}).Import(e.ctx, ImportParams{Source: source, DB: e.db, UserID: e.user, ImportService: e.svc,
		Options: importer.ImportOptions{IncludeDeleted: include}})
	if err != nil || len(result.Errors) != 0 {
		e.Fatalf("%s: %+v, %v", step, result, err)
	}
	var notes []string
	for _, note := range result.Review {
		notes = append(notes, fmt.Sprintf("%s %d", note.Reason, note.Count))
	}
	if got := (outcome{result.Imported, result.Skipped, strings.Join(notes, ", ")}); got != want {
		e.Errorf("%s: %+v, want %+v", step, got, want)
	}
}

// remove deletes the activities that the condition selects.
func (e *deletedExport) remove(condition string) {
	e.Helper()
	var ids []string
	if err := e.trimImport.db.Pool.QueryRow(e.Context(), `SELECT array_agg(id::text) FROM activities WHERE user_id = $1 AND `+condition, e.user).Scan(&ids); err != nil || len(ids) == 0 {
		e.Fatalf("activities to delete = %v, %v", ids, err)
	}
	if n, err := e.db.DeleteActivities(e.ctx, e.user, ids); err != nil || int(n) != len(ids) {
		e.Fatalf("deleted %d of %d: %v", n, len(ids), err)
	}
}

// byEarlierVersion leaves only what a server of an earlier version remembers.
func (e *deletedExport) byEarlierVersion() {
	e.Helper()
	e.exec(`DELETE FROM deleted_recordings WHERE user_id = $1 AND file_hash LIKE 'strava%'`, e.user)
}

func TestDeletedExportActivityStaysDeleted(t *testing.T) {
	e := newDeletedExport(t)
	const day = 24 * time.Hour
	rows := e.row(101, "Kept", "a.gpx", 0, 20*time.Minute) + e.row(102, "Recorded", "b.gpx", day, day+20*time.Minute) +
		e.row(103, "Without a file", "", 2*day, 2*day+20*time.Minute)
	files := map[string]string{"a.gpx": trackGPX("synthetic", planStart, 121), "b.gpx": trackGPX("synthetic", planStart.Add(day), 121)}
	// The ID is enough: a file that cannot be read would fail.
	changed := maps.Clone(files)
	changed["b.gpx"] = "changed"

	e.load("first import", rows, files, false, outcome{3, 0, ""})
	e.remove("strava_activity_id > 101")
	e.load("deleted", rows, changed, false, outcome{0, 3, "deleted 2"})
	e.load("wanted", rows, files, true, outcome{2, 1, ""})
	e.load("there again", rows, files, false, outcome{0, 3, ""})
	e.remove("strava_activity_id > 101")
	e.load("deleted again", rows, changed, false, outcome{0, 3, "deleted 2"})

	e.load("wanted again", rows, files, true, outcome{2, 1, ""})
	e.remove("strava_activity_id > 101")
	e.byEarlierVersion()
	e.load("recognized by the file", rows, files, false, outcome{0, 3, "deleted 2"})
	e.load("recognized by the ID", rows, changed, false, outcome{0, 3, "deleted 2"})

	// An interrupted import of a wanted activity is finished.
	e.load("wanted for the third time", rows, files, true, outcome{2, 1, ""})
	e.exec(`UPDATE activities SET import_pending_hash = file_hash, strava_activity_id = NULL WHERE user_id = $1 AND strava_activity_id = 102`, e.user)
	e.load("finished", rows, files, false, outcome{1, 2, ""})
	if titles := e.titles(); titles != "Kept,Recorded,Without a file" {
		t.Errorf("activities = %s", titles)
	}
}

// upload stores a file as another way to import it does.
func (e *deletedExport) upload(file string) {
	e.Helper()
	data, err := gpximport.ParseGPX(strings.NewReader(file), "upload.gpx")
	if err != nil {
		e.Fatal(err)
	}
	if added, err := e.svc.FinishActivity(e.ctx, e.user, data, []byte(file), "gpx", "upload.gpx", importer.ImportMetadata{SourcePlatform: "webui"}); err != nil || added.Status != "created" {
		e.Fatalf("upload: %+v, %v", added, err)
	}
}

func (e *deletedExport) linked(step, want string) {
	e.Helper()
	var ids string
	if err := e.trimImport.db.Pool.QueryRow(e.Context(), `SELECT COALESCE(string_agg(COALESCE(strava_activity_id, 0)::text, ',' ORDER BY started_at), '') FROM activities WHERE user_id = $1`, e.user).Scan(&ids); err != nil || ids != want {
		e.Errorf("%s: linked to %s, %v, want %s", step, ids, err, want)
	}
}

// Once the recording is there again in any way, the import treats its rows as if
// they had never been deleted.
func TestDeletedActivityThatWasUploadedAgain(t *testing.T) {
	file := trackGPX("synthetic", planStart, 121)
	files := map[string]string{"ride.gpx": file, "copy.gpx": file}
	var builder trimImport
	t.Run("one row", func(t *testing.T) {
		e := newDeletedExport(t)
		rows := e.row(101, "Ride", "ride.gpx", 0, 20*time.Minute)
		e.load("first import", rows, files, false, outcome{1, 0, ""})
		e.remove("true")
		e.upload(file)
		e.load("uploaded again", rows, files, false, outcome{0, 1, ""})
		e.linked("uploaded again", "101")
		e.remove("true")
		e.load("deleted again", rows, nil, false, outcome{0, 1, "deleted 1"})
	})
	t.Run("divided", func(t *testing.T) {
		e := newDeletedExport(t)
		e.load("first import", builder.threeRows(), files, false, outcome{3, 0, ""})
		e.remove("true")
		e.upload(file)
		e.load("uploaded again", builder.threeRows(), files, false, outcome{0, 3, ""})
		e.linked("uploaded again", "101")
		e.load("once more", builder.threeRows(), files, false, outcome{0, 3, ""})
	})
}

// A second row of the same ride has a file of its own and was recognized as a
// duplicate. It must not bring the deleted activity back.
func TestDeletedActivityWithASecondFile(t *testing.T) {
	e := newDeletedExport(t)
	files := map[string]string{"a.gpx": trackGPX("one", planStart, 121), "b.gpx": trackGPX("two", planStart, 121)}
	rows := e.row(101, "First", "a.gpx", 0, 20*time.Minute) + e.row(102, "Second", "b.gpx", 0, 20*time.Minute)
	e.load("first import", rows, files, false, outcome{1, 1, ""})
	e.remove("true")
	e.load("deleted", rows, files, false, outcome{0, 2, "deleted 2"})
	e.load("remembered", rows, nil, false, outcome{0, 2, "deleted 2"})
}

func TestDeletedPartsOfADividedRecording(t *testing.T) {
	e := newDeletedExport(t)
	file := trackGPX("synthetic", planStart, 121)
	files := map[string]string{"ride.gpx": file, "copy.gpx": file}
	rows := e.threeRows()
	e.load("first import", rows, files, false, outcome{3, 0, ""})
	e.remove("strava_activity_id = 102")
	e.load("one part deleted", rows, files, false, outcome{0, 3, "deleted 1"})
	e.load("one part remembered by its ID", e.row(102, "Second", "missing.gpx", 5*time.Minute, 12*time.Minute), nil, false, outcome{0, 1, "deleted 1"})
	// As long as another part is there, no import creates one.
	e.load("one part wanted", rows, files, true, outcome{0, 3, ""})
	e.remove("true")
	// The second part has been wanted since its deletion, but got no activity.
	for range 2 {
		e.load("all deleted", rows, files, false, outcome{0, 3, "deleted 2, recording_deleted 1"})
	}
	e.load("all wanted", rows, files, true, outcome{3, 0, ""})
	e.remove("true")
	e.load("all deleted at once", rows, map[string]string{}, false, outcome{0, 3, "deleted 3"})
	e.load("all wanted once more", rows, files, true, outcome{3, 0, ""})
	e.remove("true")
	e.byEarlierVersion()
	// Nothing tells which of the three activities had been there.
	for range 2 {
		e.load("recognized by the file", rows, files, false, outcome{0, 3, "recording_deleted 3"})
	}
	e.load("all wanted again", rows, files, true, outcome{3, 0, ""})
	e.load("there again", rows, files, false, outcome{0, 3, ""})

	// An interrupted import of wanted parts is finished.
	e.remove("true")
	e.load("all wanted for the third time", rows, files, true, outcome{3, 0, ""})
	e.exec(`UPDATE activities SET import_pending_hash = $2, strava_activity_id = NULL WHERE user_id = $1`, e.user, contentHash([]byte(file)))
	e.load("finished", rows, files, false, outcome{3, 0, ""})
	e.linked("finished", "101,102,103")
}

// Two activities of the service with one recording that cannot be divided
// share one activity. Creating it again settles both.
func TestDeletedActivityOfTwoRows(t *testing.T) {
	e := newDeletedExport(t)
	files := map[string]string{"ride.gpx": trackGPX("synthetic", planStart, 121)}
	rows := e.row(101, "First", "ride.gpx", 0, 20*time.Minute) + e.row(102, "Second", "ride.gpx", 0, 20*time.Minute)
	e.load("first import", rows, files, false, outcome{1, 1, "shared_recording 1"})
	e.remove("true")
	// The second one never had an activity that could have been deleted.
	for range 2 {
		e.load("deleted", rows, files, false, outcome{0, 2, "deleted 1, recording_deleted 1"})
	}
	if history := e.history(); !strings.HasSuffix(history, "skipped deleted, skipped recording_deleted") {
		t.Errorf("history = %s", history)
	}
	e.load("wanted", rows, files, true, outcome{1, 1, "shared_recording 1"})
	e.load("there again", rows, files, false, outcome{0, 2, ""})
}

func TestDeletedMultisportRows(t *testing.T) {
	const s = time.Second
	fit := string(multisportFIT(t, planStart, 7))
	files, none := map[string]string{"ride.fit": fit}, map[string]string{}
	var builder trimImport
	whole := builder.row(201, "Brick", "ride.fit", 0, 70*s)
	legs := builder.row(202, "Ride", "ride.fit", 0, 30*s) + builder.row(203, "Run", "ride.fit", 40*s, 70*s)
	for _, tc := range []struct {
		name, rows     string
		first          outcome
		remove         string
		earlier        bool // the deletion was remembered by an earlier version
		forgotten      bool // the deletion was not remembered at all
		deleted, again outcome
		files          map[string]string // enough for the third import
		wanted         outcome
	}{
		{name: "one row, one leg", rows: whole, first: outcome{1, 0, ""}, remove: "sport_type = 'running'",
			deleted: outcome{0, 2, "deleted 1"}, again: outcome{0, 2, "deleted 1"}, files: files, wanted: outcome{0, 1, ""}},
		{name: "one row, everything", rows: whole, first: outcome{1, 0, ""}, remove: "true",
			deleted: outcome{0, 1, "deleted 1"}, again: outcome{0, 1, "deleted 1"}, files: none, wanted: outcome{1, 0, ""}},
		{name: "one row, legs kept", rows: whole, first: outcome{1, 0, ""}, remove: "parent_id IS NULL", forgotten: true,
			deleted: outcome{0, 1, "legs_kept 1"}, again: outcome{0, 1, "deleted 1"}, files: none, wanted: outcome{0, 1, "legs_kept 1"}},
		{name: "a row per leg, first leg", rows: legs, first: outcome{2, 0, ""}, remove: "strava_activity_id = 202",
			deleted: outcome{0, 2, "deleted 1"}, again: outcome{0, 2, "deleted 1"}, files: files, wanted: outcome{1, 1, ""}},
		{name: "a row per leg, first leg, earlier version", rows: legs, first: outcome{2, 0, ""}, remove: "strava_activity_id = 202", earlier: true,
			deleted: outcome{0, 2, "deleted 1"}, again: outcome{0, 2, "deleted 1"}, files: files, wanted: outcome{1, 1, ""}},
		{name: "a row per leg, everything, earlier version", rows: legs, first: outcome{2, 0, ""}, remove: "true", earlier: true,
			deleted: outcome{0, 2, "deleted 2"}, again: outcome{0, 2, "deleted 2"}, files: none, wanted: outcome{2, 0, ""}},
		{name: "all rows, legs kept", rows: whole + legs, first: outcome{3, 0, ""}, remove: "parent_id IS NULL", forgotten: true,
			deleted: outcome{0, 3, "legs_kept 1"}, again: outcome{0, 3, "deleted 1"}, files: files, wanted: outcome{0, 3, "legs_kept 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeletedExport(t)
			e.load("first import", tc.rows, files, false, tc.first)
			e.remove(tc.remove)
			if tc.earlier {
				e.byEarlierVersion()
			}
			if tc.forgotten {
				e.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, e.user)
			}
			e.load("deleted", tc.rows, files, false, tc.deleted)
			e.load("once more", tc.rows, tc.files, false, tc.again)
			e.load("wanted", tc.rows, files, true, tc.wanted)
		})
	}
}

// An interrupted import of a wanted multisport activity is finished, although
// its activities are not linked to their rows. The rows no longer count as
// deleted, even if the export lists them at another time than the recording.
func TestInterruptedImportOfAWantedMultisportActivity(t *testing.T) {
	const s = time.Second
	files := map[string]string{"ride.fit": string(multisportFIT(t, planStart, 7))}
	var builder trimImport
	for _, tc := range []struct {
		name, rows string
		want       outcome
	}{
		{"a row per leg", builder.row(202, "Ride", "ride.fit", 0, 30*s) + builder.row(203, "Run", "ride.fit", 40*s, 70*s), outcome{2, 0, ""}},
		{"one row, listed later", builder.row(201, "Brick", "ride.fit", 3*time.Hour, 3*time.Hour+70*s), outcome{1, 0, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeletedExport(t)
			count := func(sql string) (n int) {
				t.Helper()
				if err := e.trimImport.db.Pool.QueryRow(t.Context(), sql, e.user).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			e.load("first import", tc.rows, files, false, tc.want)
			e.remove("true")
			e.load("wanted", tc.rows, files, true, tc.want)
			if marks := count(`SELECT count(*) FROM deleted_recordings WHERE user_id = $1 AND file_hash LIKE 'strava%'`); marks != 0 {
				t.Errorf("%d wanted rows still count as deleted", marks)
			}
			e.exec(`UPDATE activities SET import_pending_hash = file_hash, strava_activity_id = NULL WHERE user_id = $1`, e.user)
			e.load("finished", tc.rows, files, false, tc.want)
			if linked := count(`SELECT count(*) FROM activities WHERE user_id = $1 AND strava_activity_id IS NOT NULL`); linked != tc.want.imported {
				t.Errorf("linked activities = %d", linked)
			}
			if open := count(`SELECT count(*) FROM activities WHERE user_id = $1 AND import_pending_hash IS NOT NULL`); open != 0 {
				t.Errorf("unfinished activities = %d", open)
			}
		})
	}
}

// The media of a deleted activity goes to another one of its time. What fits none
// would otherwise wait for an activity in the queue.
func TestMediaOfDeletedActivities(t *testing.T) {
	const s, day = time.Second, 24 * time.Hour
	fit := map[string]string{"ride.fit": string(multisportFIT(t, planStart, 7))}
	var builder trimImport
	for _, tc := range []struct {
		name, rows string
		files      map[string]string
		first      outcome
		remove     string
		kept       string // the activity that gets the photo
	}{
		{"legs kept", builder.row(201, "Brick", "ride.fit", 0, 70*s), fit, outcome{1, 0, ""}, "parent_id IS NULL", "true"},
		{"same ride from another source", builder.row(201, "Ride", "", 0, time.Hour) + builder.row(202, "Copy", "", s, time.Hour), nil,
			outcome{2, 0, ""}, "strava_activity_id = 201", "strava_activity_id = 202"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeletedExport(t)
			e.load("first import", tc.rows, tc.files, false, tc.first)
			e.remove(tc.remove)
			dir := t.TempDir()
			fs := shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1<<20, "", "", "")
			e.svc = importer.NewService(e.db, fs, nil)
			t.Cleanup(e.svc.Close)
			at := func(offset time.Duration) exiftest.Tags {
				return exiftest.Tags{Original: planStart.Add(offset).Format("2006:01:02 15:04:05")}
			}
			media := map[string]string{
				"media.csv":         "Media Filename,Media Caption\nmedia/fits.jpg,\nmedia/alone.jpg,\nmedia/undated.jpg,\n",
				"media/fits.jpg":    string(exiftest.JPEG(t, []byte(photo(t, 0)), at(20*s))),
				"media/alone.jpg":   string(exiftest.JPEG(t, []byte(photo(t, 1)), at(30*day))),
				"media/undated.jpg": photo(t, 2),
			}
			params := ImportParams{DB: e.db, UserID: e.user, ImportService: e.svc, ShadowFS: fs,
				Source: writeTestStravaExport(t, "Activity ID,Media\n201,media/fits.jpg|media/alone.jpg|media/undated.jpg\n", "", media)}
			check := func(step string, want outcome, queued int) {
				t.Helper()
				result, err := (&MediaImporter{}).Import(e.ctx, params)
				if err != nil || len(result.Errors) != 0 {
					t.Fatalf("%s: %+v, %v", step, result, err)
				}
				got := outcome{result.Imported, result.Skipped, ""}
				for _, note := range result.Review {
					got.review += fmt.Sprintf("%s %d", note.Reason, note.Count)
				}
				var photos, waiting int
				if err := e.trimImport.db.Pool.QueryRow(t.Context(), `SELECT
					(SELECT count(*) FROM activity_photos p JOIN activities a ON a.id = p.activity_id WHERE a.user_id = $1 AND `+tc.kept+`),
					(SELECT count(*) FROM import_queue WHERE user_id = $1 AND queue_type = 'image_no_match')`, e.user).Scan(&photos, &waiting); err != nil {
					t.Fatal(err)
				}
				if got != want || photos != 1 || waiting != queued {
					t.Errorf("%s: %+v, %d photos, %d queued, want %+v, 1, %d", step, got, photos, waiting, want, queued)
				}
			}
			check("left out", outcome{1, 2, "media_deleted 2"}, 0)
			if history := e.history(); !strings.Contains(history, "completed, skipped deleted, skipped deleted") {
				t.Errorf("history = %s", history)
			}
			check("once more", outcome{0, 3, "media_deleted 2"}, 0)
			params.Options.IncludeDeleted = true
			check("wanted", outcome{2, 1, ""}, 2)
			params.Options.IncludeDeleted = false
			check("queued already", outcome{0, 3, ""}, 2)
		})
	}
}

func TestMediaListedForAKeptActivityToo(t *testing.T) {
	e := newDeletedExport(t)
	const day = 24 * time.Hour
	e.load("first import", e.row(101, "Deleted", "", 0, time.Hour)+e.row(102, "Kept", "", day, day+time.Hour), nil, false, outcome{2, 0, ""})
	e.remove("strava_activity_id = 101")
	source := writeTestStravaExport(t, "Activity ID,Media\n101,media/own.jpg|media/shared.jpg\n102,media/shared.jpg\n103,\n", "", nil)
	owners, ofDeleted, err := buildMediaActivityMap(e.ctx, ImportParams{Source: source, DB: e.db, UserID: e.user, ImportService: e.svc})
	if err != nil || len(owners) != 1 || owners["shared"] == "" || !maps.Equal(ofDeleted, map[string]bool{"own": true}) {
		t.Errorf("media = %v, of deleted activities %v, %v", owners, ofDeleted, err)
	}
}
