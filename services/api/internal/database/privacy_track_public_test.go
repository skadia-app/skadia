package database

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic straight track along latitude 47.0 from lon 11.000 to 11.020
// (vertex every 0.001°, about 76 m). A circle zone at lon 11.010 with a
// 200 m radius masks the middle and leaves two outside parts of ~560 m.
const (
	ptTrackLat     = 47.0
	ptTrackLonFrom = 11.000
	ptTrackLonTo   = 11.020
	ptZoneLon      = 11.010
	ptZoneRadiusM  = 200
)

func ptLineWKT(lons ...float64) string {
	var sb strings.Builder
	sb.WriteString("LINESTRING(")
	for i, lon := range lons {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(strconv.FormatFloat(lon, 'f', 6, 64))
		sb.WriteString(" ")
		sb.WriteString(strconv.FormatFloat(ptTrackLat, 'f', 6, 64))
	}
	sb.WriteString(")")
	return sb.String()
}

func ptStraightTrackWKT() string {
	var lons []float64
	for i := 0; i <= 20; i++ {
		lons = append(lons, ptTrackLonFrom+float64(i)*0.001)
	}
	return ptLineWKT(lons...)
}

type ptFixture struct {
	pool       *pgxpool.Pool
	db         *DB
	userID     string
	activityID string
}

// privacyTrackTestFixture creates a user with one GPS activity whose
// track_full is trackWKT (SRID 4326).
func privacyTrackTestFixture(t *testing.T, trackWKT string) ptFixture {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	f := ptFixture{pool: pool, db: &DB{Pool: pool}, userID: uuid.NewString(), activityID: uuid.NewString()}

	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		f.userID, "pt-test-"+f.userID[:8], "pt-test-"+f.userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, f.userID)
	})
	testdb.CleanupUserJobs(t, pool, f.userID)
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, title, started_at, has_gps, exclude_from_heatmap, is_group_secondary)
		 VALUES ($1, $2, 'cycling', 'Privacy split test', $3, true, false, false)`,
		f.activityID, f.userID, time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC),
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		 SELECT $1, g, g, ST_Envelope(ST_Expand(g, 0.0000001)), ST_NPoints(g)
		 FROM (SELECT ST_GeomFromText($2, 4326) AS g) s`,
		f.activityID, trackWKT,
	); err != nil {
		t.Fatalf("insert track: %v", err)
	}
	return f
}

func (f ptFixture) addCircleZone(t *testing.T, lon float64, radiusM int) string {
	t.Helper()
	var zoneID string
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		 VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), $4, true)
		 RETURNING id::text`,
		f.userID, lon, ptTrackLat, radiusM,
	).Scan(&zoneID); err != nil {
		t.Fatalf("insert privacy zone: %v", err)
	}
	return zoneID
}

func (f ptFixture) clearHeatmap(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `WITH l AS (DELETE FROM heatmap_lines WHERE activity_id = $1)
		DELETE FROM heatmap_points WHERE activity_id = $1`, f.activityID); err != nil {
		t.Fatalf("delete heatmap rows: %v", err)
	}
}

// zoneCoreSQL is the zone shrunk by 1 m so points clipped exactly onto the
// zone boundary do not count as inside.
const ptZoneCoreSQL = `ST_Buffer(ST_SetSRID(ST_MakePoint($2, $3), 4326)::geography, $4 - 1)::geometry`

// assertSplitAroundZone checks that track_public and the heatmap rows keep
// both outside parts of the straight track and nothing inside the zone.
func (f ptFixture) assertSplitAroundZone(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	args := []any{f.activityID, ptZoneLon, ptTrackLat, ptZoneRadiusM}

	var (
		geomType               string
		parts                  int
		publicLenM, fullLenM   float64
		hitsZone               bool
		coversStart, coversEnd bool
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT GeometryType(t.track_public),
		       ST_NumGeometries(t.track_public),
		       ST_Length(t.track_public::geography),
		       ST_Length(t.track_full::geography),
		       ST_Intersects(t.track_public, `+ptZoneCoreSQL+`),
		       ST_DWithin(t.track_public::geography, ST_StartPoint(t.track_full)::geography, 0.5),
		       ST_DWithin(t.track_public::geography, ST_EndPoint(t.track_full)::geography, 0.5)
		FROM activity_tracks t
		WHERE t.activity_id = $1`, args...,
	).Scan(&geomType, &parts, &publicLenM, &fullLenM, &hitsZone, &coversStart, &coversEnd); err != nil {
		t.Fatalf("read track_public: %v", err)
	}
	if geomType != "MULTILINESTRING" || parts != 2 {
		t.Fatalf("track_public = %s with %d parts, want MULTILINESTRING with 2 parts", geomType, parts)
	}
	if hitsZone {
		t.Fatal("track_public enters the privacy zone")
	}
	if !coversStart || !coversEnd {
		t.Fatalf("track_public lost an outside part: covers start=%v end=%v", coversStart, coversEnd)
	}
	// The zone removes one diameter of the straight track.
	if want := fullLenM - 2*ptZoneRadiusM; math.Abs(publicLenM-want) > 5 {
		t.Fatalf("track_public length = %.1f m, want %.1f m ± 5", publicLenM, want)
	}

	var (
		lines, bad3857         int
		linesHitZone           bool
		linesStart, linesEnd   bool
		linesLenM              float64
		points, pointsInZone   int
		pointsStart, pointsEnd bool
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE h.geom_3857 IS NULL OR NOT ST_Equals(h.geom_3857, ST_Transform(h.geom, 3857))),
		       COALESCE(bool_or(ST_Intersects(h.geom, `+ptZoneCoreSQL+`)), false),
		       COALESCE(bool_or(ST_DWithin(h.geom::geography, ST_StartPoint(t.track_full)::geography, 0.5)), false),
		       COALESCE(bool_or(ST_DWithin(h.geom::geography, ST_EndPoint(t.track_full)::geography, 0.5)), false),
		       COALESCE(SUM(ST_Length(h.geom::geography)), 0)
		FROM heatmap_lines h
		JOIN activity_tracks t ON t.activity_id = h.activity_id
		WHERE h.activity_id = $1`, args...,
	).Scan(&lines, &bad3857, &linesHitZone, &linesStart, &linesEnd, &linesLenM); err != nil {
		t.Fatalf("read heatmap_lines: %v", err)
	}
	if lines != 2 {
		t.Fatalf("heatmap_lines rows = %d, want 2 (one per outside part)", lines)
	}
	if bad3857 != 0 {
		t.Fatalf("%d heatmap_lines rows have a missing or mismatched geom_3857", bad3857)
	}
	if linesHitZone {
		t.Fatal("heatmap_lines bridge or enter the privacy zone")
	}
	if !linesStart || !linesEnd {
		t.Fatalf("heatmap_lines lost an outside part: start=%v end=%v", linesStart, linesEnd)
	}
	if math.Abs(linesLenM-publicLenM) > 1 {
		t.Fatalf("heatmap_lines length = %.1f m, want track_public length %.1f m", linesLenM, publicLenM)
	}

	if err := f.pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE ST_Intersects(p.geom, `+ptZoneCoreSQL+`)),
		       COALESCE(bool_or(ST_DWithin(p.geom::geography, ST_StartPoint(t.track_full)::geography, 0.5)), false),
		       COALESCE(bool_or(ST_DWithin(p.geom::geography, ST_EndPoint(t.track_full)::geography, 0.5)), false)
		FROM heatmap_points p
		JOIN activity_tracks t ON t.activity_id = p.activity_id
		WHERE p.activity_id = $1`, args...,
	).Scan(&points, &pointsInZone, &pointsStart, &pointsEnd); err != nil {
		t.Fatalf("read heatmap_points: %v", err)
	}
	if points == 0 || pointsInZone != 0 {
		t.Fatalf("heatmap_points = %d with %d inside the zone, want > 0 and none inside", points, pointsInZone)
	}
	if !pointsStart || !pointsEnd {
		t.Fatalf("heatmap_points lost an outside part: start=%v end=%v", pointsStart, pointsEnd)
	}
}

func TestTrackPublic_MidRouteZoneKeepsBothOutsideParts(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)

	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}

	// Every heatmap write path decomposes the parts without bridging the gap.
	t.Run("RebuildActivityHeatmapAtomic", func(t *testing.T) {
		f.clearHeatmap(t)
		if err := f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID); err != nil {
			t.Fatalf("RebuildActivityHeatmapAtomic: %v", err)
		}
		f.assertSplitAroundZone(t)
	})
	t.Run("BackfillHeatmapAll", func(t *testing.T) {
		f.clearHeatmap(t)
		if _, err := f.db.BackfillHeatmapAll(ctx, f.userID); err != nil {
			t.Fatalf("BackfillHeatmapAll: %v", err)
		}
		f.assertSplitAroundZone(t)
	})
}

func TestTrackPublic_RecomputeAllAppliesAndClearsZones(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	if err := f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID); err != nil {
		t.Fatalf("RebuildActivityHeatmapAtomic: %v", err)
	}

	zoneID := f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)
	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}
	f.assertSplitAroundZone(t)

	// Without an active zone track_public is NULL and the heatmap shows the
	// whole track again as one line.
	if _, err := f.pool.Exec(ctx, `UPDATE user_privacy_zones SET is_active = false WHERE id = $1`, zoneID); err != nil {
		t.Fatalf("deactivate zone: %v", err)
	}
	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic after deactivation: %v", err)
	}
	var (
		publicIsNull bool
		lines        int
		covers       bool
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT t.track_public IS NULL,
		       (SELECT COUNT(*) FROM heatmap_lines h WHERE h.activity_id = t.activity_id),
		       (SELECT ST_Covers(ST_Buffer(h.geom::geography, 0.5)::geometry, t.track_full)
		          FROM heatmap_lines h WHERE h.activity_id = t.activity_id LIMIT 1)
		FROM activity_tracks t WHERE t.activity_id = $1`, f.activityID,
	).Scan(&publicIsNull, &lines, &covers); err != nil {
		t.Fatalf("read state after deactivation: %v", err)
	}
	if !publicIsNull || lines != 1 || !covers {
		t.Fatalf("after deactivation: track_public NULL=%v, heatmap_lines=%d, covers track=%v; want true, 1, true",
			publicIsNull, lines, covers)
	}
}

func TestTrackPublic_FullyMaskedStoresEmptyAndNoHeatmap(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	f.addCircleZone(t, ptZoneLon, 5000)

	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}
	if err := f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID); err != nil {
		t.Fatalf("RebuildActivityHeatmapAtomic: %v", err)
	}
	var (
		wkt           string
		lines, points int
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT ST_AsText(t.track_public),
		       (SELECT COUNT(*) FROM heatmap_lines h WHERE h.activity_id = t.activity_id),
		       (SELECT COUNT(*) FROM heatmap_points p WHERE p.activity_id = t.activity_id)
		FROM activity_tracks t WHERE t.activity_id = $1`, f.activityID,
	).Scan(&wkt, &lines, &points); err != nil {
		t.Fatalf("read state: %v", err)
	}
	if wkt != "MULTILINESTRING EMPTY" || lines != 0 || points != 0 {
		t.Fatalf("fully masked: track_public=%s lines=%d points=%d; want MULTILINESTRING EMPTY, 0, 0", wkt, lines, points)
	}
}

// An out-and-back ride on the same road keeps both passages: the masked track
// is not merged where the outbound and return passages overlap.
func TestTrackPublic_OutAndBackKeepsBothPassages(t *testing.T) {
	ctx := context.Background()
	var lons []float64
	for i := 0; i <= 20; i++ {
		lons = append(lons, ptTrackLonFrom+float64(i)*0.001)
	}
	for i := 19; i >= 0; i-- {
		lons = append(lons, ptTrackLonFrom+float64(i)*0.001)
	}
	f := privacyTrackTestFixture(t, ptLineWKT(lons...))
	// Home zone at the start/end of the ride.
	f.addCircleZone(t, ptTrackLonFrom, ptZoneRadiusM)

	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}
	var (
		parts                int
		publicLenM, fullLenM float64
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT ST_NumGeometries(track_public),
		       ST_Length(track_public::geography),
		       ST_Length(track_full::geography)
		FROM activity_tracks WHERE activity_id = $1`, f.activityID,
	).Scan(&parts, &publicLenM, &fullLenM); err != nil {
		t.Fatalf("read track_public: %v", err)
	}
	if parts != 1 {
		t.Fatalf("out-and-back track_public parts = %d, want 1", parts)
	}
	if want := fullLenM - 2*ptZoneRadiusM; math.Abs(publicLenM-want) > 5 {
		t.Fatalf("out-and-back track_public length = %.1f m, want %.1f m ± 5 (both passages)", publicLenM, want)
	}
}

// A track that crosses itself keeps its crossing when a zone masks its end:
// it stays one part with its original vertices (no noding at the crossing).
func TestTrackPublic_SelfCrossingTrackStaysOnePart(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t,
		"LINESTRING(11 47,11.01 47.01,11.01 47,11 47.01,11 47.005)")
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		 VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(11, 47.005), 4326), 200, true)`,
		f.userID,
	); err != nil {
		t.Fatalf("insert privacy zone: %v", err)
	}
	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}
	var (
		parts, points int
		verticesKept  bool
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT ST_NumGeometries(track_public), ST_NPoints(track_public),
		       ST_Equals(
		           ST_RemovePoint(ST_GeometryN(track_public, 1), 4),
		           ST_RemovePoint(track_full, 4))
		FROM activity_tracks WHERE activity_id = $1`, f.activityID,
	).Scan(&parts, &points, &verticesKept); err != nil {
		t.Fatalf("read track_public: %v", err)
	}
	// The four original vertices before the zone stay unchanged; only the
	// last vertex is replaced by the point where the track enters the zone.
	if parts != 1 || points != 5 || !verticesKept {
		t.Fatalf("self-crossing track_public parts=%d points=%d verticesKept=%v; want 1, 5, true", parts, points, verticesKept)
	}
}

// Direct cases for skadia_privacy_mask_track. Zones are given as WKT polygons
// or as circles (lon, radius in m) on latitude 47.
func TestPrivacyMaskTrack_Cases(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	circleSQL := func(lon, radiusM string) string {
		return "ST_Buffer(ST_SetSRID(ST_MakePoint(" + lon + ", 47), 4326)::geography, " + radiusM + ")::geometry"
	}
	straight := "'" + ptStraightTrackWKT() + "'"
	cases := []struct {
		name      string
		track     string // SQL expression (SRID 4326 applied)
		zones     string // SQL geometry expression
		wantParts int
	}{
		{"identical points inside zone", "'LINESTRING(11.01 47,11.01 47,11.01 47)'", circleSQL("11.01", "200"), 0},
		{"identical points outside zone", "'LINESTRING(11 47,11 47)'", circleSQL("11.01", "200"), 1},
		{"polygon zone across the middle", straight,
			`ST_GeomFromText('POLYGON((11.009 46.99,11.011 46.99,11.011 47.01,11.009 47.01,11.009 46.99))', 4326)`, 2},
		{"union of two zones", straight,
			`ST_Union(` + circleSQL("11.005", "100") + `, ` + circleSQL("11.015", "100") + `)`, 3},
		{"one segment clipped into three pieces", "'LINESTRING(11 47,11.02 47)'",
			`ST_Union(` + circleSQL("11.007", "100") + `, ` + circleSQL("11.013", "100") + `)`, 3},
		{"reversed segment direction", "'LINESTRING(11.02 47,11 47)'", circleSQL("11.01", "200"), 2},
		// Out-and-back that turns around inside the zone: the outbound and the
		// return passage leave and re-enter at the same boundary point but are
		// separated by the masked turnaround, so they stay two parts.
		{"turnaround inside zone", "'" + ptLineWKT(11, 11.005, 11.01, 11.005, 11) + "'", circleSQL("11.01", "200"), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				parts  int
				inZone bool
				typ    string
			)
			if err := pool.QueryRow(ctx, `
				SELECT ST_NumGeometries(m), GeometryType(m),
				       ST_Intersects(m, ST_Buffer(z, -0.00001))
				FROM (SELECT skadia_privacy_mask_track(ST_GeomFromText(`+tc.track+`, 4326), z) AS m, z
				      FROM (SELECT `+tc.zones+` AS z) zz) q`,
			).Scan(&parts, &typ, &inZone); err != nil {
				t.Fatalf("mask: %v", err)
			}
			if typ != "MULTILINESTRING" || parts != tc.wantParts || inZone {
				t.Fatalf("got %s with %d parts (inside zone=%v), want MULTILINESTRING with %d parts outside the zone",
					typ, parts, inZone, tc.wantParts)
			}
		})
	}

	t.Run("rejects MultiLineString input", func(t *testing.T) {
		var wkt string
		err := pool.QueryRow(ctx, `
			SELECT ST_AsText(skadia_privacy_mask_track(
				ST_GeomFromText('MULTILINESTRING((11 47,11.02 47))', 4326), `+circleSQL("11.01", "200")+`))`,
		).Scan(&wkt)
		if err == nil || !strings.Contains(err.Error(), "must be a LineString") {
			t.Fatalf("err = %v (result %q), want LineString rejection", err, wkt)
		}
	})
}

// A self-intersecting polygon zone drawn by the user does not make masking
// fail; it is repaired and still masks the track.
func TestTrackPublic_InvalidPolygonZoneStillMasks(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)
	// Bowtie around lon 11.003 (self-intersecting at its centre).
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active, polygon)
		 VALUES ($1, 'Bowtie', 'polygon', ST_SetSRID(ST_MakePoint(11.003, 47), 4326), 200, true,
		         ST_GeomFromText('POLYGON((11.002 46.999,11.004 47.001,11.004 46.999,11.002 47.001,11.002 46.999))', 4326))`,
		f.userID,
	); err != nil {
		t.Fatalf("insert polygon zone: %v", err)
	}
	if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic with an invalid polygon zone: %v", err)
	}
	var (
		parts      int
		hitsCircle bool
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT ST_NumGeometries(track_public),
		       ST_Intersects(track_public, `+ptZoneCoreSQL+`)
		FROM activity_tracks WHERE activity_id = $1`,
		f.activityID, ptZoneLon, ptTrackLat, ptZoneRadiusM,
	).Scan(&parts, &hitsCircle); err != nil {
		t.Fatalf("read track_public: %v", err)
	}
	// The bowtie and the circle each cut the straight track once.
	if parts != 3 || hitsCircle {
		t.Fatalf("track_public parts=%d hitsCircle=%v; want 3 parts outside both zones", parts, hitsCircle)
	}
}

func TestHeatmapTrackLines_SplitsPartsAndJumps(t *testing.T) {
	pool := testdb.Open(t)
	var lines int
	// Two parts; the second has a ~7.6 km GPS jump and splits again.
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM skadia_heatmap_track_lines(ST_GeomFromText(
			'MULTILINESTRING((11 47,11.001 47),(11.002 47,11.003 47,11.103 47,11.104 47))', 4326))`,
	).Scan(&lines); err != nil {
		t.Fatalf("skadia_heatmap_track_lines: %v", err)
	}
	if lines != 3 {
		t.Fatalf("heatmap lines = %d, want 3", lines)
	}
}

// Every way of storing a track masks active zones in the same write, without
// the caller asking for it, and stores no mask without a zone.
func TestTrackPublic_EveryTrackWriteMasksActiveZones(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	start := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	var points []model.TrackPoint
	var streams []model.StreamPoint
	for i := range 21 {
		lon := ptTrackLonFrom + float64(i)*0.001
		points = append(points, model.TrackPoint{Lat: ptTrackLat, Lng: lon})
		streams = append(streams, model.StreamPoint{Time: start.Add(time.Duration(i) * time.Second), Lat: new(ptTrackLat), Lng: new(lon)})
	}
	if err := f.db.InsertStreams(ctx, f.activityID, streams); err != nil {
		t.Fatal(err)
	}
	writes := map[string]func() error{
		"InsertTrack":         func() error { return f.db.InsertTrack(ctx, f.activityID, points) },
		"InsertTrackWithRate": func() error { return f.db.InsertTrackWithRate(ctx, f.activityID, points, true) },
		"EnsureActivityTrack": func() error { return f.db.EnsureActivityTrack(ctx, f.activityID) },
		"RebuildActivityTrack": func() error {
			_, err := f.db.RebuildActivityTrack(ctx, f.activityID)
			return err
		},
	}
	for _, existing := range []bool{true, false} {
		for name, write := range writes {
			t.Run(fmt.Sprintf("%s/existing track %t", name, existing), func(t *testing.T) {
				zoneID := f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)
				if !existing {
					if err := f.db.DeleteTrack(ctx, f.activityID); err != nil {
						t.Fatal(err)
					}
				}
				if err := write(); err != nil {
					t.Fatal(err)
				}
				if err := f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID); err != nil {
					t.Fatal(err)
				}
				f.assertSplitAroundZone(t)

				if _, err := f.pool.Exec(ctx, `DELETE FROM user_privacy_zones WHERE id = $1`, zoneID); err != nil {
					t.Fatal(err)
				}
				if err := write(); err != nil {
					t.Fatal(err)
				}
				var unmasked bool
				if err := f.pool.QueryRow(ctx, `SELECT track_public IS NULL FROM activity_tracks WHERE activity_id = $1`, f.activityID).Scan(&unmasked); err != nil {
					t.Fatal(err)
				}
				if !unmasked {
					t.Fatal("track_public is set without an active zone")
				}
			})
		}
	}
}

// A track write that has to wait for a zone change masks with the new zones.
func TestTrackPublic_WriteWaitingForZoneChangeUsesNewZones(t *testing.T) {
	ctx := context.Background()
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	var points []model.TrackPoint
	for i := range 21 {
		points = append(points, model.TrackPoint{Lat: ptTrackLat, Lng: ptTrackLonFrom + float64(i)*0.001})
	}

	zoneTx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer zoneTx.Rollback(ctx) //nolint:errcheck
	if _, err := zoneTx.Exec(ctx, `SELECT 1 FROM activity_tracks WHERE activity_id = $1 FOR UPDATE`, f.activityID); err != nil {
		t.Fatal(err)
	}
	pids := make(chan int32, 1)
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			pids <- pid
			return insertTrack(ctx, tx, f.activityID, points, false)
		})
	}()
	var pid int32
	select {
	case pid = <-pids:
	case err := <-done:
		t.Fatalf("writer ended early: %v", err)
	}
	f.waitUntilBlocked(t, `$1 = pid`, pid)
	if _, err := zoneTx.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), $4, true)`,
		f.userID, ptZoneLon, ptTrackLat, ptZoneRadiusM); err != nil {
		t.Fatal(err)
	}
	if err := zoneTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID); err != nil {
		t.Fatal(err)
	}
	f.assertSplitAroundZone(t)
}

// waitUntilBlocked waits until a session that matches the condition on
// pg_stat_activity waits for a lock.
func (f ptFixture) waitUntilBlocked(t *testing.T, condition string, arg any) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := f.pool.QueryRow(context.Background(), `
			SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			               WHERE datname = current_database() AND wait_event_type = 'Lock' AND `+condition+`)`, arg).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
	}
	t.Fatal("no session waits for the lock")
}

// A zone change that has to wait for a track write masks the new track, also
// when the write replaces the row or the old track lies outside the zone.
func TestTrackPublic_ZoneChangeWaitingForWriteMasksNewTrack(t *testing.T) {
	ctx := context.Background()
	var points []model.TrackPoint
	for i := range 21 {
		points = append(points, model.TrackPoint{Lat: ptTrackLat, Lng: ptTrackLonFrom + float64(i)*0.001})
	}
	for name, replace := range map[string]bool{"updated row": false, "replaced row": true} {
		t.Run(name, func(t *testing.T) {
			// The stored track ends before the new zone: masked with the zone
			// further away, it needs no change of its own.
			f := privacyTrackTestFixture(t, ptLineWKT(ptTrackLonFrom, ptTrackLonFrom+0.001, ptTrackLonFrom+0.002))
			f.addCircleZone(t, ptTrackLonTo+0.5, ptZoneRadiusM)
			if err := f.db.RecomputeAllTrackPublic(ctx, f.userID); err != nil {
				t.Fatal(err)
			}
			writeTx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writeTx.Rollback(ctx) //nolint:errcheck
			if replace {
				if err := deleteTrack(ctx, writeTx, f.activityID); err != nil {
					t.Fatal(err)
				}
			}
			if err := insertTrack(ctx, writeTx, f.activityID, points, false); err != nil {
				t.Fatal(err)
			}
			f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)
			var writer int32
			if err := writeTx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&writer); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- f.db.RecomputeAllTrackPublic(ctx, f.userID) }()
			f.waitUntilBlocked(t, `$1 = ANY(pg_blocking_pids(pid))`, writer)
			if err := writeTx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			f.assertSplitAroundZone(t)
		})
	}
}

// The first track has no row to lock. Both writers must still see the
// preceding transaction, whichever one starts first.
func TestTrackPublic_FirstTrackAndZone(t *testing.T) {
	for _, first := range []string{"track", "zone"} {
		t.Run(first+" first", func(t *testing.T) {
			f := privacyTrackTestFixture(t, ptStraightTrackWKT())
			ctx := t.Context()
			if _, err := f.pool.Exec(ctx, "DELETE FROM activity_tracks WHERE activity_id=$1", f.activityID); err != nil {
				t.Fatal(err)
			}
			points := make([]model.TrackPoint, 21)
			for i := range points {
				points[i] = model.TrackPoint{Lat: ptTrackLat, Lng: ptTrackLonFrom + float64(i)*0.001}
			}
			track := func(tx pgx.Tx) error { return insertTrack(ctx, tx, f.activityID, points, false) }
			zone := func(tx pgx.Tx) error {
				_, err := ChangePrivacyZonesTx(ctx, tx, f.userID, func(tx pgx.Tx) error {
					_, err := createPrivacyZoneOn(ctx, tx, f.userID, "Zone", ptTrackLat, ptZoneLon, ptZoneRadiusM, model.DefaultPrivacyZoneColor, "circle", nil)
					return err
				})
				return err
			}
			start, wait := track, zone
			if first == "zone" {
				start, wait = zone, track
			}
			tx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			if err := start(tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- pgx.BeginFunc(ctx, f.pool, wait) }()
			f.waitUntilBlocked(t, `$1 = ANY(pg_blocking_pids(pid))`, int32(tx.Conn().PgConn().PID()))
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if first == "zone" {
				// Verify the write itself, before the queued job could repair it.
				err = f.db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.activityID)
			} else {
				err = f.db.RecomputeAllTrackPublic(ctx, f.userID)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.assertSplitAroundZone(t)
		})
	}
}

// A backfill selected the unmasked track, then waited while the refresh
// committed the mask. Stop the refresh before it could repair a stale backfill.
func TestTrackPublic_BackfillDuringRefresh(t *testing.T) {
	f := privacyTrackTestFixture(t, ptStraightTrackWKT())
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia_heatmap_activity'), hashtext($1::text))`, f.activityID); err != nil {
		t.Fatal(err)
	}
	pid := int32(tx.Conn().PgConn().PID())
	done := make(chan error, 2)
	go func() { _, err := f.db.BackfillHeatmapAll(ctx, f.userID); done <- err }()
	f.waitUntilBlocked(t, `$1 = ANY(pg_blocking_pids(pid))`, pid)
	f.addCircleZone(t, ptZoneLon, ptZoneRadiusM)
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { done <- f.db.RecomputeAllTrackPublic(work, f.userID) }()
	f.waitUntilBlocked(t, `$1 = ANY(pg_blocking_pids(pid)) AND EXISTS (SELECT FROM pg_stat_activity other WHERE other.pid <> pg_stat_activity.pid AND $1 = ANY(pg_blocking_pids(other.pid)))`, pid)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("refresh did not stop at the heatmap lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.assertSplitAroundZone(t)
}
