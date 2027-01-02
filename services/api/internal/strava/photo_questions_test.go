package strava

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// photoExport imports one photo, taken 50 seconds after planStart, again and
// again from exports that list different activities for it.
type photoExport struct {
	*deletedExport
	photoSvc *importer.Service
	file     string
}

func newPhotoExport(t *testing.T) *photoExport {
	t.Helper()
	e := &photoExport{deletedExport: newDeletedExport(t)}
	dir := t.TempDir()
	e.photoSvc = importer.NewService(e.db, shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir,
		shadowfs.NewSchemaRenderer(), nil, 1<<20, "", "", ""), nil)
	t.Cleanup(e.photoSvc.Close)
	e.file = string(exiftest.JPEG(t, []byte(photo(t, 0)),
		exiftest.Tags{Original: planStart.Add(50 * time.Second).Format("2006:01:02 15:04:05"), OriginalOffset: "+00:00"}))
	return e
}

func (e *photoExport) photos(step, rows string, include bool, want outcome) {
	e.Helper()
	source := writeTestStravaExport(e.T, "Activity ID,Media\n"+rows, "",
		map[string]string{"media.csv": "Media Filename,Media Caption\nmedia/one.jpg,\n", "media/one.jpg": e.file})
	result, err := (&MediaImporter{}).Import(e.ctx, ImportParams{DB: e.db, UserID: e.user, ImportService: e.photoSvc, ShadowFS: e.photoSvc.ShadowFS,
		Source: source, Options: importer.ImportOptions{IncludeDeleted: include}})
	if err != nil || len(result.Errors) != 0 {
		e.Fatalf("%s: %+v, %v", step, result, err)
	}
	if got := (outcome{imported: result.Imported, skipped: result.Skipped}); got != want {
		e.Errorf("%s: %+v, want %+v", step, got, want)
	}
}

func (e *photoExport) text(sql string) (value string) {
	e.Helper()
	if err := e.trimImport.db.Pool.QueryRow(e.Context(), sql, e.user).Scan(&value); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (e *photoExport) check(step, want string) {
	e.Helper()
	if got := e.text(`SELECT concat_ws(', ',
		(SELECT count(*) FROM import_queue WHERE user_id = $1 AND status = 'pending') || ' open',
		(SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'queued') || ' waiting',
		'photo on ' || COALESCE((SELECT a.sport_type || CASE WHEN a.parent_id IS NULL THEN '' ELSE ' leg' END
			FROM activity_photos p JOIN activities a ON a.id = p.activity_id WHERE p.user_id = $1), 'nothing'))`); got != want {
		e.Errorf("%s: %s, want %s", step, got, want)
	}
}

func TestWaitingPhotoFindsItsActivityAndLeg(t *testing.T) {
	e := newPhotoExport(t)
	e.photos("without an activity", "", false, outcome{imported: 1})
	e.check("without an activity", "1 open, 1 waiting, photo on nothing")
	e.photos("once more", "", false, outcome{skipped: 1})
	e.check("once more", "1 open, 1 waiting, photo on nothing")

	e.load("recording", e.row(201, "Brick", "ride.fit", 0, 70*time.Second), map[string]string{"ride.fit": string(multisportFIT(t, planStart, 7))}, false, outcome{1, 0, ""})
	e.photos("recording known", "", false, outcome{imported: 1})
	if got := e.text(`SELECT count(*) || ' ' || bool_and((metadata->>'auto_closed')::boolean) FROM import_queue WHERE user_id = $1 AND status = 'resolved'`); got != "1 true" {
		t.Errorf("closed questions = %s", got)
	}
	// The time led to the recording or to one of its legs. The export then names
	// the other leg.
	e.exec(`UPDATE activities SET strava_activity_id = NULL WHERE user_id = $1`, e.user)
	e.exec(`UPDATE activities SET strava_activity_id = 301 WHERE user_id = $1 AND sport_type = 'running'`, e.user)
	e.exec(`UPDATE activity_photos SET activity_id = (SELECT id FROM activities WHERE user_id = $1 AND parent_id IS NULL) WHERE user_id = $1`, e.user)
	e.photos("leg known", "301,media/one.jpg\n", false, outcome{skipped: 1})
	e.check("leg known", "0 open, 0 waiting, photo on running leg")
}

func TestPhotoOfADeletedActivityKeepsItsQuestion(t *testing.T) {
	e := newPhotoExport(t)
	const listed = "101,media/one.jpg\n"
	e.load("first import", e.row(101, "Deleted", "", 0, time.Hour), nil, false, outcome{1, 0, ""})
	e.remove("strava_activity_id = 101")
	e.photos("left out", listed, false, outcome{skipped: 1})
	e.check("left out", "0 open, 0 waiting, photo on nothing")

	e.photos("wanted", listed, true, outcome{imported: 1})
	question := e.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending'`)
	e.photos("waiting", listed, false, outcome{skipped: 1})
	e.check("waiting", "1 open, 1 waiting, photo on nothing")
	if got := e.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending'`); got != question {
		t.Errorf("question %s, want %s", got, question)
	}

	e.load("another activity", e.row(102, "Kept", "", 0, time.Hour), nil, false, outcome{1, 0, ""})
	e.photos("another activity fits", listed, false, outcome{imported: 1})
	e.check("another activity fits", "0 open, 0 waiting, photo on cycling")
}
