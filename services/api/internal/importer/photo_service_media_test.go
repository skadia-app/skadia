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
			media := inspectActivityPhoto(context.Background(), data, PhotoMetadata{OriginalFilename: tc.filename, ContentType: tc.contentType})
			if media.contentType != tc.wantType || media.ext != tc.wantExt || media.isVideo || media.videoMeta != nil || !media.pHashOK || media.pHash != int64(hash) {
				t.Fatalf("media = %#v", media)
			}
		})
	}
	if w, h := decodePhotoDimensions(context.Background(), data, ".jpg"); w != 64 || h != 32 {
		t.Fatalf("dimensions = %dx%d", w, h)
	}
}

func TestActivityPhotoStillDerivatives(t *testing.T) {
	data := syntheticPhotoMediaJPEG(t, 4096, 128)
	meta := PhotoMetadata{OriginalFilename: "sample.jpg", ContentType: "image/jpeg"}
	media := inspectActivityPhoto(context.Background(), data, meta)
	for _, tc := range []struct {
		settings                    *model.EnrichmentSettings
		previewWidth, previewHeight int
	}{
		{nil, 2048, 64}, {&model.EnrichmentSettings{}, 2560, 80},
		{&model.EnrichmentSettings{PhotoPreviewSize: "invalid"}, 2560, 80},
		{&model.EnrichmentSettings{PhotoPreviewSize: "original"}, 2048, 64},
		{&model.EnrichmentSettings{PhotoPreviewSize: "4k"}, 3840, 120},
	} {
		settings := tc.settings
		thumb, preview := buildNewActivityPhotoDerivatives(context.Background(), data, meta, media, settings)
		storedThumb, storedPreview := buildActivityPhotoDerivatives(context.Background(), data, media.contentType, media.ext, nil, settings)
		if !bytes.Equal(thumb, storedThumb) || !bytes.Equal(preview, storedPreview) {
			t.Fatal("new/replacement derivatives diverged")
		}
		for _, tc := range []struct {
			data          []byte
			width, height int
		}{{thumb, 200, 6}, {preview, tc.previewWidth, tc.previewHeight}} {
			config, _, err := image.DecodeConfig(bytes.NewReader(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if config.Width != tc.width || config.Height != tc.height {
				t.Fatalf("derivative dimensions = %dx%d, want %dx%d", config.Width, config.Height, tc.width, tc.height)
			}
		}
	}
}

func TestActivityPhotoDerivativesDoNotUpscale(t *testing.T) {
	data := syntheticPhotoMediaJPEG(t, 64, 32)
	meta := PhotoMetadata{OriginalFilename: "sample.jpg", ContentType: "image/jpeg"}
	thumb, preview := buildNewActivityPhotoDerivatives(context.Background(), data, meta, inspectActivityPhoto(context.Background(), data, meta), nil)
	if thumb != nil || preview != nil {
		t.Fatal("small images must preserve nil derivatives")
	}
}

func TestPhotoContentTypeAndExtensionSelection(t *testing.T) {
	for _, tc := range []struct{ filename, contentType, ext string }{
		{"sample.HEIF", "image/heic", ".heif"}, {"sample.jxl", "image/jxl", ".jxl"},
		{"sample.avif", "image/avif", ".avif"}, {"sample.m4v", "video/mp4", ".m4v"},
		{"sample.mov", "video/quicktime", ".mov"}, {"sample.avi", "video/x-msvideo", ".avi"},
		{"sample.mkv", "video/x-matroska", ".mkv"}, {"sample.webm", "video/webm", ".webm"},
		{"sample", "application/octet-stream", ".jpg"},
	} {
		if got := contentTypeFromFilename(tc.filename); got != tc.contentType {
			t.Errorf("content type(%s) = %s", tc.filename, got)
		}
		if got := fileExtFromContentType(tc.contentType, tc.filename); got != tc.ext {
			t.Errorf("extension(%s) = %s", tc.filename, got)
		}
	}
	for _, ct := range []string{"image/heic", "image/heif", "image/jxl", "image/avif"} {
		if !usesFFmpegStillPipeline(ct) {
			t.Errorf("missing ffmpeg still type %s", ct)
		}
	}
	for _, ct := range []string{"image/jpeg", "image/png", "video/mp4", ""} {
		if usesFFmpegStillPipeline(ct) {
			t.Errorf("unexpected ffmpeg still type %s", ct)
		}
	}
}
