package relief

import (
	"image"
	"testing"
)

func TestPalette_ContourSpacingByDirection(t *testing.T) {
	p := palette{theme: themes[Light], low: 900, span: 600, exaggeration: 1, interval: 20}
	without := p
	without.contourAlpha = 0
	for _, tc := range []struct {
		name                        string
		east, north, pixelX, pixelY float64
		wantLine                    bool
	}{
		// With a 0.1 slope, a 10 m pixel rises by 1 m and a 100 m pixel
		// rises by 10 m. Lines 20 m apart must disappear at a 2 px gap.
		{name: "wide northward ground pixels", north: 0.1, pixelX: 10, pixelY: 100},
		{name: "same pixels eastward slope", east: 0.1, pixelX: 10, pixelY: 100, wantLine: true},
		{name: "square pixels northward slope", north: 0.1, pixelX: 10, pixelY: 10, wantLine: true},
		{name: "square pixels eastward slope", east: 0.1, pixelX: 10, pixelY: 10, wantLine: true},
		{name: "square pixels diagonal slope", east: 0.06, north: 0.08, pixelX: 10, pixelY: 10, wantLine: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 1000 m lies on a major contour. Compare with the same shaded
			// terrain without contours; neither the tint nor light should change.
			got := p.at(1000, tc.east, tc.north, tc.pixelX, tc.pixelY)
			base := without.at(1000, tc.east, tc.north, tc.pixelX, tc.pixelY)
			if (got != base) != tc.wantLine {
				t.Errorf("colour %v, unlined colour %v, want a contour: %t", got, base, tc.wantLine)
			}
		})
	}
}

func TestDraw_ContourDensityUsesVerticalPixelLength(t *testing.T) {
	v := testView(Light)
	v.Height = 20
	// A northward rise of 200 m crosses ten 20 m contours in 20 rows.
	// The resulting two-pixel spacing is too dense to draw any lines.
	plane := terrain(func(lat, _ float64) float64 {
		return 1005 + (lat-v.Bounds.South)/(v.Bounds.North-v.Bounds.South)*200
	})
	w, err := plane.Window(t.Context(), v.Bounds, v.Width*v.Height)
	if err != nil {
		t.Fatal(err)
	}
	img, err := draw(t.Context(), w, v)
	if err != nil {
		t.Fatal(err)
	}
	for y := 2; y < v.Height-2; y++ {
		here := brightness(img, image.Rect(20, y, v.Width-20, y+1))
		beside := (brightness(img, image.Rect(20, y-1, v.Width-20, y)) + brightness(img, image.Rect(20, y+1, v.Width-20, y+2))) / 2
		if beside-here > 6 {
			t.Errorf("row %d: unexpected dark contour in a two-pixel gap (contrast %.1f)", y, beside-here)
		}
	}
}
