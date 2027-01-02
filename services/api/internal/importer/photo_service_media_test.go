package importer

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/phash"
)

func syntheticPhotoMediaJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x + y), A: 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestInspectActivityPhotoStillImage(t *testing.T) {
	data := syntheticPhotoMediaJPEG(t, 64, 32)
	hash, err := phash.ComputeFromBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, contentType, filename, wantType, wantExt string }{
		{"sniff", "", "sample.dat", "image/jpeg", ".jpg"},
		{"filename extension", "", "sample.PNG", "image/jpeg", ".png"},
		{"explicit content type", "image/png", "sample.jpeg", "image/png", ".jpeg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media := inspectActivityPhoto(context.Background(), data, readPhotoFile(data, PhotoMetadata{OriginalFilename: tc.filename, ContentType: tc.contentType}).source)
			if media.contentType != tc.wantType || media.ext != tc.wantExt || media.isVideo || media.videoMeta != nil || !media.pHashOK || media.pHash != int64(hash) {
				t.Fatalf("media = %#v", media)
			}
		})
	}
	if w, h := decodePhotoDimensions(context.Background(), data, ".jpg"); w != 64 || h != 32 {
		t.Fatalf("dimensions = %dx%d", w, h)
	}
}

func TestPhotoCopiesFollowPreviewSetting(t *testing.T) {
	data := syntheticPhotoMediaJPEG(t, 4096, 128)
	for _, tc := range []struct {
		settings     *model.EnrichmentSettings
		previewWidth int // 0: the original serves as the preview
	}{
		{nil, 2560}, {&model.EnrichmentSettings{}, 2560},
		{&model.EnrichmentSettings{PhotoPreviewSize: "invalid"}, 2560},
		{&model.EnrichmentSettings{PhotoPreviewSize: "1080p"}, 1920},
		{&model.EnrichmentSettings{PhotoPreviewSize: "4k"}, 3840},
		{&model.EnrichmentSettings{PhotoPreviewSize: "original"}, 0},
	} {
		copies := renderPhotoCopies(context.Background(), data, "image/jpeg", ".jpg", nil, tc.settings)
		if w, h := decodePhotoDimensions(context.Background(), copies.thumb, ".jpg"); w != 200 || h != 6 {
			t.Fatalf("%+v: thumbnail = %dx%d", tc.settings, w, h)
		}
		if tc.previewWidth == 0 {
			if copies.preview != nil || !copies.noPreview {
				t.Fatalf("%+v: made a preview", tc.settings)
			}
			continue
		}
		if w, h := decodePhotoDimensions(context.Background(), copies.preview, ".jpg"); w != tc.previewWidth || h != tc.previewWidth/32 || copies.noPreview {
			t.Fatalf("%+v: preview = %dx%d, none needed %t", tc.settings, w, h, copies.noPreview)
		}
	}
}

func TestPhotoCopiesTellSmallFromBroken(t *testing.T) {
	small := renderPhotoCopies(context.Background(), syntheticPhotoMediaJPEG(t, 64, 32), "image/jpeg", ".jpg", nil, nil)
	if small.thumb != nil || small.preview != nil || !small.noThumb || !small.noPreview {
		t.Fatalf("small photo: %+v", small)
	}
	broken := renderPhotoCopies(context.Background(), []byte("no image"), "image/jpeg", ".jpg", nil, nil)
	if broken.thumb != nil || broken.preview != nil || broken.noThumb || broken.noPreview {
		t.Fatalf("broken photo: %+v", broken)
	}
}

func TestPhotoExtensionSelection(t *testing.T) {
	for _, tc := range []struct{ filename, contentType, ext string }{
		{"sample.HEIF", "image/heic", ".heif"}, {"sample.jxl", "image/jxl", ".jxl"},
		{"sample.avif", "image/avif", ".avif"}, {"sample.m4v", "video/mp4", ".m4v"},
		{"sample.mov", "video/quicktime", ".mov"}, {"sample.avi", "video/x-msvideo", ".avi"},
		{"sample.mkv", "video/x-matroska", ".mkv"}, {"sample.webm", "video/webm", ".webm"},
		{"sample", "application/octet-stream", ".jpg"},
	} {
		if got := fileExtFromContentType(tc.contentType, tc.filename); got != tc.ext {
			t.Errorf("extension(%s) = %s", tc.filename, got)
		}
	}
}
