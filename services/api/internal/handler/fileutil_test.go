package handler

import (
	"bytes"
	"errors"
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

func TestMaxUnpackedSize(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name                  string
		packed, maxSize, want int64
	}{
		{"small file up to the path limit", 1, 50 * mib, 50 * mib},
		{"a tenth of the path limit", 5 * mib, 50 * mib, 50 * mib},
		{"larger file up to ten times its size", 6 * mib, 50 * mib, 60 * mib},
		{"never above the total limit", 60 * mib, 100 * mib, 500 * mib},
		{"path limit above the total limit", 1, 600 * mib, 500 * mib},
		{"small path limit", 900, 256, 2560},
		{"extreme values", math.MaxInt64, math.MaxInt64, 500 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := maxUnpackedSize(tc.packed, tc.maxSize); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDetectFormatAndDecompressSizeLimit(t *testing.T) {
	point := []byte(`<trkpt lat="10.0001" lon="11.0001"><time>2026-03-05T12:00:00Z</time></trkpt>`)
	raw := bytes.Join([][]byte{[]byte(`<gpx version="1.1"><trk><trkseg>`), bytes.Repeat(point, 500), []byte(`</trkseg></trk></gpx>`)}, nil)
	packed := gzipImport(t, raw)
	if len(raw) <= 10*len(packed) {
		t.Fatalf("sample shrinks only from %d to %d bytes", len(raw), len(packed))
	}
	size := int64(len(raw))
	got, format, err := detectFormatAndDecompress(packed, "ride.gpx", true, size)
	if err != nil || format != "gpx" || !bytes.Equal(got, raw) {
		t.Fatalf("at the limit: format %q, %d bytes, %v", format, len(got), err)
	}
	if _, _, err := detectFormatAndDecompress(packed, "ride.gpx", true, size-1); !errors.Is(err, importdiag.ErrFileTooLarge) {
		t.Fatalf("one byte above the limit: %v", err)
	}
}
