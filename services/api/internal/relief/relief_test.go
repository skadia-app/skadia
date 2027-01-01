package relief

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"testing"
	"testing/synctest"

	"github.com/skadia-app/skadia/services/api/internal/dem"
)

// terrain gives the elevation in meters at a position, or NaN for a gap.
type terrain func(lat, lon float64) float64

const testStep = 1.0 / 3600

func (f terrain) Window(_ context.Context, b dem.Bounds, _ int) (*dem.Window, error) {
	w := &dem.Window{North: b.North + 2*testStep, West: b.West - 2*testStep, Step: testStep}
	w.Rows = int(math.Ceil((b.North-b.South)/testStep)) + 5
	w.Cols = int(math.Ceil((b.East-b.West)/testStep)) + 5
	for row := range w.Rows {
		for col := range w.Cols {
			v := f(w.North-float64(row)*testStep, w.West+float64(col)*testStep)
			if math.IsNaN(v) {
				w.Meters = append(w.Meters, dem.VoidPost)
				continue
			}
			w.Meters = append(w.Meters, int16(math.Round(v)))
		}
	}
	return w, nil
}

// testView is 0.04 degrees wide around 47/10.
func testView(theme Theme) View {
	return View{Bounds: dem.Bounds{West: 9.98, South: 46.99, East: 10.02, North: 47.01}, Width: 400, Height: 200, Theme: theme}
}

func render(t *testing.T, f terrain, v View) image.Image {
	t.Helper()
	p, err := NewRenderer(f).Render(t.Context(), "user", v)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(p.Data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != v.Width || img.Bounds().Dy() != v.Height || p.ContentType != "image/jpeg" {
		t.Fatalf("picture %v of type %q, want %dx%d", img.Bounds(), p.ContentType, v.Width, v.Height)
	}
	return img
}

// brightness is the mean of an area of the picture.
func brightness(img image.Image, area image.Rectangle) float64 {
	sum := 0.0
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			sum += float64(r+g+b) / 3 / 257
		}
	}
	return sum / float64(area.Dx()*area.Dy())
}

// The light comes from the north-west: of a ridge from north to south the west
// side is bright, of one from west to east the north side.
func TestRender_LightFromNorthWest(t *testing.T) {
	left, right := image.Rect(40, 20, 160, 180), image.Rect(240, 20, 360, 180)
	upper, lower := image.Rect(20, 20, 380, 80), image.Rect(20, 120, 380, 180)
	for _, theme := range []Theme{Light, Dark} {
		img := render(t, func(_, lon float64) float64 { return 1500 - math.Abs(lon-10)*30_000 }, testView(theme))
		if west, east := brightness(img, left), brightness(img, right); west < east+8 {
			t.Errorf("theme %d: west side %.0f, east side %.0f", theme, west, east)
		}
		img = render(t, func(lat, _ float64) float64 { return 1500 - math.Abs(lat-47)*30_000 }, testView(theme))
		if north, south := brightness(img, upper), brightness(img, lower); north < south+8 {
			t.Errorf("theme %d: north side %.0f, south side %.0f", theme, north, south)
		}
	}
}

// Next to a gap the picture looks as if the gap was not there: a missing value
// taken for a number would show as a cliff.
func TestRender_Gap(t *testing.T) {
	slope := func(lat, _ float64) float64 { return 1000 + (lat-47)*20_000 }
	whole := render(t, slope, testView(Light))
	holed := render(t, func(lat, lon float64) float64 {
		if lon > 10.01 {
			return math.NaN()
		}
		return slope(lat, lon)
	}, testView(Light))
	beside := image.Rect(200, 60, 264, 140)
	if a, b := brightness(whole, beside), brightness(holed, beside); math.Abs(a-b) > 1 {
		t.Errorf("beside the gap %.1f, without it %.1f", b, a)
	}
	ground := themes[Light].ground
	want := (float64(ground[0]) + float64(ground[1]) + float64(ground[2])) / 3
	if got := brightness(holed, image.Rect(330, 20, 390, 180)); math.Abs(got-want) > 2 {
		t.Errorf("gap has %.1f, want the ground %.1f", got, want)
	}
	_, err := NewRenderer(terrain(func(_, lon float64) float64 {
		if lon > 9.995 {
			return math.NaN()
		}
		return 500
	})).Render(t.Context(), "user", testView(Light))
	if !errors.Is(err, ErrNoRelief) {
		t.Errorf("more than half missing: %v", err)
	}
}

// Level ground, the sea and land below it have no lines and no shading.
func TestRender_LevelGround(t *testing.T) {
	for _, height := range []float64{-4, 0, 500} {
		img := render(t, func(_, _ float64) float64 { return height }, testView(Light))
		first := brightness(img, image.Rect(0, 0, 40, 40))
		for x := 0; x < 400; x += 40 {
			if got := brightness(img, image.Rect(x, 80, x+40, 120)); math.Abs(got-first) > 1 {
				t.Fatalf("%v m: %.1f at %d, %.1f at the corner", height, got, x, first)
			}
		}
	}
}

// A large area, where several posts fall on a pixel: a ridge lies where the
// projection of the maps puts its latitude, which is not in the proportion of the
// degrees.
func TestRender_LargeAreaInMapProjection(t *testing.T) {
	const ridge = 61.5
	v := View{Bounds: dem.Bounds{West: 10, South: 60, East: 10.5, North: 63}, Width: 80, Height: 1000, Theme: Light}
	img := render(t, func(lat, _ float64) float64 { return max(3000-math.Abs(lat-ridge)*20_000, 0) }, v)
	// The north side is bright and the south side dark, so the ridge lies at the
	// largest drop.
	found, drop := 0, 0.0
	for y := 10; y < v.Height-10; y++ {
		above, below := image.Rect(10, y-6, 70, y-2), image.Rect(10, y+2, 70, y+6)
		if d := brightness(img, above) - brightness(img, below); d > drop {
			found, drop = y, d
		}
	}
	want := (mercator(v.Bounds.North) - mercator(ridge)) / (mercator(v.Bounds.North) - mercator(v.Bounds.South)) * float64(v.Height)
	if math.Abs(want-float64(v.Height)/2) < 10 {
		t.Fatal("the view does not tell the projections apart")
	}
	if math.Abs(float64(found)-want) > 4 {
		t.Errorf("ridge at row %d, want %.0f", found, want)
	}
}

// Lines of equal height cross an even slope at even distances.
func TestRender_ContourLines(t *testing.T) {
	// 20 m between two lines, each 40 pixels from the next: the slope rises by
	// 200 m over the 400 pixels.
	v := testView(Light)
	img := render(t, func(_, lon float64) float64 { return 1010 + (lon-v.Bounds.West)/(v.Bounds.East-v.Bounds.West)*200 }, v)
	var lines []int
	for x := 3; x < v.Width-3; x++ {
		here := brightness(img, image.Rect(x, 20, x+1, 180))
		beside := (brightness(img, image.Rect(x-3, 20, x-2, 180)) + brightness(img, image.Rect(x+3, 20, x+4, 180))) / 2
		if beside-here > 4 && (len(lines) == 0 || x-lines[len(lines)-1] > 5) {
			lines = append(lines, x)
		}
	}
	if len(lines) != 10 {
		t.Fatalf("lines at %v, want 10", lines)
	}
	for i, x := range lines {
		if math.Abs(float64(x)-float64(20+40*i)) > 3 {
			t.Errorf("line %d at %d, want %d", i, x, 20+40*i)
		}
	}
}

// Drawing stops when nobody waits any more.
func TestRender_CancelledWhileDrawing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	posts := 0
	_, err := NewRenderer(terrain(func(_, _ float64) float64 {
		if posts++; posts == 1000 {
			cancel()
		}
		return 500
	})).Render(ctx, "user", testView(Light))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestRender_Refuses(t *testing.T) {
	r := NewRenderer(terrain(func(_, _ float64) float64 { return 500 }))
	for name, change := range map[string]func(*View){
		"too wide in degrees": func(v *View) { v.Bounds.East = v.Bounds.West + 3.1 },
		"too high in degrees": func(v *View) { v.Bounds.North = v.Bounds.South + 3.1 },
		"reversed":            func(v *View) { v.Bounds.West, v.Bounds.East = v.Bounds.East, v.Bounds.West },
		"across the meridian": func(v *View) { v.Bounds.West, v.Bounds.East = 179.9, 180.1 },
		"at the pole":         func(v *View) { v.Bounds.South, v.Bounds.North = 88, 89 },
		"no number":           func(v *View) { v.Bounds.West = math.NaN() },
		"too wide":            func(v *View) { v.Width = MaxWidth + 1 },
		"too high":            func(v *View) { v.Height = MaxHeight + 1 },
		"no size":             func(v *View) { v.Height = 0 },
	} {
		v := testView(Light)
		change(&v)
		if _, err := r.Render(t.Context(), "user", v); !errors.Is(err, ErrInvalidView) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Render(ctx, "user", testView(Light)); !errors.Is(err, context.Canceled) {
		t.Errorf("nobody waits: %v", err)
	}
}

// blockedElevations holds every picture until it may go on.
type blockedElevations struct{ goOn chan struct{} }

func (b blockedElevations) Window(ctx context.Context, _ dem.Bounds, _ int) (*dem.Window, error) {
	select {
	case <-b.goOn:
		return nil, dem.ErrNoCoverage
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// One user cannot take the places of the others, and nobody waits without end.
func TestRender_Busy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := blockedElevations{goOn: make(chan struct{})}
		r := NewRenderer(b)
		results := make(chan error, 20)
		start := func(user string) {
			go func() {
				_, err := r.Render(context.Background(), user, testView(Light))
				results <- err
			}()
			synctest.Wait()
		}
		for range 1 + maxWaitingPerUser {
			start("greedy")
		}
		if _, err := r.Render(t.Context(), "greedy", testView(Light)); !errors.Is(err, ErrBusy) {
			t.Fatalf("one more of the same user: %v", err)
		}
		start("other") // gets the second place at once
		b.goOn <- struct{}{}
		b.goOn <- struct{}{}
		for range 2 {
			if err := <-results; !errors.Is(err, ErrNoRelief) {
				t.Fatalf("drawn: %v", err)
			}
		}
		// The rest of the first user follows one at a time; the last one gives up.
		synctest.Wait()
		if err := <-results; !errors.Is(err, ErrBusy) {
			t.Fatalf("waited too long: %v", err)
		}
		close(b.goOn)
		if err := <-results; !errors.Is(err, ErrNoRelief) {
			t.Fatalf("last one: %v", err)
		}
		if r.users.Keys() != 0 || r.all.Keys() != 0 {
			t.Error("a place is still taken")
		}
	})
}
