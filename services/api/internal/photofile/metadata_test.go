package photofile_test

import (
	"bytes"
	"image"
	"image/jpeg"
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/photofile"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
)

func picture(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestReadMetadataCaptureTime(t *testing.T) {
	// The time zone of the server must not matter, not even if it is UTC or
	// has the offset that the file names.
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	clock := time.Date(2026, 5, 10, 14, 30, 0, 0, time.UTC)
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("", 2*3600)} {
		time.Local = zone
		for _, tc := range []struct {
			name string
			tags exiftest.Tags
			want *photofile.CaptureTime
		}{
			{"offset", exiftest.Tags{Original: "2026:05:10 14:30:00", OriginalOffset: "+02:00"}, &photofile.CaptureTime{Time: clock.Add(-2 * time.Hour)}},
			{"UTC", exiftest.Tags{Original: "2026:05:10 14:30:00", OriginalOffset: "+00:00"}, &photofile.CaptureTime{Time: clock}},
			{"no offset", exiftest.Tags{Original: "2026:05:10 14:30:00"}, &photofile.CaptureTime{Time: clock, Local: true}},
			{"unreadable offset", exiftest.Tags{Original: "2026:05:10 14:30:00", OriginalOffset: "summer"}, &photofile.CaptureTime{Time: clock, Local: true}},
			{"offset of another time", exiftest.Tags{Original: "2026:05:10 14:30:00", Changed: "2026:05:11 09:00:00", ChangedOffset: "+02:00"}, &photofile.CaptureTime{Time: clock, Local: true}},
			{"only the time of the change", exiftest.Tags{Changed: "2026:05:10 14:30:00", ChangedOffset: "-01:00"}, nil},
			{"unset camera clock", exiftest.Tags{Original: "0000:00:00 00:00:00"}, nil},
			{"none", exiftest.Tags{}, nil},
		} {
			got := photofile.ReadMetadata(exiftest.JPEG(t, picture(t), tc.tags), "image/jpeg").TakenAt
			if (got == nil) != (tc.want == nil) || got != nil && (!got.Time.Equal(tc.want.Time) || got.Local != tc.want.Local) {
				t.Errorf("%s with the server in %s: %+v, want %+v", tc.name, zone, got, tc.want)
			}
		}
	}
}

func TestReadMetadataPlace(t *testing.T) {
	for _, place := range [][2]float64{{11.25, 22.5}, {-11.25, -22.5}, {0, 22.5}} {
		tags := exiftest.Tags{Original: "2026:05:10 14:30:00", Place: &place}
		for contentType, data := range map[string][]byte{
			"image/jpeg": exiftest.JPEG(t, picture(t), tags),
			"image/heic": exiftest.HEIC(tags),
		} {
			got := photofile.ReadMetadata(data, contentType)
			if got.TakenAt == nil || got.Lat == nil || math.Abs(*got.Lat-place[0]) > 1e-9 || math.Abs(*got.Lng-place[1]) > 1e-9 {
				t.Errorf("%s: %+v, want time and %v", contentType, got, place)
			}
		}
	}
	for name, place := range map[string][2]float64{"origin": {0, 0}, "latitude": {91, 10}, "longitude": {10, 181}} {
		got := photofile.ReadMetadata(exiftest.JPEG(t, picture(t), exiftest.Tags{Original: "2026:05:10 14:30:00", Place: &place}), "image/jpeg")
		if got.Lat != nil || got.Lng != nil || got.TakenAt == nil {
			t.Errorf("%s: %+v, want only the time", name, got)
		}
	}
}

func TestReadMetadataOfUnreadableFile(t *testing.T) {
	whole := exiftest.JPEG(t, picture(t), exiftest.Tags{Original: "2026:05:10 14:30:00"})
	for _, data := range [][]byte{nil, []byte("no picture"), whole[:30], picture(t)} {
		if got := photofile.ReadMetadata(data, "image/jpeg"); got != (photofile.Metadata{}) {
			t.Errorf("%d bytes: %+v, want nothing", len(data), got)
		}
	}
}
