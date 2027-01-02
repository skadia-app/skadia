package routing

import (
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ProfileConfig holds user-facing routing profile parameters.
// Nil fields inherit from the built-in profile defaults.
type ProfileConfig struct {
	Profile         string                `json:"profile"` // trekking/hiking/mtb/gravel/road
	Name            string                `json:"name,omitempty"`
	SportTypes      []string              `json:"sport_types,omitempty"`
	Predicates      []sport.Predicate     `json:"predicates,omitempty"`
	ModifierFilters sport.ModifierFilters `json:"modifier_filters"`

	// Elevation
	UphillCost        *float32 `json:"uphill_cost,omitempty"`
	DownhillCost      *float32 `json:"downhill_cost,omitempty"`
	UphillCutoffPct   *float32 `json:"uphill_cutoff_pct,omitempty"` // slope % (e.g. 1.5 = 1.5%)
	DownhillCutoffPct *float32 `json:"downhill_cutoff_pct,omitempty"`
	ElevPenaltyBuffer *float32 `json:"elev_penalty_buffer_m,omitempty"`
	ElevMaxBuffer     *float32 `json:"elev_max_buffer_m,omitempty"`
	ElevBufferReduce  *float32 `json:"elev_buffer_reduce,omitempty"`

	// Difficulty
	MaxSacScale             *int     `json:"max_sac_scale,omitempty"`              // 0-6
	SacPreferred            *int     `json:"sac_preferred,omitempty"`              // 0-6
	MaxMtbScale             *int     `json:"max_mtb_scale,omitempty"`              // 0-5
	MaxViaFerrata           *int     `json:"max_via_ferrata,omitempty"`            // 0-6
	AllowUnscaledViaFerrata *bool    `json:"allow_unscaled_via_ferrata,omitempty"` // default nil = false (sicher)
	MaxTrailVisibility      *int     `json:"max_trail_visibility,omitempty"`       // 0-6 (0 or unset = no limit)
	TrailVisibilityPenalty  *float32 `json:"trail_visibility_penalty,omitempty"`   // 0.0-2.0
	AllowSteps              *bool    `json:"allow_steps,omitempty"`
	AllowFerries            *bool    `json:"allow_ferries,omitempty"`

	// Enrichment weights (0=ignore, 1=full BRouter-calibrated effect)
	ForestBonus    *float32 `json:"forest_bonus,omitempty"`
	NoisePenalty   *float32 `json:"noise_penalty,omitempty"`
	TrafficPenalty *float32 `json:"traffic_penalty,omitempty"`
	ProtectedBonus *float32 `json:"protected_bonus,omitempty"`

	// Route adherence
	CyclerouteBoost *float32 `json:"cycleroute_boost,omitempty"`
	HikerouteBoost  *float32 `json:"hikeroute_boost,omitempty"`

	// Behavior
	WetWeather      *bool    `json:"wet_weather,omitempty"`
	PathPreference  *float32 `json:"path_preference,omitempty"` // 0-30
	TurnCost        *float32 `json:"turn_cost,omitempty"`       // 0-150
	InitialCostRoad *float32 `json:"initial_cost_road,omitempty"`

	// A*
	Pass0Coefficient *float32 `json:"pass0_coefficient,omitempty"`

	// Snap
	SnapThresholdM *float32 `json:"snap_threshold_m,omitempty"` // 10-500, default 100

	// Highway cost overrides (nil = profile default)
	PathCost         *float32 `json:"path_cost,omitempty"`
	TrackCost        *float32 `json:"track_cost,omitempty"`
	TrackGrade1Cost  *float32 `json:"track_grade1_cost,omitempty"`
	TrackGrade2Cost  *float32 `json:"track_grade2_cost,omitempty"`
	TrackGrade3Cost  *float32 `json:"track_grade3_cost,omitempty"`
	TrackGrade4Cost  *float32 `json:"track_grade4_cost,omitempty"`
	TrackGrade5Cost  *float32 `json:"track_grade5_cost,omitempty"`
	FootwayCost      *float32 `json:"footway_cost,omitempty"`
	CyclewayCost     *float32 `json:"cycleway_cost,omitempty"`
	BridlewayCost    *float32 `json:"bridleway_cost,omitempty"`
	PedestrianCost   *float32 `json:"pedestrian_cost,omitempty"`
	ResidentialCost  *float32 `json:"residential_cost,omitempty"`
	ServiceCost      *float32 `json:"service_cost,omitempty"`
	UnclassifiedCost *float32 `json:"unclassified_cost,omitempty"`
	TertiaryCost     *float32 `json:"tertiary_cost,omitempty"`
	SecondaryCost    *float32 `json:"secondary_cost,omitempty"`
	PrimaryCost      *float32 `json:"primary_cost,omitempty"`
}

// ErrProfilesNotLoaded is returned while no route-cost profiles are loaded.
var ErrProfilesNotLoaded = errors.New("routing: route-cost profiles not loaded")

// ProfilesLoaded reports whether any route-cost profile is loaded: false
// before LoadBuiltinProfiles and when the profile directory was missing,
// unreadable or held no valid profile.
func ProfilesLoaded() bool {
	m := loadedBuiltins.Load()
	return m != nil && len(*m) > 0
}

// BuiltinProfile returns the built-in defaults for the given profile name.
func BuiltinProfile(name string) (ProfileConfig, error) {
	m := loadedBuiltins.Load()
	if m == nil {
		return ProfileConfig{}, ErrProfilesNotLoaded
	}
	p, ok := (*m)[name]
	if !ok {
		return ProfileConfig{}, fmt.Errorf("unknown profile: %q", name)
	}
	return p, nil
}

// isBikeProfile returns true for bike-oriented profiles.
func isBikeProfile(profile string) bool {
	return profile == "trekking" || profile == "mtb" || profile == "gravel" || profile == "road"
}

// BuildCostConfig merges user overrides into a built-in profile and produces a CostConfig.
func BuildCostConfig(p ProfileConfig) (*CostConfig, error) {
	base, err := BuiltinProfile(p.Profile)
	if err != nil {
		return nil, err
	}

	merged := MergeProfile(base, p)

	cfg := &CostConfig{
		UphillCost:        deref32(merged.UphillCost),
		DownhillCost:      deref32(merged.DownhillCost),
		UphillCutoff:      deref32(merged.UphillCutoffPct) / 100.0,
		DownhillCutoff:    deref32(merged.DownhillCutoffPct) / 100.0,
		ElevPenaltyBuffer: deref32(merged.ElevPenaltyBuffer),
		ElevMaxBuffer:     deref32(merged.ElevMaxBuffer),
		ElevBufferReduce:  deref32(merged.ElevBufferReduce),
		TurnCost:          deref32(merged.TurnCost),
		Pass0Coefficient:  deref32(merged.Pass0Coefficient),
	}

	cfg.MaxLatentCost = cfg.ElevMaxBuffer * max(cfg.UphillCost, cfg.DownhillCost)
	cfg.EdgeCost = buildEdgeCostClosure(merged)
	setAvgCostPerKm(cfg, p.Profile)

	cfg.SnapThresholdM = effectiveSnapThresholdM(merged)

	cfg.EdgeCostRaw = cfg.EdgeCost

	return cfg, nil
}

// DefaultCostConfig returns a CostConfig for the default trekking profile;
// nil while the profiles are not loaded.
func DefaultCostConfig() *CostConfig {
	cfg, _ := BuildCostConfig(ProfileConfig{Profile: "trekking"})
	return cfg
}

// --- Merge logic ---

func MergeProfile(base, override ProfileConfig) ProfileConfig {
	m := base
	m.Profile = base.Profile // profile name is always from base

	mergePtr(&m.UphillCost, override.UphillCost)
	mergePtr(&m.DownhillCost, override.DownhillCost)
	mergePtr(&m.UphillCutoffPct, override.UphillCutoffPct)
	mergePtr(&m.DownhillCutoffPct, override.DownhillCutoffPct)
	mergePtr(&m.ElevPenaltyBuffer, override.ElevPenaltyBuffer)
	mergePtr(&m.ElevMaxBuffer, override.ElevMaxBuffer)
	mergePtr(&m.ElevBufferReduce, override.ElevBufferReduce)
	mergePtrInt(&m.MaxSacScale, override.MaxSacScale)
	mergePtrInt(&m.SacPreferred, override.SacPreferred)
	mergePtrInt(&m.MaxMtbScale, override.MaxMtbScale)
	mergePtrInt(&m.MaxViaFerrata, override.MaxViaFerrata)
	mergePtrBool(&m.AllowUnscaledViaFerrata, override.AllowUnscaledViaFerrata)
	mergePtrInt(&m.MaxTrailVisibility, override.MaxTrailVisibility)
	mergePtr(&m.TrailVisibilityPenalty, override.TrailVisibilityPenalty)
	mergePtrBool(&m.AllowSteps, override.AllowSteps)
	mergePtrBool(&m.AllowFerries, override.AllowFerries)
	mergePtr(&m.ForestBonus, override.ForestBonus)
	mergePtr(&m.NoisePenalty, override.NoisePenalty)
	mergePtr(&m.TrafficPenalty, override.TrafficPenalty)
	mergePtr(&m.ProtectedBonus, override.ProtectedBonus)
	mergePtr(&m.CyclerouteBoost, override.CyclerouteBoost)
	mergePtr(&m.HikerouteBoost, override.HikerouteBoost)
	mergePtrBool(&m.WetWeather, override.WetWeather)
	mergePtr(&m.PathPreference, override.PathPreference)
	mergePtr(&m.TurnCost, override.TurnCost)
	mergePtr(&m.InitialCostRoad, override.InitialCostRoad)
	mergePtr(&m.Pass0Coefficient, override.Pass0Coefficient)
	mergePtr(&m.SnapThresholdM, override.SnapThresholdM)
	mergePtr(&m.PathCost, override.PathCost)
	mergePtr(&m.TrackCost, override.TrackCost)
	mergePtr(&m.TrackGrade1Cost, override.TrackGrade1Cost)
	mergePtr(&m.TrackGrade2Cost, override.TrackGrade2Cost)
	mergePtr(&m.TrackGrade3Cost, override.TrackGrade3Cost)
	mergePtr(&m.TrackGrade4Cost, override.TrackGrade4Cost)
	mergePtr(&m.TrackGrade5Cost, override.TrackGrade5Cost)
	mergePtr(&m.FootwayCost, override.FootwayCost)
	mergePtr(&m.CyclewayCost, override.CyclewayCost)
	mergePtr(&m.BridlewayCost, override.BridlewayCost)
	mergePtr(&m.PedestrianCost, override.PedestrianCost)
	mergePtr(&m.ResidentialCost, override.ResidentialCost)
	mergePtr(&m.ServiceCost, override.ServiceCost)
	mergePtr(&m.UnclassifiedCost, override.UnclassifiedCost)
	mergePtr(&m.TertiaryCost, override.TertiaryCost)
	mergePtr(&m.SecondaryCost, override.SecondaryCost)
	mergePtr(&m.PrimaryCost, override.PrimaryCost)
	return m
}

func mergePtr(dst **float32, src *float32) {
	if src != nil {
		*dst = src
	}
}

func mergePtrInt(dst **int, src *int) {
	if src != nil {
		*dst = src
	}
}

func mergePtrBool(dst **bool, src *bool) {
	if src != nil {
		*dst = src
	}
}

func deref32(p *float32) float32 {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func derefBool(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

// defaultSnapThresholdM applies to profiles that set no snap distance.
const defaultSnapThresholdM = 100

func effectiveSnapThresholdM(p ProfileConfig) float32 {
	if p.SnapThresholdM != nil {
		return *p.SnapThresholdM
	}
	return defaultSnapThresholdM
}

// effectiveHighwayCost returns the cost the router applies for a highway type:
// the profile value clamped to [0.5, 50], or def without one. A type that def
// blocks stays blocked.
func effectiveHighwayCost(value *float32, def float32) float32 {
	if value == nil || def >= costBlocked {
		return def
	}
	return max(0.5, min(*value, maxHighwayCost))
}

// --- Profile-specific highway costs ---

const maxHighwayCost float32 = 50

// Carrying must be dearer than even the highest selectable way cost.
const carryBikeCost = 2 * maxHighwayCost

// profileHighwayCostDefault returns the built-in highway cost factor for a
// profile/highway/tracktype combination. Called once per closure build (not hot path).
// Road profile's isPaved logic is handled separately in the closure.
func profileHighwayCostDefault(profile string, hw, tracktype uint8) float32 {
	if hw == graph.HighwaySteps && isBikeProfile(profile) {
		return carryBikeCost
	}
	switch profile {
	case "hiking":
		return hikingHighwayCost(hw)
	case "mtb":
		return mtbHighwayCost(hw)
	case "trekking":
		return trekkingHighwayCost(hw, tracktype)
	case "gravel":
		return gravelHighwayCost(hw, tracktype)
	case "road":
		return roadHighwayCostDefault(hw)
	default:
		return hikingHighwayCost(hw)
	}
}

// roadHighwayCostDefault returns the paved-surface cost for Road profile.
// The isPaved blocking logic is handled at runtime in the closure, not here.
func roadHighwayCostDefault(hw uint8) float32 {
	switch hw {
	case 18:
		return 1.0 // cycleway
	case 9, 10:
		return 1.1 // tertiary
	case 7, 8:
		return 1.2 // secondary
	case 11, 12:
		return 1.3 // residential (paved)
	case 13:
		return 1.4 // unclassified (paved)
	case 5, 6:
		return 1.5 // primary
	case 14:
		return 1.8 // service (paved)
	case 21:
		return 8.0 // pedestrian
	case 15:
		return 4.0 // track (paved only)
	case 16:
		return costBlocked // path
	case 17:
		return costBlocked // footway
	case 19:
		return costBlocked // bridleway
	case 22:
		return costBlocked // via_ferrata
	default:
		return 8.0
	}
}

func hikingHighwayCost(hw uint8) float32 {
	// Hikers prefer paths/tracks (T1-T2). Roads and cycleways are unpleasant
	// due to traffic, noise, and hard surfaces. BRouter hiking profiles use
	// similar ratios (path=1.0, cycleway~1.5, primary~4.0).
	switch hw {
	case 16: // path
		return 1.0
	case 15: // track
		return 1.0
	case 17: // footway
		return 1.0
	case 20: // steps
		return 1.1
	case 21: // pedestrian
		return 1.0
	case 22: // via_ferrata
		return 1.2
	case 19: // bridleway
		return 1.2
	case 13: // unclassified
		return 1.5
	case 14: // service
		return 1.5
	case 18: // cycleway
		return 1.8
	case 11, 12: // residential, living_street
		return 2.0
	case 9, 10: // tertiary
		return 2.5
	case 7, 8: // secondary
		return 3.5
	case 5, 6: // primary
		return 5.0
	default:
		return 2.0
	}
}

func mtbHighwayCost(hw uint8) float32 {
	switch hw {
	case 16: // path — Singletrail: MTB-Paradies, aktiv bevorzugen
		return 0.8
	case 15: // track — Forstweg: gut, aber path bevorzugt
		return 0.9
	case 17: // footway — akzeptabel, aber kein Ziel
		return 1.3
	case 19: // bridleway — oft alpine Trails, nicht blockieren
		return 1.4
	case 14: // service — Zufahrtswege: nur Durchfahrt
		return 1.4
	case 13: // unclassified — Nebenstraße: besser als Hauptstraßen
		return 1.3
	case 11, 12: // residential, living_street — Wohnstraße: meiden
		return 1.5
	case 18: // cycleway — asphaltierter Radweg: für MTBler langweilig
		return 1.6
	case 9, 10: // tertiary — Dorfstraße: meiden
		return 1.5
	case 7, 8: // secondary — stark meiden
		return 2.0
	case 5, 6: // primary — sehr stark meiden
		return 3.0
	case 21: // pedestrian
		return 2.0
	case 22: // via_ferrata
		return costBlocked
	default:
		return 1.5
	}
}

// trekkingHighwayCost berechnet den Highway-Kostenfaktor für Trekking/Tourenrad.
// Trekking-Nutzer bevorzugen Radwege und ruhige Straßen für lange Strecken.
// Stark befahrene Hauptstraßen und rauhe Pfade werden gemieden.
func trekkingHighwayCost(hw, tracktype uint8) float32 {
	switch hw {
	case 18: // cycleway — bevorzugt, sicher und komfortabel
		return 1.0
	case 15: // track (grade-dependent)
		switch tracktype {
		case 1: // grade1 — befestigter Forstweg, ideal
			return 1.0
		case 2: // grade2 — guter Schotterweg, noch OK
			return 1.5
		case 3: // grade3 — rauer Weg, grenzwertig für Tourenrad
			return 2.5
		case 4: // grade4 — sehr rau, kaum fahrbar
			return 4.0
		case 5: // grade5 — unbefahrbar für Tourenrad
			return 5.0
		default: // unknown — wie grade2 annehmen
			return 1.5
		}
	case 16: // path — zu schmal/rau für Tourenrad
		return 3.5
	case 17: // footway — Fußweg, Tourenrad ungeeignet
		return 3.0
	case 11, 12: // residential, living_street — ruhig, angenehm
		return 1.1
	case 14: // service — Zufahrtsweg, akzeptabel
		return 1.3
	case 13: // unclassified — ruhige Straße, gut geeignet
		return 1.2
	case 9, 10: // tertiary — etwas Verkehr, noch tolerierbar
		return 1.4
	case 7, 8: // secondary — mehr Verkehr, ungemütlich
		return 2.0
	case 5, 6: // primary — stark befahren, meiden
		return 4.0
	case 19: // bridleway — Reitweg, kein Radweg
		return 5.0
	case 21: // pedestrian — Fußgängerzone
		return 2.0
	case 22: // via_ferrata — gesperrt
		return costBlocked
	default:
		return 1.5
	}
}

func gravelHighwayCost(hw, tracktype uint8) float32 {
	// Gravel riders prefer unpaved tracks and quiet roads.
	// Schotter/Forstwege (track grade1-3) are ideal terrain.
	// Busy roads (primary/secondary) are unpleasant but not impossible.
	switch hw {
	case 15: // track (grade-dependent) — core gravel terrain
		switch tracktype {
		case 1: // grade1: solid surface, fast gravel
			return 1.0
		case 2: // grade2: gravel/dirt, excellent gravel terrain
			return 1.1
		case 3: // grade3: rougher surface, still good for gravel
			return 1.5
		case 4: // grade4: very rough, challenging but possible
			return 2.5
		case 5: // grade5: extreme terrain, mostly unrideable
			return 4.0
		default: // unknown tracktype — assume grade2-quality
			return 1.1
		}
	case 18: // cycleway — paved but fine
		return 1.0
	case 13: // unclassified — quiet backroads, good gravel territory
		return 1.1
	case 11, 12: // residential, living_street — low traffic, acceptable
		return 1.3
	case 14: // service
		return 1.4
	case 16: // path — often singletrack, narrower than track
		return 1.6
	case 9, 10: // tertiary — moderate traffic, acceptable for connecting
		return 1.8
	case 7, 8: // secondary — more traffic, avoid if possible
		return 2.8
	case 5, 6: // primary — high traffic, dangerous, strongly avoid
		return 4.5
	case 17: // footway — not ideal but passable
		return 2.5
	case 19: // bridleway — soft surface, often too soft
		return 2.5
	case 22: // via_ferrata
		return costBlocked
	case 21: // pedestrian
		return 2.5
	default:
		return 2.0
	}
}

// --- Profile-specific surface costs ---

func profileSurfaceCost(profile string, sf uint8) float32 {
	switch profile {
	case "road":
		return roadSurfaceCost(sf)
	case "gravel":
		return gravelSurfaceCost(sf)
	default: // hiking, mtb, trekking — outdoor
		return outdoorSurfaceCost(sf)
	}
}

func outdoorSurfaceCost(sf uint8) float32 {
	switch sf {
	case 0: // unknown
		return 1.0
	case 8, 9: // compacted, fine_gravel
		return 1.0
	case 12, 13, 16: // dirt, earth, ground
		return 1.0
	case 1, 2: // asphalt, concrete
		return 1.1
	case 10: // gravel
		return 1.1
	case 14: // grass
		return 1.1
	case 3: // paving_stones
		return 1.1
	case 17: // mud
		return 1.8
	case 18: // sand
		return 1.5
	case 22, 23: // rock, stone
		return 1.2
	case 20: // snow
		return 2.5
	case 21: // ice
		return 4.0
	default:
		return 1.1
	}
}

func roadSurfaceCost(sf uint8) float32 {
	switch sf {
	case 0: // unknown — auf Straßen meist Asphalt
		return 1.0
	case 1: // asphalt — ideal für Rennrad
		return 1.0
	case 2: // concrete — gut befahrbar
		return 1.05
	case 3: // paving_stones — holprig aber OK
		return 1.3
	case 4, 5: // sett, cobblestone — sehr holprig, Pannengefahr
		return 2.5
	case 6: // metal — rutschig bei Nässe
		return 1.5
	case 7: // wood — rutschig, selten
		return 1.8
	case 8: // compacted — fest, passierbar
		return 1.5
	case 9: // fine_gravel — riskant für Rennrad
		return 2.0
	case 10: // gravel — Pannengefahr, stark vermeiden
		return 4.0
	case 12, 13, 16: // dirt, earth, ground — unfahrbar
		return costBlocked
	case 17: // mud
		return costBlocked
	case 14: // grass
		return costBlocked
	case 18: // sand
		return costBlocked
	case 20: // snow
		return costBlocked
	case 21: // ice
		return costBlocked
	default:
		return 1.1 // unbekannte Oberfläche: auf Straßen meist befestigt
	}
}

func gravelSurfaceCost(sf uint8) float32 {
	// Gravel bikes are optimized for gravel/compacted surfaces.
	// Asphalt is slightly less preferred (hard, vibration), but fine.
	// Soft surfaces (dirt, mud) are harder and slower.
	switch sf {
	case 0: // unknown
		return 1.0
	case 8, 9: // compacted, fine_gravel — ideal gravel surface
		return 1.0
	case 10: // gravel — core terrain for gravel bikes
		return 1.0
	case 1, 2: // asphalt, concrete — smooth but not gravel's sweet spot
		return 1.1
	case 3: // paving_stones
		return 1.2
	case 4: // sett/cobblestone — rough paved
		return 1.4
	case 12, 13, 16: // dirt, earth, ground — soft, slower
		return 1.6
	case 14: // grass — soft, slow
		return 2.0
	case 17: // mud
		return 3.0
	case 18: // sand
		return 3.0
	case 20: // snow
		return 5.0
	case 21: // ice
		return 5.0
	default:
		return 1.3
	}
}

// --- Surface slope modifiers (hiking/mtb 3CF) ---

func surfaceUphillMod(sf uint8, wet bool) float32 {
	base := float32(0)
	switch sf {
	case 1, 2, 3: // paved
		base = -0.1
	case 10: // gravel
		base = 0.2
	case 17: // mud
		base = 0.3
	case 14: // grass
		base = 0.1
	case 18: // sand
		base = 0.3
	case 22, 23: // rock, stone
		base = 0.1
	case 20: // snow
		base = 0.4
	case 21: // ice
		base = 0.5
	}
	if wet {
		switch sf {
		case 12, 13, 16: // dirt, earth, ground
			base += 0.1
		case 17: // mud
			base += 0.2
		case 14: // grass
			base += 0.1
		}
	}
	return base
}

func surfaceDownhillMod(sf uint8, wet bool) float32 {
	base := float32(0)
	switch sf {
	case 1, 2, 3: // paved
		base = 0.2
	case 10: // gravel
		base = 0.3
	case 14: // grass
		base = -0.2
	case 17: // mud
		base = 0.5
	case 18: // sand
		base = 0.2
	case 22, 23: // rock, stone
		base = 0.3
	case 20: // snow
		base = 0.3
	case 21: // ice
		base = 0.8
	}
	if wet {
		switch sf {
		case 12, 13, 16: // dirt, earth, ground
			base += 0.2
		case 17: // mud
			base += 0.3
		case 14: // grass
			base += 0.1
		case 22, 23: // rock
			base += 0.1
		}
	}
	return base
}

// landmarkClosureProfile returns the ProfileConfig used by BuildLandmarkEdgeCostClosure.
// Exported as a private helper so tests can inspect individual permissive flags.
//
// Admissibility contract: every flag here MUST be the most permissive value across
// ALL possible user profiles so that landmark distances are a guaranteed lower bound
// for A*. If you add a new blocking cost-path, add the permissive flag here AND
// extend TestLandmarkClosure_PermissiveFlags.
//
// Current permissive flags (5):
//
//	MaxSacScale=6, MaxMtbScale=5, AllowSteps=true,
//	MaxViaFerrata=6, AllowUnscaledViaFerrata=true.
func landmarkClosureProfile() ProfileConfig {
	allowUnscaled := true
	return ProfileConfig{
		Profile:                 "hiking",
		UphillCost:              new(float32(0)), // overridden per LandmarkCostConfig
		DownhillCost:            new(float32(0)), // overridden per LandmarkCostConfig
		UphillCutoffPct:         new(float32(3)),
		DownhillCutoffPct:       new(float32(3)),
		ElevPenaltyBuffer:       new(float32(5)),
		ElevMaxBuffer:           new(float32(10)),
		ElevBufferReduce:        new(float32(0.01)),
		MaxSacScale:             new(6),         // allow everything
		SacPreferred:            new(0),         // no preference penalty
		MaxMtbScale:             new(5),         // allow everything
		MaxViaFerrata:           new(6),         // allow everything
		AllowUnscaledViaFerrata: &allowUnscaled, // allow unscaled VF (admissibility)
		AllowSteps:              new(true),
		AllowFerries:            new(true),
		// ALL enrichment weights = 0 (lower bound guarantee)
		ForestBonus:     new(float32(0)),
		NoisePenalty:    new(float32(0)),
		TrafficPenalty:  new(float32(0)),
		ProtectedBonus:  new(float32(0)),
		CyclerouteBoost: new(float32(0)),
		HikerouteBoost:  new(float32(0)),
		WetWeather:      new(false),
		PathPreference:  new(float32(0)),
		TurnCost:        new(float32(0)),
		InitialCostRoad: new(float32(0)),
	}
}

// BuildLandmarkEdgeCostClosure returns an edge-cost closure suitable for landmark
// preprocessing. It uses the hiking profile as base (most universal for outdoor
// routing) with ALL enrichment/preference weights zeroed out so that landmark
// distances represent pure infrastructure + elevation cost — a guaranteed lower
// bound for any real profile that adds enrichment penalties on top. A way counts
// as open when walkers or bikes may use it, because the tiles have one set of
// distances for all profiles.
//
// See landmarkClosureProfile for the admissibility contract and permissive-flag list.
func BuildLandmarkEdgeCostClosure() func(tags1, tags2 uint64) EdgeCostFactors {
	c := newPreparedEdgeCosts(landmarkClosureProfile())
	c.traveller = onFootOrByBike
	return c.edgeCost
}

// setAvgCostPerKm sets the calibrated average cost per km for isochrone budget calculation.
// Values are empirical estimates accounting for typical costfactors, elevation, and detour.
func setAvgCostPerKm(cfg *CostConfig, profileName string) {
	switch profileName {
	case "hiking":
		cfg.AvgCostPerKm = 1800
	case "mtb":
		cfg.AvgCostPerKm = 1700
	case "gravel":
		cfg.AvgCostPerKm = 1500
	case "trekking":
		cfg.AvgCostPerKm = 1400
	case "road":
		cfg.AvgCostPerKm = 1100
	default:
		cfg.AvgCostPerKm = 1800 // hiking fallback
	}
}

// ProfileDefaultsResponse is the JSON response for GET /profiles/{name}.
// Returns ALL profile defaults as single source of truth for the frontend.
// Uses pointer fields WITHOUT omitempty so null values are serialized.
type ProfileDefaultsResponse struct {
	Profile           string   `json:"profile"`
	UphillCost        *float32 `json:"uphill_cost"`
	DownhillCost      *float32 `json:"downhill_cost"`
	UphillCutoffPct   *float32 `json:"uphill_cutoff_pct"`
	DownhillCutoffPct *float32 `json:"downhill_cutoff_pct"`
	ElevPenaltyBuffer *float32 `json:"elev_penalty_buffer_m"`
	ElevMaxBuffer     *float32 `json:"elev_max_buffer_m"`
	ElevBufferReduce  *float32 `json:"elev_buffer_reduce"`
	TurnCost          *float32 `json:"turn_cost"`
	Pass0Coefficient  *float32 `json:"pass0_coefficient"`
	// Difficulty
	MaxSacScale   *int `json:"max_sac_scale"`
	SacPreferred  *int `json:"sac_preferred"`
	MaxMtbScale   *int `json:"max_mtb_scale"`
	MaxViaFerrata *int `json:"max_via_ferrata"`
	// AllowUnscaledViaFerrata WITHOUT omitempty: explicit null = "not set" / false (safe default).
	// Intentional asymmetry with ProfileConfig (which has omitempty for sparse patch semantics).
	AllowUnscaledViaFerrata *bool    `json:"allow_unscaled_via_ferrata"`
	MaxTrailVisibility      *int     `json:"max_trail_visibility"`
	TrailVisibilityPenalty  *float32 `json:"trail_visibility_penalty"`
	AllowSteps              *bool    `json:"allow_steps"`
	AllowFerries            *bool    `json:"allow_ferries"`
	// Enrichment weights
	ForestBonus    *float32 `json:"forest_bonus"`
	NoisePenalty   *float32 `json:"noise_penalty"`
	TrafficPenalty *float32 `json:"traffic_penalty"`
	ProtectedBonus *float32 `json:"protected_bonus"`
	// Route adherence
	CyclerouteBoost *float32 `json:"cycleroute_boost"`
	HikerouteBoost  *float32 `json:"hikeroute_boost"`
	// Behavior
	WetWeather      *bool    `json:"wet_weather"`
	PathPreference  *float32 `json:"path_preference"`
	InitialCostRoad *float32 `json:"initial_cost_road"`
	// Snap
	SnapThresholdM *float32 `json:"snap_threshold_m"`
	// Highway costs — null means permanently blocked for this profile
	PathCost         *float32 `json:"path_cost"`
	TrackCost        *float32 `json:"track_cost"`
	TrackGrade1Cost  *float32 `json:"track_grade1_cost"`
	TrackGrade2Cost  *float32 `json:"track_grade2_cost"`
	TrackGrade3Cost  *float32 `json:"track_grade3_cost"`
	TrackGrade4Cost  *float32 `json:"track_grade4_cost"`
	TrackGrade5Cost  *float32 `json:"track_grade5_cost"`
	FootwayCost      *float32 `json:"footway_cost"`
	CyclewayCost     *float32 `json:"cycleway_cost"`
	BridlewayCost    *float32 `json:"bridleway_cost"`
	PedestrianCost   *float32 `json:"pedestrian_cost"`
	ResidentialCost  *float32 `json:"residential_cost"`
	ServiceCost      *float32 `json:"service_cost"`
	UnclassifiedCost *float32 `json:"unclassified_cost"`
	TertiaryCost     *float32 `json:"tertiary_cost"`
	SecondaryCost    *float32 `json:"secondary_cost"`
	PrimaryCost      *float32 `json:"primary_cost"`
}

// ProfileDefaults returns the full defaults for a profile.
// Blocked highway types have nil cost (serialized as null).
func ProfileDefaults(name string) (*ProfileDefaultsResponse, error) {
	base, err := BuiltinProfile(name)
	if err != nil {
		return nil, err
	}
	base.Profile = name
	return describeProfile(base), nil
}

// describeProfile returns the values the router uses for a complete profile.
func describeProfile(base ProfileConfig) *ProfileDefaultsResponse {
	name := base.Profile
	r := &ProfileDefaultsResponse{
		Profile:           name,
		UphillCost:        base.UphillCost,
		DownhillCost:      base.DownhillCost,
		UphillCutoffPct:   base.UphillCutoffPct,
		DownhillCutoffPct: base.DownhillCutoffPct,
		ElevPenaltyBuffer: base.ElevPenaltyBuffer,
		ElevMaxBuffer:     base.ElevMaxBuffer,
		ElevBufferReduce:  base.ElevBufferReduce,
		TurnCost:          base.TurnCost,
		Pass0Coefficient:  base.Pass0Coefficient,
		// Difficulty
		MaxSacScale:             base.MaxSacScale,
		SacPreferred:            base.SacPreferred,
		MaxMtbScale:             base.MaxMtbScale,
		MaxViaFerrata:           base.MaxViaFerrata,
		AllowUnscaledViaFerrata: base.AllowUnscaledViaFerrata,
		MaxTrailVisibility:      base.MaxTrailVisibility,
		TrailVisibilityPenalty:  base.TrailVisibilityPenalty,
		AllowSteps:              base.AllowSteps,
		AllowFerries:            base.AllowFerries,
		// Enrichment
		ForestBonus:    base.ForestBonus,
		NoisePenalty:   base.NoisePenalty,
		TrafficPenalty: base.TrafficPenalty,
		ProtectedBonus: base.ProtectedBonus,
		// Route adherence
		CyclerouteBoost: base.CyclerouteBoost,
		HikerouteBoost:  base.HikerouteBoost,
		// Behavior
		WetWeather:      base.WetWeather,
		PathPreference:  base.PathPreference,
		InitialCostRoad: base.InitialCostRoad,
		SnapThresholdM:  new(effectiveSnapThresholdM(base)),
	}

	// The loaded profile comes first, as in buildEdgeCostClosure.
	setIfPassable := func(dst **float32, value *float32, hw, tracktype uint8) {
		if cost := effectiveHighwayCost(value, profileHighwayCostDefault(name, hw, tracktype)); cost < costBlocked {
			*dst = &cost
		}
	}
	setIfPassable(&r.PathCost, base.PathCost, 16, 0)
	setIfPassable(&r.TrackCost, base.TrackCost, 15, 0)
	setIfPassable(&r.TrackGrade1Cost, base.TrackGrade1Cost, 15, 1)
	setIfPassable(&r.TrackGrade2Cost, base.TrackGrade2Cost, 15, 2)
	setIfPassable(&r.TrackGrade3Cost, base.TrackGrade3Cost, 15, 3)
	setIfPassable(&r.TrackGrade4Cost, base.TrackGrade4Cost, 15, 4)
	setIfPassable(&r.TrackGrade5Cost, base.TrackGrade5Cost, 15, 5)
	setIfPassable(&r.FootwayCost, base.FootwayCost, 17, 0)
	setIfPassable(&r.CyclewayCost, base.CyclewayCost, 18, 0)
	setIfPassable(&r.BridlewayCost, base.BridlewayCost, 19, 0)
	setIfPassable(&r.PedestrianCost, base.PedestrianCost, 21, 0)
	setIfPassable(&r.ResidentialCost, base.ResidentialCost, 11, 0)
	setIfPassable(&r.ServiceCost, base.ServiceCost, 14, 0)
	setIfPassable(&r.UnclassifiedCost, base.UnclassifiedCost, 13, 0)
	setIfPassable(&r.TertiaryCost, base.TertiaryCost, 9, 0)
	setIfPassable(&r.SecondaryCost, base.SecondaryCost, 7, 0)
	setIfPassable(&r.PrimaryCost, base.PrimaryCost, 5, 0)

	return r
}

// ApplySurfaceTendency applies highway-cost multipliers for a surface tendency preset.
// Multipliers are relative to the profile's built-in defaults.
// Same package as profileHighwayCostDefault — direct access, no export needed.
func ApplySurfaceTendency(p *ProfileConfig, tendency string) {
	if tendency == "" || tendency == "mixed" {
		return
	}
	profile := p.Profile
	mul := func(target **float32, hw, tracktype uint8, m float32) {
		def := profileHighwayCostDefault(profile, hw, tracktype)
		if def >= costBlocked {
			return
		}
		v := max(float32(0.5), min(def*m, float32(50.0)))
		*target = &v
	}
	switch tendency {
	case "trails":
		mul(&p.PathCost, 16, 0, 0.5)
		mul(&p.TrackCost, 15, 0, 0.8)
		mul(&p.ResidentialCost, 11, 0, 2.0)
		mul(&p.TertiaryCost, 9, 0, 2.0)
	case "forest_roads":
		mul(&p.TrackCost, 15, 0, 0.5)
		mul(&p.TrackGrade1Cost, 15, 1, 0.6)
		mul(&p.PathCost, 16, 0, 1.5)
		mul(&p.ResidentialCost, 11, 0, 1.5)
	case "paved":
		mul(&p.ResidentialCost, 11, 0, 0.5)
		mul(&p.CyclewayCost, 18, 0, 0.5)
		mul(&p.PathCost, 16, 0, 3.0)
		mul(&p.TrackCost, 15, 0, 2.0)
	}
}

const (
	HikingBaselineAvgFlat   = 1.4
	MtbBaselineAvgFlat      = 1.3
	GravelBaselineAvgFlat   = 1.1
	TrekkingBaselineAvgFlat = 1.2
	RoadBaselineAvgFlat     = 1.0
)

// ProfileBaselineAvgFlat returns the empirical baseline AvgFlat for a profile.
func ProfileBaselineAvgFlat(profile string) float32 {
	switch profile {
	case "hiking":
		return HikingBaselineAvgFlat
	case "mtb":
		return MtbBaselineAvgFlat
	case "gravel":
		return GravelBaselineAvgFlat
	case "trekking":
		return TrekkingBaselineAvgFlat
	case "road":
		return RoadBaselineAvgFlat
	default:
		return HikingBaselineAvgFlat
	}
}
