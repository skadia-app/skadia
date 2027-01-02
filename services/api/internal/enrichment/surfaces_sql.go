package enrichment

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/edgetags"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// TrackResampleSpacingM is the uniform point spacing used when resampling tracks
// for surface/highway enrichment. Exported so the handler can include it in the
// API response; the frontend uses it for stream-index mapping.
const TrackResampleSpacingM = 10.0

const (
	surfaceMatchToleranceM = 25.0                  // max distance GPS point → nearest way
	surfaceResampleM       = TrackResampleSpacingM // resample track to uniform point spacing
	surfaceBBoxExpand      = 0.0006                // ST_Expand in degrees (~28m lon at 65°, ~67m lat)
	surfaceModeWindowSize  = 5                     // sliding window for mode filter (5 points = 50m)
)

type matchedPoint struct {
	Idx          int
	Lat, Lon     float64
	Surface      *string
	Highway      *string
	OsmID        *int64
	DistM        *float64
	SurfaceClass string
	HighwayClass string
}

// onWay reports whether the way found for the point lies within the match
// tolerance.
func (p matchedPoint) onWay() bool {
	return p.DistM != nil && *p.DistM <= surfaceMatchToleranceM
}

// classify sets the surface and the way-type class of a point from its way
// match: "offroad" for both when no way lies within the tolerance, else the
// tags of the way, "unknown" where it has none.
func (p *matchedPoint) classify() {
	if !p.onWay() {
		p.SurfaceClass, p.HighwayClass = "offroad", "offroad"
		return
	}
	p.SurfaceClass, p.HighwayClass = "unknown", "unknown"
	if p.Surface != nil {
		p.SurfaceClass = *p.Surface
	}
	if p.Highway != nil {
		p.HighwayClass = *p.Highway
	}
}

type SurfaceBreakdown struct {
	Type       string                `json:"type"`
	LengthM    float64               `json:"length_m"`
	Percentage float64               `json:"percentage"`
	Ranges     []edgetags.CoordRange `json:"-"` // not serialised; used internally for persistence
}

// fallbackRoutePointsCTE is the common table expression route_pts of the SQL
// fallback: the points of the stored track of activity $1, simplified and cut
// into pieces of at most $2 metres. Every query of the fallback reads its
// points from here, so that they all evaluate the same ones.
const fallbackRoutePointsCTE = `route_pts AS (
		    SELECT (dp).path[1] AS idx, (dp).geom AS pt
		    FROM (
		        SELECT ST_DumpPoints(
		            ST_Segmentize(ST_Simplify(track_full, 0.00005)::geography, $2)::geometry
		        ) AS dp
		        FROM activity_tracks WHERE activity_id = $1
		    ) sub
		)`

// matchTrackPointsSQLTx returns the points the SQL fallback evaluates: the
// stored track, simplified and cut into pieces of at most surfaceResampleM,
// each point with its position, the way nearest to it in the plane and the
// distance to that way. The points are classified but not smoothed.
func matchTrackPointsSQLTx(ctx context.Context, tx pgx.Tx, activityID string) ([]matchedPoint, error) {
	rows, err := tx.Query(ctx, `
		WITH `+fallbackRoutePointsCTE+`,
		matched AS (
		    SELECT rp.idx, ST_Y(rp.pt) AS lat, ST_X(rp.pt) AS lon, w.surface, w.highway, w.osm_id,
		           ST_Distance(rp.pt::geography, w.geom::geography) AS dist_m
		    FROM route_pts rp
		    LEFT JOIN LATERAL (
		        SELECT w.surface, w.highway, w.osm_id, w.geom
		        FROM osm_ways w
		        WHERE w.geom && ST_Expand(rp.pt, $3) AND NOT `+osmtables.SquareOutline+`
		        ORDER BY w.geom <-> rp.pt
		        LIMIT 1
		    ) w ON true
		)
		SELECT idx, lat, lon, surface, highway, osm_id, dist_m FROM matched ORDER BY idx
	`, activityID, surfaceResampleM, surfaceBBoxExpand)
	if err != nil {
		return nil, fmt.Errorf("surfaces_sql: query: %w", err)
	}
	defer rows.Close()

	var points []matchedPoint
	for rows.Next() {
		var p matchedPoint
		if err := rows.Scan(&p.Idx, &p.Lat, &p.Lon, &p.Surface, &p.Highway, &p.OsmID, &p.DistM); err != nil {
			return nil, fmt.Errorf("surfaces_sql: scan: %w", err)
		}

		p.classify()
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("surfaces_sql: rows iteration: %w", err)
	}
	return points, nil
}

// surfaceBreakdownsOfMatchedPoints returns the surface and the way-type
// breakdown of the points of the SQL fallback. points stays as it is.
func surfaceBreakdownsOfMatchedPoints(points []matchedPoint) (surfaces, highways []SurfaceBreakdown) {
	if len(points) == 0 {
		return nil, nil
	}

	// Smooth per-point classifications with a sliding-window majority vote.
	points = modeFilter(points)

	// Aggregate into surface and highway breakdowns.
	// SQL path: ranges are not available (no resampled-point index alignment), so withRanges=false.
	surfaceBreakdowns := aggregateByField(points, func(p matchedPoint) string { return p.SurfaceClass }, false)
	highwayBreakdowns := aggregateByField(points, func(p matchedPoint) string { return p.HighwayClass }, false)

	return surfaceBreakdowns, highwayBreakdowns
}

// modeFilter applies a sliding-window majority vote of size surfaceModeWindowSize
// over the OsmID field. For each point, if more than half the window points
// share a single OsmID different from the current point's OsmID, the current
// point adopts the classification of the majority OsmID representative.
// Offroad points (nil OsmID) are left unchanged.
func modeFilter(points []matchedPoint) []matchedPoint {
	result := make([]matchedPoint, len(points))
	copy(result, points)

	half := surfaceModeWindowSize / 2

	for i := range points {
		// Offroad points are not candidates for reassignment.
		if points[i].OsmID == nil {
			continue
		}

		// Determine window bounds.
		lo := max(0, i-surfaceModeWindowSize/2)
		hi := min(len(points), i+surfaceModeWindowSize/2+1)

		// Count OsmID occurrences in the original window (skip nil OsmIDs).
		counts := make(map[int64]int)
		firstIdx := make(map[int64]int) // index of first occurrence for representative lookup
		for j := lo; j < hi; j++ {
			if points[j].OsmID == nil {
				continue
			}
			id := *points[j].OsmID
			counts[id]++
			if _, seen := firstIdx[id]; !seen {
				firstIdx[id] = j
			}
		}

		// Find the majority OsmID (strictly more than half).
		var majorityID int64
		majorityCount := 0
		for id, cnt := range counts {
			if cnt > majorityCount {
				majorityCount = cnt
				majorityID = id
			}
		}

		if majorityCount > half && majorityID != *points[i].OsmID {
			// Adopt classification from the representative of the majority OsmID.
			rep := points[firstIdx[majorityID]]
			result[i].OsmID = rep.OsmID
			result[i].Surface = rep.Surface
			result[i].Highway = rep.Highway
			result[i].DistM = rep.DistM
			result[i].SurfaceClass = rep.SurfaceClass
			result[i].HighwayClass = rep.HighwayClass
		}
	}

	return result
}

// aggregateByField accumulates length (each point = surfaceResampleM metres)
// per unique value returned by fieldFn, computes percentages, and returns
// the results sorted descending by LengthM.
// Pass withRanges=true to also compute CoordRange slices per type; withRanges=false
// leaves Ranges nil (used for the SQL fallback path where full range data is unavailable).
func aggregateByField(points []matchedPoint, fieldFn func(matchedPoint) string, withRanges bool) []SurfaceBreakdown {
	totals := make(map[string]float64)
	for _, p := range points {
		totals[fieldFn(p)] += surfaceResampleM
	}

	totalAll := float64(len(points)) * surfaceResampleM

	var typeRanges map[string][]edgetags.CoordRange
	if withRanges && len(points) > 0 {
		labels := make([]string, len(points))
		for i, p := range points {
			labels[i] = fieldFn(p)
		}
		typeRanges = edgetags.ComputeTypeRangesFromLabels(labels)
	}

	breakdowns := make([]SurfaceBreakdown, 0, len(totals))
	for typ, lengthM := range totals {
		pct := 0.0
		if totalAll > 0 {
			pct = lengthM / totalAll * 100.0
		}
		bd := SurfaceBreakdown{
			Type:       typ,
			LengthM:    lengthM,
			Percentage: pct,
		}
		if typeRanges != nil {
			bd.Ranges = typeRanges[typ]
		}
		breakdowns = append(breakdowns, bd)
	}

	slices.SortFunc(breakdowns, func(a, b SurfaceBreakdown) int {
		if b.LengthM > a.LengthM {
			return 1
		}
		if b.LengthM < a.LengthM {
			return -1
		}
		return 0
	})

	return breakdowns
}
