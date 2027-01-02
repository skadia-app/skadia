package handler

import (
	"context"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
)

// photoDetailsFixture is an account in New York with a ride in Tokyo.
type photoDetailsFixture struct {
	*testing.T
	setup *pgxpool.Pool
	h     *Handler
	user  string
	start time.Time
	ride  string
}

func newPhotoDetailsFixture(t *testing.T, server *time.Location) *photoDetailsFixture {
	t.Helper()
	zone := time.Local
	time.Local = server
	t.Cleanup(func() { time.Local = zone })
	setup := fusionTestPool(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	files := newActivityPhotoStorageTestFS(t, pool)
	f := &photoDetailsFixture{
		T: t, setup: setup, user: insertTestUser(t, setup), start: time.Date(2026, 5, 10, 1, 0, 0, 0, time.UTC),
		h: &Handler{DB: db, ShadowFS: files, ImportService: importer.NewService(db, files, nil)},
	}
	f.exec(`UPDATE users SET timezone = 'America/New_York' WHERE id = $1`, f.user)
	f.ride = f.activity("Asia/Tokyo", 0, 10)
	return f
}

func (f *photoDetailsFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.setup.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

// activity stores an hour with a point every minute. Each is a thousandth of a
// degree north of the one before.
func (f *photoDetailsFixture) activity(zone string, from time.Duration, lat float64) string {
	f.Helper()
	id, start := uuid.NewString(), f.start.Add(from)
	f.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, timezone) VALUES ($1, $2, 'cycling', $3, $4, 3600, $5)`,
		id, f.user, start, start.Add(time.Hour), zone)
	points := make([]model.StreamPoint, 61)
	for i := range points {
		points[i] = model.StreamPoint{Time: start.Add(time.Duration(i) * time.Minute), Lat: new(lat + float64(i)/1000), Lng: new(20.0)}
	}
	if err := (&database.DB{Pool: f.setup}).ReplaceStreams(f.Context(), id, points); err != nil {
		f.Fatal(err)
	}
	return id
}

func (f *photoDetailsFixture) serve(handle http.HandlerFunc, req *http.Request, want int) string {
	f.Helper()
	rec := httptest.NewRecorder()
	handle(rec, req.WithContext(dbaccount.As(req.Context(), f.user)))
	if rec.Code != want {
		f.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
	}
	return rec.Body.String()
}

func (f *photoDetailsFixture) photo(tags exiftest.Tags) []byte {
	return exiftest.JPEG(f, jpegTestImage(f.T, 24, 24, color.RGBA{R: 90, G: 120, B: 60, A: 255}, 90), tags)
}

func (f *photoDetailsFixture) upload(activity, name string, data []byte, want int) string {
	f.Helper()
	return f.serve(f.h.UploadActivityPhoto, newPhotoUploadRequest(f.T, f.user, activity, name, data), want)
}

// check compares the only photo of the account and its activity.
func (f *photoDetailsFixture) check(activity, want string) {
	f.Helper()
	var gotActivity, got string
	if err := f.setup.QueryRow(f.Context(), `
		SELECT activity_id::text, concat_ws(' ', COALESCE(to_char(taken_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'), '-'),
			COALESCE(round(lat::numeric, 3) || ',' || round(lng::numeric, 3), '-'), COALESCE(location_source, '-'))
		FROM activity_photos WHERE user_id = $1`, f.user).Scan(&gotActivity, &got); err != nil {
		f.Fatal(err)
	}
	if gotActivity != activity || got != want {
		f.Errorf("photo is %q on %s, want %q on %s", got, gotActivity, want, activity)
	}
}

func TestUploadedPhotoGetsTimeAndPlace(t *testing.T) {
	place := &[2]float64{45.5, 7.25}
	for _, server := range []*time.Location{time.UTC, time.FixedZone("server", 3*3600)} {
		for _, tc := range []struct {
			name, zone string // zone of the ride, if not Tokyo
			tags       exiftest.Tags
			want       string
		}{
			{"time and place of the file", "", exiftest.Tags{Original: "2026:05:10 10:30:00", Place: place}, "2026-05-10 01:30 45.500,7.250 exif"},
			{"place from the track", "", exiftest.Tags{Original: "2026:05:10 10:30:00"}, "2026-05-10 01:30 10.030,20.000 activity_track"},
			{"offset", "", exiftest.Tags{Original: "2026:05:10 03:30:00", OriginalOffset: "+02:00"}, "2026-05-10 01:30 10.030,20.000 activity_track"},
			{"offset of zero", "", exiftest.Tags{Original: "2026:05:10 01:30:00", OriginalOffset: "+00:00"}, "2026-05-10 01:30 10.030,20.000 activity_track"},
			{"time of another day", "", exiftest.Tags{Original: "2026:05:11 10:30:00"}, "2026-05-11 01:30 - -"},
			{"no time", "", exiftest.Tags{}, "- - -"},
			{"place without a time", "", exiftest.Tags{Place: place}, "- 45.500,7.250 exif"},
			{"offset as the zone of the ride", "+05:30", exiftest.Tags{Original: "2026:05:10 07:00:00"}, "2026-05-10 01:30 10.030,20.000 activity_track"},
			{"unknown zone of the ride", "Nowhere/Land", exiftest.Tags{Original: "2026:05:09 21:30:00"}, "2026-05-10 01:30 10.030,20.000 activity_track"},
		} {
			t.Run(tc.name+" on a server in "+server.String(), func(t *testing.T) {
				f := newPhotoDetailsFixture(t, server)
				if tc.zone != "" {
					f.exec(`UPDATE activities SET timezone = $2 WHERE id = $1`, f.ride, tc.zone)
				}
				f.upload(f.ride, "sample.jpg", f.photo(tc.tags), http.StatusCreated)
				f.check(f.ride, tc.want)
			})
		}
	}

	t.Run("HEIC", func(t *testing.T) {
		f := newPhotoDetailsFixture(t, time.UTC)
		answer := f.upload(f.ride, "SAMPLE.HEIC", exiftest.HEIC(exiftest.Tags{Original: "2026:05:10 10:30:00", Place: place}), http.StatusCreated)
		f.check(f.ride, "2026-05-10 01:30 45.500,7.250 exif")
		if !strings.Contains(answer, `"lat":45.5`) || !strings.Contains(answer, `"lng":7.25`) {
			t.Errorf("answer without the place: %s", answer)
		}
	})
}

func TestUploadedCopyStaysOnItsActivity(t *testing.T) {
	f := newPhotoDetailsFixture(t, time.UTC)
	other := f.activity("Europe/Berlin", 30*24*time.Hour, 50)
	data := f.photo(exiftest.Tags{Original: "2026:05:10 10:30:00"})
	f.upload(f.ride, "first.jpg", data, http.StatusCreated)
	f.exec(`UPDATE activity_photos SET taken_at = NULL, lat = NULL, lng = NULL, location_source = NULL WHERE user_id = $1`, f.user)

	f.upload(other, "second.jpg", data, http.StatusOK)
	f.check(f.ride, "2026-05-10 01:30 10.030,20.000 activity_track")

	// A time the photo already has stays and decides where it was taken.
	f.exec(`UPDATE activity_photos SET taken_at = $2, lat = NULL, lng = NULL WHERE user_id = $1`, f.user, f.start.Add(10*time.Minute))
	f.upload(other, "second.jpg", data, http.StatusOK)
	f.check(f.ride, "2026-05-10 01:10 10.010,20.000 activity_track")

	// So does a place the user chose.
	f.exec(`UPDATE activity_photos SET taken_at = NULL, lat = 1, lng = 2, location_source = 'manual' WHERE user_id = $1`, f.user)
	f.upload(f.ride, "second.jpg", data, http.StatusOK)
	f.check(f.ride, "2026-05-10 01:30 1.000,2.000 manual")
}

func TestUploadedPhotoFindsItsActivity(t *testing.T) {
	f := newPhotoDetailsFixture(t, time.UTC)
	upload := func(tags exiftest.Tags) mediaUploadResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil).WithContext(dbaccount.As(t.Context(), f.user))
		return f.h.processMediaImage(req, f.user, "sample.jpg", "image/jpeg", f.photo(tags))
	}
	t.Run("activity of that time", func(t *testing.T) {
		// A time without an offset is one of the time zone of the ride.
		if result := upload(exiftest.Tags{Original: "2026:05:10 10:30:00"}); result.Status != "assigned" || *result.ActivityID != f.ride {
			t.Fatalf("upload = %+v, want the ride", result)
		}
		f.check(f.ride, "2026-05-10 01:30 10.030,20.000 activity_track")
	})
	f.activity("Asia/Tokyo", 20*time.Minute, 50) // Now only the user can tell.
	for _, stored := range []string{"", "2026-05-10T10:30:00Z"} {
		t.Run(fmt.Sprintf("answer with %q in the question", stored), func(t *testing.T) {
			f.exec(`DELETE FROM activity_photos WHERE user_id = $1`, f.user)
			queued := upload(exiftest.Tags{Original: "2026:05:10 10:30:00"})
			if queued.QueueID == nil {
				t.Fatalf("upload = %+v, want a question", queued)
			}
			if stored != "" {
				f.exec(`UPDATE import_queue SET metadata = metadata || jsonb_build_object('taken_at', $2::text) WHERE id = $1`, *queued.QueueID, stored)
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"activity_id":"`+f.ride+`"}`))
			route := chi.NewRouteContext()
			route.URLParams.Add("id", *queued.QueueID)
			ctx := withUserAndAdmin(dbaccount.As(req.Context(), f.user), f.user, false)
			f.serve(f.h.AssignImportQueueItem, req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, route)), http.StatusCreated)
			f.check(f.ride, "2026-05-10 01:30 10.030,20.000 activity_track")
		})
	}
}
