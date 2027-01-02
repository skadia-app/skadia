package routing

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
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
	// WholeWaysAscentM is the value for the selection of suggested loops: the
	// climb on the ways in EdgeHandles. On a path of the reachability search it
	// only counts the elevations at the nodes, as the search does.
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

	// EdgeHandles are the ways that count when loops are compared: for each leg
	// those that it uses from end to end, or the parts when there are none. They
	// are in no particular order and do not match the indices of EdgeCoordStart.
	EdgeHandles []uint64 `json:"-"`

	// EdgeCoordStart[i] is the index in Coordinates[] where way i begins, also for
	// ways of which the route only uses a part. The last one ends with the line.
	// EdgeTags1 and EdgeTags2 have the same length. The handlers find the ranges
	// of difficulties, forest and protected areas with them.
	EdgeCoordStart []int    `json:"-"`
	EdgeTags1      []uint64 `json:"-"`
	EdgeTags2      []uint64 `json:"-"`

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

// IgnoredPathBansM includes partial ways and all legs but no approaches.
// Only the aggregate leaves the router. A zero distinguishes a calculation
// that used the option without encountering a ban from an ordinary request.
func (r *RouteResult) IgnoredPathBansM(cfg *CostConfig) *float64 {
	if !cfg.IgnoresPathBans() {
		return nil
	}
	var metres float64
	// A segment starts at its first way. All its ways share the access,
	// type and surface used by the profile. Skip intermediate approaches.
	i := 0
	for _, s := range r.Segments {
		for i < len(r.EdgeCoordStart) && r.EdgeCoordStart[i] < s.FromIdx {
			i++
		}
		if i < len(r.EdgeCoordStart) && r.EdgeCoordStart[i] == s.FromIdx && cfg.changedUse(r.EdgeTags1[i], r.EdgeTags2[i]) {
			metres += s.ToDistM - s.FromDistM
		}
	}
	return &metres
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
	WalkingMinPerKm float64  `json:"walking_min_per_km,omitempty"`
	AscentMPerKm    *float64 `json:"ascent_m_per_km,omitempty"`
	FromIdx         int      `json:"from_idx"`
	ToIdx           int      `json:"to_idx"`
	FromDistM       float64  `json:"from_dist_m"` // cumulative distance (m) at segment start; 0 for first segment
	ToDistM         float64  `json:"to_dist_m"`   // cumulative distance (m) at segment end; enables elevation-chart hover
	Highway         string   `json:"highway"`
	Surface         string   `json:"surface"`
	SacScale        string   `json:"sac_scale,omitempty"`
	MtbScale        string   `json:"mtb_scale,omitempty"`
	Tracktype       string   `json:"tracktype,omitempty"`
	OsmWayID        int64    `json:"osm_way_id"`
	MtbScaleUphill  string   `json:"mtb_scale_uphill,omitempty"`
	ViaFerrataScale string   `json:"via_ferrata_scale,omitempty"`
	TrailVisibility string   `json:"trail_visibility,omitempty"`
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
		"segments":          r.segmentsWithPace(),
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

// Keep pace with the way so split and joined legs can reuse it. Normalize to
// one kilometre before Estimate rounds, even for very short ways.
func (r *RouteResult) segmentsWithPace() []RouteSegment {
	segments := slices.Clone(r.Segments)
	if len(segments) == 0 {
		return segments
	}
	// Smooth the entire leg across way boundaries. Do not fill missing
	// samples: a partial elevation profile cannot give a complete time.
	elevations := make([]float64, len(r.Coordinates))
	distances := make([]float64, len(r.Coordinates))
	for i, point := range r.Coordinates {
		if !point.EleValid {
			return segments
		}
		elevations[i] = point.Ele
		if i > 0 {
			prev := r.Coordinates[i-1]
			distances[i] = distances[i-1] + geo.DistanceHaversine(prev.Lat, prev.Lon, point.Lat, point.Lon)
		}
	}
	heights := elevfilter.SmoothElevation(elevations, distances)
	var inputs []SegmentInput
	for i, seg := range segments {
		if seg.FromIdx < 0 || seg.FromIdx >= seg.ToIdx || seg.ToIdx >= len(heights) {
			continue
		}
		if seg.Highway == ferryName {
			continue // No pace of the traveller applies on board.
		}
		distance := distances[seg.ToIdx] - distances[seg.FromIdx]
		if distance <= 0 {
			continue
		}
		scale := 1000 / distance
		inputs = inputs[:0]
		ascent := 0.0
		for j := seg.FromIdx + 1; j <= seg.ToIdx; j++ {
			d := distances[j] - distances[j-1]
			if d <= 0 {
				continue
			}
			change := (heights[j] - heights[j-1]) * scale
			ascent += max(0, change)
			inputs = append(inputs, SegmentInput{DistanceM: d * scale, ElevationGain: max(0, change), ElevationLoss: max(0, -change), SAC: SACScale(seg.SacScale), Surface: Surface(seg.Surface)})
		}
		segments[i].AscentMPerKm = &ascent
		segments[i].WalkingMinPerKm = Estimate(EstimateParams{Segments: inputs}).ToblerTimeMin
	}
	return segments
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

// appendLine adds the line of the next leg and returns where it begins. Legs share
// the point where they meet. When the next one begins a few metres away, the line
// in between leads over no way.
func (r *RouteResult) appendLine(line []LatLonEle) (first int) {
	first = len(r.Coordinates)
	if first > 0 && len(line) > 0 {
		if haversineSum([]LatLonEle{r.Coordinates[first-1], line[0]}) < minPartM {
			first--
			line = line[1:]
		} else {
			r.addNoWay(first - 1)
		}
	}
	r.Coordinates = append(r.Coordinates, line...)
	return first
}

// appendWays adds the ways of a leg whose line begins at the given point.
func (r *RouteResult) appendWays(leg *RouteResult, firstPoint int) {
	if len(leg.Coordinates) == 0 {
		return // Its ways have nothing to refer to.
	}
	for _, idx := range leg.EdgeCoordStart {
		r.EdgeCoordStart = append(r.EdgeCoordStart, idx+firstPoint)
	}
	r.EdgeTags1 = append(r.EdgeTags1, leg.EdgeTags1...)
	r.EdgeTags2 = append(r.EdgeTags2, leg.EdgeTags2...)
}

// addNoWay marks the line from a point on as leading over no way.
func (r *RouteResult) addNoWay(firstPoint int) {
	r.EdgeCoordStart = append(r.EdgeCoordStart, firstPoint)
	r.EdgeTags1 = append(r.EdgeTags1, 0)
	r.EdgeTags2 = append(r.EdgeTags2, 0)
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
		isLastLeg := i == len(legs)-1
		approachFromM := haversineSum(leg.ApproachFrom)
		legM := approachFromM + leg.DistanceM + haversineSum(leg.ApproachTo)

		line, coordsBeforeLine := lineWithInnerApproaches(leg, i == 0, isLastLeg)
		lineStart := result.appendLine(line)
		segOffset := lineStart + coordsBeforeLine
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
			// The stored lengths of ways differ a little from those of the line. The
			// next leg must not begin before the end of this profile or leave a gap.
			legM = legProfile[len(legProfile)-1].DistM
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

		// The approaches between two legs lead over no way.
		if coordsBeforeLine > 0 {
			result.addNoWay(lineStart)
		}
		result.appendWays(leg, segOffset)
		if !isLastLeg && len(leg.ApproachTo) > 1 {
			result.addNoWay(segOffset + len(leg.Coordinates) - 1)
		}

		// Advance distance accumulator at the END of leg processing so that the
		// current leg's profile/segment shifts use the pre-leg cumulative offset.
		mergedDistM += legM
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
