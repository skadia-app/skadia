package strava

import (
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestMediaClaimedByDifferentActivitiesIsNotAssigned(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	ids := map[int]string{}
	for _, stravaID := range []int{601, 602} {
		var id string
		if err := db.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, strava_activity_id)
			VALUES ($1, 'cycling', now(), $2) RETURNING id`, userID, stravaID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[stravaID] = id
	}
	src := memorySource{files: map[string][][]string{"activities.csv": {
		{"Activity ID", "Media"},
		{"601", "media/own.jpg|media/shared.jpg|media/twice.jpg"},
		{"601", "media/twice.jpg"},
		{"602", "media/shared.jpg"},
		{"601", "media/shared.jpg|media/skipped.jpg"},
		{"603", "media/skipped.jpg|media/unknown.jpg"},
	}}}
	got, _, err := buildMediaActivityMap(t.Context(), ImportParams{Source: src, DB: db, UserID: userID})
	if want := map[string]string{"own": ids[601], "twice": ids[601]}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("media = %v, %v, want %v", got, err, want)
	}
}

func TestMediaGetTimeAndPlace(t *testing.T) {
	zone := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = zone })
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE users SET timezone = 'America/New_York' WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 5, 10, 1, 0, 0, 0, time.UTC)
	ride := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, timezone, strava_activity_id)
		VALUES ($1, $2, 'cycling', $3, $4, 'Asia/Tokyo', 601)`, ride, userID, start, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceStreams(t.Context(), ride, []model.StreamPoint{
		{Time: start, Lat: new(10.0), Lng: new(20.0)}, {Time: start.Add(30 * time.Minute), Lat: new(10.5), Lng: new(20.0)},
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	t.Cleanup(svc.Close)
	run := func(imported, skipped int, want string, files map[string]exiftest.Tags) {
		t.Helper()
		content := map[string]string{"media.csv": "Media Filename,Media Caption\n"}
		for n, name := range []string{"listed", "bare", "found"} {
			if tags, ok := files[name]; ok {
				content["media/"+name+".jpg"] = string(exiftest.JPEG(t, []byte(photo(t, n)), tags))
				content["media.csv"] += "media/" + name + ".jpg,\n"
			}
		}
		source := writeTestStravaExport(t, "Activity ID,Media\n601,media/listed.jpg|media/bare.jpg\n", "", content)
		result, err := (&MediaImporter{}).Import(t.Context(), ImportParams{Source: source, DB: db, UserID: userID, ImportService: svc, ShadowFS: fs})
		if err != nil || len(result.Errors) != 0 || result.Imported != imported || result.Skipped != skipped {
			t.Fatalf("import = %+v, %v, want %d new and %d skipped", result, err, imported, skipped)
		}
		var got string
		if err := db.Pool.QueryRow(t.Context(), `
			SELECT string_agg(concat_ws(' ', split_part(original_filename, '.', 1), COALESCE(to_char(taken_at AT TIME ZONE 'UTC', 'DD HH24:MI'), '-'),
				COALESCE(lat || ',' || lng, '-'), COALESCE(location_source, '-')), E'\n' ORDER BY original_filename)
			FROM activity_photos WHERE activity_id = $1`, ride).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("photos:\n%s\nwant\n%s", got, want)
		}
	}
	files := map[string]exiftest.Tags{
		"listed": {Original: "2026:05:10 10:30:00"}, // in Tokyo, where the ride was
		"bare":   {},
		"found":  {Original: "2026:05:10 10:00:00"}, // there as well, which the search finds out
	}
	const first = "found 10 01:00 10,20 activity_track\nlisted 10 01:30 10.5,20 activity_track"
	run(3, 0, "bare - - -\n"+first, files)
	run(0, 3, "bare - - -\n"+first, files)

	// Earlier versions named the track without a place from it.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activity_photos SET location_source = 'activity_track' WHERE user_id = $1 AND original_filename = 'bare.jpg'`, userID); err != nil {
		t.Fatal(err)
	}
	run(0, 1, "bare - 45.5,7.25 exif\n"+first, map[string]exiftest.Tags{"bare": {Place: &[2]float64{45.5, 7.25}}})
}
