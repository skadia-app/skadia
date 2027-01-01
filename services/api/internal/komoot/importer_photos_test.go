package komoot

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
)

func TestTourPhotosGetTimeAndPlace(t *testing.T) {
	zone := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = zone })
	ctx := t.Context()
	p := testTourImport(t, "local", importer.StrategyEnrichMissing)
	start := time.Date(2026, 5, 10, 1, 0, 0, 0, time.UTC)
	ride := uuid.NewString()
	if _, err := p.DB.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, timezone)
		VALUES ($1, $2, 'cycling', $3, $4, 'Asia/Tokyo')`, ride, p.UserID, start, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := p.DB.ReplaceStreams(ctx, ride, []model.StreamPoint{{Time: start, Lat: new(10.0), Lng: new(20.0)}}); err != nil {
		t.Fatal(err)
	}
	// The pictures do not resemble each other.
	picture := func(n int, tags exiftest.Tags) string {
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
		return string(exiftest.JPEG(t, buf.Bytes(), tags))
	}
	const clock = "2026:05:10 10:00:00" // in Tokyo, where the ride was
	pictures := map[string]string{
		"/1.jpg": picture(0, exiftest.Tags{Original: clock}),
		"/2.jpg": picture(1, exiftest.Tags{Original: clock}),
		"/3.jpg": picture(2, exiftest.Tags{Original: clock, Place: &[2]float64{45.5, 7.25}}),
		"/4.jpg": picture(3, exiftest.Tags{}),
	}
	answer := func(body string) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	previous := defaultHTTPClient
	defaultHTTPClient = &http.Client{Transport: stubTransport(func(r *http.Request) (*http.Response, error) { return answer(pictures[r.URL.Path]) })}
	t.Cleanup(func() { defaultHTTPClient = previous })
	client := testTourClient(func(*http.Request) (*http.Response, error) {
		return answer(`{"name":"Morning ride","_embedded":{"cover_images":{"_embedded":{"items":[
			{"id":1,"src":"https://photos.komoot.de/1.jpg?width=100","location":{"lat":50.5,"lng":8.5}},
			{"id":2,"src":"https://photos.komoot.de/2.jpg"},
			{"id":3,"src":"https://photos.komoot.de/3.jpg","location":{"lat":50.5,"lng":8.5}},
			{"id":4,"src":"https://photos.komoot.de/4.jpg","location":{"lat":0,"lng":0}}]}}}}`)
	})
	result, err := (&PhotosImporter{Client: client, TourActivityMap: map[int64]string{91: ride}}).Import(ctx, p)
	if err != nil || result.Imported != 4 || len(result.Errors) != 0 {
		t.Fatalf("import = %+v, %v, want four photos", result, err)
	}
	var got string
	if err := p.DB.Pool.QueryRow(ctx, `
		SELECT string_agg(concat_ws(' ', COALESCE(to_char(taken_at AT TIME ZONE 'UTC', 'DD HH24:MI'), '-'),
			COALESCE(lat || ',' || lng, '-'), COALESCE(location_source, '-')), E'\n' ORDER BY original_filename)
		FROM activity_photos WHERE activity_id = $1`, ride).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "10 01:00 50.5,8.5 -\n10 01:00 10,20 activity_track\n10 01:00 45.5,7.25 exif\n- - -"; got != want {
		t.Errorf("photos:\n%s\nwant\n%s", got, want)
	}
}
