package relief

import (
	"math"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

type colour [3]uint8

type stop struct {
	at     float64
	colour [3]float64
}

// theme has the colours of the tint from low to high, and how much shading and
// contour lines change them.
type theme struct {
	ground, water colour
	ramp          []stop
	shadow, light float64
	contour       [3]float64
	contourAlpha  float64
}

var themes = map[Theme]theme{
	Light: {
		ground: colour{242, 243, 240},
		water:  colour{203, 219, 226},
		ramp: []stop{
			{0, [3]float64{205, 219, 199}},
			{0.35, [3]float64{221, 224, 207}},
			{0.7, [3]float64{226, 219, 207}},
			{1, [3]float64{240, 236, 230}},
		},
		shadow: 0.62, light: 0.16,
		contour: [3]float64{84, 74, 60}, contourAlpha: 0.34,
	},
	Dark: {
		ground: colour{24, 26, 25},
		water:  colour{24, 34, 42},
		ramp: []stop{
			{0, [3]float64{36, 62, 51}},
			{0.35, [3]float64{56, 72, 62}},
			{0.7, [3]float64{86, 83, 77}},
			{1, [3]float64{132, 129, 126}},
		},
		shadow: 0.84, light: 0.7,
		contour: [3]float64{214, 220, 212}, contourAlpha: 0.2,
	},
}

const (
	// leastRange keeps the tint of flat land from turning small differences
	// into mountains.
	leastRange = 600
	// Contour lines keep at least this distance in pixels, below twice of it
	// they fade.
	contourGap = 4
	// mostContours is roughly how many lines lie between valley and summit.
	mostContours = 24
	// On ground flatter than this the lines fade: they would follow the noise of
	// the model and fill level areas.
	leastSlope = 0.02
)

// The light comes from the north-west at 45 degrees, as usual on maps: relief lit
// from below looks inverted.
const (
	lightEast  = -0.5
	lightNorth = 0.5
)

type palette struct {
	theme
	low, span    float64
	exaggeration float64
	interval     float64
}

func newPalette(t Theme, s *surface) *palette {
	p := &palette{theme: themes[t], low: s.low, span: max(s.high-s.low, leastRange)}
	// Coarser posts have gentler slopes. Without help a large area looks flat.
	p.exaggeration = 1.1 * math.Pow(max(1, s.step*geo.MetersPerDegreeLat/35), 0.25)
	for _, p.interval = range []float64{20, 50, 100, 200, 500} {
		if (s.high-s.low)/p.interval <= mostContours {
			break
		}
	}
	return p
}

// at returns the colour for an elevation and its slope towards east and north.
// pixelX and pixelY are the ground lengths of a pixel in meters.
func (p *palette) at(height, east, north, pixelX, pixelY float64) colour {
	steepness := math.Hypot(east, north)
	if height == 0 && steepness == 0 {
		return p.water // the model has the sea at exactly 0
	}
	tint := p.tint((height - p.low) / p.span)

	e, n := east*p.exaggeration, north*p.exaggeration
	// 1 on level ground, 0 where no light arrives.
	lit := max(0, (1-(e*lightEast+n*lightNorth)*math.Sqrt2)/math.Sqrt(1+e*e+n*n))
	factor := 1 + (lit-1)*p.shadow
	if lit > 1 {
		factor = 1 + (lit-1)*p.light
	}

	line := 0.0
	if rise := math.Hypot(east*pixelX, north*pixelY); rise > 0 {
		if gap := p.interval / rise; gap > contourGap {
			number := math.Round(height / p.interval)
			distance := math.Abs(height-number*p.interval) / rise
			line = min(max(1.1-distance, 0), 1) * min((gap-contourGap)/contourGap, 1) * min(steepness/leastSlope, 1) * p.contourAlpha
			if math.Mod(number, 5) != 0 {
				line *= 0.6
			}
		}
	}
	var out colour
	for i := range out {
		value := tint[i] * factor
		value += (p.contour[i] - value) * line
		out[i] = uint8(min(max(value, 0), 255))
	}
	return out
}

func (p *palette) tint(at float64) [3]float64 {
	at = min(max(at, 0), 1)
	last := p.ramp[0]
	for _, next := range p.ramp[1:] {
		if at <= next.at {
			t := (at - last.at) / (next.at - last.at)
			for i := range last.colour {
				last.colour[i] += (next.colour[i] - last.colour[i]) * t
			}
			return last.colour
		}
		last = next
	}
	return last.colour
}
