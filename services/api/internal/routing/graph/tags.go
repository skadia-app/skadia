package graph

import (
	"math"
	"strconv"
	"strings"
)

// RawTags holds OSM tag strings as loaded from PostGIS before bit-packing.
type RawTags struct {
	Highway         string
	Surface         string
	Tracktype       string
	SacScale        string
	MtbScale        string
	MtbScaleUphill  string
	ViaFerrataScale string
	TrailVisibility string
	Smoothness      string
	Access          string
	Vehicle         string
	Bicycle         string
	Foot            string
	Horse           string
	Cycleway        string
	CyclewayLeft    string
	CyclewayRight   string
	CyclewayBoth    string
	Maxspeed        string
	Width           string
	Incline         string
	Sidewalk        string
	Lanes           int
	Oneway          bool
	OnewayBicycle   bool
	OnewayReverse   bool
	SingleDirection bool // the one-way direction counts for everybody, not for bikes alone
	Bridge          bool
	Tunnel          bool
	Ford            bool
	Lit             bool
	Segregated      bool
	BicycleRoad     bool
	// MtbRoute marks a way of a signposted mountain bike route. It comes from
	// the route relations and not from a tag of the way.
	MtbRoute bool
	plainBan bool
}

// RawEnrichment holds the values of a way that are not raw OSM tags: its
// landscape values, sampled from the coverage reader, and its route
// membership from the database. Zero values represent unknown.
type RawEnrichment struct {
	ForestPct         int
	NoiseScore        int
	TrafficClass      int
	ProtectedArea     int
	IsCycleroute      bool
	IsHikeroute       bool
	CyclerouteNetwork string
	HikerouteNetwork  string
	LanduseClass      int
	Urbanization      int // 0-255
	RiverProximity    int // 0-255
}

var highwayEnum = map[string]uint8{
	"motorway": 1, "motorway_link": 2, "trunk": 3, "trunk_link": 4,
	"primary": 5, "primary_link": 6, "secondary": 7, "secondary_link": 8,
	"tertiary": 9, "tertiary_link": 10, "residential": 11, "living_street": 12,
	"unclassified": 13, "service": 14, "track": 15, "path": 16,
	"footway": 17, "cycleway": 18, "bridleway": 19, "steps": 20,
	"pedestrian": 21, "via_ferrata": 22,
	// Tiles do not keep unknown kinds apart from ferries. The import only passes on
	// ways of these kinds (TestEveryImportedWayHasAKind).
	"ferry": 0,
}

// Highway enum constants. Values mirror highwayEnum above; keep the two in
// sync. Exported so callers can compare DecodeHighway() results without
// hardcoding magic numbers.
const (
	HighwayFerry         uint8 = 0
	HighwayMotorway      uint8 = 1
	HighwayMotorwayLink  uint8 = 2
	HighwayTrunk         uint8 = 3
	HighwayTrunkLink     uint8 = 4
	HighwayPrimary       uint8 = 5
	HighwayPrimaryLink   uint8 = 6
	HighwaySecondary     uint8 = 7
	HighwaySecondaryLink uint8 = 8
	HighwayTertiary      uint8 = 9
	HighwayTertiaryLink  uint8 = 10
	HighwayResidential   uint8 = 11
	HighwayLivingStreet  uint8 = 12
	HighwayUnclassified  uint8 = 13
	HighwayService       uint8 = 14
	HighwayTrack         uint8 = 15
	HighwayPath          uint8 = 16
	HighwayFootway       uint8 = 17
	HighwayCycleway      uint8 = 18
	HighwayBridleway     uint8 = 19
	HighwaySteps         uint8 = 20
	HighwayPedestrian    uint8 = 21
	HighwayViaFerrata    uint8 = 22
)

// IsFerry reports whether a way is a ferry.
func IsFerry(tags1 uint64) bool { return DecodeHighway(tags1) == HighwayFerry }

// Climb returns the height difference in decimeters along an edge between its
// nodes at and target. Nobody climbs on board: piers of different height do not
// make a crossing harder.
func (g *Graph) Climb(edge, at, target uint32) int32 {
	if IsFerry(g.EdgeTags1[edge]) {
		return 0
	}
	return g.NodeEle[target] - g.NodeEle[at]
}

var surfaceEnum = map[string]uint8{
	"asphalt": 1, "concrete": 2, "paving_stones": 3, "sett": 4,
	"cobblestone": 5, "metal": 6, "wood": 7,
	"compacted": 8, "fine_gravel": 9, "gravel": 10, "pebblestone": 11,
	"dirt": 12, "earth": 13, "grass": 14, "grass_paver": 15,
	"ground": 16, "mud": 17, "sand": 18, "woodchips": 19,
	"snow": 20, "ice": 21, "rock": 22, "stone": 23,
	"unhewn_cobblestone": 24, "clay": 25, "tartan": 26, "artificial_turf": 27,
	"decoturf": 28, "carpet": 29, "rubber": 30, "acrylic": 31,
	"brick": 32, "chipseal": 33, "concrete_plates": 34, "concrete_lanes": 35,
	"metal_grid": 36, "stepping_stones": 37,
}

// PavedSurface returns the canonical paved material or zero for other
// surfaces. Preserve the original IDs in tiles and reported way details.
func PavedSurface(id uint8) uint8 {
	switch id {
	case 1, 2, 3, 4, 5, 6, 7:
		return id
	case 32:
		return 3 // brick
	case 33:
		return 1 // chipseal
	case 34, 35:
		return 2 // concrete plates and lanes
	case 36:
		return 6 // metal grid
	}
	return 0
}

var tracktypeEnum = map[string]uint8{
	"grade1": 1, "grade2": 2, "grade3": 3, "grade4": 4, "grade5": 5,
}

var sacScaleEnum = map[string]uint8{
	"hiking": 1, "mountain_hiking": 2, "demanding_mountain_hiking": 3,
	"alpine_hiking": 4, "demanding_alpine_hiking": 5, "difficult_alpine_hiking": 6,
}

// viaFerrataScaleEnum: Reverse-Lookup-Basis für ViaFerrataScaleName (Display).
// Encoding läuft via ParseViaFerrataScale (toleranter Parser, Spec v5 §4.1.1).
var viaFerrataScaleEnum = map[string]uint8{
	"K1": 1, "K2": 2, "K3": 3, "K4": 4, "K5": 5, "K6": 6,
	"k1": 1, "k2": 2, "k3": 3, "k4": 4, "k5": 5, "k6": 6,
}

var trailVisibilityEnum = map[string]uint8{
	"excellent": 1, "good": 2, "intermediate": 3,
	"bad": 4, "horrible": 5, "no": 6,
}

var sidewalkEnum = map[string]uint8{
	"yes": 1, "both": 2, "left": 3, "right": 4, "no": SidewalkNo,
}

// SidewalkNo is the value of DecodeSidewalk for a road known to have none.
const SidewalkNo uint8 = 5

var smoothnessEnum = map[string]uint8{
	"excellent": 1, "good": 2, "intermediate": 3, "bad": 4,
	"very_bad": 5, "horrible": 6, "very_horrible": 7, "impassable": 8,
}

// Values of DecodeAccess, DecodeBicycle and DecodeFoot. AccessUnknown stands for
// a missing tag and for every value not listed here.
const (
	AccessUnknown     uint8 = 0
	AccessYes         uint8 = 1
	AccessNo          uint8 = 2
	AccessPrivate     uint8 = 3
	AccessPermissive  uint8 = 4
	AccessDestination uint8 = 5
	AccessCustomers   uint8 = 6
	AccessDesignated  uint8 = 7
)

var accessEnum = map[string]uint8{
	"yes": AccessYes, "no": AccessNo, "private": AccessPrivate, "permissive": AccessPermissive,
	"destination": AccessDestination, "customers": AccessCustomers, "designated": AccessDesignated,
}

var cyclewayEnum = map[string]uint8{
	"lane": 1, "track": 2, "shared_lane": 3, "share_busway": 4,
	"opposite": 5, "opposite_lane": 6, "opposite_track": 7,
}

// routeNetworkEnum encodes route network hierarchy levels.
// Cycling and hiking networks are stored in separate 3-bit fields (bits 21-23
// and 24-26), so they use the same value range independently.
// Values: 1=international, 2=national, 3=regional, 4=local.
var routeNetworkEnum = map[string]uint8{
	"icn": 1, "ncn": 2, "rcn": 3, "lcn": 4,
	"iwn": 1, "nwn": 2, "rwn": 3, "lwn": 4,
}

// EncodeOSMTags packs RawTags into the first uint64.
//
// Bit layout (see spec section 4.4):
//
//	Bits  0- 4: highway (5), 5-10: surface (6), 11-13: tracktype (3),
//	14-16: sac_scale (3), 17-19: mtb_scale (3), 20-23: smoothness (4),
//	24-26: access (3), 27-29: bicycle (3), 30-32: foot (3), 33-35: horse (3),
//	36: oneway, 37: oneway_bicycle, 38: bridge, 39: tunnel, 40: ford, 41: lit,
//	42-44: cycleway (3), 45-52: maxspeed (8), 53-55: lanes (3),
//	56: segregated, 57: bicycle_road, 58-60: cycleway_side (3),
//	61: reverse edge (see DecodeIsReverse), 62: mtb_route, 63: plain access ban (see DecodePlainBan)
func EncodeOSMTags(t *RawTags) uint64 {
	var v uint64
	v |= uint64(highwayEnum[t.Highway])
	v |= uint64(ParseSurface(t.Surface)) << 5
	v |= uint64(tracktypeEnum[t.Tracktype]) << 11
	v |= uint64(sacScaleEnum[t.SacScale]) << 14
	v |= uint64(ParseMtbScale(t.MtbScale)) << 17
	v |= uint64(smoothnessEnum[t.Smoothness]) << 20
	v |= uint64(accessEnum[t.Access]) << 24
	v |= uint64(bicycleAccess(t)) << 27
	v |= uint64(accessEnum[t.Foot]) << 30
	v |= uint64(accessEnum[t.Horse]) << 33
	if t.Oneway {
		v |= 1 << 36
	}
	if t.OnewayBicycle {
		v |= 1 << 37
	}
	if t.Bridge {
		v |= 1 << 38
	}
	if t.Tunnel {
		v |= 1 << 39
	}
	if t.Ford {
		v |= 1 << 40
	}
	if t.Lit {
		v |= 1 << 41
	}
	v |= uint64(cyclewayEnum[t.Cycleway]) << 42
	v |= uint64(ParseMaxspeed(t.Maxspeed)) << 45
	lanes := max(min(t.Lanes, 7), 0)
	v |= uint64(lanes) << 53
	if t.Segregated {
		v |= 1 << 56
	}
	if t.BicycleRoad {
		v |= 1 << 57
	}
	v |= uint64(encodeCyclewaySide(t)) << 58
	if t.plainBan {
		v |= 1 << 63
	}
	if t.MtbRoute {
		v |= 1 << 62
	}
	return v
}

func encodeCyclewaySide(t *RawTags) uint8 {
	if t.CyclewayBoth != "" {
		return 3 // both
	}
	hasLeft := t.CyclewayLeft != ""
	hasRight := t.CyclewayRight != ""
	switch {
	case hasLeft && hasRight:
		return 3 // both
	case hasLeft:
		return 1 // left
	case hasRight:
		return 2 // right
	default:
		return 0 // none
	}
}

// EncodeEdgeTags2 packs enrichment data and extended OSM tags into the second uint64.
//
// Bit layout:
//
//	Bits  0- 6: forest_pct (7)           — enrichment
//	Bits  7-13: noise_score (7)          — enrichment
//	Bits 14-16: traffic_class (3)        — enrichment (6 BRouter classes)
//	Bits 17-18: protected_area (2)       — enrichment
//	Bit  19:    is_cycleroute            — enrichment
//	Bit  20:    is_hikeroute             — enrichment
//	Bits 21-23: cycleroute_network (3)   — enrichment
//	Bits 24-26: hikeroute_network (3)    — enrichment
//	Bits 27-29: landuse_class (3)        — enrichment
//	Bits 30-32: mtb_scale_uphill (3)     — OSM extended
//	Bits 33-35: via_ferrata_scale (3)    — OSM extended
//	Bits 36-38: trail_visibility (3)     — OSM extended
//	Bits 39-46: width_dm (8)             — OSM extended
//	Bits 47-54: incline_offset (8)       — OSM extended (value+128, 0=unknown)
//	Bits 55-57: sidewalk (3)             — OSM extended
//	Bits 58-60: urbanization (3)        — enrichment
//	Bits 61-63: river_proximity (3)     — enrichment
func EncodeEdgeTags2(t *RawTags, e *RawEnrichment) uint64 {
	var v uint64
	// Enrichment (bits 0-29)
	v |= uint64(clamp(e.ForestPct, 0, 100))
	v |= uint64(clamp(e.NoiseScore, 0, 100)) << 7
	v |= uint64(clamp(e.TrafficClass, 0, 6)) << 14
	v |= uint64(clamp(e.ProtectedArea, 0, 3)) << 17
	if e.IsCycleroute {
		v |= 1 << 19
	}
	if e.IsHikeroute {
		v |= 1 << 20
	}
	v |= uint64(routeNetworkEnum[e.CyclerouteNetwork]) << 21
	v |= uint64(routeNetworkEnum[e.HikerouteNetwork]) << 24
	v |= uint64(clamp(e.LanduseClass, 0, 7)) << 27
	// OSM extended (bits 30-57)
	v |= uint64(ParseMtbScale(t.MtbScaleUphill)) << 30
	v |= uint64(ParseViaFerrataScale(t.ViaFerrataScale)) << 33
	v |= uint64(trailVisibilityEnum[t.TrailVisibility]) << 36
	v |= uint64(ParseWidth(t.Width)) << 39
	v |= uint64(ParseIncline(t.Incline)) << 47
	v |= uint64(sidewalkEnum[t.Sidewalk]) << 55

	// Bits 58-60: urbanization (3 bits, 0-7 classes)
	urbanClass := 0
	switch {
	case e.Urbanization >= 200:
		urbanClass = 7
	case e.Urbanization >= 150:
		urbanClass = 6
	case e.Urbanization >= 100:
		urbanClass = 5
	case e.Urbanization >= 60:
		urbanClass = 4
	case e.Urbanization >= 30:
		urbanClass = 3
	case e.Urbanization >= 10:
		urbanClass = 2
	case e.Urbanization >= 1:
		urbanClass = 1
	}
	v |= uint64(urbanClass) << 58

	// Bits 61-63: river_proximity (3 bits, 0-7 classes)
	riverClass := 0
	switch {
	case e.RiverProximity >= 200:
		riverClass = 7
	case e.RiverProximity >= 150:
		riverClass = 6
	case e.RiverProximity >= 100:
		riverClass = 5
	case e.RiverProximity >= 60:
		riverClass = 4
	case e.RiverProximity >= 30:
		riverClass = 3
	case e.RiverProximity >= 10:
		riverClass = 2
	case e.RiverProximity >= 1:
		riverClass = 1
	}
	v |= uint64(riverClass) << 61

	return v
}

// EncodeEnrichmentTags is a convenience wrapper for callers that only have enrichment data.
// Equivalent to EncodeEdgeTags2(&RawTags{}, e).
func EncodeEnrichmentTags(e *RawEnrichment) uint64 {
	return EncodeEdgeTags2(&RawTags{}, e)
}

// --- Decode helpers ---

// DecodeHighway extracts the highway enum (bits 0-4).
func DecodeHighway(v uint64) uint8 { return uint8(v & 0x1F) }

// DecodeSurface extracts the surface enum (bits 5-10).
func DecodeSurface(v uint64) uint8 { return uint8((v >> 5) & 0x3F) }

// DecodeSacScale extracts the sac_scale enum (bits 14-16 of EdgeTags1).
// Returns 0 if not tagged, 1..6 for T1..T6.
func DecodeSacScale(v uint64) uint8 { return uint8((v >> 14) & 0x07) }

// DecodeMtbScale extracts the mtb_scale enum (bits 17-19 of EdgeTags1).
// Returns 0 if not tagged, 1..7 for S0..S6.
func DecodeMtbScale(v uint64) uint8 { return uint8((v >> 17) & 0x07) }

// DecodeAccess extracts the access enum (bits 24-26).
func DecodeAccess(v uint64) uint8 { return uint8((v >> 24) & 0x07) }

// DecodeBicycle extracts the access of bikes (bits 27-29), with the values of DecodeAccess.
func DecodeBicycle(v uint64) uint8 { return uint8((v >> 27) & 0x07) }

// DecodeFoot extracts the access of walkers (bits 30-32), with the values of DecodeAccess.
func DecodeFoot(v uint64) uint8 { return uint8((v >> 30) & 0x07) }

// DecodeOneway reports whether a way has a one-way direction (bit 36).
func DecodeOneway(v uint64) bool { return (v>>36)&1 == 1 }

// DecodeOnewayBicycle reports whether the one-way direction also counts for bikes (bit 37).
func DecodeOnewayBicycle(v uint64) bool { return (v>>37)&1 == 1 }

// DecodeBool extracts a single boolean bit at position pos.
func DecodeBool(v uint64, pos int) bool { return (v>>pos)&1 == 1 }

// DecodeField extracts a field of width bits starting at bit position start.
func DecodeField(v uint64, start, width int) uint64 {
	mask := uint64((1 << width) - 1)
	return (v >> start) & mask
}

// --- EdgeTags2 Decode helpers ---
// All functions operate on the second uint64 produced by EncodeEdgeTags2.

// DecodeForestPct extracts forest_pct (bits 0-6).
func DecodeForestPct(v uint64) uint8 { return uint8(v & 0x7F) }

// DecodeNoiseScore extracts noise_score (bits 7-13).
func DecodeNoiseScore(v uint64) uint8 { return uint8((v >> 7) & 0x7F) }

// DecodeTrafficClass extracts traffic_class (bits 14-16).
func DecodeTrafficClass(v uint64) uint8 { return uint8((v >> 14) & 0x07) }

// DecodeProtectedArea extracts protected_area (bits 17-18).
func DecodeProtectedArea(v uint64) uint8 { return uint8((v >> 17) & 0x03) }

// DecodeIsCycleroute extracts is_cycleroute (bit 19).
func DecodeIsCycleroute(v uint64) bool { return (v>>19)&1 == 1 }

// DecodeIsHikeroute extracts is_hikeroute (bit 20).
func DecodeIsHikeroute(v uint64) bool { return (v>>20)&1 == 1 }

// DecodeCyclerouteNetwork extracts cycleroute_network (bits 21-23).
func DecodeCyclerouteNetwork(v uint64) uint8 { return uint8((v >> 21) & 0x07) }

// DecodeHikerouteNetwork extracts hikeroute_network (bits 24-26).
func DecodeHikerouteNetwork(v uint64) uint8 { return uint8((v >> 24) & 0x07) }

// DecodeLanduseClass extracts landuse_class (bits 27-29).
func DecodeLanduseClass(v uint64) uint8 { return uint8((v >> 27) & 0x07) }

// DecodeMtbScaleUphill extracts mtb_scale_uphill (bits 30-32).
func DecodeMtbScaleUphill(v uint64) uint8 { return uint8((v >> 30) & 0x07) }

// DecodeViaFerrataScale extracts via_ferrata_scale (bits 33-35).
func DecodeViaFerrataScale(v uint64) uint8 { return uint8((v >> 33) & 0x07) }

// DecodeTrailVisibility extracts trail_visibility (bits 36-38).
func DecodeTrailVisibility(v uint64) uint8 { return uint8((v >> 36) & 0x07) }

// DecodeWidthDm extracts width_dm (bits 39-46).
func DecodeWidthDm(v uint64) uint8 { return uint8((v >> 39) & 0xFF) }

// DecodeInclineOffset extracts incline_offset (bits 47-54).
// Value is stored as ParseIncline result (0=unknown, 128=flat, 128+pct=positive incline).
func DecodeInclineOffset(v uint64) uint8 { return uint8((v >> 47) & 0xFF) }

// DecodeSidewalk extracts sidewalk (bits 55-57).
func DecodeSidewalk(v uint64) uint8 { return uint8((v >> 55) & 0x07) }

// DecodeUrbanization extracts urbanization class (bits 58-60).
func DecodeUrbanization(v uint64) uint8 { return uint8((v >> 58) & 0x07) }

// DecodeRiverProximity extracts river_proximity class (bits 61-63).
func DecodeRiverProximity(v uint64) uint8 { return uint8((v >> 61) & 0x07) }

// --- EdgeTags1 reverse-direction bit ---

// DecodeIsReverse extracts bit 61 from EdgeTags1, which is set on reverse
// edges (bidirectional ways traversed from To→From in the CSR).
func DecodeIsReverse(v uint64) bool { return (v>>61)&1 == 1 }

// WithoutDirection clears the bit of DecodeIsReverse, which is no property of
// the way itself.
func WithoutDirection(v uint64) uint64 { return v &^ (1 << 61) }

// OppositeDirection returns the tags of the same way in its other direction.
func OppositeDirection(v uint64) uint64 { return v ^ (1 << 61) }

// DecodePlainBan reports a prohibition which the import could distinguish
// from other restrictions. In older tiles the bit is always clear.
func DecodePlainBan(v uint64) bool { return DecodeBool(v, 63) }

// DecodeIsMtbRoute extracts mtb_route (bit 62 of EdgeTags1). Tiles built before
// the bit was introduced never have it.
func DecodeIsMtbRoute(v uint64) bool { return (v>>62)&1 == 1 }

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Reverse lookup maps (enum value → string).
var highwayNames = reverseMap(highwayEnum)
var surfaceNames = reverseMap(surfaceEnum)
var tracktypeNames = reverseMap(tracktypeEnum)
var sacScaleNames = reverseMap(sacScaleEnum)
var viaFerrataScaleNames = reverseMap(viaFerrataScaleEnum)
var trailVisibilityNames = reverseMap(trailVisibilityEnum)
var sidewalkNames = reverseMap(sidewalkEnum)

func reverseMap(m map[string]uint8) map[uint8]string {
	r := make(map[uint8]string, len(m))
	for k, v := range m {
		r[v] = k
	}
	return r
}

// HighwayName returns the string name for a highway enum value.
func HighwayName(v uint8) string { return highwayNames[v] }

// SurfaceName returns the string name for a surface enum value.
func SurfaceName(v uint8) string { return surfaceNames[v] }

// TrackTypeName returns the string name for a tracktype enum value.
func TrackTypeName(v uint8) string { return tracktypeNames[v] }

// SacScaleName returns the string name for a sac_scale enum value.
func SacScaleName(v uint8) string { return sacScaleNames[v] }

// ViaFerrataScaleName returns the string name for a via_ferrata_scale enum value.
func ViaFerrataScaleName(v uint8) string { return viaFerrataScaleNames[v] }

// TrailVisibilityName returns the string name for a trail_visibility enum value.
func TrailVisibilityName(v uint8) string { return trailVisibilityNames[v] }

// SidewalkName returns the string name for a sidewalk enum value.
func SidewalkName(v uint8) string { return sidewalkNames[v] }

// ParseWidth converts an OSM width string (e.g. "2.5", "3", "0.8 m") to uint8 decimeters.
// Returns 0 for empty/unparseable values. Clamps to 255.
func ParseWidth(s string) uint8 {
	if s == "" {
		return 0
	}
	// Feet/inches: "5'" or "6'6\"" or "5 ft"
	if strings.HasSuffix(s, "'") || strings.HasSuffix(s, "ft") {
		s = strings.TrimSuffix(s, "'")
		s = strings.TrimSuffix(s, " ft")
		s = strings.TrimSuffix(s, "ft")
		s = strings.TrimSpace(s)
		s = strings.Replace(s, ",", ".", 1)
		if ft, err := strconv.ParseFloat(s, 64); err == nil && ft > 0 {
			meters := ft * 0.3048
			dm := min(int(math.Round(meters*10)), 255)
			return uint8(dm)
		}
		return 0
	}
	s = strings.TrimSuffix(s, " m")
	s = strings.TrimSuffix(s, "m")
	s = strings.TrimSpace(s)
	s = strings.Replace(s, ",", ".", 1) // European comma-decimal notation
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0
	}
	dm := min(int(math.Round(f*10)), 255)
	return uint8(dm)
}

// ParseIncline converts an OSM incline string to uint8 with offset 128 (= 0%).
// "15%" → 143, "-10%" → 118, "up" → 138 (+10%), "down" → 118 (-10%).
// Returns 0 for empty/unparseable values (0 = unknown, distinct from 128 = 0%).
func ParseIncline(s string) uint8 {
	if s == "" {
		return 0
	}
	switch s {
	case "up":
		return 128 + 10
	case "down":
		return 128 - 10
	case "steep":
		return 128 + 20
	case "-steep":
		return 128 - 20
	case "flat":
		return 128
	}
	// Degrees → percent conversion: tan(deg * pi/180) * 100
	if before, ok := strings.CutSuffix(s, "°"); ok {
		degStr := before
		degStr = strings.TrimSpace(degStr)
		if deg, err := strconv.ParseFloat(degStr, 64); err == nil {
			pct := math.Tan(deg*math.Pi/180) * 100
			v := min(max(int(math.Round(pct))+128, 0), 255)
			return uint8(v)
		}
		return 0
	}
	s = strings.TrimSuffix(s, "%")
	s = strings.TrimSpace(s)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	v := min(max(int(math.Round(f))+128, 0), 255)
	return uint8(v)
}

// vfScaleDirectMap — alle direkten Mappings (UPPERCASE-Keys).
// Grundlage für ParseViaFerrataScale + viaFerrataScaleEnum (Reverse-Lookup
// für ViaFerrataScaleName weiterhin via viaFerrataScaleNames).
var vfScaleDirectMap = map[string]uint8{
	"0": 1, // Outdoor-Safety: "0" explizit getaggt → K1, nicht unbekannt
	"1": 1, "2": 2, "3": 3, "4": 4, "5": 5, "6": 6,
	"K1": 1, "K2": 2, "K3": 3, "K4": 4, "K5": 5, "K6": 6,
	"F":  1,
	"PD": 1,
	"B":  2,
	"AD": 2,
	"C":  3,
	"D":  3,
	"MD": 4,
	"TD": 4,
	"ED": 5,
}

// vfScaleRangeMap — explizite Alpin-Skala-Range-Mappings (round-UP + Safety).
// Grund: "C/D" mappt NICHT auf direct["D"]=3, sondern explizit auf 4 (eine
// Stufe über dem rechten Wert, weil Range-Mitte zwischen C und D oft K4-Passagen
// enthält). Numerische Ranges ("1-2", "2-3") bleiben beim Right-Side-Lookup.
var vfScaleRangeMap = map[string]uint8{
	"A/B": 2, "B/C": 3, "C/D": 4, "D/E": 5,
}

// vfScaleRangeStartOnly lists letter grades that are accepted as the start of
// a range although they are no grade on their own ("A" and "E" alone stay
// unknown), with or without a trailing modifier. The values only serve the
// order check of the range.
var vfScaleRangeStartOnly = map[string]uint8{"A": 1, "E": 5}

// ParseViaFerrataScale converts an OSM via_ferrata_scale string into a grade
// 1..6, or 0 for unknown. It is the only place that interprets the tag.
//
// Examples (Spec v5 §4.1.1, DB analysis 2026-04-20):
//
//	""              → 0  (no tag)
//	"1".."6"        → 1..6
//	"K1".."K6"      → 1..6 (case-insensitive)
//	"1+", "3-"      → 1, 3 (trailing modifier is dropped)
//	"1.5", "2,5"    → 2, 3 (decimal, point or comma → rounded up)
//	"1-2", "2/3"    → 2, 3 (range → upper bound)
//	"F", "PD"       → 1
//	"B", "AD"       → 2
//	"C", "D"        → 3
//	"MD", "TD"      → 4
//	"ED"            → 5
//	"A/B".."D/E"    → 2..5 (see vfScaleRangeMap)
//	"0"             → 1  (an explicitly tagged 0 is at least K1)
//	"A", "E", "II"  → 0  (no grade on their own)
//
// A number is anything strconv.ParseFloat reads, so "+3" and "1e0" count too;
// numbers above 6 and negative numbers are unknown. A range needs a valid
// start and a valid end, and the start must not map to a higher grade than the
// end: "broken/3", "7-3", "6-1" and "1-2/3" are unknown. The two ends are not
// read alike, see vfScaleRange.
//
// Whitespace around the value and spaces inside it are ignored. The router
// treats unknown values like a missing tag (AllowUnscaledViaFerrata opt-in).
func ParseViaFerrataScale(s string) uint8 {
	// Decimal comma ("1,5") and whitespace inside the value ("1 - 2", "K 3")
	// are common spellings.
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	s = strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	if s == "" {
		return 0
	}
	if v, ok := vfScaleSingle(s); ok {
		return v
	}
	if v, ok := vfScaleRangeMap[s]; ok {
		return v
	}
	// "/" separates before "-", so the start of "2-/3" keeps its modifier. A
	// separator at the first or last position is no range: "-3.5" is a negative
	// number, "7-" a modifier on an unknown grade.
	i := strings.IndexByte(s, '/')
	if i < 0 {
		i = strings.IndexByte(s, '-')
	}
	if i > 0 && i < len(s)-1 {
		return vfScaleRange(s[:i], s[i+1:])
	}
	v, _ := vfScaleDecimal(s)
	return v
}

// vfScaleSingle reads one grade name, with an optional trailing "+" or "-".
// s is upper case without whitespace.
func vfScaleSingle(s string) (uint8, bool) {
	if v, ok := vfScaleDirectMap[s]; ok {
		return v, true
	}
	v, ok := vfScaleDirectMap[vfScaleDropModifier(s)]
	return v, ok
}

// vfScaleDropModifier removes one trailing "+" or "-" from a grade name.
func vfScaleDropModifier(s string) string {
	if n := len(s); n >= 2 && (s[n-1] == '+' || s[n-1] == '-') {
		return s[:n-1]
	}
	return s
}

// vfScaleDecimal reads a number in 0..6 and rounds it up to the next grade.
func vfScaleDecimal(s string) (uint8, bool) {
	f, err := strconv.ParseFloat(s, 64)
	// The bounds are checked on the float: converting an out-of-range value to
	// uint8 first would wrap it into a valid grade. NaN fails both comparisons.
	if err != nil || !(f >= 0 && f <= 6) {
		return 0, false
	}
	if f == 0 {
		return 1, true // same rule as the name "0"
	}
	return uint8(math.Ceil(f)), true
}

// vfScaleRange returns the upper bound of the range start..end, or 0 when a
// part is invalid or the start maps to a higher grade than the end. The end
// must be a plain grade name; the start may also carry a modifier, be a
// number or one of vfScaleRangeStartOnly, and other whitespace than a space
// may follow it ("1\t-2").
func vfScaleRange(start, end string) uint8 {
	hi, ok := vfScaleDirectMap[end]
	if !ok {
		return 0
	}
	start = strings.TrimSpace(start)
	lo, ok := vfScaleSingle(start)
	if !ok {
		lo, ok = vfScaleDecimal(start)
	}
	if !ok {
		lo, ok = vfScaleRangeStartOnly[vfScaleDropModifier(start)]
	}
	if !ok || lo > hi {
		return 0
	}
	return hi
}

// reverseDirection turns the tags that depend on the direction of the way, for
// a way whose coordinates are reversed.
func (t *RawTags) reverseDirection() {
	t.Incline = NegateInclineStr(t.Incline)
	t.CyclewayLeft, t.CyclewayRight = t.CyclewayRight, t.CyclewayLeft
	switch t.Sidewalk {
	case "left":
		t.Sidewalk = "right"
	case "right":
		t.Sidewalk = "left"
	}
}

// NegateInclineStr reverses the sign of an OSM incline string.
func NegateInclineStr(s string) string {
	switch s {
	case "up":
		return "down"
	case "down":
		return "up"
	case "steep":
		return "-steep"
	case "-steep":
		return "steep"
	case "flat", "":
		return s
	}
	if strings.HasPrefix(s, "-") {
		return s[1:]
	}
	return "-" + strings.TrimPrefix(s, "+")
}

// --- Display short codes (F26) ---

// MtbScaleShort maps encoded mtb_scale (1..7) to user-facing "S0".."S6".
// Empty string for unknown/out-of-range.
func MtbScaleShort(v uint8) string {
	if v < 1 || v > MtbScaleMax {
		return ""
	}
	// encoded 1→S0, 2→S1, …
	s := []byte("S0")
	s[1] = byte('0' + v - 1)
	return string(s)
}

// SacScaleShort maps encoded sac_scale (1..6) to "T1".."T6".
func SacScaleShort(v uint8) string {
	if v < 1 || v > 6 {
		return ""
	}
	s := []byte("T0")
	s[1] = byte('0' + v)
	return string(s)
}

// ViaFerrataScaleShort maps encoded via_ferrata_scale (1..6) to "K1".."K6".
func ViaFerrataScaleShort(v uint8) string {
	if v < 1 || v > 6 {
		return ""
	}
	s := []byte("K0")
	s[1] = byte('0' + v)
	return string(s)
}
