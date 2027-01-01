package photofile

import (
	"bytes"
	"math"
	"strings"
	"time"

	"github.com/bep/imagemeta"
)

// Metadata is what the file of a photo says about when and where it was
// taken. Lat and Lng are both set or both nil.
type Metadata struct {
	TakenAt  *CaptureTime
	Lat, Lng *float64
}

// CaptureTime is the time a photo was taken as its file states it.
type CaptureTime struct {
	// Time is the instant, or the clock reading written in UTC if Local.
	Time time.Time
	// Local says that the file names no offset from UTC: only the time zone of
	// the place turns the clock reading into an instant.
	Local bool
}

// ReadMetadata reads the EXIF data of an image of the given MIME type. What
// is missing or unreadable is left out.
func ReadMetadata(data []byte, contentType string) Metadata {
	var tags imagemeta.Tags
	_, err := imagemeta.Decode(imagemeta.Options{
		R:           bytes.NewReader(data),
		ImageFormat: imageFormat(contentType),
		Sources:     imagemeta.EXIF,
		HandleTag: func(info imagemeta.TagInfo) error {
			tags.Add(info)
			return nil
		},
	})
	if err != nil {
		return Metadata{}
	}
	exif := tags.EXIF()
	meta := Metadata{TakenAt: captureTime(exif)}
	lat, latOK := coordinate(exif, "GPSLatitude", "S", 90)
	lng, lngOK := coordinate(exif, "GPSLongitude", "W", 180)
	if latOK && lngOK && (lat != 0 || lng != 0) {
		meta.Lat, meta.Lng = &lat, &lng
	}
	return meta
}

func imageFormat(contentType string) imagemeta.ImageFormat {
	switch {
	case strings.Contains(contentType, "png"):
		return imagemeta.PNG
	case strings.Contains(contentType, "tiff"):
		return imagemeta.TIFF
	case strings.Contains(contentType, "webp"):
		return imagemeta.WebP
	case strings.Contains(contentType, "heic"), strings.Contains(contentType, "heif"):
		return imagemeta.HEIF
	case strings.Contains(contentType, "avif"):
		return imagemeta.AVIF
	case strings.Contains(contentType, "jxl"):
		return imagemeta.JXL
	default:
		return imagemeta.JPEG
	}
}

// captureTime reads the tags itself: imagemeta reads a time without an offset
// in the time zone of the server and does not tell that it did. The time of
// the last change (ModifyDate) says nothing about when a photo was taken.
func captureTime(exif map[string]imagemeta.TagInfo) *CaptureTime {
	clock := text(exif, "DateTimeOriginal")
	if at, err := time.Parse("2006:01:02 15:04:05-07:00", clock+text(exif, "OffsetTimeOriginal")); err == nil {
		return &CaptureTime{Time: at.UTC()}
	}
	if at, err := time.Parse("2006:01:02 15:04:05", clock); err == nil {
		return &CaptureTime{Time: at, Local: true}
	}
	return nil
}

func text(exif map[string]imagemeta.TagInfo, tag string) string {
	value, _ := exif[tag].Value.(string)
	return strings.TrimSpace(value)
}

// coordinate returns the value of a GPS tag in degrees, negative if its
// reference tag names the hemisphere negative.
func coordinate(exif map[string]imagemeta.TagInfo, tag, negative string, limit float64) (float64, bool) {
	value, ok := exif[tag].Value.(float64)
	if !ok || math.IsNaN(value) || math.Abs(value) > limit {
		return 0, false
	}
	if text(exif, tag+"Ref") == negative {
		value = -value
	}
	return value, true
}
