package routing

import (
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// buildElevationProfile iterates edge handles and returns the full-resolution
// elevation profile plus per-edge distance anchors. Both retrackUnified and
// BuildRouteResultFromEdges call this.
//
// Returns:
//   - profile: cumulative-distance-anchored elevation points, RAW resolution
//   - edgeStartDistM: cumulative distance at the START of edge i (before any of its points)
//   - edgeEndDistM:   cumulative distance at the END of edge i (after its last point)
//
// Both anchors are populated for every edge, including DEM-less edges.
// edgeStartDistM[i] / edgeEndDistM[i] feed buildSegmentsUnified for the
// FromDistM / ToDistM segment fields.
func buildElevationProfile(
	reader graphReaderForElev,
	edgeHandles []uint64,
) (profile []ElevationPoint, edgeStartDistM, edgeEndDistM []float64) {
	nEdges := len(edgeHandles)
	edgeStartDistM = make([]float64, nEdges)
	edgeEndDistM = make([]float64, nEdges)

	var distAccum float64

	for i, edgeHandle := range edgeHandles {
		edgeStartDistM[i] = distAccum

		elevs, segDists := reader.EdgeElevProfile(edgeHandle)
		var edgeDistM float64
		if len(elevs) < 2 || len(segDists) < len(elevs)-1 {
			edgeDistM = float64(reader.EdgeDistanceCm(edgeHandle)) / 100.0
		}

		// No DEM data: still advance the distance axis.
		if len(elevs) == 0 {
			distAccum += edgeDistM
			edgeEndDistM[i] = distAccum
			continue
		}
		// A single-point profile has no segment distances.
		if len(elevs) == 1 {
			if i == 0 {
				profile = append(profile, ElevationPoint{
					DistM: distAccum,
					EleM:  new(float64(elevs[0]) / 10.0),
				})
			}
			distAccum += edgeDistM
			edgeEndDistM[i] = distAccum
			continue
		}
		// Multiple elevations require a distance for each segment.
		if segDists == nil || len(segDists) < len(elevs)-1 {
			slog.Warn("buildElevationProfile: nil/short segDists with elevs>1",
				"edgeHandle", edgeHandle, "nElevs", len(elevs))
			distAccum += edgeDistM
			edgeEndDistM[i] = distAccum
			continue
		}

		// First point of edge:
		//   i==0 → emit (route start)
		//   i>0  → suppress (Junction-Dedup with previous edge's last point)
		if i == 0 {
			profile = append(profile, ElevationPoint{
				DistM: distAccum,
				EleM:  new(float64(elevs[0]) / 10.0),
			})
		}
		// All subsequent points: emit. Distance ALWAYS accumulates including
		// segDists[0] for follow-edges (the dropped junction-point's outgoing
		// segment still belongs to the route distance).
		for k := 1; k < len(elevs); k++ {
			distAccum += float64(segDists[k-1]) / 100.0
			profile = append(profile, ElevationPoint{
				DistM: distAccum,
				EleM:  new(float64(elevs[k]) / 10.0),
			})
		}
		edgeEndDistM[i] = distAccum
	}
	return profile, edgeStartDistM, edgeEndDistM
}

// climbOf adds up the ascent and descent between samples with an elevation.
func climbOf(profile []ElevationPoint) (ascentM, descentM float64) {
	for i := 1; i < len(profile); i++ {
		if profile[i].EleM == nil || profile[i-1].EleM == nil {
			continue
		}
		if diff := *profile[i].EleM - *profile[i-1].EleM; diff > 0 {
			ascentM += diff
		} else {
			descentM -= diff
		}
	}
	return ascentM, descentM
}

// InterpolateProfileEleAt returns the linearly interpolated elevation at a
// cumulative route distance. Queries outside the profile clamp to a boundary.
// Empty profiles and interpolation brackets containing missing elevations
// return zero.
func InterpolateProfileEleAt(profile []ElevationPoint, distM float64) float64 {
	ele, _ := SampleProfileAt(profile, distM)
	return ele
}

// SampleProfileAt returns both elevation and availability from the same
// interpolation bracket. A genuine zero elevation remains valid.
func SampleProfileAt(profile []ElevationPoint, distM float64) (float64, bool) {
	if len(profile) == 0 {
		return 0, false
	}
	if distM <= profile[0].DistM {
		if profile[0].EleM == nil {
			return 0, false
		}
		return *profile[0].EleM, true
	}
	last := len(profile) - 1
	if distM >= profile[last].DistM {
		if profile[last].EleM == nil {
			return 0, false
		}
		return *profile[last].EleM, true
	}
	// Binary search: find largest lo with profile[lo].DistM <= distM
	lo, hi := 0, last
	for lo < hi-1 {
		mid := (lo + hi) / 2
		if profile[mid].DistM <= distM {
			lo = mid
		} else {
			hi = mid
		}
	}
	if profile[lo].EleM == nil {
		return 0, false
	}
	d0, e0 := profile[lo].DistM, *profile[lo].EleM
	if distM == d0 {
		return e0, true
	}
	if profile[lo+1].EleM == nil {
		return 0, false
	}
	d1, e1 := profile[lo+1].DistM, *profile[lo+1].EleM
	span := d1 - d0
	if span <= 0 {
		// Defensive: equal/non-monotonic adjacent samples → no interpolation,
		// pick the lower-anchor's elevation (consistent with clamp semantics).
		return e0, true
	}
	t := (distM - d0) / span
	return e0*(1-t) + e1*t, true
}

// applyProfileToCoords updates inline elevations against cumulative Haversine
// distance. Geometry simplification can make this axis differ slightly from
// the raw edge-distance axis of the profile. Empty inputs are left unchanged.
func applyProfileToCoords(coords []LatLonEle, profile []ElevationPoint) {
	if len(profile) == 0 || len(coords) == 0 {
		return
	}
	var distAccum float64
	for i := range coords {
		if i > 0 {
			distAccum += geo.DistanceHaversine(
				coords[i-1].Lat, coords[i-1].Lon,
				coords[i].Lat, coords[i].Lon,
			)
		}
		ele, valid := SampleProfileAt(profile, distAccum)
		coords[i].Ele = ele
		coords[i].EleValid = valid
	}
}

// graphReaderForElev is the minimal subset of graph-reader methods needed
// here. Defined locally so tests can supply a small fake without satisfying
// the full GraphReader interface.
type graphReaderForElev interface {
	EdgeElevProfile(handle uint64) ([]int32, []uint16) // decimeters, cm
	EdgeDistanceCm(handle uint64) uint32               // cm
}
