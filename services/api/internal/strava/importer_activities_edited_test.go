package strava

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// An export brings another recording of an activity the user has trimmed. The
// account is told that it was left out, and the values the row lists for the
// whole recording are not taken for the part.
func TestImportNamesEditedActivityThatKeepsItsRecording(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	start := time.Date(2033, 8, 13, 9, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gpx := func(creator string) string {
		var sb strings.Builder
		fmt.Fprintf(&sb, `<?xml version="1.0" encoding="UTF-8"?><gpx version="1.1" creator="%s" xmlns="http://www.topografix.com/GPX/1/1"><trk><trkseg>`, creator)
		for i := range 121 {
			fmt.Fprintf(&sb, `<trkpt lat="%.6f" lon="-30.5"><time>%s</time></trkpt>`, -40+float64(i)*0.0003, start.Add(time.Duration(i)*10*time.Second).Format(time.RFC3339))
		}
		sb.WriteString(`</trkseg></trk></gpx>`)
		return sb.String()
	}
	run := func() *ImportResult {
		t.Helper()
		result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc,
			Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}})
		if err != nil || len(result.Errors) != 0 {
			t.Fatalf("import = %+v, %v", result, err)
		}
		return result
	}
	write("activities.csv", "Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time,Average Heart Rate,Calories\n"+
		"101,\"13.08.2033, 09:00:00\",Ride,Synthetic ride,ride.gpx,1200,,\n")
	write("ride.gpx", gpx("first"))
	if result := run(); result.Imported != 1 || len(result.Review) != 0 {
		t.Fatalf("first import = %+v", result)
	}
	var id string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE user_id = $1`, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	from, to := start.Add(5*time.Minute), start.Add(15*time.Minute)
	if err := db.WithActivityStreamsLock(t.Context(), id, func(tx pgx.Tx) error {
		_, _, err := activityedit.RecordTrimTx(t.Context(), db, tx, activityedit.Trim{ActivityID: id, UserID: userID, Start: &from, End: &to})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	write("activities.csv", "Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time,Average Heart Rate,Calories\n"+
		"101,\"13.08.2033, 09:00:00\",Ride,Synthetic ride,ride.gpx,1200,141,800\n")
	if result := run(); len(result.Review) != 0 {
		t.Errorf("same file: review = %+v, want none", result.Review)
	}
	write("ride.gpx", gpx("second"))
	result := run()
	if len(result.Review) != 1 || result.Review[0].Reason != importutil.ReviewEditsKept || result.Review[0].Names[0] != "Synthetic ride" {
		t.Errorf("other file: review = %+v, want the edited activity", result.Review)
	}
	// A file that cannot be read was not left out for the edit.
	write("ride.gpx", "no track")
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc,
		Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}})
	if err != nil || len(result.Errors) != 1 || len(result.Review) != 0 {
		t.Errorf("unreadable file: %+v, %v, want its error alone", result, err)
	}
	var reason string
	if err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(skip_reason, '') FROM import_log WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, userID).Scan(&reason); err != nil || reason == "edits_kept" {
		t.Errorf("history of the unreadable file names %q, %v", reason, err)
	}
	var elapsed, activities int
	var hr *float64
	var calories *int
	if err := db.Pool.QueryRow(t.Context(), `SELECT elapsed_time_s, avg_heart_rate, total_calories,
		(SELECT count(*) FROM activities WHERE user_id = $2) FROM activities WHERE id = $1`, id, userID).Scan(&elapsed, &hr, &calories, &activities); err != nil {
		t.Fatal(err)
	}
	if elapsed != 600 || hr != nil || calories != nil || activities != 1 {
		t.Errorf("elapsed %d, heart rate %v, calories %v, %d activities, want the trimmed part alone", elapsed, hr, calories, activities)
	}
}
