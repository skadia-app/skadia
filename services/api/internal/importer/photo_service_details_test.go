package importer

import (
	"context"
	"errors"
	"image/color"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// In the night to October 25 clocks in Berlin show the hour from two twice.
func TestPhotoTimeInTheHourShownTwice(t *testing.T) {
	first := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	file := photoFile{own: photofile.Metadata{TakenAt: &photofile.CaptureTime{Time: time.Date(2026, 10, 25, 2, 30, 0, 0, time.UTC), Local: true}}}
	place := database.PhotoHashRow{Lat: new(1.0), Lng: new(1.0)} // Known, so that no track is read.
	svc := &Service{}
	for _, tc := range []struct {
		name       string
		start, end time.Duration // of the activity, from first
		want       time.Time
	}{
		{"during the first", -time.Hour, 10 * time.Minute, first},
		{"during the second", 50 * time.Minute, 3 * time.Hour, second},
		{"during both", -time.Hour, 3 * time.Hour, first},
		{"just after the first", -time.Hour, -2 * time.Minute, first},
		{"just before the second", 62 * time.Minute, 3 * time.Hour, second},
		{"as close to both", 29 * time.Minute, 31 * time.Minute, first},
	} {
		window := activitytime.Window{Start: first.Add(tc.start), End: first.Add(tc.end)}
		holder := &photoHolder{tour: phototour.New("", []phototour.Recording{{TimeZone: "Europe/Berlin", Window: window}}, "UTC")}
		if got, err := svc.photoDetails(t.Context(), "", holder, file, place); err != nil || !got.takenAt.Equal(tc.want) {
			t.Errorf("activity %s: %v, %v, want %v", tc.name, got.takenAt, err, tc.want)
		}
	}
	file.own.TakenAt.Local = false
	if got, err := svc.photoDetails(t.Context(), "", nil, file, place); err != nil || !got.takenAt.Equal(file.own.TakenAt.Time) {
		t.Errorf("time with an offset = %v, %v", got.takenAt, err)
	}
}

// storedPhotoDetails returns what is stored with the only photo of the user.
func storedPhotoDetails(t *testing.T, svc *Service, userID string) (row database.PhotoHashRow) {
	t.Helper()
	if err := svc.DB.Pool.QueryRow(context.WithoutCancel(t.Context()), `SELECT activity_id::text, taken_at, lat, lng, location_source FROM activity_photos WHERE user_id = $1`, userID).
		Scan(&row.ActivityID, &row.TakenAt, &row.Lat, &row.Lng, &row.LocationSource); err != nil {
		t.Fatal(err)
	}
	return row
}

func addPhotoTestTrack(t *testing.T, db *database.DB, activityID string, lat float64) time.Time {
	t.Helper()
	var start time.Time
	if err := db.Pool.QueryRow(t.Context(), `UPDATE activities SET timezone = 'Asia/Tokyo' WHERE id = $1 RETURNING started_at`, activityID).Scan(&start); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceStreams(t.Context(), activityID, []model.StreamPoint{{Time: start, Lat: &lat, Lng: new(20.0)}, {Time: start.Add(time.Minute), Lat: &lat, Lng: new(20.0)}}); err != nil {
		t.Fatal(err)
	}
	return start
}

func clockReading(at time.Time, zone string) string {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		panic(err)
	}
	return at.In(loc).Format("2006:01:02 15:04:05")
}

// A picture on another activity only looks similar. What is only known about
// the place and the time zone of this activity does not go to that one.
func TestSimilarPhotoOnAnotherActivityOnlyGetsWhatTheFileSays(t *testing.T) {
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)
	other := insertImporterPhotoTestActivity(t, svc.DB, userID)
	start := addPhotoTestTrack(t, svc.DB, activityID, 10)
	picture := func(quality int, tags exiftest.Tags) []byte {
		return exiftest.JPEG(t, jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, G: 20, B: 180, A: 255}, quality), tags)
	}
	process := func(activity string, data []byte, want string) {
		t.Helper()
		if result, err := svc.ProcessPhoto(t.Context(), userID, activity, data, PhotoMetadata{OriginalFilename: "sample.jpg"}); err != nil || result.Status != want {
			t.Fatalf("import = %+v, %v, want %s", result, err, want)
		}
	}
	process(other, picture(80, exiftest.Tags{}), "created")
	process(activityID, picture(85, exiftest.Tags{Original: clockReading(start, "Asia/Tokyo")}), "duplicate_phash")
	if got := storedPhotoDetails(t, svc, userID); got.ActivityID != other || got.TakenAt != nil || got.Lat != nil || got.LocationSource != nil {
		t.Errorf("photo of the other activity = %+v, want no time and no place", got)
	}
	process(activityID, picture(90, exiftest.Tags{Original: clockReading(start, "UTC"), OriginalOffset: "+00:00", Place: &[2]float64{45.5, 7.25}}), "duplicate_phash")
	if got := storedPhotoDetails(t, svc, userID); got.ActivityID != other || got.TakenAt == nil || !got.TakenAt.Equal(start) || got.Lat == nil || *got.Lat != 45.5 || *got.Lng != 7.25 || *got.LocationSource != "exif" {
		t.Errorf("photo of the other activity = %+v, want the time and the place of the file", got)
	}
}

func TestSimilarPhotoOnTheSameActivityGetsAPlaceFromTheTrack(t *testing.T) {
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)
	start := addPhotoTestTrack(t, svc.DB, activityID, 10)
	for i, want := range []string{"created", "replaced"} {
		size := 24 * (i + 1)
		data := jpegPhotoTestBytes(t, size, size, color.RGBA{R: 90, G: 20, B: 180, A: 255}, 90)
		if i == 1 {
			data = exiftest.JPEG(t, data, exiftest.Tags{Original: clockReading(start, "Asia/Tokyo")})
		}
		if result, err := svc.ProcessPhoto(t.Context(), userID, activityID, data, PhotoMetadata{OriginalFilename: "sample.jpg"}); err != nil || result.Status != want {
			t.Fatalf("import = %+v, %v, want %s", result, err, want)
		}
	}
	if got := storedPhotoDetails(t, svc, userID); got.TakenAt == nil || !got.TakenAt.Equal(start) || got.Lat == nil || *got.Lat != 10 || *got.LocationSource != "activity_track" {
		t.Errorf("replaced photo = %+v, want time and place", got)
	}
}

func TestPhotoOfAnActivityOfAnotherAccountIsRefused(t *testing.T) {
	svc, pool, _, activityID := newPhotoServiceStorageFixture(t)
	start := addPhotoTestTrack(t, svc.DB, activityID, 10)
	userID := insertImporterPhotoTestUser(t, pool)
	data := exiftest.JPEG(t, jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, A: 255}, 90), exiftest.Tags{Original: clockReading(start, "Asia/Tokyo")})
	if result, err := svc.ProcessPhoto(t.Context(), userID, activityID, data, PhotoMetadata{OriginalFilename: "sample.jpg"}); !errors.Is(err, database.ErrActivityNotFound) {
		t.Errorf("import = %+v, %v, want activity not found", result, err)
	}
	if got := activityPhotoRowCount(t, pool, userID) + activeMediaCount(t, pool, userID); got != 0 {
		t.Errorf("%d rows stored, want none", got)
	}
}

func TestPhotoIsStoredWhenTheTrackCannotBeRead(t *testing.T) {
	svc, _, userID, activityID := newPhotoServiceStorageFixture(t)
	start := addPhotoTestTrack(t, svc.DB, activityID, 10)
	svc.DB = &database.DB{Pool: testdb.OpenFailing(t, "FROM activity_streams")}
	data := exiftest.JPEG(t, jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, A: 255}, 90), exiftest.Tags{Original: clockReading(start, "Asia/Tokyo")})
	if result, err := svc.ProcessPhoto(t.Context(), userID, activityID, data, PhotoMetadata{OriginalFilename: "sample.jpg"}); err != nil || result.Status != "created" {
		t.Fatalf("import = %+v, %v", result, err)
	}
	if got := storedPhotoDetails(t, svc, userID); got.TakenAt == nil || !got.TakenAt.Equal(start) || got.Lat != nil || got.LocationSource != nil {
		t.Errorf("photo = %+v, want the time and no place", got)
	}
}

// The question holds the time of the file, read in the time zone of the
// account. That must not reach a photo of an activity it was not meant for.
func TestAnswerGivesASimilarPhotoOnAnotherActivityNoLocalTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		want string
	}{{"equal size", 24, "duplicate_phash"}, {"larger", 48, "replaced"}} {
		t.Run(tc.name, func(t *testing.T) {
			setup, _, userID, other := newPhotoServiceStorageFixture(t)
			setPhotoPhashThreshold(t, setup.DB.Pool, userID, 64)
			answered := insertImporterPhotoTestActivity(t, setup.DB, userID)
			start := addPhotoTestTrack(t, setup.DB, answered, 10)

			pool, accounts := strict.Open(t)
			db := &database.DB{Pool: pool, Accounts: accounts}
			dir := t.TempDir()
			svc := NewService(db, shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", ""), nil)
			t.Cleanup(svc.Close)
			ctx := dbaccount.As(t.Context(), userID)
			picture := func(size, quality int) []byte {
				return jpegPhotoTestBytes(t, size, size, color.RGBA{R: 90, G: 20, B: 180, A: 255}, quality)
			}
			if result, err := svc.ProcessPhoto(ctx, userID, other, picture(24, 80), PhotoMetadata{OriginalFilename: "first.jpg"}); err != nil || result.Status != "created" {
				t.Fatalf("first photo = %+v, %v", result, err)
			}

			data := exiftest.JPEG(t, picture(tc.size, 95), exiftest.Tags{Original: clockReading(start.Add(48*time.Hour), "Asia/Tokyo")})
			queued, err := svc.ProcessOrphanPhoto(ctx, userID, data, PhotoMetadata{OriginalFilename: "second.jpg"})
			if err != nil || queued.Status != "queued" {
				t.Fatalf("second photo = %+v, %v, want a question", queued, err)
			}
			if item, err := db.GetImportQueueItem(ctx, queued.QueueEntryID, userID); err != nil || item.Metadata["taken_at"] == nil {
				t.Fatalf("question = %+v, %v, want one with a time", item, err)
			}
			if result, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, answered); err != nil || result.Status != tc.want {
				t.Fatalf("answer = %+v, %v, want %s", result, err, tc.want)
			}
			if got := storedPhotoDetails(t, setup, userID); got.ActivityID != other || got.TakenAt != nil || got.Lat != nil || got.LocationSource != nil {
				t.Errorf("photo of the other activity = %+v, taken at %v, want no time and no place", got, got.TakenAt)
			}
		})
	}
}
