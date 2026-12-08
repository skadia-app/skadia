package database

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ElevationPoint represents a single point in an elevation profile.
type ElevationPoint struct {
	Fraction  float64  `json:"fraction"`
	Elevation *float64 `json:"elevation"` // nil when no DEM coverage
	Lat       float64  `json:"lat"`
	Lng       float64  `json:"lng"`
}

// GetElevation queries DEM elevation for a list of [lng, lat] points using the
// dem.get_elevation() PostgreSQL function from Migration 000130.
// Returns the elevations in the same order as the input points, along with the
// data source identifier of the best-resolution DEM raster tile.
// Uses a single batch query via unnest to avoid N+1 roundtrips.
func (db *DB) GetElevation(ctx context.Context, points [][2]float64) ([]float64, string, error) {
	if len(points) == 0 {
		return nil, "none", nil
	}

	// Detect best available DEM source with a single query.
	var source string
	err := db.Pool.QueryRow(ctx, `
		SELECT CASE
			WHEN EXISTS (SELECT 1 FROM dem.raster_tiles WHERE source LIKE 'lidar_%') THEN 'lidar'
			WHEN EXISTS (SELECT 1 FROM dem.raster_tiles WHERE source = 'eea10') THEN 'eea10'
			WHEN EXISTS (SELECT 1 FROM dem.raster_tiles LIMIT 1) THEN
				(SELECT source FROM dem.raster_tiles ORDER BY resolution_m ASC LIMIT 1)
			ELSE 'none'
		END
	`).Scan(&source)
	if err != nil || source == "none" {
		return make([]float64, len(points)), "none", err
	}

	// Build parallel arrays for the batch query. Input points are [lng, lat].
	lngs := make([]float64, len(points))
	lats := make([]float64, len(points))
	for i, p := range points {
		lngs[i] = p[0]
		lats[i] = p[1]
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT COALESCE(dem.get_elevation(ST_SetSRID(ST_MakePoint(lng, lat), 4326)), 0)
		FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS t(lng, lat, ord)
		ORDER BY ord
	`, lngs, lats)
	if err != nil {
		return nil, source, fmt.Errorf("batch elevation query: %w", err)
	}
	defer rows.Close()

	elevations := make([]float64, 0, len(points))
	for rows.Next() {
		var elev float64
		if err := rows.Scan(&elev); err != nil {
			return nil, source, fmt.Errorf("scan elevation: %w", err)
		}
		elevations = append(elevations, elev)
	}
	if err := rows.Err(); err != nil {
		return nil, source, fmt.Errorf("batch elevation rows: %w", err)
	}
	return elevations, source, nil
}

// GetElevationProfile samples elevation along a GeoJSON geometry using the
// dem.get_elevation_profile() set-returning PostgreSQL function from Migration 000130.
// geojson must be a valid GeoJSON geometry string (LineString / MultiLineString).
// numPoints controls the sampling density (default 100 if <= 0).
func (db *DB) GetElevationProfile(ctx context.Context, geojson string, numPoints int) ([]ElevationPoint, error) {
	if numPoints <= 0 {
		numPoints = 100
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT fraction, elevation, ST_X(point), ST_Y(point)
		FROM dem.get_elevation_profile(ST_GeomFromGeoJSON($1), $2)
	`, geojson, numPoints)
	if err != nil {
		return nil, fmt.Errorf("get elevation profile: %w", err)
	}
	defer rows.Close()

	var profile []ElevationPoint
	for rows.Next() {
		var p ElevationPoint
		if err := rows.Scan(&p.Fraction, &p.Elevation, &p.Lng, &p.Lat); err != nil {
			return nil, fmt.Errorf("scan elevation profile row: %w", err)
		}
		profile = append(profile, p)
	}
	// E15: always check rows.Err() after iteration.
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate elevation profile rows: %w", err)
	}
	return profile, nil
}

// demCorrectionThresholdM is the maximum allowed deviation between device altitude
// and DEM value before the DEM value is rejected (device barometry is more precise
// for large local pressure deviations).
const demCorrectionThresholdM = 50.0

// DEMRewritePolicy is the one place that says how the elevation model
// replaces stored altitude.
type DEMRewritePolicy struct {
	// MaxDeviationM rejects a model value further than this from the
	// stored altitude (0 = no limit). Until the user decides otherwise it
	// is demCorrectionThresholdM, the rule the DEM correction always had.
	MaxDeviationM float64
	// ClearUnpositioned sets the altitude of rows without a position to
	// NULL when the rewrite corrected at least one point: the model cannot
	// sample them, so their recorded altitude would mix with model altitude.
	ClearUnpositioned bool
}

// selectedDEMPolicy is the policy of the selectable dem source. Replacing
// every covered point regardless of its deviation is MaxDeviationM: 0.
var selectedDEMPolicy = DEMRewritePolicy{MaxDeviationM: demCorrectionThresholdM, ClearUnpositioned: true}

// SelectedDEMPolicy returns the rewrite policy of the selectable dem source
// for callers outside this package.
func SelectedDEMPolicy() DEMRewritePolicy { return selectedDEMPolicy }

// DEMRewriteStats counts what one DEM rewrite did.
type DEMRewriteStats struct {
	GPSPoints    int    // stream rows with lat and lng
	Corrected    int    // altitude replaced by the elevation model
	Uncovered    int    // GPS rows without a usable model value (no tile, NODATA)
	Rejected     int    // model value deviates more than policy.MaxDeviationM
	Unpositioned int    // rows without a position whose altitude was cleared
	Source       string // source of the last correction, "none" without one
}

// CorrectActivityElevationFromDEM queries PostGIS DEM elevations for all GPS-bearing
// stream points of an activity, writes the corrected altitudes back and makes
// the elevation from the corrected altitude the effective elevation: the
// user's elevation decision becomes dem (ApplyActivityTotalsTx), which also
// writes the elevation_source mirror. Reading, correcting, writing and the
// decision run in one transaction under the activity's stream lock
// (concurrent locked stream writers are neither overwritten nor duplicated);
// when the decision is refused (ErrValueSourceUnavailable: the check offers
// no elevation from the corrected altitude) nothing is stored. Only altitude
// values change in the stream (selectedDEMPolicy); every other stream column
// and developer_fields are written back as read. Nothing is written when no
// point was corrected.
//
// Returns the number of stream points whose altitude was corrected and the DEM source
// identifier of the last successfully queried raster tile.
func (db *DB) CorrectActivityElevationFromDEM(ctx context.Context, activityID string) (corrected int, source string, err error) {
	var ch TotalsChange
	err = db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		ch = TotalsChange{}
		stats, err := db.correctStreamsFromDEMTx(ctx, tx, activityID)
		corrected, source = stats.Corrected, stats.Source
		if err != nil || stats.Corrected == 0 {
			return err
		}
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{
			UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM},
			DEMStream:    DEMStreamApplied,
		})
		return err
	})
	if err != nil {
		return 0, "none", fmt.Errorf("DEM elevation correction: %w", err)
	}
	if err := db.AfterTotalsChange(ctx, ch); err != nil {
		return corrected, source, fmt.Errorf("DEM elevation correction: %w", err)
	}
	return corrected, source, nil
}

// correctStreamsFromDEMTx reads the activity's stream points in tx, applies
// the DEM correction with selectedDEMPolicy and writes them back when a
// point was corrected. The caller holds the activity's stream lock in tx.
// The returned statistics are zero (Source "none") when nothing was written.
func (db *DB) correctStreamsFromDEMTx(ctx context.Context, tx pgx.Tx, activityID string) (DEMRewriteStats, error) {
	none := DEMRewriteStats{Source: "none"}
	streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return none, err
	}
	if len(streams) == 0 {
		return none, nil
	}
	stats, err := applyDEMCorrection(ctx, tx, streams, selectedDEMPolicy)
	if err != nil {
		return none, err
	}
	if stats.Corrected == 0 {
		return stats, nil
	}
	if err := db.ReplaceStreamsTx(ctx, tx, activityID, streams); err != nil {
		return none, err
	}
	return stats, nil
}

// applyDEMCorrection replaces the altitude of GPS-bearing stream points with
// the DEM elevation (dem.get_elevation) where the model has a value and the
// deviation from the recorded altitude stays within policy.MaxDeviationM.
// When at least one point was corrected and policy.ClearUnpositioned is set,
// the altitude of rows without a position is cleared. The rows without a
// position stay untouched when nothing was corrected, so a caller that
// writes streams regardless of the result keeps the recorded altitude.
func applyDEMCorrection(ctx context.Context, q Querier, streams []model.StreamPoint, policy DEMRewritePolicy) (DEMRewriteStats, error) {
	stats := DEMRewriteStats{Source: "none"}

	// Collect GPS-bearing points and their indices for a single batch DEM query.
	type gpsIdx struct {
		streamIdx int
		lat, lng  float64
	}
	gpsPoints := make([]gpsIdx, 0, len(streams))
	for i := range streams {
		if streams[i].Lat == nil || streams[i].Lng == nil {
			continue
		}
		gpsPoints = append(gpsPoints, gpsIdx{streamIdx: i, lat: *streams[i].Lat, lng: *streams[i].Lng})
	}
	stats.GPSPoints = len(gpsPoints)
	if len(gpsPoints) == 0 {
		return stats, nil
	}

	// Build parallel arrays for unnest batch query.
	lats := make([]float64, len(gpsPoints))
	lngs := make([]float64, len(gpsPoints))
	for i, p := range gpsPoints {
		lats[i] = p.lat
		lngs[i] = p.lng
	}

	rows, err := q.Query(ctx, `
		SELECT
			COALESCE(dem.get_elevation(ST_SetSRID(ST_MakePoint(lng, lat), 4326)), -9999),
			COALESCE((
				SELECT source FROM dem.raster_tiles
				WHERE ST_Intersects(rast, ST_SetSRID(ST_MakePoint(lng, lat), 4326))
				ORDER BY resolution_m ASC LIMIT 1
			), 'none')
		FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS t(lng, lat, ord)
		ORDER BY ord
	`, lngs, lats)
	if err != nil {
		return DEMRewriteStats{Source: "none"}, fmt.Errorf("batch DEM correction query: %w", err)
	}
	defer rows.Close()

	idx := 0
	for rows.Next() {
		var demElev float64
		var src string
		if err := rows.Scan(&demElev, &src); err != nil {
			return DEMRewriteStats{Source: "none"}, fmt.Errorf("scan DEM correction row: %w", err)
		}
		si := gpsPoints[idx].streamIdx
		idx++

		// Skip points with no DEM coverage (sentinel value).
		if demElev == -9999 || src == "none" {
			stats.Uncovered++
			continue
		}

		// Reject correction when deviation exceeds the policy limit (barometer may be more precise).
		if policy.MaxDeviationM > 0 && streams[si].AltitudeM != nil &&
			math.Abs(demElev-*streams[si].AltitudeM) > policy.MaxDeviationM {
			stats.Rejected++
			continue
		}

		v := demElev
		streams[si].AltitudeM = &v
		stats.Source = src
		stats.Corrected++
	}
	if err := rows.Err(); err != nil {
		return DEMRewriteStats{Source: "none"}, fmt.Errorf("batch DEM correction rows: %w", err)
	}

	if policy.ClearUnpositioned && stats.Corrected > 0 {
		for i := range streams {
			if (streams[i].Lat == nil || streams[i].Lng == nil) && streams[i].AltitudeM != nil {
				streams[i].AltitudeM = nil
				stats.Unpositioned++
			}
		}
	}
	return stats, nil
}

// demUsableSources are the tile sources dem.get_elevation samples, in its
// order. They mirror the current definition of the function in
// migrate/migrations/000157_routing_enrichment_columns.up.sql:28–58; a
// pattern with % is matched with LIKE, any other with =.
// TestDEMUsableSourcesMatchGetElevation fails when the function changes.
var demUsableSources = []string{"lidar_%", "eea10", "glo30"}

// demUsableSourcesSQL returns the SQL condition on the column source that
// selects the tiles dem.get_elevation samples.
func demUsableSourcesSQL() string {
	parts := make([]string, 0, len(demUsableSources))
	for _, s := range demUsableSources {
		op := "="
		if strings.Contains(s, "%") {
			op = "LIKE"
		}
		parts = append(parts, "source "+op+" '"+s+"'")
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// DEM coverage states of DEMCoverage.Status.
const (
	DEMCoverageComplete = "complete"
	DEMCoveragePartial  = "partial"
	DEMCoverageNone     = "none"
	DEMCoverageNoGPS    = "no_gps"
)

// demCoverageSpacingM is the minimum distance between two points the
// coverage check tests.
const demCoverageSpacingM = 100.0

// DEMCoverage is how much of an activity's DEM rewrite point set the
// elevation model has values for.
type DEMCoverage struct {
	Status string  // "complete", "partial", "none", "no_gps"
	Pct    float64 // covered share of the tested points, 0–100, one decimal
	Tested int     // points tested (after sampling)
	Points int     // GPS rows of the stored stream
}

// demCoveragePoint is one stored stream position.
type demCoveragePoint struct {
	lat, lng float64
}

// sampleDEMCoveragePoints keeps the first and the last point and every
// point at least demCoverageSpacingM (haversine) from the last kept one. pts
// is in stream order.
//
// Most points of a recording lie a few meters from the last kept one. They
// are dropped without the haversine formula when the length of a path from
// the last kept point to them — along the meridian, then along the parallel
// nearer the equator — is shorter than the spacing: that path is never
// shorter than the great-circle distance, so the result equals testing
// every point with geo.DistanceHaversine.
func sampleDEMCoveragePoints(pts []demCoveragePoint) []demCoveragePoint {
	if len(pts) <= 2 {
		return slices.Clone(pts)
	}
	const radPerDeg = math.Pi / 180
	// Margin for rounding: the bound only skips points clearly below the spacing.
	const skipBelowM = demCoverageSpacingM * 0.999
	kept := []demCoveragePoint{pts[0]}
	last := pts[0]
	lastCos := math.Cos(last.lat * radPerDeg)
	for _, p := range pts[1 : len(pts)-1] {
		pCos := math.Cos(p.lat * radPerDeg)
		bound := orb.EarthRadius * radPerDeg * (math.Abs(p.lat-last.lat) + max(lastCos, pCos)*math.Abs(p.lng-last.lng))
		if bound < skipBelowM {
			continue
		}
		if geo.DistanceHaversine(last.lat, last.lng, p.lat, p.lng) >= demCoverageSpacingM {
			kept = append(kept, p)
			last, lastCos = p, pCos
		}
	}
	return append(kept, pts[len(pts)-1])
}

// DEMCoverage tests whether the positions of the activity's stored stream
// lie in the footprint of a tile the elevation model samples
// (demUsableSources): every stored row with lat and lng, inside or outside
// the activity window, because the DEM rewrite rewrites all of them. The
// positions are sampled to one per demCoverageSpacingM plus the first and
// last (sampleDEMCoveragePoints). The test is the tile footprint, not the
// sampled value: a NODATA hole inside a usable tile counts as covered,
// while the rewrite leaves such a point uncovered (DEMRewriteStats). Pct is
// rounded to one decimal; a partial result stays within 0.1–99.9 so it
// never reads as none or complete.
func (db *DB) DEMCoverage(ctx context.Context, q Querier, activityID string) (DEMCoverage, error) {
	rows, err := q.Query(ctx, `
		SELECT lat, lng FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL
		ORDER BY time`, activityID)
	if err != nil {
		return DEMCoverage{}, fmt.Errorf("load DEM coverage points: %w", err)
	}
	var pts []demCoveragePoint
	for rows.Next() {
		var p demCoveragePoint
		if err := rows.Scan(&p.lat, &p.lng); err != nil {
			rows.Close()
			return DEMCoverage{}, fmt.Errorf("scan DEM coverage point: %w", err)
		}
		pts = append(pts, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return DEMCoverage{}, fmt.Errorf("load DEM coverage points: %w", err)
	}
	if len(pts) == 0 {
		return DEMCoverage{Status: DEMCoverageNoGPS}, nil
	}

	sample := sampleDEMCoveragePoints(pts)
	covered, err := countDEMFootprintCovered(ctx, q, sample)
	if err != nil {
		return DEMCoverage{}, err
	}
	return demCoverageResult(covered, len(sample), len(pts)), nil
}

// demCoverageChunk is the number of consecutive sample points whose
// envelope one index probe looks up.
const demCoverageChunk = 32

// demTileBox is the footprint of a tile without skew (every tile the
// import writes): its bounding box.
type demTileBox struct {
	chunk                  int
	minX, minY, maxX, maxY float64
}

// countDEMFootprintCovered counts the points that lie in the footprint of a
// usable tile. One query looks up, through idx_dem_raster_geom, the tiles
// whose footprint touches the envelope of each run of demCoverageChunk
// consecutive points; the points are then tested against the boxes of
// their run in Go. A probe per point, or the sampled value per point
// (dem.get_elevation), reads candidate tiles once per point and misses the
// time budget of the detail read path on long recordings. The point test
// is inclusive like ST_Intersects; for a skewed tile it would count the
// corners of its bounding box as covered.
func countDEMFootprintCovered(ctx context.Context, q Querier, pts []demCoveragePoint) (int, error) {
	if len(pts) == 0 {
		return 0, nil
	}
	nChunks := (len(pts) + demCoverageChunk - 1) / demCoverageChunk
	minX := make([]float64, nChunks)
	minY := make([]float64, nChunks)
	maxX := make([]float64, nChunks)
	maxY := make([]float64, nChunks)
	for c := range nChunks {
		run := pts[c*demCoverageChunk : min(len(pts), (c+1)*demCoverageChunk)]
		minX[c], maxX[c], minY[c], maxY[c] = run[0].lng, run[0].lng, run[0].lat, run[0].lat
		for _, p := range run[1:] {
			minX[c], maxX[c] = math.Min(minX[c], p.lng), math.Max(maxX[c], p.lng)
			minY[c], maxY[c] = math.Min(minY[c], p.lat), math.Max(maxY[c], p.lat)
		}
	}
	rows, err := q.Query(ctx, `
		SELECT e.i - 1, ST_XMin(t.b), ST_YMin(t.b), ST_XMax(t.b), ST_YMax(t.b)
		FROM unnest($1::float8[], $2::float8[], $3::float8[], $4::float8[]) WITH ORDINALITY AS e(x0, y0, x1, y1, i)
		CROSS JOIN LATERAL (
			SELECT ST_ConvexHull(rast)::box2d AS b FROM dem.raster_tiles
			WHERE ST_ConvexHull(rast) && ST_MakeEnvelope(e.x0, e.y0, e.x1, e.y1, 4326)
			AND `+demUsableSourcesSQL()+`
		) t`, minX, minY, maxX, maxY)
	if err != nil {
		return 0, fmt.Errorf("test DEM coverage: %w", err)
	}
	boxes := make([][]demTileBox, nChunks)
	for rows.Next() {
		var b demTileBox
		if err := rows.Scan(&b.chunk, &b.minX, &b.minY, &b.maxX, &b.maxY); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan DEM coverage tile: %w", err)
		}
		boxes[b.chunk] = append(boxes[b.chunk], b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("test DEM coverage: %w", err)
	}
	covered := 0
	for i, p := range pts {
		for _, b := range boxes[i/demCoverageChunk] {
			if p.lng >= b.minX && p.lng <= b.maxX && p.lat >= b.minY && p.lat <= b.maxY {
				covered++
				break
			}
		}
	}
	return covered, nil
}

// demCoverageResult classifies covered of tested sample points.
func demCoverageResult(covered, tested, points int) DEMCoverage {
	c := DEMCoverage{Tested: tested, Points: points}
	switch {
	case tested == 0:
		c.Status = DEMCoverageNoGPS
	case covered >= tested:
		c.Status, c.Pct = DEMCoverageComplete, 100
	case covered <= 0:
		c.Status, c.Pct = DEMCoverageNone, 0
	default:
		pct := math.Round(float64(covered)*1000/float64(tested)) / 10
		c.Status, c.Pct = DEMCoveragePartial, math.Min(99.9, math.Max(0.1, pct))
	}
	return c
}

// DEMTileFingerprint identifies the current set of usable elevation tiles
// as "<count>:<max rid>". A coverage result is stale when the fingerprint
// it was computed under differs from the current one.
func DEMTileFingerprint(ctx context.Context, q Querier) (string, error) {
	var n, maxRID int64
	if err := q.QueryRow(ctx, `
		SELECT count(*), COALESCE(max(rid), 0) FROM dem.raster_tiles
		WHERE `+demUsableSourcesSQL()).Scan(&n, &maxRID); err != nil {
		return "", fmt.Errorf("DEM tile fingerprint: %w", err)
	}
	return strconv.FormatInt(n, 10) + ":" + strconv.FormatInt(maxRID, 10), nil
}
