package routing

import "github.com/skadia-app/skadia/services/api/internal/routing/graph"

// trailGrade carries the part of the price that depends on the direction
// of travel. Elevation hysteresis can lag behind a turn from downhill to
// uphill, so it must not decide whether a technical trail is a climb.
type trailGrade struct {
	preference     float32
	climb          uint8 // one-based, like the packed ratings
	trail, unrated bool
}

// trailCost classifies paths once, before applying surface and slope costs.
// A bike grade already accounts for rough ground on a trail, so charge
// at most the ordinary bad-surface surcharge there.
func (c *preparedEdgeCosts) trailCost(hw, surface, mtb, visibility uint8, tags2 uint64, rough float32) (trailGrade, float32) {
	// Paved paths and roads keep their configured way cost. The surcharge
	// stays constant so that climbing a road does not make it cheaper.
	if graph.PavedSurface(surface) != 0 {
		return trailGrade{}, rough + c.pathPreference
	}
	g := trailGrade{climb: graph.DecodeMtbScaleUphill(tags2)}
	if hw != graph.HighwayPath && hw != graph.HighwayFootway && hw != graph.HighwayBridleway {
		return g, rough + c.pathPreference
	}
	g.trail = true
	if mtb != 0 {
		g.preference = c.pathPreference
		g.climb = max(g.climb, mtb)
		return g, min(rough, c.smoothness[4])
	}
	g.unrated = true
	// With no bike grade, budget for at least an S1 climb.
	g.climb = max(g.climb, 2)
	extra := rough + c.pathPreference + .2
	if visibility >= 4 {
		extra += .5 * float32(visibility-2)
	}
	if width := graph.DecodeWidthDm(tags2); width > 0 && width <= 5 {
		extra += 1.5
	}
	return g, extra
}

// onGrade uses the net rise of the traversed edge in every search pass.
// Spread a short rise over at least 40 m and taper its influence again
// with length, so a noisy endpoint cannot turn a few metres into a wall.
func (f EdgeCostFactors) onGrade(riseDm int32, distanceM float32) EdgeCostFactors {
	g := f.grade
	if riseDm == 0 || g == (trailGrade{}) {
		return f
	}
	// Use the same noise allowance as the default elevation buffer.
	const noiseM = 5
	rise := float32(riseDm) / 10
	run := max(40, distanceM)
	slope := rise / run
	confidence := min(1, distanceM/40)
	// Fade out the flat preference over the first four percent of climb.
	up := min(1, max(0, slope/.04)) * confidence
	var difficulty float32
	if g.climb > 1 {
		// A small reversal on a descent is not evidence of a technical
		// climb. Ramp up over another two percent after the noise margin.
		climb := max(0, (rise-noiseM)/(.02*run))
		difficulty = min(up, climb) * float32(g.climb)
	}
	if g.trail {
		// An unrated uphill path can be harder than a rated climb.
		// Ramp from 8 to 16 percent there, 12 to 24 elsewhere.
		start := float32(.12)
		if g.unrated {
			if slope > 0 {
				start = .08
			}
			slope = max(slope, -slope)
		}
		// A steep technical climb pays for its harder aspect only once.
		steep := min(1, max(0, (slope-noiseM/run-start)/start))
		difficulty = max(difficulty, 4*confidence*steep)
	}
	extra := difficulty + up*g.preference
	f.Flat = max(1, f.Flat+extra)
	f.Up = max(1, f.Up+extra)
	f.Down = max(1, f.Down+extra)
	return f
}
