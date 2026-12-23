package routing

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// ElevationPoint is a single point in the full-resolution elevation profile,
// anchored to cumulative route distance before approach-distance stitching.
// EleM is a pointer so that JSON can retain null for points without
// valid DEM data; null MUST be preserved in JSON (no omitempty).
type ElevationPoint struct {
	DistM float64  `json:"dist_m"`
	EleM  *float64 `json:"ele_m"`
}

// PtrEle returns a pointer to v, for use in ElevationPoint literals.
//
//go:fix inline
func PtrEle(v float64) *float64 { return new(v) }

// RouteResult holds the complete routing result.
type RouteResult struct {
	Coordinates    []LatLonEle `json:"-"`
	DistanceM      float64     `json:"distance_m"`       // network + VE-tail (sub-edge between projection and seed node). Click-to-projection straight-line approach is in TotalDistanceM - DistanceM.
	TotalDistanceM float64     `json:"total_distance_m"` // approach-inclusive (= ElevationProfile[last].DistM after addApproach)
	AscentM        float64     `json:"ascent_m"`
	DescentM       float64     `json:"descent_m"`
	// WholeWaysAscentM is the value for the selection of suggested loops. It
	// leaves out the partial ways at both ends. On a path of the reachability
	// search it only counts the elevations at the nodes, as the search does.
	// Within a single way it equals AscentM.
	WholeWaysAscentM float64        `json:"-"`
	Cost             float64        `json:"cost"`
	Segments         []RouteSegment `json:"segments"`
	PassStats        PassStats      `json:"stats"`
	ApproachFrom     []LatLonEle    `json:"-"` // Straight line: click point → edge projection (start)
	ApproachTo       []LatLonEle    `json:"-"` // Straight line: edge projection → click point (end)

	// Accumulators for Quality-Gate AvgFlat computation.
	// Populated during retrack (findRouteUnified) or reconstruction (Pareto).
	DistSum    float32 `json:"-"`
	QualitySum float32 `json:"-"` // Σ (edge.dist × edge.flat_factor_raw)
	AscentSum  float32 `json:"-"`
	DescentSum float32 `json:"-"`

	// EdgeHandles stores the edge handle sequence of the route.
	// Used for WayID-based overlap detection in round-trip quality gate.
	// Populated by retrackUnified; empty for approach segments.
	EdgeHandles []uint64 `json:"-"`

	// EdgeCoordStart[i] = index in Coordinates[] where edge i begins (the network
	// node of that edge). len(EdgeCoordStart) == len(EdgeHandles). The last edge's
	// coord-range ends at len(Coordinates)-1 (destination coord).
	// Populated analog zu EdgeHandles in retrackUnified und BuildRouteResultFromEdges.
	// json:"-" — intern für Handler-seitige Range-Berechnung, nicht im API-Response.
	EdgeCoordStart []int    `json:"-"`
	EdgeTags1      []uint64 `json:"-"` // Tags1 pro Edge — SAC/MTB-Stufen-Ranges
	EdgeTags2      []uint64 `json:"-"` // Tags2 pro Edge — Forest/Protected/Traffic-Ranges

	// LastEdgeCoordEnd is the coordinate index (exclusive upper bound) of the last
	// real network edge — i.e. len(Coordinates) at the moment the destination node
	// was appended, BEFORE any dst virtual-edge (VE) air-line tail is concatenated.
	//
	// Use this as the lastCoordIdx argument to computeAllRanges instead of
	// len(Coordinates)-1 to prevent range-highlights from bleeding into the
	// straight-line approach segment appended by the dst-VE path.
	// Zero means no dst-VE was appended (dst-VE is nil); callers should fall back to
	// len(Coordinates)-1 when this field is zero.
	LastEdgeCoordEnd int `json:"-"`

	// ElevationProfile holds the full-resolution elevation profile for this route.
	// Pointer-to-slice so nil is distinguishable from empty slice in JSON:
	//   nil  → JSON null  (profile not yet computed)
	//   &[]  → JSON []    (computed, but empty — should not occur in practice)
	// Populated by the DEM enrichment step.
	// JSON serialisation happens via buildProperties (key "elevation_profile");
	// this field itself is excluded from direct struct marshalling (json:"-").
	ElevationProfile *[]ElevationPoint `json:"-"` // nil → JSON null via buildProperties

	// ApproachFromProfile is the 2-point profile header for the snap-line from
	// click_src to edge-projection_src. DistM=0 at click, DistM=approach_from_m
	// at projection. EleM nil when DEM has no coverage.
	// Excluded from JSON — emitted as part of the combined elevation_profile via
	// buildProperties / addApproach.
	ApproachFromProfile []ElevationPoint `json:"-"`

	// ApproachToProfile is the 2-point profile header for the snap-line from
	// edge-projection_dst to click_dst. DistM=0 at projection, DistM=approach_to_m
	// at click. EleM nil when DEM has no coverage.
	ApproachToProfile []ElevationPoint `json:"-"`
}

// AvgFlat returns the distance-weighted average flat cost factor of this route.
func (r *RouteResult) AvgFlat() float32 {
	if r.DistSum == 0 {
		return 0
	}
	return r.QualitySum / r.DistSum
}

// LatLonEle is a coordinate with elevation.
type LatLonEle struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
	// Ele is the elevation in meters. The value is deterministically derived
	// from the route's ElevationProfile via applyProfileToCoords. coord[2]
	// remains a 3D-GeoJSON-standard property for export compatibility.
	//
	// When EleValid is false, Ele is 0 as a sentinel value (no DEM data).
	// Consumers MUST check EleValid before using Ele — 0 does NOT mean sea level.
	//
	Ele float64 `json:"ele"`
	// EleValid is false when the corresponding ElevationPoint.EleM is nil
	// (profile gap filling will populate real values; unresolved points stay
	// nil). Omitted from JSON when true (happy path).
	//
	// JSON contract: when EleValid=false, ToGeoJSON emits coord[2]=0 as sentinel.
	// Downstream consumers (FIT/GPX export, third-party tools) cannot distinguish
	// this from a genuine sea-level point — they MUST gate on the ele_valid field.
	EleValid bool `json:"ele_valid,omitempty"`
}

// RouteSegment describes a contiguous section with the same OSM way properties.
type RouteSegment struct {
	FromIdx         int     `json:"from_idx"`
	ToIdx           int     `json:"to_idx"`
	FromDistM       float64 `json:"from_dist_m"` // cumulative distance (m) at segment start; 0 for first segment
	ToDistM         float64 `json:"to_dist_m"`   // cumulative distance (m) at segment end; enables elevation-chart hover
	Highway         string  `json:"highway"`
	Surface         string  `json:"surface"`
	SacScale        string  `json:"sac_scale,omitempty"`
	MtbScale        string  `json:"mtb_scale,omitempty"`
	Tracktype       string  `json:"tracktype,omitempty"`
	OsmWayID        int64   `json:"osm_way_id"`
	MtbScaleUphill  string  `json:"mtb_scale_uphill,omitempty"`
	ViaFerrataScale string  `json:"via_ferrata_scale,omitempty"`
	TrailVisibility string  `json:"trail_visibility,omitempty"`
}

// PassStats contains timing/expansion metrics for debugging.
type PassStats struct {
	Pass0Expansions int   `json:"pass0_expansions"`
	Pass0DurationMs int64 `json:"pass0_duration_ms"`
	Pass1Expansions int   `json:"pass1_expansions"`
	Pass1DurationMs int64 `json:"pass1_duration_ms"`
	TotalDurationMs int64 `json:"total_duration_ms"`
}

// LatLon is a simple lat/lon pair for via-point routing.
type LatLon struct {
	Lat float64
	Lon float64
}

// ToGeoJSON converts a RouteResult to a GeoJSON FeatureCollection.
// GeoJSON coordinate contract: each point is [lon, lat, ele].
// When a coordinate has EleValid=false, ele is emitted as 0 (sentinel for NoData).
// Consumers that care about elevation MUST check the ele_valid field; 0 is NOT
// guaranteed to mean sea level.
func (r *RouteResult) ToGeoJSON() json.RawMessage {
	return r.ToGeoJSONWithExtras(nil)
}

// ToGeoJSONWithExtras adds or replaces feature properties without modifying
// the route or the extras map.
func (r *RouteResult) ToGeoJSONWithExtras(extras map[string]any) json.RawMessage {
	coords := make([][]float64, len(r.Coordinates))
	for i, c := range r.Coordinates {
		coords[i] = []float64{c.Lon, c.Lat, c.Ele} // GeoJSON: [lon, lat, ele]
	}

	props := r.buildProperties()
	maps.Copy(props, extras)

	feature := map[string]any{
		"type": "FeatureCollection",
		"features": []map[string]any{{
			"type": "Feature",
			"geometry": map[string]any{
				"type":        "LineString",
				"coordinates": coords,
			},
			"properties": props,
		}},
	}

	b, err := json.Marshal(feature)
	if err != nil {
		return json.RawMessage(`{"type":"FeatureCollection","features":[]}`)
	}
	return b
}

func (r *RouteResult) buildProperties() map[string]any {
	props := map[string]any{
		"distance_m":        int(r.DistanceM),
		"total_distance_m":  int(r.TotalDistanceM),
		"ascent_m":          int(r.AscentM),
		"descent_m":         int(r.DescentM),
		"cost":              int(r.Cost),
		"segments":          r.Segments,
		"stats":             r.PassStats,
		"elevation_profile": r.ElevationProfile, // nil pointer → JSON null; set → dereferenced array
	}
	if len(r.ApproachFrom) > 0 {
		ac := make([][]float64, len(r.ApproachFrom))
		for i, c := range r.ApproachFrom {
			ac[i] = []float64{c.Lon, c.Lat}
		}
		props["approach_from"] = ac
		props["approach_from_m"] = int(haversineSum(r.ApproachFrom))
	}
	if len(r.ApproachTo) > 0 {
		ac := make([][]float64, len(r.ApproachTo))
		for i, c := range r.ApproachTo {
			ac[i] = []float64{c.Lon, c.Lat}
		}
		props["approach_to"] = ac
		props["approach_to_m"] = int(haversineSum(r.ApproachTo))
	}
	return props
}

func haversineSum(pts []LatLonEle) float64 {
	var sum float64
	for i := 1; i < len(pts); i++ {
		sum += geo.DistanceHaversine(pts[i-1].Lat, pts[i-1].Lon, pts[i].Lat, pts[i].Lon)
	}
	return sum
}

// MergeLegs concatenates multiple RouteResults (via-point legs) into one.
// Exported wrapper around mergeLegs for use by handler code.
func MergeLegs(legs []*RouteResult) *RouteResult {
	return mergeLegs(legs)
}

// lineWithInnerApproaches returns the line of a leg together with the approaches
// that lie between it and its neighbours, and how many points come before it.
func lineWithInnerApproaches(leg *RouteResult, isFirst, isLast bool) ([]LatLonEle, int) {
	line, before := leg.Coordinates, 0
	if !isFirst && len(leg.ApproachFrom) > 0 {
		before = len(leg.ApproachFrom) - 1
		line = slices.Concat(leg.ApproachFrom[:before], line)
	}
	if !isLast && len(leg.ApproachTo) > 0 {
		line = slices.Concat(line, leg.ApproachTo[1:])
	}
	return line, before
}

// mergeLegs concatenates multiple RouteResults (via-point legs) into one. The
// approaches at both ends of the route stay approaches. Those between two legs
// become part of the line: they count for TotalDistanceM, not for DistanceM.
func mergeLegs(legs []*RouteResult) *RouteResult {
	if len(legs) == 0 {
		return &RouteResult{}
	}
	if len(legs) == 1 {
		return legs[0]
	}

	first, last := legs[0], legs[len(legs)-1]
	result := &RouteResult{
		ApproachFrom:        first.ApproachFrom,
		ApproachFromProfile: first.ApproachFromProfile,
		ApproachTo:          last.ApproachTo,
		ApproachToProfile:   last.ApproachToProfile,
	}
	firstApproachM := haversineSum(first.ApproachFrom)
	var mergedProfile []ElevationPoint
	var mergedDistM float64

	for i, leg := range legs {
		coordsBefore := len(result.Coordinates)
		isLastLeg := i == len(legs)-1
		approachFromM := haversineSum(leg.ApproachFrom)

		line, coordsBeforeLine := lineWithInnerApproaches(leg, i == 0, isLastLeg)
		if i == 0 {
			result.Coordinates = append(result.Coordinates, line...)
		} else if len(line) > 0 {
			// Skip first coordinate (duplicate of previous leg's last)
			result.Coordinates = append(result.Coordinates, line[1:]...)
		}
		result.DistanceM += leg.DistanceM
		result.AscentM += leg.AscentM
		result.DescentM += leg.DescentM
		result.WholeWaysAscentM += leg.WholeWaysAscentM
		result.Cost += leg.Cost
		result.DistSum += leg.DistSum
		result.QualitySum += leg.QualitySum
		result.AscentSum += leg.AscentSum
		result.DescentSum += leg.DescentSum

		// Deduplicate profile junctions only after a prior profile contributed
		// points. Earlier legs without profiles must not hide this first point.
		if leg.ElevationProfile != nil && len(*leg.ElevationProfile) > 0 {
			legProfile := *leg.ElevationProfile
			startIdx := 0
			if len(mergedProfile) > 0 {
				startIdx = 1
			}
			for j := startIdx; j < len(legProfile); j++ {
				mergedProfile = append(mergedProfile, ElevationPoint{
					DistM: mergedDistM + legProfile[j].DistM,
					EleM:  legProfile[j].EleM,
				})
			}
		}

		segOffset := 0
		if i > 0 {
			segOffset = coordsBefore - 1 + coordsBeforeLine
		}
		// Way distances start with the line, the profile with the first approach.
		lineStartM := mergedDistM + approachFromM - firstApproachM
		for _, seg := range leg.Segments {
			adjusted := seg
			adjusted.FromIdx += segOffset
			adjusted.ToIdx += segOffset
			adjusted.FromDistM += lineStartM
			adjusted.ToDistM += lineStartM
			result.Segments = append(result.Segments, adjusted)
		}

		result.PassStats.Pass0Expansions += leg.PassStats.Pass0Expansions
		result.PassStats.Pass1Expansions += leg.PassStats.Pass1Expansions
		result.PassStats.Pass0DurationMs += leg.PassStats.Pass0DurationMs
		result.PassStats.Pass1DurationMs += leg.PassStats.Pass1DurationMs
		result.PassStats.TotalDurationMs += leg.PassStats.TotalDurationMs
		result.EdgeHandles = append(result.EdgeHandles, leg.EdgeHandles...)

		// EdgeCoordStart, EdgeTags1, EdgeTags2 are per-edge slices that MUST stay
		// length-synchronous (invariant: len(EdgeTags1) == len(EdgeTags2) == len(EdgeCoordStart)).
		// contiguousRangesFromMatch / computeScaleRanges iterate over edgeTags* and
		// index edgeCoordStart[i] directly — a length mismatch causes an out-of-range panic.
		//
		// Guard: a follow-leg with no Coordinates has no real edges to contribute.
		// Appending its tags (or CoordStart entries) without a corresponding coord anchor
		// would break the invariant and produce bogus map-range data.
		// EdgeHandles is intentionally NOT guarded here: its consumers (aggregateLegOutdoor,
		// aggregateLeg2Coverage, ExtractWayIDsFromHandles) iterate handles independently
		// via reader.EdgeTags*(handle) and do not correlate with EdgeCoordStart by index.
		if i == 0 {
			result.EdgeCoordStart = append(result.EdgeCoordStart, leg.EdgeCoordStart...)
			result.EdgeTags1 = append(result.EdgeTags1, leg.EdgeTags1...)
			result.EdgeTags2 = append(result.EdgeTags2, leg.EdgeTags2...)
		} else if len(leg.Coordinates) > 0 {
			for _, idx := range leg.EdgeCoordStart {
				result.EdgeCoordStart = append(result.EdgeCoordStart, idx+segOffset)
			}
			result.EdgeTags1 = append(result.EdgeTags1, leg.EdgeTags1...)
			result.EdgeTags2 = append(result.EdgeTags2, leg.EdgeTags2...)
		}
		// Empty follow-leg (len(Coordinates)==0): EdgeCoordStart/Tags1/Tags2 skipped above.

		// Propagate LastEdgeCoordEnd only from the last leg.
		// Intermediate legs are internally cut — their LastEdgeCoordEnd is a
		// mid-route boundary that is irrelevant for the merged route's dst-VE
		// cutoff. If every leg with LastEdgeCoordEnd > 0 overwrote the result, a
		// stale value from a penultimate leg would persist when the final leg has
		// LastEdgeCoordEnd == 0 (e.g. no dst-VE on that leg), producing incorrect
		// range-highlight truncation for the merged route.
		// Only the final leg determines where the dst-VE tail begins (if any).
		if isLastLeg && leg.LastEdgeCoordEnd > 0 {
			result.LastEdgeCoordEnd = leg.LastEdgeCoordEnd + segOffset
		}

		// Advance distance accumulator at the END of leg processing so that the
		// current leg's profile/segment shifts use the pre-leg cumulative offset.
		mergedDistM += approachFromM + leg.DistanceM + haversineSum(leg.ApproachTo)
	}

	if len(mergedProfile) > 0 {
		if last.ElevationProfile == nil || len(*last.ElevationProfile) == 0 {
			mergedProfile = append(mergedProfile, ElevationPoint{DistM: mergedDistM})
		}
		result.ElevationProfile = &mergedProfile
		// TotalDistanceM for a merged multi-leg route: derive from the combined
		// profile's last point (approach-inclusive, mirrors the single-leg contract
		// set by addApproach). Falls back to the summed leg lengths when no profile.
		result.TotalDistanceM = mergedProfile[len(mergedProfile)-1].DistM
	} else {
		result.TotalDistanceM = mergedDistM
	}
	return result
}
