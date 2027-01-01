package dem

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// sourceDir creates the folder of the default source in a temporary data folder
// and returns both.
func sourceDir(t *testing.T) (root, glo30 string) {
	t.Helper()
	root = t.TempDir()
	glo30 = filepath.Join(root, SourceGLO30)
	if err := os.Mkdir(glo30, 0o750); err != nil {
		t.Fatal(err)
	}
	return root, glo30
}

// plane is a surface that continues across cells. It rises by 5 m from one post
// to the next towards the east and by 15 m towards the north.
func plane(postLat, postLon float64) float64 { return 15*postLat + 5*postLon }

// createPlane writes a cell of plane like the download does: it stretches the
// 1200 values of a degree to the 1201 of a file. As in some of those files the
// last row and column have only zeros.
func createPlane(t *testing.T, dir string, lat, lon int) {
	t.Helper()
	stretched := func(i int) float64 { return min(max((float64(i)+0.5)*1200/1201-0.5, 0), 1199) }
	createTestHGT(t, dir, HGTCell{Lat: lat, Lon: lon}.FileName(), func(row, col int) int16 {
		if row == 1200 || col == 1200 {
			return 0
		}
		return int16(math.Round(plane(float64((lat+1)*1200)-stretched(row), float64(lon*1200)+stretched(col))))
	})
}

// checkPlane allows for rounding, which is less than the step between two posts.
func checkPlane(t *testing.T, w *Window) {
	t.Helper()
	for row := range w.Rows {
		for col := range w.Cols {
			lat, lon := (w.North-float64(row)*w.Step)*1200, (w.West+float64(col)*w.Step)*1200
			if got, want := float64(w.Meters[row*w.Cols+col]), plane(lat, lon); math.Abs(got-want) > 1.6 {
				t.Fatalf("row %d col %d is %v, want the value %v of post %.0f/%.0f", row, col, got, want, lat, lon)
			}
		}
	}
}

func voidPosts(w *Window) (n int) {
	for _, v := range w.Meters {
		if v == VoidPost {
			n++
		}
	}
	return n
}

// The four cells around 0/0 have different signs in their names and share edges.
func TestWindow_JoinsCells(t *testing.T) {
	root, glo30 := sourceDir(t)
	for _, lat := range []int{-1, 0} {
		for _, lon := range []int{-1, 0} {
			createPlane(t, glo30, lat, lon)
		}
	}
	svc := NewService(HGTDirsForConfig(root))
	defer svc.Close()
	bounds := Bounds{West: -0.031, South: -0.05, East: 0.02, North: 0.01}

	full, err := svc.Window(t.Context(), bounds, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	if full.Step != 1.0/1200 {
		t.Fatalf("step %v", full.Step)
	}
	checkPlane(t, full)

	thin, err := svc.Window(t.Context(), bounds, 700)
	if err != nil {
		t.Fatal(err)
	}
	if len(thin.Meters) > 700 || thin.Step <= full.Step {
		t.Fatalf("%d posts with step %v, want at most 700", len(thin.Meters), thin.Step)
	}
	checkPlane(t, thin)

	for _, w := range []*Window{full, thin} {
		south, east := w.North-float64(w.Rows-1)*w.Step, w.West+float64(w.Cols-1)*w.Step
		margin := 1.999 * w.Step
		if w.North < bounds.North+margin || south > bounds.South-margin || w.West > bounds.West-margin || east < bounds.East+margin {
			t.Fatalf("window %v..%v / %v..%v has less than two posts around %+v", south, w.North, w.West, east, bounds)
		}
	}
}

// Only the default model is read, also where a finer one has a cell.
func TestWindow_ReadsOneModel(t *testing.T) {
	root, glo30 := sourceDir(t)
	finer := filepath.Join(root, "sonny-1")
	if err := os.Mkdir(finer, 0o750); err != nil {
		t.Fatal(err)
	}
	createTestHGT(t, glo30, "N47E008.hgt", func(_, _ int) int16 { return 500 })
	createTestHGT(t, finer, "N47E008.hgt", func(_, _ int) int16 { return 900 })
	svc := NewService(HGTDirsForConfig(root))
	defer svc.Close()

	if ele, _ := svc.ElevationAt(47.5, 8.5); ele != 9000 {
		t.Fatalf("ElevationAt = %d, want the finer source", ele)
	}
	w, err := svc.Window(t.Context(), Bounds{West: 8.4, South: 47.4, East: 8.41, North: 47.41}, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range w.Meters {
		if v != 500 {
			t.Fatalf("got %d from another source", v)
		}
	}
}

// Small gaps are filled like in ElevationAt, larger ones and missing cells stay
// recognisable, and a cell downloaded later is found.
func TestWindow_Gaps(t *testing.T) {
	root, glo30 := sourceDir(t)
	createTestHGT(t, glo30, "N47E008.hgt", func(row, col int) int16 {
		if row == 600 && col == 1100 || row > 700 {
			return VoidPost
		}
		return 500
	})
	svc := NewService(HGTDirsForConfig(root))
	defer svc.Close()

	small, err := svc.Window(t.Context(), Bounds{West: 8.9, South: 47.49, East: 8.92, North: 47.51}, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	if n := voidPosts(small); n != 0 {
		t.Fatalf("%d posts missing, want the single gap filled", n)
	}

	// Half of the area lies in the next cell.
	edge := Bounds{West: 8.9, South: 47.6, East: 9.1, North: 47.7}
	half, err := svc.Window(t.Context(), edge, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range half.Meters {
		lon := half.West + float64(i%half.Cols)*half.Step
		if beyond := lon > 9-1e-9; beyond != (v == VoidPost) {
			t.Fatalf("post at %v has %d", lon, v)
		}
	}
	createTestHGT(t, glo30, "N47E009.hgt", func(_, _ int) int16 { return 600 })
	if n := svc.ForgetMissing(); n != 1 {
		t.Fatalf("ForgetMissing = %d, want 1", n)
	}
	whole, err := svc.Window(t.Context(), edge, 100_000)
	if err != nil || voidPosts(whole) != 0 {
		t.Fatalf("after the download: missing %d, err %v", voidPosts(whole), err)
	}
}

// An area that ends with the cell has values around it to interpolate up to its
// edge, although there is no cell beyond.
func TestWindow_NoCellBeyondTheArea(t *testing.T) {
	root, glo30 := sourceDir(t)
	createTestHGT(t, glo30, "N47E008.hgt", func(_, _ int) int16 { return 500 })
	svc := NewService(HGTDirsForConfig(root))
	defer svc.Close()
	for name, b := range map[string]Bounds{
		"south-west": {West: 8, South: 47, East: 8.01, North: 47.01},
		"north-east": {West: 8.99, South: 47.99, East: 9, North: 48},
	} {
		w, err := svc.Window(t.Context(), b, 10_000)
		if err != nil {
			t.Fatal(err)
		}
		if n := voidPosts(w); n != 0 {
			t.Errorf("%s: %d posts missing", name, n)
		}
	}
}

// Cells of different resolution meet without the edge row of either.
func TestWindow_MixedResolutions(t *testing.T) {
	root, glo30 := sourceDir(t)
	createTestHGT(t, glo30, "N47E008.hgt", func(row, col int) int16 {
		if row == 1200 || col == 1200 {
			return 0
		}
		return 500
	})
	fine := make([]byte, 0, 3601*3601*2)
	for i := range 3601 * 3601 {
		v := 500
		if i/3601 == 3600 || i%3601 == 3600 {
			v = 0
		}
		fine = append(fine, byte(v>>8), byte(v))
	}
	if err := os.WriteFile(filepath.Join(glo30, "N46E008.hgt"), fine, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(HGTDirsForConfig(root))
	defer svc.Close()
	w, err := svc.Window(t.Context(), Bounds{West: 8.5, South: 46.99, East: 8.51, North: 47.01}, 100_000)
	if err != nil || w.Step != 1.0/3600 {
		t.Fatalf("window %+v, err %v", w, err)
	}
	for i, v := range w.Meters {
		if v != 500 {
			t.Fatalf("post %d is %d", i, v)
		}
	}
}

func TestWindow_Refuses(t *testing.T) {
	root, glo30 := sourceDir(t)
	createTestHGT(t, glo30, "N47E008.hgt", func(_, _ int) int16 { return 500 })
	svc := NewService(HGTDirsForConfig(root))
	good := Bounds{West: 8.4, South: 47.4, East: 8.6, North: 47.6}
	for name, b := range map[string]Bounds{
		"empty":      {West: 8, South: 47, East: 8, North: 48},
		"reversed":   {West: 179, South: 47, East: -179, North: 48},
		"off earth":  {West: 8, South: 89, East: 9, North: 91},
		"not number": {West: math.NaN(), South: 47, East: 9, North: 48},
	} {
		if _, err := svc.Window(t.Context(), b, 1000); !errors.Is(err, ErrInvalidWindow) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := svc.Window(t.Context(), good, 10); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("room for less than the margin: %v", err)
	}
	if _, err := svc.Window(t.Context(), Bounds{West: 11, South: 47, East: 11.1, North: 47.1}, 1000); !errors.Is(err, ErrNoCoverage) {
		t.Errorf("area without a cell: %v", err)
	}
	finerOnly := NewService([]string{filepath.Join(root, "sonny-1")})
	if _, err := finerOnly.Window(t.Context(), good, 1000); !errors.Is(err, ErrNoCoverage) {
		t.Errorf("without the default model: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Window(ctx, good, 1000); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	svc.Close()
	if _, err := svc.Window(t.Context(), good, 1000); err == nil {
		t.Error("window from a closed service")
	}
}
