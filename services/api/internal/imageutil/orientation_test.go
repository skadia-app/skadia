package imageutil

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// inverseOrientation returns the EXIF orientation whose transform is the inverse of o.
func inverseOrientation(o int) int {
	switch o {
	case 6:
		return 8
	case 8:
		return 6
	default:
		// 1, 2, 3, 4, 5, 7 are self-inverse involutions.
		return o
	}
}

func TestApplyEXIFOrientation_RoundTripAndPixels(t *testing.T) {
	// 3x2 grid with 6 unique pixel colors so every orientation mapping is verified exactly.
	// Layout:
	//   (0,0)=1  (1,0)=2  (2,0)=3
	//   (0,1)=4  (1,1)=5  (2,1)=6
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	vals := [][]uint8{
		{1, 2, 3},
		{4, 5, 6},
	}
	for y := range 2 {
		for x := range 3 {
			src.SetNRGBA(x, y, color.NRGBA{R: vals[y][x], A: 255})
		}
	}

	readGrid := func(im image.Image) [][]uint8 {
		b := im.Bounds()
		out := make([][]uint8, b.Dy())
		for y := range b.Dy() {
			out[y] = make([]uint8, b.Dx())
			for x := range b.Dx() {
				r, _, _, _ := im.At(b.Min.X+x, b.Min.Y+y).RGBA()
				out[y][x] = uint8(r >> 8)
			}
		}
		return out
	}

	wantGrids := map[int][][]uint8{
		1: {{1, 2, 3}, {4, 5, 6}},
		2: {{3, 2, 1}, {6, 5, 4}},
		3: {{6, 5, 4}, {3, 2, 1}},
		4: {{4, 5, 6}, {1, 2, 3}},
		5: {{1, 4}, {2, 5}, {3, 6}},
		6: {{4, 1}, {5, 2}, {6, 3}},
		7: {{6, 3}, {5, 2}, {4, 1}},
		8: {{3, 6}, {2, 5}, {1, 4}},
	}

	for o := 1; o <= 8; o++ {
		got := ApplyEXIFOrientation(src, o)
		gotGrid := readGrid(got)
		want := wantGrids[o]
		if len(gotGrid) != len(want) || len(gotGrid[0]) != len(want[0]) {
			t.Fatalf("orientation %d dims = %dx%d, want %dx%d", o, len(gotGrid[0]), len(gotGrid), len(want[0]), len(want))
		}
		for y := range want {
			for x := range want[y] {
				if gotGrid[y][x] != want[y][x] {
					t.Errorf("orientation %d at (%d,%d) = %d, want %d (grid=%v)", o, x, y, gotGrid[y][x], want[y][x], gotGrid)
				}
			}
		}

		// Applying the inverse orientation must restore the exact original pixel grid.
		restored := readGrid(ApplyEXIFOrientation(got, inverseOrientation(o)))
		for y := range vals {
			for x := range vals[y] {
				if restored[y][x] != vals[y][x] {
					t.Errorf("orientation %d round-trip at (%d,%d) = %d, want %d", o, x, y, restored[y][x], vals[y][x])
				}
			}
		}
	}

	// Verify non-zero Bounds.Min sub-image handling.
	big := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := range 2 {
		for x := range 3 {
			big.SetNRGBA(4+x, 5+y, color.NRGBA{R: vals[y][x], A: 255})
		}
	}
	sub := big.SubImage(image.Rect(4, 5, 7, 7))
	gotSub := readGrid(ApplyEXIFOrientation(sub, 6))
	want6 := wantGrids[6]
	for y := range want6 {
		for x := range want6[y] {
			if gotSub[y][x] != want6[y][x] {
				t.Errorf("sub-image orientation 6 at (%d,%d) = %d, want %d", x, y, gotSub[y][x], want6[y][x])
			}
		}
	}
}

func TestEXIFTagAndFormatMapping(t *testing.T) {
	t.Run("orientationInt_types", func(t *testing.T) {
		if v, ok := orientationInt(uint8(6)); !ok || v != 6 {
			t.Errorf("orientationInt(uint8(6)) = (%d, %v)", v, ok)
		}
		if v, ok := orientationInt(int8(3)); !ok || v != 3 {
			t.Errorf("orientationInt(int8(3)) = (%d, %v)", v, ok)
		}
		if _, ok := orientationInt("6"); ok {
			t.Error("expected string to fail orientationInt")
		}
	})

	t.Run("exifImageFormat_mapping", func(t *testing.T) {
		for _, name := range []string{"jpeg", "png", "webp", "tiff"} {
			f, ok := exifImageFormat(name)
			if !ok || !strings.EqualFold(f.String(), name) {
				t.Errorf("exifImageFormat(%q) = (%v, %v)", name, f, ok)
			}
		}
		if _, ok := exifImageFormat("gif"); ok {
			t.Error("expected gif to return ok=false")
		}
	})
}
