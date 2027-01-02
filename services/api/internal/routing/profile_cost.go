package routing

import (
	"math"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// preparedEdgeCosts snapshots profile values once, before traversing any edges.
// The routing and permissive landmark closures share this calculation path.
// Whether and how a way may be used is decided by traveller alone.
type preparedEdgeCosts struct {
	traveller                                traveller
	ignorePathBans                           bool
	mtb, gravel                              bool
	pathPreference                           float32
	road, directional                        bool
	maxSac, maxMtb, maxVF, maxVisibility     int
	allowUnscaledVF, allowSteps              bool
	allowFerries                             bool
	forest, noise, traffic, protected        float32
	cycleBoost, hikeBoost, visibilityPenalty float32
	surfaceChoice                            string
	highway                                  [32]float32
	track                                    [6]float32
	sac                                      [7]float32
	surfaces                                 [64]preparedSurfaceCosts
	smoothness                               [16]float32
}

// toDestinationPenalty is added for a way that is open only to those who have a
// destination there.
const toDestinationPenalty float32 = 1

// pushingBikePenalty is added per metre where a bike has to be pushed. Riding costs
// about 1 to 4, so pushing for 50 m pays off if it saves about one kilometre: enough
// to cross a square or a bridge, too much for a whole path.
const pushingBikePenalty float32 = 20

type preparedSurfaceCosts struct {
	multiplier, wet, uphill, downhill float32
	push                              bool
	extra                             float32
}

func buildEdgeCostClosure(p ProfileConfig) func(tags1, tags2 uint64) EdgeCostFactors {
	return newPreparedEdgeCosts(p).edgeCost
}

func newPreparedEdgeCosts(p ProfileConfig) *preparedEdgeCosts {
	directional := p.Profile == "hiking" || p.Profile == "mtb"
	who := onFoot
	if isBikeProfile(p.Profile) {
		who = byBike
	}
	if p.SurfaceTendency == "mixed" {
		p.SurfaceTendency = ""
	}
	var preference float32
	if p.Profile == "mtb" {
		preference = deref32(p.PathPreference) / 100
	}
	return &preparedEdgeCosts{
		mtb:               p.Profile == "mtb",
		gravel:            p.Profile == "gravel",
		pathPreference:    preference,
		traveller:         who,
		road:              p.Profile == "road",
		directional:       directional,
		maxSac:            DifficultyLimit(p.MaxSacScale),
		maxMtb:            DifficultyLimit(p.MaxMtbScale),
		maxVF:             derefInt(p.MaxViaFerrata),
		maxVisibility:     derefInt(p.MaxTrailVisibility),
		allowUnscaledVF:   derefBool(p.AllowUnscaledViaFerrata),
		allowSteps:        derefBool(p.AllowSteps),
		allowFerries:      derefBool(p.AllowFerries),
		surfaceChoice:     p.SurfaceTendency,
		forest:            deref32(p.ForestBonus),
		noise:             deref32(p.NoisePenalty),
		traffic:           deref32(p.TrafficPenalty),
		protected:         deref32(p.ProtectedBonus),
		cycleBoost:        deref32(p.CyclerouteBoost),
		hikeBoost:         deref32(p.HikerouteBoost),
		visibilityPenalty: deref32(p.TrailVisibilityPenalty),
		highway:           prepareHighwayCosts(p),
		track:             prepareTrackCosts(p),
		sac:               prepareSacPenalties(DifficultyLimit(p.MaxSacScale), derefInt(p.SacPreferred)),
		smoothness:        smoothnessCosts(p.Profile),
		surfaces:          prepareSurfaceCosts(p.Profile, derefBool(p.WetWeather), directional),
	}
}

// ExceedsDifficulty compares zero-based limits, including explicit S0 and T0.
func ExceedsDifficulty(limit, grade int) bool {
	return limit >= 0 && grade > limit
}

// DifficultyLimit normalizes a missing ceiling to the explicit no-limit value.
func DifficultyLimit(p *int) int {
	if p == nil {
		return -1
	}
	return *p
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
	// A trunk road released for bikes or walkers is a main road like any other.
	costs[graph.HighwayTrunk], costs[graph.HighwayTrunkLink] = costs[graph.HighwayPrimary], costs[graph.HighwayPrimaryLink]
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
		case ExceedsDifficulty(maxSac, s):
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
		if isBikeProfile(profile) && costs[i].multiplier >= costBlocked {
			costs[i].push = true
			costs[i].multiplier = 1
		} else if profile == "road" && sf != 0 && graph.PavedSurface(sf) == 0 {
			// Keep short gravel links possible. Apply the same surcharge on every kind of way.
			costs[i].extra = 14
		}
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

// A ban on riding may already allow pushing. Count it only if the
// permission actually changes, using the same profile and surface rules.
func (c *preparedEdgeCosts) changedUse(tags1, tags2 uint64) bool {
	if !pathBan(tags1) {
		return false
	}
	push := c.surfaces[graph.DecodeSurface(tags1)].push
	return c.traveller.useOf(tags1, tags2, c.mtb, push, true) != c.traveller.useOf(tags1, tags2, c.mtb, push, false)
}

func (c *preparedEdgeCosts) edgeCost(tags1, tags2 uint64) EdgeCostFactors {
	hw, surface := graph.DecodeHighway(tags1), graph.DecodeSurface(tags1)
	sf := c.surfaces[surface]
	use := c.traveller.useOf(tags1, tags2, c.mtb, sf.push, c.ignorePathBans)
	if use == wayClosed {
		return blockedEdge
	}
	if hw == graph.HighwayFerry {
		if !c.allowFerries {
			return blockedEdge
		}
		return ferryCost(use)
	}
	sac, mtb, visibility, blocked := c.difficulty(hw, tags1, tags2)
	if blocked {
		return blockedEdge
	}
	// Pushing costs extra after everything else, so that no bonus makes it cheaper.
	var penalty, pushing float32
	if use&wayToDestination != 0 {
		penalty = toDestinationPenalty
	}
	if use&wayPushingBike != 0 {
		pushing = pushingBikePenalty
	}
	// Even rural connectors must be passable. Keep the surcharge outside
	// route discounts and above the cost floor.
	smoothness := graph.DecodeField(tags1, 20, 4)
	rough := c.smoothness[smoothness]
	if rough == costBlocked {
		return blockedEdge
	}
	track := uint8(graph.DecodeField(tags1, 11, 3))
	highwayCost := c.highwayCost(hw, track)
	// A short technical link can save a long detour on gravel.
	// An extra 80 per ten metres is well below the cost of pushing.
	if c.gravel && mtb >= 2 {
		rough += 8
	}
	var grade trailGrade
	if c.mtb {
		grade, rough = c.trailCost(hw, surface, mtb, visibility, tags2, rough)
	}
	if highwayCost >= costBlocked || sf.multiplier >= costBlocked || hw == graph.HighwaySteps && sf.push {
		return blockedEdge
	}

	// Carrying replaces pushing, including where cycling is forbidden.
	// Keep destination restrictions and exclude all riding discounts.
	if hw == graph.HighwaySteps && c.traveller == byBike {
		return EdgeCostFactors{Flat: highwayCost + penalty}
	}

	// Preserve the penalty accumulation order.
	if sac > 6 {
		sac = 0 // Unknown SAC values use the untagged penalty.
	}
	penalty += c.sac[sac]
	wayPrice := highwayCost * sf.multiplier
	if c.road {
		// The surface surcharge outside the discounts also counts towards the cost of pushing.
		wayPrice = min(wayPrice, highwayCost+(pushingBikePenalty-sf.extra))
	}
	base := wayPrice + penalty + sf.wet

	forestAdd := c.forestAdd(tags2)
	noiseAdd := c.noiseAdd(tags2)
	trafficAdd := c.trafficAdd(tags2)
	protectedSub := c.protectedSub(tags2)
	// Apply boosts sequentially, then additive enrichment. Do not reassociate
	// these float32 expressions: all three directional costs use this result.
	if base > 1 && c.cycleBoost > 0 && graph.DecodeIsCycleroute(tags2) {
		base = base*(1.0-c.cycleBoost) + 1.0*c.cycleBoost
	}
	if c.hikeBoost > 0 && graph.DecodeIsHikeroute(tags2) {
		base = base*(1.0-c.hikeBoost) + 1.0*c.hikeBoost
	}
	var visibilityAdd float32
	if c.visibilityPenalty > 0 && visibility >= 3 && int(visibility) < len(tvSeverity) {
		visibilityAdd = c.visibilityPenalty * tvSeverity[visibility]
	}
	cost := base + forestAdd + noiseAdd + trafficAdd + visibilityAdd - protectedSub
	// Keep the configured way price, but use the same trail classification
	// when evaluating the rider's surface preference.
	if grade.trail {
		hw = graph.HighwayPath
	}
	// Charge a surface mismatch above the cost floor, even on cheap paths.
	extra := c.surfacePenalty(hw, surface) + rough + sf.extra
	if c.road && surface == 0 && smoothness != 1 { // excellent smoothness is evidence of a good riding surface
		extra += roadPathPenalty(hw, track)
	}
	if c.directional {
		return EdgeCostFactors{
			Flat:  max(1, cost) + extra + pushing,
			Up:    max(1, cost+sf.uphill) + extra + pushing,
			Down:  max(1, cost+sf.downhill) + extra + pushing,
			grade: grade,
		}
	}
	return EdgeCostFactors{Flat: max(1, cost) + extra + pushing, grade: grade}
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

// Unclassified surfaces on paths give little assurance of a smooth ride.
// Keep short connections possible without pricing them as asphalt.
func roadPathPenalty(hw, track uint8) float32 {
	// Cycleways and grade 1 tracks are usually paved, even when the material is missing.
	if hw == graph.HighwayCycleway || hw == graph.HighwayTrack && track == 1 {
		return 1
	}
	switch hw {
	case graph.HighwayPath, graph.HighwayFootway, graph.HighwayBridleway, graph.HighwayTrack:
		return 9
	}
	return 0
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

// An unknown material is halfway between a match and a known mismatch.
// Tracks of every grade take part. Way type matters for trails and forest
// roads, but never substitutes for the recorded surface.
func (c *preparedEdgeCosts) surfacePenalty(hw, surface uint8) float32 {
	if c.surfaceChoice == "" || c.surfaceChoice == "mixed" {
		return 0
	}
	paved := graph.PavedSurface(surface) != 0
	var penalty float32
	switch c.surfaceChoice {
	case "paved":
		if paved {
			return 0
		}
	case "forest_roads":
		if hw != graph.HighwayTrack {
			penalty = 1
		}
		if surface >= 8 && surface <= 11 {
			return penalty
		}
	case "trails":
		if hw != graph.HighwayPath {
			penalty = 1
		}
		if surface != 0 && !paved {
			return penalty
		}
	}
	if surface == 0 {
		return penalty + .5
	}
	return penalty + 1
}
