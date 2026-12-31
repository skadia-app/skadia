package routing

import (
	"math"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// preparedEdgeCosts snapshots profile values once, before traversing any edges.
// The routing and permissive landmark closures share this calculation path.
type preparedEdgeCosts struct {
	bike, road, directional                  bool
	maxSac, maxMtb, maxVF, maxVisibility     int
	allowUnscaledVF, allowSteps              bool
	forest, noise, traffic, protected        float32
	cycleBoost, hikeBoost, visibilityPenalty float32
	highway                                  [32]float32
	track                                    [6]float32
	sac                                      [7]float32
	surfaces                                 [64]preparedSurfaceCosts
}

type preparedSurfaceCosts struct {
	multiplier, wet, uphill, downhill float32
}

func buildEdgeCostClosure(p ProfileConfig) func(tags1, tags2 uint64) EdgeCostFactors {
	return newPreparedEdgeCosts(p).edgeCost
}

func newPreparedEdgeCosts(p ProfileConfig) *preparedEdgeCosts {
	directional := p.Profile == "hiking" || p.Profile == "mtb"
	return &preparedEdgeCosts{
		bike:              isBikeProfile(p.Profile),
		road:              p.Profile == "road",
		directional:       directional,
		maxSac:            derefInt(p.MaxSacScale),
		maxMtb:            derefInt(p.MaxMtbScale),
		maxVF:             derefInt(p.MaxViaFerrata),
		maxVisibility:     derefInt(p.MaxTrailVisibility),
		allowUnscaledVF:   derefBool(p.AllowUnscaledViaFerrata),
		allowSteps:        derefBool(p.AllowSteps),
		forest:            deref32(p.ForestBonus),
		noise:             deref32(p.NoisePenalty),
		traffic:           deref32(p.TrafficPenalty),
		protected:         deref32(p.ProtectedBonus),
		cycleBoost:        deref32(p.CyclerouteBoost),
		hikeBoost:         deref32(p.HikerouteBoost),
		visibilityPenalty: deref32(p.TrailVisibilityPenalty),
		highway:           prepareHighwayCosts(p),
		track:             prepareTrackCosts(p),
		sac:               prepareSacPenalties(derefInt(p.MaxSacScale), derefInt(p.SacPreferred)),
		surfaces:          prepareSurfaceCosts(p.Profile, derefBool(p.WetWeather), directional),
	}
}

func prepareHighwayCosts(p ProfileConfig) (costs [32]float32) {
	for hw := range costs {
		costs[hw] = profileHighwayCostDefault(p.Profile, uint8(hw), 0)
	}
	override := func(value *float32, indices ...int) {
		for _, i := range indices {
			costs[i] = effectiveHighwayCost(value, costs[i])
		}
	}
	override(p.PathCost, 16)
	override(p.FootwayCost, 17)
	override(p.CyclewayCost, 18)
	override(p.BridlewayCost, 19)
	override(p.PedestrianCost, 21)
	override(p.ResidentialCost, 11, 12)
	override(p.ServiceCost, 14)
	override(p.UnclassifiedCost, 13)
	override(p.TertiaryCost, 9, 10)
	override(p.SecondaryCost, 7, 8)
	override(p.PrimaryCost, 5, 6)
	return costs
}

func prepareTrackCosts(p ProfileConfig) (costs [6]float32) {
	overrides := [6]*float32{p.TrackCost, p.TrackGrade1Cost, p.TrackGrade2Cost, p.TrackGrade3Cost, p.TrackGrade4Cost, p.TrackGrade5Cost}
	// TrackCost changes only the unknown grade, not all track grades.
	for grade, value := range overrides {
		costs[grade] = effectiveHighwayCost(value, profileHighwayCostDefault(p.Profile, 15, uint8(grade)))
	}
	return costs
}

func prepareSacPenalties(maxSac, preferred int) (penalties [7]float32) {
	for s := range penalties {
		diff := s - preferred
		switch {
		case s == preferred:
			penalties[s] = 0
		case maxSac > 0 && s > maxSac:
			penalties[s] = 9000
		case diff < 0:
			penalties[s] = float32(math.Pow(1.05, float64(-diff)) - 1)
		default:
			penalties[s] = float32(math.Pow(1.6, float64(diff)) - 1)
		}
	}
	return penalties
}

// Surface factors, wet penalties and slope modifiers depend only on the
// decoded six-bit surface and the profile. Resolve all three once.
func prepareSurfaceCosts(profile string, wet, directional bool) (costs [64]preparedSurfaceCosts) {
	for i := range costs {
		sf := uint8(i)
		costs[i].multiplier = profileSurfaceCost(profile, sf)
		if wet {
			costs[i].wet = wetSurfacePenalty(sf)
		}
		if directional {
			costs[i].uphill = surfaceUphillMod(sf, wet)
			costs[i].downhill = surfaceDownhillMod(sf, wet)
		}
	}
	return costs
}

func wetSurfacePenalty(surface uint8) float32 {
	switch surface {
	case 12, 13, 16:
		return 1.0 // dirt, earth, ground
	case 17:
		return 2.0 // mud
	case 14, 18:
		return 0.5 // grass, sand
	default:
		return 0
	}
}

func (c *preparedEdgeCosts) edgeCost(tags1, tags2 uint64) EdgeCostFactors {
	hw, surface, access := graph.DecodeHighway(tags1), graph.DecodeSurface(tags1), graph.DecodeAccess(tags1)

	// Traversability gates. Foot profiles may traverse against vehicle traffic.
	if c.blocksReverse(tags1) || access == 3 || (access == 2 && c.bike) {
		return EdgeCostFactors{Flat: costBlocked}
	}
	if hw <= 4 || (hw == graph.HighwaySteps && !c.allowSteps) || (hw == graph.HighwayViaFerrata && c.blocksViaFerrata(tags2)) {
		return EdgeCostFactors{Flat: costBlocked}
	}
	sac := graph.DecodeSacScale(tags1)
	if c.maxSac > 0 && sac > 0 && int(sac) > c.maxSac {
		return EdgeCostFactors{Flat: costBlocked}
	}
	// MTB grades are stored one-based (zero means untagged).
	mtb := graph.DecodeMtbScale(tags1)
	if c.maxMtb > 0 && mtb > 0 && int(mtb) > c.maxMtb+1 {
		return EdgeCostFactors{Flat: costBlocked}
	}
	// Visibility remains lazy: disabled profiles never decode the field.
	var visibility uint8
	if c.maxVisibility > 0 || c.visibilityPenalty > 0 {
		visibility = graph.DecodeTrailVisibility(tags2)
	}
	if c.maxVisibility > 0 && visibility > 0 && int(visibility) > c.maxVisibility {
		return EdgeCostFactors{Flat: costBlocked}
	}
	if c.unpavedRoad(hw, surface) {
		return EdgeCostFactors{Flat: 15.0}
	}
	highwayCost := c.highwayCost(hw, uint8(graph.DecodeField(tags1, 11, 3)))
	if highwayCost >= costBlocked {
		return EdgeCostFactors{Flat: costBlocked}
	}

	// Preserve the penalty accumulation order and the early connector return.
	penalty := accessPenalty(access)
	if c.bike && footOnlyAccess(tags1) {
		penalty += 4.0
	}
	if sac > 6 {
		sac = 0 // Unknown SAC values use the untagged penalty.
	}
	penalty += c.sac[sac]
	if c.bike && graph.DecodeBool(tags1, 36) && graph.DecodeIsReverse(tags1) {
		penalty += reversePenalty(hw)
	}
	sf := c.surfaces[surface]
	base := highwayCost*sf.multiplier + penalty + sf.wet

	forestAdd := c.forestAdd(tags2)
	noiseAdd := c.noiseAdd(tags2)
	trafficAdd := c.trafficAdd(tags2)
	protectedSub := c.protectedSub(tags2)
	// Apply boosts sequentially, then additive enrichment. Do not reassociate
	// these float32 expressions: all three directional costs use this result.
	if c.cycleBoost > 0 && graph.DecodeIsCycleroute(tags2) {
		base = base*(1.0-c.cycleBoost) + 1.0*c.cycleBoost
	}
	if c.hikeBoost > 0 && graph.DecodeIsHikeroute(tags2) {
		base = base*(1.0-c.hikeBoost) + 1.0*c.hikeBoost
	}
	var visibilityAdd float32
	if c.visibilityPenalty > 0 && visibility >= 3 {
		visibilityAdd = c.visibilityPenalty * tvSeverity[visibility]
	}
	cost := base + forestAdd + noiseAdd + trafficAdd + visibilityAdd - protectedSub
	if c.directional {
		return EdgeCostFactors{Flat: max(1.0, cost), Up: max(1.0, cost+sf.uphill), Down: max(1.0, cost+sf.downhill), WayClass: 0}
	}
	return EdgeCostFactors{Flat: max(1.0, cost), WayClass: 0}
}

func (c *preparedEdgeCosts) blocksReverse(tags uint64) bool {
	return graph.DecodeIsReverse(tags) && graph.DecodeBool(tags, 36) && c.bike && graph.DecodeBool(tags, 37)
}

func (c *preparedEdgeCosts) blocksViaFerrata(tags uint64) bool {
	scale := graph.DecodeViaFerrataScale(tags)
	if c.maxVF == 0 {
		return true
	}
	if scale == 0 {
		// An unscaled via ferrata may be difficult; require explicit opt-in.
		return !c.allowUnscaledVF
	}
	return int(scale) > c.maxVF
}

func (c *preparedEdgeCosts) unpavedRoad(hw, surface uint8) bool {
	// Keep rural connectors traversable. Unknown surfaces retain normal costs.
	if !c.road || surface == 0 || (surface >= 1 && surface <= 7) {
		return false
	}
	return hw >= 11 && hw <= 15
}

func (c *preparedEdgeCosts) highwayCost(hw, track uint8) float32 {
	if hw == 15 && track <= 5 {
		return c.track[track]
	}
	if int(hw) < len(c.highway) {
		return c.highway[hw]
	}
	return 2.0
}

func accessPenalty(access uint8) float32 {
	switch access {
	case 2:
		return 10 // no (foot profile only; bikes already blocked)
	case 5:
		return 1.0 // destination
	default:
		return 0
	}
}

func footOnlyAccess(tags uint64) bool {
	bicycle, foot := uint8(graph.DecodeField(tags, 27, 3)), uint8(graph.DecodeField(tags, 30, 3))
	return bicycle == 2 && (foot == 1 || foot == 7)
}

func reversePenalty(hw uint8) float32 {
	switch hw {
	case 5, 6:
		return 50
	case 7, 8:
		return 30
	case 9, 10:
		return 20
	default:
		return 4
	}
}

func (c *preparedEdgeCosts) forestAdd(tags uint64) float32 {
	if c.forest > 0 {
		if pct := graph.DecodeForestPct(tags); pct > 0 {
			return (1.0 - float32(pct)/100.0) * c.forest
		}
	}
	return 0
}

func (c *preparedEdgeCosts) noiseAdd(tags uint64) float32 {
	if c.noise > 0 {
		if score := graph.DecodeNoiseScore(tags); score > 0 {
			return float32(score) / 100.0 * c.noise * 2.0
		}
	}
	return 0
}

func (c *preparedEdgeCosts) trafficAdd(tags uint64) float32 {
	if c.traffic > 0 {
		if class := graph.DecodeTrafficClass(tags); class > 0 {
			return float32(class) / 6.0 * c.traffic
		}
	}
	return 0
}

func (c *preparedEdgeCosts) protectedSub(tags uint64) float32 {
	if c.protected > 0 {
		if area := graph.DecodeProtectedArea(tags); area > 0 {
			return float32(area) / 3.0 * c.protected * 0.5
		}
	}
	return 0
}
