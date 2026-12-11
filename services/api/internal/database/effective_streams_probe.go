package database

import (
	"context"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// EffectiveStreamProbe is one derived load of an activity, measured: what
// the effective stream layer would serve for the given sources, for the
// calibration command's consistency report.
type EffectiveStreamProbe struct {
	// Rows is the number of stream rows inside the window (the derived
	// load); OutsideWindow the number of stored rows outside it.
	Rows, OutsideWindow int
	// Applied reports that derived values replace the stored ones; Stale
	// is the layer's stale flag (EffectiveStreamMeta.Stale).
	Applied, Stale bool
	// LastCumulativeM is the derived cumulative distance of the last row
	// and MaxSpeedMS the maximum derived per-point speed; nil when no
	// distance was derived.
	LastCumulativeM, MaxSpeedMS *float64
	// Load is the time of the windowed stream query including the scan,
	// Derive the time of the derivation including the pause query.
	Load, Derive time.Duration
}

// ProbeEffectiveStream loads and derives the window of one activity the way
// GetEffectiveStreamPointsFor does, for the sources given instead of the
// stored decision: distance is the effective distance source with its
// applied value appliedM, elevationDEM marks elevation-model altitude, and
// the decision counts as one of the current algorithm version. It reads
// only, so a READ ONLY transaction works.
func ProbeEffectiveStream(ctx context.Context, q Querier, activityID string, distance valuecheck.Source, appliedM *float64, elevationDEM bool) (EffectiveStreamProbe, error) {
	var out EffectiveStreamProbe
	src, err := probeStreamSources(ctx, q, activityID, distance, appliedM, elevationDEM)
	if err != nil {
		return out, err
	}
	if err := q.QueryRow(ctx, `
		SELECT count(*) FROM activity_streams
		WHERE activity_id = $1 AND (time < $2 OR ($3::timestamptz IS NOT NULL AND time > $3))`,
		activityID, src.StartedAt, src.EndedAt).Scan(&out.OutsideWindow); err != nil {
		return out, fmt.Errorf("probe rows outside the window: %w", err)
	}
	if !src.Derives() {
		return out, nil
	}

	t0 := time.Now()
	rows, err := queryEffectiveWindow(ctx, q, effectiveFullSQL, src)
	if err != nil {
		return out, fmt.Errorf("probe effective stream: %w", err)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	for rows.Next() {
		var s model.StreamPoint
		if err := rows.Scan(streamPointScanDest(&s)...); err != nil {
			rows.Close()
			return out, fmt.Errorf("probe scan effective stream point: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		pts = append(pts, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("probe effective stream: %w", err)
	}
	out.Load = time.Since(t0)
	out.Rows = len(pts)

	t1 := time.Now()
	d, err := deriveEffectiveWindow(ctx, q, src, pts, true)
	if err != nil {
		return out, err
	}
	d.applyToPoints(pts)
	out.Derive = time.Since(t1)
	out.Applied, out.Stale = d.apply, d.stale
	if d.apply && d.points.CumulativeM != nil && len(pts) > 0 {
		out.LastCumulativeM = new(*pts[len(pts)-1].DistanceM)
		for i := range pts {
			if v := pts[i].SpeedMS; v != nil && (out.MaxSpeedMS == nil || *v > *out.MaxSpeedMS) {
				out.MaxSpeedMS = new(*v)
			}
		}
	}
	return out, nil
}

// probeStreamSources returns the effective stream sources of one activity
// for the given distance source, applied value and elevation-model flag,
// as a decision of the current algorithm version.
func probeStreamSources(ctx context.Context, q Querier, activityID string, distance valuecheck.Source, appliedM *float64, elevationDEM bool) (model.EffectiveStreamSources, error) {
	src := model.EffectiveStreamSources{
		ActivityID:       activityID,
		DistanceSource:   string(distance),
		DistanceAppliedM: appliedM,
		AlgorithmVersion: valuecheck.AlgorithmVersion,
		ElevationDEM:     elevationDEM,
	}
	var pointCount *int
	if err := q.QueryRow(ctx, `
		SELECT a.started_at, a.ended_at, t.point_count
		FROM activities a
		LEFT JOIN activity_tracks t ON t.activity_id = a.id
		WHERE a.id = $1`, activityID).Scan(&src.StartedAt, &src.EndedAt, &pointCount); err != nil {
		return src, fmt.Errorf("probe effective stream sources: %w", err)
	}
	windowS := int64(-1)
	if src.EndedAt != nil {
		windowS = max(0, int64(src.EndedAt.Sub(src.StartedAt)/time.Second))
	}
	pc := 0
	if pointCount != nil {
		pc = *pointCount
	}
	src.PointCountHint = streamCapacityHint(pc, windowS)
	return src, nil
}
