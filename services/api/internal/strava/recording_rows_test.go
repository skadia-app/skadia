package strava

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// trackGPX records a point every ten seconds.
func trackGPX(creator string, start time.Time, points int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, `<?xml version="1.0" encoding="UTF-8"?><gpx version="1.1" creator="%s" xmlns="http://www.topografix.com/GPX/1/1"><trk><trkseg>`, creator)
	for i := range points {
		fmt.Fprintf(&sb, `<trkpt lat="%.6f" lon="-30.5"><ele>%d</ele><time>%s</time></trkpt>`,
			-40+float64(i)*0.0003, 100+i, start.Add(time.Duration(i)*10*time.Second).Format(time.RFC3339))
	}
	sb.WriteString(`</trkseg></trk></gpx>`)
	return sb.String()
}

// readsSource counts how often each file is read.
type readsSource struct {
	*DirSource
	reads map[string]int
}

func (s readsSource) ReadFile(name string) ([]byte, error) {
	s.reads[name]++
	return s.DirSource.ReadFile(name)
}

func TestRowsOfARecording(t *testing.T) {
	start := time.Date(2033, 8, 13, 9, 0, 0, 0, time.UTC)
	const header = "Activity ID,Activity Date,Activity Type,Filename,Elapsed Time\n"
	dir := writeTestStravaExport(t, header, "", map[string]string{
		"a.gpx": "same", "copy.gpx": "same", "late.gpx": "same", "other.gpx": "different", "edge.gpx": "same", "beyond.gpx": "same",
	})
	source := readsSource{DirSource: dir, reads: map[string]int{}}
	at := func(offset time.Duration) string { return start.Add(offset).Format("02.01.2006, 15:04:05") }
	rows := [][]string{
		{"1", at(10 * time.Minute), "Ride", "a.gpx", "300"},
		{"2", "no date", "Ride", "a.gpx", "300"},
		{"3", at(0), "Ride", "a.gpx", ""},
		{"4", at(5 * time.Minute), "Unheard of", "copy.gpx", "60"},
		{"5", at(5 * time.Minute), "Ride", "other.gpx", "60"},
		{"6", at(5 * time.Minute), "Ride", "missing.gpx", "60"},
		{"7", at(48 * time.Hour), "Ride", "late.gpx", "60"},
		{"8", at(20*time.Minute + edgeTolerance), "Ride", "edge.gpx", "60"},
		{"9", at(20*time.Minute + edgeTolerance + time.Second), "Ride", "beyond.gpx", "60"},
		{"10", at(5 * time.Minute), "Ride", "", "60"},
		{"11", at(5 * time.Minute), "Ride", "", "60"},
	}
	recordings := newExportRecordings(source, rows, CSVHeader(strings.Split(strings.TrimSpace(header), ",")))
	ids := func(rows []exportRow) (ids []int64) {
		for _, row := range rows {
			ids = append(ids, row.id)
		}
		return ids
	}
	if got, want := ids(recordings.rows), []int64{3, 4, 5, 6, 10, 11, 1, 8, 9, 7, 2}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	row := func(id int64) exportRow {
		return recordings.rows[slices.IndexFunc(recordings.rows, func(r exportRow) bool { return r.id == id })]
	}
	// The points tell when the recording ran, not the times of the session.
	session := &model.ActivityData{StartedAt: start.Add(-72 * time.Hour), EndedAt: start.Add(72 * time.Hour),
		Streams: []model.StreamPoint{{Time: start}, {Time: start.Add(20 * time.Minute)}}}
	hash := contentHash([]byte("same"))
	for range 2 {
		if got, want := ids(recordings.sharing(row(3), hash, session)), []int64{3, 4, 1, 8, 2}; !slices.Equal(got, want) {
			t.Fatalf("rows of the recording = %v, want %v", got, want)
		}
	}
	if len(source.reads) != 4 {
		t.Errorf("read %v, want only the files of rows that begin during the recording", source.reads)
	}
	for file, reads := range source.reads {
		if reads != 1 {
			t.Errorf("%s was read %d times", file, reads)
		}
	}
	if got := ids(recordings.sharing(row(10), "")); !slices.Equal(got, []int64{10}) {
		t.Errorf("a row without a file shares it with %v", got)
	}
	// Nothing but the name is known of a file that cannot be read.
	if got := ids(recordings.sharing(row(6), "")); !slices.Equal(got, []int64{6}) {
		t.Errorf("an unreadable file is shared with %v", got)
	}
}

func TestEarliestRowCreatesTheRecording(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	start := time.Date(2033, 8, 13, 9, 0, 0, 0, time.UTC)
	track := trackGPX("synthetic", start, 121)
	source := writeTestStravaExport(t, "Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time\n"+
		"102,\"13.08.2033, 09:10:00\",Hike,Second,copy.gpx,600\n"+
		"103,no date,Hike,Third,ride.gpx,600\n"+
		"101,\"13.08.2033, 09:00:00\",Ride,First,ride.gpx,600\n", "", map[string]string{"ride.gpx": track, "copy.gpx": track})
	var progress []int
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, DB: db, UserID: userID, ImportService: svc,
		OnProgress: func(done, _ int, _ string) { progress = append(progress, done) }})
	if err != nil || len(result.Errors) != 0 || result.Imported != 1 || result.Skipped != 2 {
		t.Fatalf("import = %+v, %v, want each row once", result, err)
	}
	if !slices.Equal(progress, []int{1, 2, 3}) {
		t.Errorf("progress = %v", progress)
	}
	var id int64
	var sport string
	if err := db.Pool.QueryRow(t.Context(), `SELECT strava_activity_id, sport_type FROM activities WHERE user_id = $1`, userID).Scan(&id, &sport); err != nil {
		t.Fatal(err)
	}
	if id != 101 || sport != "cycling" {
		t.Errorf("the recording belongs to %d as %s, want the earliest row", id, sport)
	}
}
