package imageutil

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/image/tiff"
)

func TestPreviewSizes(t *testing.T) {
	for _, tc := range []struct {
		setting, contentType string
		edge                 int
	}{
		{PreviewSize1080p, "image/jpeg", 1920},
		{PreviewSizeWQHD, "image/jpeg", 2560},
		{PreviewSize4K, "image/jpeg", 3840},
		{PreviewSizeOriginal, "image/jpeg", 0},
		{"", "image/jpeg", 2560},
		{"unknown", "image/jpeg", 2560},
		// Browsers cannot show the original.
		{PreviewSizeOriginal, "image/heic", 3840},
		{PreviewSizeOriginal, "image/tiff", 3840},
		{PreviewSizeOriginal, "video/mp4", 2560},
		{PreviewSize1080p, "video/mp4", 2560},
	} {
		if got := Preview(tc.setting, tc.contentType).MaxEdge; got != tc.edge {
			t.Errorf("Preview(%q, %q) = %d, want %d", tc.setting, tc.contentType, got, tc.edge)
		}
	}
}

func decoded(t *testing.T, data []byte, err error) image.Image {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "jpeg" {
		t.Fatalf("result is %q: %v", format, err)
	}
	return img
}

// sidewaysJPEG is a photo taken upright and stored on its side: EXIF
// orientation 6 says to turn it a quarter clockwise. The left half, which
// becomes the upper one, is red.
func sidewaysJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 0, width/2, height), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	out := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(exif)+2))
	return append(append(out, exif...), buf.Bytes()[2:]...)
}

func TestRenderTurnsPhotoUpright(t *testing.T) {
	data := sidewaysJPEG(t, 400, 200)
	out, err := Render(context.Background(), Source{Data: data, ContentType: "image/jpeg"}, Thumbnail)
	img := decoded(t, out, err)
	if b := img.Bounds(); b.Dx() != 100 || b.Dy() != 200 {
		t.Fatalf("thumbnail = %v, want 100x200", b)
	}
	if r, _, b, _ := img.At(50, 20).RGBA(); r < b {
		t.Fatal("the upper half is not on top")
	}
	if r, _, b, _ := img.At(50, 180).RGBA(); b < r {
		t.Fatal("the lower half is not at the bottom")
	}
}

func TestResizeLimitsApplyToUprightImage(t *testing.T) {
	// Upright the photo is 200 wide and 400 high.
	data := sidewaysJPEG(t, 400, 200)
	out, err := Resize(data, 200, 100, 80)
	if b := decoded(t, out, err).Bounds(); b.Dx() != 50 || b.Dy() != 100 {
		t.Fatalf("resized = %v, want 50x100", b)
	}
	if out, err := Resize(data, 200, 400, 80); out != nil || err != nil {
		t.Fatalf("a fitting photo was resized: %d bytes, %v", len(out), err)
	}
}

func TestRenderPutsTransparencyOnWhite(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 400, 400))); err != nil {
		t.Fatal(err)
	}
	out, err := Render(context.Background(), Source{Data: buf.Bytes(), ContentType: "image/png"}, Thumbnail)
	if r, g, b, _ := decoded(t, out, err).At(50, 50).RGBA(); min(r, g, b) < 0xf000 {
		t.Fatalf("background = %x %x %x, want white", r, g, b)
	}
}

func TestRenderPutsTransparencyOnWhiteWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	in, file := filepath.Join(dir, "clear.png"), filepath.Join(dir, "clear.jxl")
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 400, 200))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-i", in, file).CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg cannot make the sample: %v: %s", err, out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Render(context.Background(), Source{Data: data, ContentType: "image/jxl", Ext: ".jxl"}, Thumbnail)
	img := decoded(t, out, err)
	if b := img.Bounds(); b.Dx() != 200 || b.Dy() != 100 {
		t.Fatalf("thumbnail = %v, want 200x100", b)
	}
	if r, g, b, _ := img.At(50, 50).RGBA(); min(r, g, b) < 0xf000 {
		t.Fatalf("background = %x %x %x, want white", r, g, b)
	}
}

func TestRenderOnlyWhatIsNeeded(t *testing.T) {
	var small, smallTIFF bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	if err := jpeg.Encode(&small, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&smallTIFF, img, nil); err != nil {
		t.Fatal(err)
	}
	jpg := Source{Data: small.Bytes(), ContentType: "image/jpeg"}
	for _, r := range []Rendition{{}, Thumbnail} {
		if out, err := Render(context.Background(), jpg, r); out != nil || err != nil {
			t.Fatalf("%+v: %d bytes, %v", r, len(out), err)
		}
	}
	// Browsers cannot show a TIFF, so even a small one is converted.
	out, err := Render(context.Background(), Source{Data: smallTIFF.Bytes(), ContentType: "image/tiff"}, Thumbnail)
	if b := decoded(t, out, err).Bounds(); b.Dx() != 64 || b.Dy() != 32 {
		t.Fatalf("converted TIFF = %v, want 64x32", b)
	}
	if _, err := Render(context.Background(), Source{Data: []byte("no image"), ContentType: "image/jpeg"}, Thumbnail); err == nil {
		t.Fatal("broken photo without an error")
	}
}

func TestRenderVideoFrame(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	flat, turned := filepath.Join(dir, "flat.mp4"), filepath.Join(dir, "turned.mp4")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc=size=640x320:rate=5:duration=1", "-c:v", "mpeg4", flat},
		{"-display_rotation", "90", "-i", flat, "-c", "copy", turned},
	} {
		if out, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error"}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("this ffmpeg cannot make the sample: %v: %s", err, out)
		}
	}
	for _, tc := range []struct {
		file       string
		edge, w, h int
	}{{flat, 200, 200, 100}, {flat, 2560, 640, 320}, {turned, 200, 100, 200}, {turned, 2560, 320, 640}} {
		data, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		out, err := Render(context.Background(), Source{Data: data, ContentType: "video/mp4", Ext: ".mp4"}, Rendition{MaxEdge: tc.edge})
		if b := decoded(t, out, err).Bounds(); b.Dx() != tc.w || b.Dy() != tc.h {
			t.Errorf("%s at %d = %v, want %dx%d", filepath.Base(tc.file), tc.edge, b, tc.w, tc.h)
		}
	}
}
