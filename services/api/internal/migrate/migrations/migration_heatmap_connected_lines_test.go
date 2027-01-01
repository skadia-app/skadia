package migrations_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const (
	heatmapConnectedWorldHalf  = math.Pi * 6378137.0
	heatmapConnectedTileExtent = 8192
	heatmapConnectedPxPerTile  = 512.0
	heatmapConnectedUnitsPerPx = float64(heatmapConnectedTileExtent) / heatmapConnectedPxPerTile
)

type heatmapConnectedPoint struct {
	X int64
	Y int64
}

type heatmapConnectedMercPoint struct {
	X float64
	Y float64
}

type heatmapConnectedFeature struct {
	Props map[string]any
	Lines [][]heatmapConnectedPoint
}

type heatmapConnectedLayer struct {
	Extent   uint32
	Features []heatmapConnectedFeature
}

type heatmapConnectedEnvelope struct {
	XMin float64
	YMin float64
	XMax float64
	YMax float64
}

func (e heatmapConnectedEnvelope) width() float64  { return e.XMax - e.XMin }
func (e heatmapConnectedEnvelope) height() float64 { return e.YMax - e.YMin }
func (e heatmapConnectedEnvelope) px() float64     { return e.width() / heatmapConnectedPxPerTile }

func (e heatmapConnectedEnvelope) tileToMerc(p heatmapConnectedPoint, extent uint32) heatmapConnectedMercPoint {
	ex := float64(extent)
	return heatmapConnectedMercPoint{
		X: e.XMin + (float64(p.X)/ex)*e.width(),
		Y: e.YMax - (float64(p.Y)/ex)*e.height(),
	}
}

func heatmapConnectedTileEnvelope(z, x, y int) heatmapConnectedEnvelope {
	n := math.Exp2(float64(z))
	size := (2.0 * heatmapConnectedWorldHalf) / n
	xMin := -heatmapConnectedWorldHalf + float64(x)*size
	yMax := heatmapConnectedWorldHalf - float64(y)*size
	return heatmapConnectedEnvelope{
		XMin: xMin,
		YMin: yMax - size,
		XMax: xMin + size,
		YMax: yMax,
	}
}

func heatmapConnectedLonLatToMerc(lon, lat float64) heatmapConnectedMercPoint {
	return heatmapConnectedMercPoint{
		X: lon * math.Pi / 180.0 * 6378137.0,
		Y: math.Log(math.Tan(math.Pi/4.0+lat*math.Pi/360.0)) * 6378137.0,
	}
}

// decodeHeatmapConnectedMVT returns the lines and properties of the
// heatmap_lines layer; an empty tile gives an empty layer.
func decodeHeatmapConnectedMVT(t *testing.T, tile []byte) heatmapConnectedLayer {
	t.Helper()
	if len(tile) == 0 {
		return heatmapConnectedLayer{}
	}
	layers, err := mvt.Unmarshal(tile)
	if err != nil {
		t.Fatalf("decode vector tile: %v", err)
	}
	if len(layers) != 1 || layers[0].Name != "heatmap_lines" {
		t.Fatalf("vector tile has %d layers, want only heatmap_lines", len(layers))
	}
	props := mvtFeatureProps(t, tile, "heatmap_lines")
	if len(props) != len(layers[0].Features) {
		t.Fatalf("decoded %d feature props but %d geometries", len(props), len(layers[0].Features))
	}

	out := heatmapConnectedLayer{Extent: layers[0].Extent}
	for i, f := range layers[0].Features {
		var parts orb.MultiLineString
		switch g := f.Geometry.(type) {
		case orb.LineString:
			parts = orb.MultiLineString{g}
		case orb.MultiLineString:
			parts = g
		default:
			t.Fatalf("feature %d is a %s, want lines", i, f.Geometry.GeoJSONType())
		}
		lines := make([][]heatmapConnectedPoint, len(parts))
		for j, part := range parts {
			for _, pt := range part {
				lines[j] = append(lines[j], heatmapConnectedPoint{X: int64(pt.X()), Y: int64(pt.Y())})
			}
		}
		out.Features = append(out.Features, heatmapConnectedFeature{Props: props[i], Lines: lines})
	}
	return out
}

func heatmapConnectedJSON(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return string(b)
}

func heatmapConnectedInsertUser(ctx context.Context, t *testing.T, tx pgx.Tx) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		id, "hcl-"+id[:8], "hcl-"+id[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert synthetic user: %v", err)
	}
	return id
}

func heatmapConnectedInsertActivity(ctx context.Context, t *testing.T, tx pgx.Tx, userID, sportType string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps)
		 VALUES ($1, $2, $3, '2026-06-01T10:00:00Z', true)`,
		id, userID, sportType,
	); err != nil {
		t.Fatalf("insert synthetic activity: %v", err)
	}
	return id
}

func heatmapConnectedInsertLine4326(
	ctx context.Context,
	t *testing.T,
	tx pgx.Tx,
	userID, activityID, sportType string,
	subType *string,
	activityDate string,
	geomSQL string,
	args ...any,
) int64 {
	t.Helper()
	baseArgs := []any{userID, activityID, sportType, subType, activityDate}
	allArgs := append(baseArgs, args...)
	var id int64
	q := `WITH g AS (SELECT (` + geomSQL + `) AS geom4326)
		  INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		  SELECT $1, $2, $3, $4, g.geom4326, ST_Transform(g.geom4326, 3857), $5::date
		  FROM g
		  RETURNING id`
	if err := tx.QueryRow(ctx, q, allArgs...).Scan(&id); err != nil {
		t.Fatalf("insert heatmap_lines: %v", err)
	}
	return id
}

func heatmapConnectedQueryMVT(ctx context.Context, t *testing.T, tx pgx.Tx, z, x, y int, params string) []byte {
	t.Helper()
	var mvt []byte
	if err := tx.QueryRow(ctx,
		`SELECT heatmap_lines_mvt($1, $2, $3, $4::json)`, z, x, y, params,
	).Scan(&mvt); err != nil {
		t.Fatalf("heatmap_lines_mvt(%d,%d,%d,%s): %v", z, x, y, params, err)
	}
	return mvt
}

func heatmapConnectedFeatureByActivity(layer heatmapConnectedLayer, activityID string) (heatmapConnectedFeature, bool) {
	for _, f := range layer.Features {
		if got, _ := f.Props["activity_id"].(string); got == activityID {
			return f, true
		}
	}
	return heatmapConnectedFeature{}, false
}

func heatmapConnectedPointToSegmentDist(p, a, b heatmapConnectedMercPoint) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(p.X-a.X, p.Y-a.Y)
	}
	t := ((p.X-a.X)*dx + (p.Y-a.Y)*dy) / l2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	projX := a.X + t*dx
	projY := a.Y + t*dy
	return math.Hypot(p.X-projX, p.Y-projY)
}

func heatmapConnectedPointToLinesDist(p heatmapConnectedMercPoint, lines [][]heatmapConnectedMercPoint) float64 {
	best := math.Inf(1)
	for _, line := range lines {
		for i := 0; i+1 < len(line); i++ {
			if d := heatmapConnectedPointToSegmentDist(p, line[i], line[i+1]); d < best {
				best = d
			}
		}
	}
	return best
}

func heatmapConnectedFeatureLinesMerc(f heatmapConnectedFeature, env heatmapConnectedEnvelope, extent uint32) [][]heatmapConnectedMercPoint {
	out := make([][]heatmapConnectedMercPoint, len(f.Lines))
	for i, line := range f.Lines {
		pts := make([]heatmapConnectedMercPoint, len(line))
		for j, p := range line {
			pts[j] = env.tileToMerc(p, extent)
		}
		out[i] = pts
	}
	return out
}

func heatmapConnectedReadMercLines(ctx context.Context, t *testing.T, tx pgx.Tx, query string, args ...any) [][]heatmapConnectedMercPoint {
	t.Helper()
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("query lines: %v", err)
	}
	defer rows.Close()

	var lines [][]heatmapConnectedMercPoint
	for rows.Next() {
		var xs, ys []float64
		if err := rows.Scan(&xs, &ys); err != nil {
			t.Fatalf("scan line coords: %v", err)
		}
		if len(xs) != len(ys) {
			t.Fatalf("mismatched coordinate slices: %d vs %d", len(xs), len(ys))
		}
		pts := make([]heatmapConnectedMercPoint, len(xs))
		for i := range xs {
			pts[i] = heatmapConnectedMercPoint{X: xs[i], Y: ys[i]}
		}
		lines = append(lines, pts)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("line rows: %v", err)
	}
	return lines
}

// Verifies jump threshold just below and above the limit at latitudes 0, 48 and 70.
func TestMigration_HeatmapConnectedLines_JumpThresholdAtLatitudes(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)

	locations := []struct {
		name string
		lon  float64
		lat  float64
	}{
		{"lat0", -140.0, 0.0},
		{"lat48", -30.0, 48.0},
		{"lat70", 0.0, 70.0},
	}
	directions := []struct {
		name    string
		azimuth float64
	}{
		{"east_west", math.Pi / 2.0},
		{"north_south", 0.0},
	}
	limits := []float64{300.0, 100.0}

	const z = 14

	// Insert a 4-point line centered around tile center: 40m lead-in, gap_m middle segment, 40m lead-out.
	insertGapLine := func(actID string, centerLon, centerLat, gapM, azimuth float64) {
		t.Helper()
		backAz := math.Mod(azimuth+math.Pi, 2*math.Pi)
		geomSQL := `
			(SELECT ST_MakeLine(ARRAY[
				ST_Project(ST_Project(c, $8 / 2.0, $10), 40.0, $10)::geometry,
				ST_Project(c, $8 / 2.0, $10)::geometry,
				ST_Project(c, $8 / 2.0, $9)::geometry,
				ST_Project(ST_Project(c, $8 / 2.0, $9), 40.0, $9)::geometry
			])
			FROM (SELECT ST_SetSRID(ST_MakePoint($6, $7), 4326)::geography AS c) s)`
		heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
			geomSQL, centerLon, centerLat, gapM, azimuth, backAz)
	}

	for _, loc := range locations {
		tileX, tileY := lonLatToTile(loc.lon, loc.lat, z)
		env := heatmapConnectedTileEnvelope(z, tileX, tileY)
		var centerLon, centerLat float64
		if err := tx.QueryRow(ctx,
			`SELECT ST_X(p), ST_Y(p) FROM (SELECT ST_Transform(ST_SetSRID(ST_MakePoint($1, $2), 3857), 4326) AS p) q`,
			(env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0,
		).Scan(&centerLon, &centerLat); err != nil {
			t.Fatalf("tile center: %v", err)
		}

		for _, dir := range directions {
			for _, limit := range limits {
				name := fmt.Sprintf("%s_%s_limit%.0f", loc.name, dir.name, limit)
				t.Run(name, func(t *testing.T) {
					belowAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
					aboveAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")

					insertGapLine(belowAct, centerLon, centerLat, limit*0.99, dir.azimuth)
					insertGapLine(aboveAct, centerLon, centerLat, limit*1.01, dir.azimuth)

					params := heatmapConnectedJSON(t, map[string]any{
						"user_id":              userID,
						"teleport_threshold_m": limit,
					})
					mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, tileX, tileY, params)
					layer := decodeHeatmapConnectedMVT(t, mvt)
					if layer.Extent != heatmapConnectedTileExtent {
						t.Fatalf("extent = %d, want %d", layer.Extent, heatmapConnectedTileExtent)
					}

					belowFeat, ok := heatmapConnectedFeatureByActivity(layer, belowAct)
					if !ok {
						t.Fatalf("below-limit line missing from tile")
					}
					if len(belowFeat.Lines) != 1 {
						t.Errorf("below-limit (%.1fm <= %.0fm): got %d polylines, want 1", limit*0.99, limit, len(belowFeat.Lines))
					}

					aboveFeat, ok := heatmapConnectedFeatureByActivity(layer, aboveAct)
					if !ok {
						t.Fatalf("above-limit line missing from tile")
					}
					if len(aboveFeat.Lines) != 2 {
						t.Errorf("above-limit (%.1fm > %.0fm): got %d polylines, want 2", limit*1.01, limit, len(aboveFeat.Lines))
					}
				})
			}
		}
	}
	// Hairpin reversal: 24 m east, 99 m or 101 m west, 24 m east at limit 100 m
	// (stresses the quick-check thinning tolerance before exact distance testing).
	t.Run("hairpin_reversal_lat48_limit100", func(t *testing.T) {
		tileX, tileY := lonLatToTile(-30.0, 48.0, z)
		env := heatmapConnectedTileEnvelope(z, tileX, tileY)
		var centerLon, centerLat float64
		if err := tx.QueryRow(ctx,
			`SELECT ST_X(p), ST_Y(p) FROM (SELECT ST_Transform(ST_SetSRID(ST_MakePoint($1, $2), 3857), 4326) AS p) q`,
			(env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0,
		).Scan(&centerLon, &centerLat); err != nil {
			t.Fatalf("tile center: %v", err)
		}
		insertHairpin := func(actID string, jumpM float64) {
			t.Helper()
			geomSQL := `
				(SELECT ST_MakeLine(ARRAY[
					c::geometry,
					ST_Project(c, 24.0, pi() / 2)::geometry,
					ST_Project(ST_Project(c, 24.0, pi() / 2), $8::float8, 3 * pi() / 2)::geometry,
					ST_Project(ST_Project(ST_Project(c, 24.0, pi() / 2), $8::float8, 3 * pi() / 2), 24.0, pi() / 2)::geometry
				])
				FROM (SELECT ST_SetSRID(ST_MakePoint($6::float8, $7::float8), 4326)::geography AS c) s)`
			heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
				geomSQL, centerLon, centerLat, jumpM)
		}
		belowAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		aboveAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		insertHairpin(belowAct, 99.0)
		insertHairpin(aboveAct, 101.0)

		params := heatmapConnectedJSON(t, map[string]any{
			"user_id":              userID,
			"teleport_threshold_m": 100,
		})
		layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, tileX, tileY, params))
		if f, ok := heatmapConnectedFeatureByActivity(layer, belowAct); !ok || len(f.Lines) != 1 {
			t.Errorf("hairpin 99m: ok=%v polylines=%d, want 1", ok, len(f.Lines))
		}
		if f, ok := heatmapConnectedFeatureByActivity(layer, aboveAct); !ok || len(f.Lines) != 2 {
			t.Errorf("hairpin 101m: ok=%v polylines=%d, want 2", ok, len(f.Lines))
		}
	})
}

// Verifies a jump-free line stays one polyline and checks extent, properties and id ordering.
func TestMigration_HeatmapConnectedLines_JoinedSinglePolylineAndProperties(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	const z = 14
	tileX, tileY := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, tileX, tileY)
	cx := (env.XMin + env.XMax) / 2.0
	cy := (env.YMin + env.YMax) / 2.0

	gravel := "gravel_cycling"
	trail := "trail"
	type wantRow struct {
		rowID      int64
		activityID string
		sportType  string
		subType    *string
		date       string
	}
	specs := []struct {
		explicitID int64
		sport      string
		sub        *string
		date       string
		yShift     float64
		nPts       int
	}{
		{900000000003, "cycling", &gravel, "2026-06-01", -200, 20},
		{900000000001, "running", &trail, "2026-06-02", 0, 12},
		{900000000002, "hiking", nil, "2026-06-03", 200, 10},
	}

	var rows []wantRow
	for _, s := range specs {
		actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, s.sport)
		if _, err := tx.Exec(ctx, `
			WITH g AS (
				SELECT ST_Transform(
					ST_MakeLine(
						ST_SetSRID(ST_MakePoint($6::float8 + (i - $9::float8 / 2.0) * 35.0, $7::float8 + $8::float8 + sin(i * 0.7) * 40.0), 3857)
						ORDER BY i
					), 4326) AS geom4326
				FROM generate_series(0, $9 - 1) AS i
			)
			INSERT INTO heatmap_lines (id, user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
			SELECT $10, $1, $2, $3, $4, g.geom4326, ST_Transform(g.geom4326, 3857), $5::date
			FROM g`,
			userID, actID, s.sport, s.sub, s.date, cx, cy, s.yShift, s.nPts, s.explicitID,
		); err != nil {
			t.Fatalf("insert heatmap_lines id=%d: %v", s.explicitID, err)
		}
		rows = append(rows, wantRow{
			rowID:      s.explicitID,
			activityID: actID,
			sportType:  s.sport,
			subType:    s.sub,
			date:       s.date,
		})
	}
	slices.SortFunc(rows, func(a, b wantRow) int { return cmp.Compare(a.rowID, b.rowID) })

	for _, params := range []map[string]any{
		{"user_id": userID},
		{"user_id": userID, "teleport_threshold_m": 300},
	} {
		mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, tileX, tileY, heatmapConnectedJSON(t, params))
		layer := decodeHeatmapConnectedMVT(t, mvt)
		if layer.Extent != heatmapConnectedTileExtent {
			t.Fatalf("extent = %d, want %d", layer.Extent, heatmapConnectedTileExtent)
		}
		if len(layer.Features) != len(rows) {
			t.Fatalf("feature count = %d, want %d", len(layer.Features), len(rows))
		}
		for i, want := range rows {
			f := layer.Features[i]
			if len(f.Lines) != 1 {
				t.Errorf("feature %d (%s): got %d polylines (MoveTo), want 1 joined polyline", i, want.sportType, len(f.Lines))
			} else if len(f.Lines[0]) < 4 {
				t.Errorf("feature %d (%s): got %d vertices, want curved multi-vertex polyline", i, want.sportType, len(f.Lines[0]))
			}
			var gotID int64
			switch v := f.Props["id"].(type) {
			case int64:
				gotID = v
			case uint64:
				gotID = int64(v)
			default:
				t.Errorf("feature %d id = %#v (%T), want %d (ordered by id)", i, f.Props["id"], f.Props["id"], want.rowID)
				continue
			}
			if gotID != want.rowID {
				t.Errorf("feature %d id = %d, want %d (ordered by id)", i, gotID, want.rowID)
			}
			if got := f.Props["activity_id"]; got != want.activityID {
				t.Errorf("feature %d activity_id = %v, want %s", i, got, want.activityID)
			}
			if got := f.Props["sport_type"]; got != want.sportType {
				t.Errorf("feature %d sport_type = %v, want %s", i, got, want.sportType)
			}
			if want.subType == nil {
				if v, present := f.Props["sub_type"]; present && v != nil {
					t.Errorf("feature %d sub_type = %v, want absent/nil", i, v)
				}
			} else if got := f.Props["sub_type"]; got != *want.subType {
				t.Errorf("feature %d sub_type = %v, want %s", i, got, *want.subType)
			}
			if got := f.Props["activity_date"]; got != want.date {
				t.Errorf("feature %d activity_date = %v, want %s", i, got, want.date)
			}
		}
	}
}

// Verifies jumps spanning a whole tile vanish and border-crossing segments below the limit stay.
func TestMigration_HeatmapConnectedLines_JumpAcrossWholeTile(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, tc := range []struct {
		name string
		z    int
		lon  float64
		lat  float64
	}{
		{"z12_lat48", 12, -30.0, 48.0},
		{"z14_lat48", 14, -30.0, 48.0},
		{"z16_lat48", 16, -30.0, 48.0},
		{"z16_lat70", 16, 0.0, 70.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := heatmapConnectedInsertUser(ctx, t, tx)
			actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
			midX, midY := lonLatToTile(tc.lon, tc.lat, tc.z)
			midEnv := heatmapConnectedTileEnvelope(tc.z, midX, midY)
			yMid := (midEnv.YMin + midEnv.YMax) / 2.0

			// Place P1 in tile midX-1 and P2 in tile midX+1, well outside midEnv's 32px buffer
			// and guaranteed > 300 m real distance apart even at z16 lat 70.
			px := midEnv.px()
			offset := math.Max(60.0*px, 350.0*math.Cosh(math.Abs(yMid)/6378137.0))
			x1 := midEnv.XMin - offset
			x2 := midEnv.XMax + offset
			lead := 40.0 * math.Cosh(math.Abs(yMid)/6378137.0)

			// Line: P0 -> P1 (west stub), jump across mid tile, P2 -> P3 (east stub).
			geomSQL := `ST_Transform(ST_SetSRID(ST_MakeLine(ARRAY[
				ST_MakePoint($6, $10),
				ST_MakePoint($7, $10),
				ST_MakePoint($8, $10),
				ST_MakePoint($9, $10)
			]), 3857), 4326)`
			heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
				geomSQL, x1-lead, x1, x2, x2+lead, yMid)

			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              userID,
				"teleport_threshold_m": 300,
			})

			// Middle tile must be completely empty.
			midMVT := heatmapConnectedQueryMVT(ctx, t, tx, tc.z, midX, midY, params)
			if len(decodeHeatmapConnectedMVT(t, midMVT).Features) != 0 {
				t.Fatalf("middle tile (%d,%d,%d) contains jump segment, want empty", tc.z, midX, midY)
			}

			// Check every tile touched by the jump between x1 and x2 (exclusive of the stub tiles) is empty,
			// and the stub tiles contain no point inside the jump interval (x1+tol, x2-tol).
			westX := int(math.Floor((x1 + heatmapConnectedWorldHalf) / midEnv.width()))
			eastX := int(math.Floor((x2 + heatmapConnectedWorldHalf) / midEnv.width()))
			tolMerc := 2.0 * px
			for txIdx := westX; txIdx <= eastX; txIdx++ {
				env := heatmapConnectedTileEnvelope(tc.z, txIdx, midY)
				mvt := heatmapConnectedQueryMVT(ctx, t, tx, tc.z, txIdx, midY, params)
				layer := decodeHeatmapConnectedMVT(t, mvt)
				if txIdx > westX && txIdx < eastX {
					if len(layer.Features) != 0 {
						t.Errorf("intermediate tile (%d,%d,%d) has %d features, want 0", tc.z, txIdx, midY, len(layer.Features))
					}
					continue
				}
				for _, f := range layer.Features {
					for _, line := range heatmapConnectedFeatureLinesMerc(f, env, layer.Extent) {
						for _, pt := range line {
							if pt.X > x1+tolMerc && pt.X < x2-tolMerc {
								t.Errorf("tile (%d,%d,%d) has drawn vertex inside jump (x=%.1f, jump=(%.1f..%.1f))",
									tc.z, txIdx, midY, pt.X, x1, x2)
							}
						}
					}
				}
			}
		})
	}

	// Jump-free straight segment of nearly the limit across a z16 tile border stays in both tiles.
	for _, loc := range []struct {
		name string
		lon  float64
		lat  float64
	}{
		{"border_z16_lat48", -30.0, 48.0},
		{"border_z16_lat70", 0.0, 70.0},
	} {
		t.Run(loc.name, func(t *testing.T) {
			userID := heatmapConnectedInsertUser(ctx, t, tx)
			actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
			const z = 16
			x, y := lonLatToTile(loc.lon, loc.lat, z)
			env := heatmapConnectedTileEnvelope(z, x, y)
			yMid := (env.YMin + env.YMax) / 2.0

			// 297 m total (148.5 m west + 148.5 m east of shared border x = env.XMax).
			geomSQL := `
				(SELECT ST_MakeLine(
					ST_Project(m, 148.5, 3 * pi() / 2)::geometry,
					ST_Project(m, 148.5, pi() / 2)::geometry
				)
				FROM (SELECT ST_Transform(ST_SetSRID(ST_MakePoint($6, $7), 3857), 4326)::geography AS m) s)`
			heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
				geomSQL, env.XMax, yMid)

			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              userID,
				"teleport_threshold_m": 300,
			})
			for _, tileX := range []int{x, x + 1} {
				mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, tileX, y, params)
				layer := decodeHeatmapConnectedMVT(t, mvt)
				f, ok := heatmapConnectedFeatureByActivity(layer, actID)
				if !ok {
					t.Fatalf("tile (%d,%d,%d): 297m border-crossing segment missing", z, tileX, y)
				}
				if len(f.Lines) != 1 {
					t.Errorf("tile (%d,%d,%d): got %d polylines, want 1", z, tileX, y, len(f.Lines))
				}
			}
		})
	}
}

// Verifies clipping before jump detection matches splitting the whole track.
func TestMigration_HeatmapConnectedLines_ClipFirstEqualsWholeLine(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	walks := []struct {
		name    string
		seed    uint64
		lon     float64
		lat     float64
		limitM  float64
		nPoints int
	}{
		{"seed1_lat48_300m", 101, -30.0, 48.0, 300.0, 220},
		{"seed2_lat70_300m", 202, 0.0, 70.0, 300.0, 200},
		{"seed3_lat48_150m", 303, -32.0, 48.0, 150.0, 180},
	}

	for _, w := range walks {
		t.Run(w.name, func(t *testing.T) {
			userID := heatmapConnectedInsertUser(ctx, t, tx)
			actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")

			rng := rand.New(rand.NewPCG(w.seed, w.seed^0x9e3779b97f4a7c15))
			origin := heatmapConnectedLonLatToMerc(w.lon, w.lat)
			scale := math.Cosh(math.Abs(origin.Y) / 6378137.0)

			xs := make([]float64, w.nPoints)
			ys := make([]float64, w.nPoints)
			cx, cy := origin.X, origin.Y
			heading := rng.Float64() * 2 * math.Pi
			jumpIndices := map[int]float64{
				30:  w.limitM * 1.15,
				60:  w.limitM * 2.5,
				95:  w.limitM * 4.0,
				96:  w.limitM * 1.8, // consecutive jump
				135: w.limitM * 1.08,
				170: w.limitM * 6.0,
			}
			for i := range w.nPoints {
				xs[i], ys[i] = cx, cy
				if jumpM, isJump := jumpIndices[i]; isJump {
					jumpHeading := rng.Float64() * 2 * math.Pi
					cx += jumpM * scale * math.Cos(jumpHeading)
					cy += jumpM * scale * math.Sin(jumpHeading)
				} else {
					heading += (rng.Float64() - 0.5) * 1.2
					stepM := (0.15 + 0.65*rng.Float64()) * w.limitM
					cx += stepM * scale * math.Cos(heading)
					cy += stepM * scale * math.Sin(heading)
				}
			}

			rowID := heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
				`(SELECT ST_Transform(
					ST_MakeLine(ST_SetSRID(ST_MakePoint(p.x, p.y), 3857) ORDER BY p.ord),
					4326)
				  FROM unnest($6::float8[], $7::float8[]) WITH ORDINALITY AS p(x, y, ord))`,
				xs, ys)

			refLines := heatmapConnectedReadMercLines(ctx, t, tx, `
				SELECT array_agg(ST_X(dp.geom) ORDER BY dp.path[1]),
				       array_agg(ST_Y(dp.geom) ORDER BY dp.path[1])
				FROM (
					SELECT row_number() OVER () AS line_id, s.line
					FROM heatmap_lines hl,
					     LATERAL skadia_heatmap_track_lines(hl.geom_3857, $2) AS s(line)
					WHERE hl.id = $1
				) l
				CROSS JOIN LATERAL ST_DumpPoints(l.line) dp
				GROUP BY l.line_id`, rowID, w.limitM)
			if len(refLines) < 3 {
				t.Fatalf("expected >= 3 reference pieces from whole-line split, got %d", len(refLines))
			}

			var minX, minY, maxX, maxY float64
			minX, minY = math.Inf(1), math.Inf(1)
			maxX, maxY = math.Inf(-1), math.Inf(-1)
			for i := range xs {
				minX = math.Min(minX, xs[i])
				maxX = math.Max(maxX, xs[i])
				minY = math.Min(minY, ys[i])
				maxY = math.Max(maxY, ys[i])
			}

			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              userID,
				"teleport_threshold_m": w.limitM,
			})

			for _, z := range []int{12, 14, 16} {
				n := math.Exp2(float64(z))
				tileSize := (2.0 * heatmapConnectedWorldHalf) / n
				xMinIdx := int(math.Floor((minX + heatmapConnectedWorldHalf) / tileSize))
				xMaxIdx := int(math.Floor((maxX + heatmapConnectedWorldHalf) / tileSize))
				yMinIdx := int(math.Floor((heatmapConnectedWorldHalf - maxY) / tileSize))
				yMaxIdx := int(math.Floor((heatmapConnectedWorldHalf - minY) / tileSize))

				type tileCoord struct{ x, y int }
				var tiles []tileCoord
				for txIdx := xMinIdx; txIdx <= xMaxIdx; txIdx++ {
					for tyIdx := yMinIdx; tyIdx <= yMaxIdx; tyIdx++ {
						tiles = append(tiles, tileCoord{txIdx, tyIdx})
					}
				}
				// Cap z16 tile grid sampling deterministically to keep runtime small.
				if len(tiles) > 20 {
					step := len(tiles) / 20
					var sampled []tileCoord
					for i := 0; i < len(tiles); i += step {
						sampled = append(sampled, tiles[i])
					}
					tiles = sampled
				}

				for _, tc := range tiles {
					env := heatmapConnectedTileEnvelope(z, tc.x, tc.y)
					tol := 1.0 * env.px()
					inCore := func(p heatmapConnectedMercPoint) bool {
						return p.X >= env.XMin+tol && p.X <= env.XMax-tol &&
							p.Y >= env.YMin+tol && p.Y <= env.YMax-tol
					}
					inBounds := func(p heatmapConnectedMercPoint) bool {
						return p.X >= env.XMin && p.X <= env.XMax &&
							p.Y >= env.YMin && p.Y <= env.YMax
					}

					mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, tc.x, tc.y, params)
					layer := decodeHeatmapConnectedMVT(t, mvt)
					var drawn [][]heatmapConnectedMercPoint
					for _, f := range layer.Features {
						drawn = append(drawn, heatmapConnectedFeatureLinesMerc(f, env, layer.Extent)...)
					}

					// Every reference whole-track segment crossing the tile core must be covered by drawn lines.
					for _, rl := range refLines {
						for i := 0; i+1 < len(rl); i++ {
							a, b := rl[i], rl[i+1]
							for _, frac := range []float64{0.0, 0.25, 0.5, 0.75, 1.0} {
								p := heatmapConnectedMercPoint{
									X: a.X + frac*(b.X-a.X),
									Y: a.Y + frac*(b.Y-a.Y),
								}
								if !inCore(p) {
									continue
								}
								if d := heatmapConnectedPointToLinesDist(p, drawn); d > tol {
									t.Fatalf("z=%d tile(%d,%d): whole-track point (%.1f,%.1f) missing from drawn tile (dist=%.2f px > 1 px)",
										z, tc.x, tc.y, p.X, p.Y, d/env.px())
								}
							}
						}
					}

					// Every drawn segment inside tile bounds must run along a reference whole-track line.
					for _, dl := range drawn {
						for i := 0; i+1 < len(dl); i++ {
							a, b := dl[i], dl[i+1]
							for _, frac := range []float64{0.0, 0.25, 0.5, 0.75, 1.0} {
								p := heatmapConnectedMercPoint{
									X: a.X + frac*(b.X-a.X),
									Y: a.Y + frac*(b.Y-a.Y),
								}
								if !inBounds(p) {
									continue
								}
								if d := heatmapConnectedPointToLinesDist(p, refLines); d > tol {
									t.Fatalf("z=%d tile(%d,%d): drawn point (%.1f,%.1f) deviates from whole-track lines by %.2f px (> 1 px)",
										z, tc.x, tc.y, p.X, p.Y, d/env.px())
								}
							}
						}
					}
				}
			}
		})
	}
}

// Verifies a line crossing tile borders continues within the zoom simplification bound.
func TestMigration_HeatmapConnectedLines_NeighbouringTilesContinuity(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Interpolate Y where a polyline crosses vertical line X = targetX.
	crossVertical := func(lines [][]heatmapConnectedPoint, targetX float64) (float64, bool) {
		for _, line := range lines {
			for i := 0; i+1 < len(line); i++ {
				x1, y1 := float64(line[i].X), float64(line[i].Y)
				x2, y2 := float64(line[i+1].X), float64(line[i+1].Y)
				if (x1 <= targetX && x2 >= targetX) || (x2 <= targetX && x1 >= targetX) {
					if x1 == x2 {
						return (y1 + y2) / 2.0, true
					}
					frac := (targetX - x1) / (x2 - x1)
					return y1 + frac*(y2-y1), true
				}
			}
		}
		return 0, false
	}
	// Interpolate X where a polyline crosses horizontal line Y = targetY.
	crossHorizontal := func(lines [][]heatmapConnectedPoint, targetY float64) (float64, bool) {
		for _, line := range lines {
			for i := 0; i+1 < len(line); i++ {
				x1, y1 := float64(line[i].X), float64(line[i].Y)
				x2, y2 := float64(line[i+1].X), float64(line[i+1].Y)
				if (y1 <= targetY && y2 >= targetY) || (y2 <= targetY && y1 >= targetY) {
					if y1 == y2 {
						return (x1 + x2) / 2.0, true
					}
					frac := (targetY - y1) / (y2 - y1)
					return x1 + frac*(x2-x1), true
				}
			}
		}
		return 0, false
	}

	zooms := []struct {
		z         int
		maxOffset float64 // screen pixels
	}{
		{6, 0.5},
		{8, 0.5},
		{9, 0.25},
		{12, 0.25},
		{16, 0.25},
	}

	for _, zc := range zooms {
		t.Run(fmt.Sprintf("z%d", zc.z), func(t *testing.T) {
			userID := heatmapConnectedInsertUser(ctx, t, tx)
			x, y := lonLatToTile(-30.0, 48.0, zc.z)
			env := heatmapConnectedTileEnvelope(zc.z, x, y)
			px := env.px()

			// Wavy line crossing the east border (between x and x+1).
			// Step spacing stays well under 300 m for z >= 12 and uses fine ripples to exercise ST_Simplify.
			nPts := 200
			span := 0.8 * env.width()
			if span/float64(nPts) > 200 {
				span = float64(nPts) * 180
			}
			// Ensure the wavy line still spans well across both sides of the border (at least 80 px each side).
			if span < 160*px {
				nPts = int(math.Ceil(160*px/180)) + 2
				span = float64(nPts) * 180
			}
			yMid := (env.YMin + env.YMax) / 2.0
			actV := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
			heatmapConnectedInsertLine4326(ctx, t, tx, userID, actV, "cycling", nil, "2026-06-01",
				`(SELECT ST_Transform(
					ST_MakeLine(
						ST_SetSRID(ST_MakePoint(
							$6 + (i::float8 / $10 - 0.5) * $8,
							$7 + sin(i * 0.45) * (0.4 * $9) + cos(i * 0.13) * (3.0 * $9)
						), 3857) ORDER BY i
					), 4326)
				  FROM generate_series(0, $10) AS i)`,
				env.XMax, yMid, span, px, nPts)

			// Wavy line crossing the south border (between y and y+1).
			xMid := (env.XMin + env.XMax) / 2.0
			actH := heatmapConnectedInsertActivity(ctx, t, tx, userID, "running")
			heatmapConnectedInsertLine4326(ctx, t, tx, userID, actH, "running", nil, "2026-06-01",
				`(SELECT ST_Transform(
					ST_MakeLine(
						ST_SetSRID(ST_MakePoint(
							$6 + sin(i * 0.45) * (0.4 * $9) + cos(i * 0.13) * (3.0 * $9),
							$7 + (i::float8 / $10 - 0.5) * $8
						), 3857) ORDER BY i
					), 4326)
				  FROM generate_series(0, $10) AS i)`,
				xMid, env.YMin, span, px, nPts)

			for _, limit := range []float64{2000, 300} {
				params := heatmapConnectedJSON(t, map[string]any{
					"user_id":              userID,
					"teleport_threshold_m": limit,
				})

				leftLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, zc.z, x, y, params))
				rightLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, zc.z, x+1, y, params))
				fLeft, okL := heatmapConnectedFeatureByActivity(leftLayer, actV)
				fRight, okR := heatmapConnectedFeatureByActivity(rightLayer, actV)
				if !okL || !okR {
					t.Fatalf("z=%d limit=%.0f vertical border: feature missing (left=%v right=%v)", zc.z, limit, okL, okR)
				}
				yLeft, okCL := crossVertical(fLeft.Lines, float64(heatmapConnectedTileExtent))
				yRight, okCR := crossVertical(fRight.Lines, 0)
				if !okCL || !okCR {
					t.Fatalf("z=%d limit=%.0f vertical border: polyline did not cross border (left=%v right=%v)", zc.z, limit, okCL, okCR)
				}
				offsetV := math.Abs(yLeft-yRight) / heatmapConnectedUnitsPerPx
				if offsetV > zc.maxOffset {
					t.Errorf("z=%d limit=%.0f vertical border offset = %.3f px, want <= %.2f px", zc.z, limit, offsetV, zc.maxOffset)
				}

				bottomLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, zc.z, x, y+1, params))
				fTop, okT := heatmapConnectedFeatureByActivity(leftLayer, actH)
				fBot, okB := heatmapConnectedFeatureByActivity(bottomLayer, actH)
				if !okT || !okB {
					t.Fatalf("z=%d limit=%.0f horizontal border: feature missing (top=%v bottom=%v)", zc.z, limit, okT, okB)
				}
				xTop, okCT := crossHorizontal(fTop.Lines, float64(heatmapConnectedTileExtent))
				xBot, okCB := crossHorizontal(fBot.Lines, 0)
				if !okCT || !okCB {
					t.Fatalf("z=%d limit=%.0f horizontal border: polyline did not cross border (top=%v bottom=%v)", zc.z, limit, okCT, okCB)
				}
				offsetH := math.Abs(xTop-xBot) / heatmapConnectedUnitsPerPx
				if offsetH > zc.maxOffset {
					t.Errorf("z=%d limit=%.0f horizontal border offset = %.3f px, want <= %.2f px", zc.z, limit, offsetH, zc.maxOffset)
				}
			}
		})
	}
}

// Verifies lines inside the 32 px tile buffer are included and farther lines are omitted.
func TestMigration_HeatmapConnectedLines_TileBuffer(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	const z = 14
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	px := env.px()
	y0 := env.YMin + 0.3*env.height()
	y1 := env.YMin + 0.7*env.height()
	x0 := env.XMin + 0.3*env.width()
	x1 := env.XMin + 0.7*env.width()

	insertVert := func(xPos float64) string {
		actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
			`(SELECT ST_Transform(
				ST_MakeLine(
					ST_SetSRID(ST_MakePoint($6::float8, $7::float8 + (i::float8 / 10.0) * ($8::float8 - $7::float8)), 3857)
					ORDER BY i
				), 4326)
			  FROM generate_series(0, 10) AS i)`,
			xPos, y0, y1)
		return actID
	}
	insertHoriz := func(yPos float64) string {
		actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
			`(SELECT ST_Transform(
				ST_MakeLine(
					ST_SetSRID(ST_MakePoint($6::float8 + (i::float8 / 10.0) * ($7::float8 - $6::float8), $8::float8), 3857)
					ORDER BY i
				), 4326)
			  FROM generate_series(0, 10) AS i)`,
			x0, x1, yPos)
		return actID
	}

	nearEast := insertVert(env.XMax + 16*px)
	nearNorth := insertHoriz(env.YMax + 30*px)
	justOutsideWest := insertVert(env.XMin - 34*px)
	farSouth := insertHoriz(env.YMin - 100*px)

	for _, limit := range []float64{2000, 300} {
		params := heatmapConnectedJSON(t, map[string]any{
			"user_id":              userID,
			"teleport_threshold_m": limit,
		})
		layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params))

		fEast, ok := heatmapConnectedFeatureByActivity(layer, nearEast)
		if !ok {
			t.Errorf("limit=%.0f: line 16px outside east edge missing", limit)
		} else if len(fEast.Lines) == 0 || fEast.Lines[0][0].X <= heatmapConnectedTileExtent || fEast.Lines[0][0].X > heatmapConnectedTileExtent+512 {
			t.Errorf("limit=%.0f: line 16px east has unexpected MVT X=%v (want in (8192, 8704])", limit, fEast.Lines)
		}
		if _, ok := heatmapConnectedFeatureByActivity(layer, nearNorth); !ok {
			t.Errorf("limit=%.0f: line 30px outside north edge missing", limit)
		}
		if _, ok := heatmapConnectedFeatureByActivity(layer, justOutsideWest); ok {
			t.Errorf("limit=%.0f: line 34px outside west edge should not be contained", limit)
		}
		if _, ok := heatmapConnectedFeatureByActivity(layer, farSouth); ok {
			t.Errorf("limit=%.0f: line 100px outside south edge should not be contained", limit)
		}
	}
}

// Verifies small recordings and small pieces between jumps stay visible where extent >= 1/8 px.
func TestMigration_HeatmapConnectedLines_SmallRecordingsAndSmallPieces(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	const (
		lon = -30.0
		lat = 48.0
	)
	center := heatmapConnectedLonLatToMerc(lon, lat)
	scale := math.Cosh(math.Abs(center.Y) / 6378137.0)

	// 25 m swimming pool: 6 back-and-forth laps in a 25 m x 10 m rectangle.
	poolAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "swimming")
	poolRow := heatmapConnectedInsertLine4326(ctx, t, tx, userID, poolAct, "swimming", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint(
					$6 + (CASE WHEN i % 2 = 0 THEN 0.0 ELSE 25.0 * $8 END),
					$7 + (i / 2) * (2.0 * $8)
				), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 11) AS i)`,
		center.X, center.Y, scale)

	// 400 m stadium lap: closed oval (start == end), ~140 m long x ~80 m wide.
	stadiumAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "running")
	stadiumRow := heatmapConnectedInsertLine4326(ctx, t, tx, userID, stadiumAct, "running", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint(
					$6 + 70.0 * $8 * cos(2 * pi() * i / 40.0),
					$7 + 40.0 * $8 * sin(2 * pi() * i / 40.0)
				), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 40) AS i)`,
		center.X+5000, center.Y, scale)

	// Large track (~15 km loop) so zoom 0 itself meets >= 1/8 px.
	wideAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	wideRow := heatmapConnectedInsertLine4326(ctx, t, tx, userID, wideAct, "cycling", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint(
					$6 + 7500.0 * $8 * cos(2 * pi() * i / 360.0),
					$7 + 7500.0 * $8 * sin(2 * pi() * i / 360.0)
				), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 360) AS i)`,
		center.X, center.Y+20000, scale)

	// Small 150 m piece between two 20 km jumps, so that the flanks stay outside the checked range at every zoom.
	pieceAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	midPieceX := center.X - 6000
	midPieceY := center.Y - 6000
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, pieceAct, "cycling", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(ARRAY[
			-- West flank (500 m)
			ST_MakePoint($6 - 20500.0 * $8, $7),
			ST_MakePoint($6 - 20250.0 * $8,  $7 + 50.0 * $8),
			ST_MakePoint($6 - 20000.0 * $8,  $7),
			-- Jump 1 (20 km) -> small 150 m middle piece
			ST_MakePoint($6,               $7),
			ST_MakePoint($6 + 75.0 * $8,   $7 + 40.0 * $8),
			ST_MakePoint($6 + 150.0 * $8,  $7),
			-- Jump 2 (20 km) -> east flank (500 m)
			ST_MakePoint($6 + 20150.0 * $8,  $7),
			ST_MakePoint($6 + 20400.0 * $8, $7 - 50.0 * $8),
			ST_MakePoint($6 + 20650.0 * $8, $7)
		]), 3857), 4326)`,
		midPieceX, midPieceY, scale)

	// Measure actual 3857 extents of each recording/piece from PostGIS.
	extentOfRow := func(rowID int64) (ext, cx, cy float64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			SELECT GREATEST(ST_XMax(b) - ST_XMin(b), ST_YMax(b) - ST_YMin(b)),
			       (ST_XMin(b) + ST_XMax(b)) / 2.0,
			       (ST_YMin(b) + ST_YMax(b)) / 2.0
			FROM (SELECT Box2D(geom_3857)::box3d AS b FROM heatmap_lines WHERE id = $1) q`, rowID,
		).Scan(&ext, &cx, &cy); err != nil {
			t.Fatalf("measure extent of row %d: %v", rowID, err)
		}
		return ext, cx, cy
	}

	type target struct {
		name      string
		actID     string
		extentM   float64
		cx, cy    float64
		limitM    float64
		checkMid  bool
		midMinX   float64
		midMaxX   float64
		midCenter heatmapConnectedMercPoint
	}
	poolExt, poolCX, poolCY := extentOfRow(poolRow)
	stadExt, stadCX, stadCY := extentOfRow(stadiumRow)
	wideExt, wideCX, wideCY := extentOfRow(wideRow)
	midExt := 150.0 * scale

	targets := []target{
		{name: "pool_25m", actID: poolAct, extentM: poolExt, cx: poolCX, cy: poolCY, limitM: 2000},
		{name: "stadium_400m", actID: stadiumAct, extentM: stadExt, cx: stadCX, cy: stadCY, limitM: 2000},
		{name: "wide_15km", actID: wideAct, extentM: wideExt, cx: wideCX + 7500.0*scale, cy: wideCY, limitM: 2000},
		{
			name:      "small_piece_between_jumps",
			actID:     pieceAct,
			extentM:   midExt,
			cx:        midPieceX + 75.0*scale,
			cy:        midPieceY,
			limitM:    300,
			checkMid:  true,
			midMinX:   midPieceX - 50.0*scale,
			midMaxX:   midPieceX + 200.0*scale,
			midCenter: heatmapConnectedMercPoint{X: midPieceX + 75.0*scale, Y: midPieceY},
		},
	}

	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			checked := 0
			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              userID,
				"teleport_threshold_m": tg.limitM,
			})
			for z := 0; z <= 16; z++ {
				n := math.Exp2(float64(z))
				tileSize := (2.0 * heatmapConnectedWorldHalf) / n
				px := tileSize / heatmapConnectedPxPerTile
				if tg.extentM < px/8.0 {
					continue
				}
				checked++
				tileX := int(math.Floor((tg.cx + heatmapConnectedWorldHalf) / tileSize))
				tileY := int(math.Floor((heatmapConnectedWorldHalf - tg.cy) / tileSize))
				env := heatmapConnectedTileEnvelope(z, tileX, tileY)
				layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, tileX, tileY, params))
				f, ok := heatmapConnectedFeatureByActivity(layer, tg.actID)
				if !ok {
					t.Errorf("z=%d (extent=%.1fm >= 1/8 px=%.1fm): feature missing", z, tg.extentM, px/8.0)
					continue
				}
				if len(f.Lines) == 0 {
					t.Errorf("z=%d: feature has no polylines", z)
					continue
				}
				if tg.checkMid {
					// Confirm the middle piece itself is drawn, not only the two outer flanks.
					mercLines := heatmapConnectedFeatureLinesMerc(f, env, layer.Extent)
					if d := heatmapConnectedPointToLinesDist(tg.midCenter, mercLines); d > 2.0*px+tg.extentM {
						t.Errorf("z=%d: small middle piece missing (min dist to drawn lines = %.1fm)", z, d)
					}
					foundMidPoly := false
					for _, ml := range mercLines {
						for _, pt := range ml {
							if pt.X >= tg.midMinX-px && pt.X <= tg.midMaxX+px {
								foundMidPoly = true
								break
							}
						}
					}
					if !foundMidPoly {
						t.Errorf("z=%d: no drawn vertex inside middle piece X range [%.1f..%.1f]", z, tg.midMinX, tg.midMaxX)
					}
				}
			}
			if checked == 0 {
				t.Fatalf("no zoom level met >= 1/8 px threshold for %s", tg.name)
			}
		})
	}
}

// Verifies MultiLineString parts are never joined across gaps and SRID 4326 matches 3857.
func TestMigration_HeatmapConnectedLines_TrackLinesMultiLineAndSRID(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Build a 3-part MultiLineString in SRID 4326:
	// - Part 1: 3 points (step 40 m)
	// - Gap of only 5 m (masked privacy zone)
	// - Part 2: 2 points (step 40 m), then a 450 m jump, then 2 points (step 40 m)
	// - Gap of 20 m
	// - Part 3: 3 points (step 40 m)
	buildMultiSQL := `
		WITH pts AS (
			SELECT
				p0,
				ST_Project(p0, 40, pi()/2) AS p1,
				ST_Project(p0, 80, pi()/2) AS p2,
				ST_Project(p0, 85, pi()/2) AS q0,   -- 5 m gap after p2
				ST_Project(p0, 125, pi()/2) AS q1,
				ST_Project(p0, 575, pi()/2) AS q2,  -- 450 m jump inside part 2
				ST_Project(p0, 615, pi()/2) AS q3,
				ST_Project(p0, 635, pi()/2) AS r0,  -- 20 m gap after q3
				ST_Project(p0, 675, pi()/2) AS r1,
				ST_Project(p0, 715, pi()/2) AS r2
			FROM (SELECT ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography AS p0) base
		)
		SELECT ST_Collect(ARRAY[
			ST_MakeLine(ARRAY[p0::geometry, p1::geometry, p2::geometry]),
			ST_MakeLine(ARRAY[q0::geometry, q1::geometry, q2::geometry, q3::geometry]),
			ST_MakeLine(ARRAY[r0::geometry, r1::geometry, r2::geometry])
		]) FROM pts`

	for _, tc := range []struct {
		name         string
		lon          float64
		lat          float64
		limitM       float64
		wantLines    int
		wantPtCounts []int
	}{
		{"lat48_limit300", -30.0, 48.0, 300.0, 4, []int{3, 2, 2, 3}},
		{"lat48_limit2000", -30.0, 48.0, 2000.0, 3, []int{3, 4, 3}},
		{"lat70_limit300", 0.0, 70.0, 300.0, 4, []int{3, 2, 2, 3}},
		{"lat70_limit2000", 0.0, 70.0, 2000.0, 3, []int{3, 4, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readSplit := func(srid int) [][]heatmapConnectedMercPoint {
				t.Helper()
				inputExpr := "m.g"
				if srid == 3857 {
					inputExpr = "ST_Transform(m.g, 3857)"
				}
				return heatmapConnectedReadMercLines(ctx, t, tx, `
					WITH m AS (SELECT (`+buildMultiSQL+`) AS g),
					     split AS (
					         SELECT row_number() OVER () AS idx, ST_Transform(line, 4326) AS g4326
					         FROM m, LATERAL skadia_heatmap_track_lines(`+inputExpr+`, $3) AS line
					     )
					SELECT array_agg(ST_X(dp.geom) ORDER BY dp.path[1]),
					       array_agg(ST_Y(dp.geom) ORDER BY dp.path[1])
					FROM split
					CROSS JOIN LATERAL ST_DumpPoints(g4326) dp
					GROUP BY idx
					ORDER BY idx`, tc.lon, tc.lat, tc.limitM)
			}

			lines4326 := readSplit(4326)
			lines3857 := readSplit(3857)

			if len(lines4326) != tc.wantLines {
				t.Fatalf("SRID 4326 returned %d lines, want %d", len(lines4326), tc.wantLines)
			}
			if len(lines3857) != tc.wantLines {
				t.Fatalf("SRID 3857 returned %d lines, want %d", len(lines3857), tc.wantLines)
			}

			for i := range tc.wantLines {
				if len(lines4326[i]) != tc.wantPtCounts[i] {
					t.Errorf("SRID 4326 line %d has %d points, want %d", i, len(lines4326[i]), tc.wantPtCounts[i])
				}
				if len(lines3857[i]) != tc.wantPtCounts[i] {
					t.Errorf("SRID 3857 line %d has %d points, want %d", i, len(lines3857[i]), tc.wantPtCounts[i])
				}
				if len(lines4326[i]) == len(lines3857[i]) {
					for j := range lines4326[i] {
						dx := math.Abs(lines4326[i][j].X - lines3857[i][j].X)
						dy := math.Abs(lines4326[i][j].Y - lines3857[i][j].Y)
						if dx > 1e-6 || dy > 1e-6 {
							t.Errorf("line %d point %d differs between 4326 and 3857: (%.7f,%.7f) vs (%.7f,%.7f)",
								i, j, lines4326[i][j].X, lines4326[i][j].Y, lines3857[i][j].X, lines3857[i][j].Y)
						}
					}
				}
			}
		})
	}
}

// Verifies date-line tracks across latitudes and zooms, with a negative control against down.sql.
func TestMigration_HeatmapConnectedLines_DateLine(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	_, downSQL := migrationSQLFilesByTopic(t, "heatmap_connected_lines")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Build a synthetic track crossing the antimeridian at lat:
	// 150 steps east of +179.774 up to +179.999 (~25 km in 3857, each step <= 160 m real),
	// crossing 0.002 deg to -179.999 (<= 213 m real, > 180 deg lon),
	// then 150 steps to -179.774 (~25 km in 3857).
	dateLineSQL := `
		(SELECT ST_MakeLine(pt ORDER BY ord)
		 FROM (
			SELECT i AS ord, ST_SetSRID(ST_MakePoint(179.774 + i * 0.0015, $1), 4326) AS pt
			FROM generate_series(0, 150) AS i
			UNION ALL
			SELECT 151 + i AS ord, ST_SetSRID(ST_MakePoint(-179.999 + i * 0.0015, $1), 4326) AS pt
			FROM generate_series(0, 150) AS i
		 ) pts)`

	// checkDateLineTiles returns an error string describing the first fault found, or "" if clean.
	checkDateLineTiles := func(userID string, lat float64, params string, checkZoomsHigh bool) string {
		// z = 0: both halves visible, no segment spans more than half the world or crosses x=4096.
		mvt0 := heatmapConnectedQueryMVT(ctx, t, tx, 0, 0, 0, params)
		layer0 := decodeHeatmapConnectedMVT(t, mvt0)
		if len(layer0.Features) == 0 {
			return "z=0 tile is empty, expected both halves"
		}
		var sawWest, sawEast bool
		halfExtent := float64(layer0.Extent) / 2.0
		for _, f := range layer0.Features {
			for _, line := range f.Lines {
				for i, pt := range line {
					if float64(pt.X) < halfExtent*0.25 {
						sawWest = true
					}
					if float64(pt.X) > halfExtent*1.75 {
						sawEast = true
					}
					if i+1 < len(line) {
						next := line[i+1]
						if math.Abs(float64(next.X-pt.X)) > halfExtent {
							return fmt.Sprintf("z=0 segment spans > half world: x %d -> %d (extent %d)", pt.X, next.X, layer0.Extent)
						}
						if (float64(pt.X) < halfExtent && float64(next.X) > halfExtent) ||
							(float64(pt.X) > halfExtent && float64(next.X) < halfExtent) {
							return fmt.Sprintf("z=0 segment crosses prime meridian: x %d -> %d", pt.X, next.X)
						}
					}
				}
			}
		}
		if !sawWest || !sawEast {
			return fmt.Sprintf("z=0 missing a half (west=%v east=%v)", sawWest, sawEast)
		}

		maxZ := 4
		if checkZoomsHigh {
			maxZ = 16
		}
		for z := 1; z <= maxZ; z++ {
			nTiles := 1 << z
			eastX, tileY := lonLatToTile(179.999, lat, z)
			westX, _ := lonLatToTile(-179.999, lat, z)

			// Near the date line: both edge tiles must show their half and never draw > half the world.
			for _, edge := range []struct {
				label string
				x     int
			}{{"east", eastX}, {"west", westX}} {
				env := heatmapConnectedTileEnvelope(z, edge.x, tileY)
				layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, edge.x, tileY, params))
				if len(layer.Features) == 0 {
					return fmt.Sprintf("z=%d %s edge tile (%d,%d) is empty", z, edge.label, edge.x, tileY)
				}
				for _, f := range layer.Features {
					for _, line := range heatmapConnectedFeatureLinesMerc(f, env, layer.Extent) {
						for i := 0; i+1 < len(line); i++ {
							if math.Abs(line[i+1].X-line[i].X) > heatmapConnectedWorldHalf {
								return fmt.Sprintf("z=%d %s edge tile has segment spanning > half world", z, edge.label)
							}
						}
						// At z=1, check no vertex leaks across the prime meridian (x = 0).
						if z == 1 {
							for _, pt := range line {
								if edge.label == "east" && pt.X < heatmapConnectedWorldHalf*0.5 {
									return fmt.Sprintf("z=1 east tile has stray stroke near prime meridian (x=%.0f)", pt.X)
								}
								if edge.label == "west" && pt.X > -heatmapConnectedWorldHalf*0.5 {
									return fmt.Sprintf("z=1 west tile has stray stroke near prime meridian (x=%.0f)", pt.X)
								}
							}
						}
					}
				}
			}

			// Elsewhere (z = 2..4): tiles between west and east edges must be completely empty.
			if z >= 2 && z <= 4 {
				for midX := 1; midX < nTiles-1; midX++ {
					layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, midX, tileY, params))
					if len(layer.Features) != 0 {
						return fmt.Sprintf("z=%d intermediate tile (%d,%d) has %d features, want 0", z, midX, tileY, len(layer.Features))
					}
				}
			}
		}

		// Also check a high-zoom tile in the middle of the world (lon = 0).
		if checkZoomsHigh {
			midX, midY := lonLatToTile(0.0, lat, 12)
			if len(decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, 12, midX, midY, params)).Features) != 0 {
				return fmt.Sprintf("z=12 middle-of-world tile (%d,%d) has unexpected stroke", midX, midY)
			}
		}
		return ""
	}

	for _, lat := range []float64{17.0, 50.0, 80.0} {
		for _, mode := range []string{"single_old_row", "split_on_save"} {
			t.Run(fmt.Sprintf("lat%.0f_%s", lat, mode), func(t *testing.T) {
				userID := heatmapConnectedInsertUser(ctx, t, tx)
				actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")

				if mode == "single_old_row" {
					if _, err := tx.Exec(ctx, `
						WITH raw AS (SELECT `+dateLineSQL+` AS g)
						INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
						SELECT $2, $3, 'cycling', g, ST_Transform(g, 3857), '2026-06-01'::date FROM raw`,
						lat, userID, actID,
					); err != nil {
						t.Fatalf("insert single old date-line row: %v", err)
					}
				} else {
					var inserted int
					if err := tx.QueryRow(ctx, `
						WITH raw AS (SELECT `+dateLineSQL+` AS g),
						     ins AS (
						         INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
						         SELECT $2, $3, 'cycling', l.geom, ST_Transform(l.geom, 3857), '2026-06-01'::date
						         FROM raw, LATERAL skadia_heatmap_track_lines(raw.g, 2000) AS l(geom)
						         RETURNING id
						     )
						SELECT count(*) FROM ins`, lat, userID, actID,
					).Scan(&inserted); err != nil {
						t.Fatalf("insert split date-line rows: %v", err)
					}
					if inserted != 2 {
						t.Fatalf("skadia_heatmap_track_lines split date-line track into %d rows, want 2", inserted)
					}
				}

				for _, p := range []struct {
					label  string
					params map[string]any
				}{
					{"default", map[string]any{"user_id": userID}},
					{"300m", map[string]any{"user_id": userID, "teleport_threshold_m": 300}},
					{"infinity", map[string]any{"user_id": userID, "teleport_threshold_m": "Infinity"}},
				} {
					if fault := checkDateLineTiles(userID, lat, heatmapConnectedJSON(t, p.params), true); fault != "" {
						t.Errorf("%s: %s", p.label, fault)
					}
				}
			})
		}
	}

	// Negative control against the previous functions (run down.sql inside a savepoint).
	t.Run("negative_control_previous_function", func(t *testing.T) {
		userID := heatmapConnectedInsertUser(ctx, t, tx)
		actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		if _, err := tx.Exec(ctx, `
			WITH raw AS (SELECT `+dateLineSQL+` AS g)
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			SELECT $2, $3, 'cycling', g, ST_Transform(g, 3857), '2026-06-01'::date FROM raw`,
			50.0, userID, actID,
		); err != nil {
			t.Fatalf("insert old date-line row for negative control: %v", err)
		}

		if _, err := tx.Exec(ctx, "SAVEPOINT prev_dateline"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		if _, err := tx.Exec(ctx, downSQL); err != nil {
			t.Fatalf("apply down.sql: %v", err)
		}

		// Previous skadia_heatmap_track_lines only checked geodesic distance, so it failed to split the date line.
		var prevSplitCount int
		if err := tx.QueryRow(ctx, `
			WITH raw AS (SELECT `+dateLineSQL+` AS g)
			SELECT count(*) FROM raw, LATERAL skadia_heatmap_track_lines(raw.g, 2000)`, 50.0,
		).Scan(&prevSplitCount); err != nil {
			t.Fatalf("previous skadia_heatmap_track_lines: %v", err)
		}
		if prevSplitCount != 1 {
			t.Errorf("negative control: expected previous skadia_heatmap_track_lines not to split date line (count=1), got %d", prevSplitCount)
		}

		// Previous heatmap_lines_mvt with Infinity threshold draws a world-spanning stroke caught by checkDateLineTiles.
		prevParams := heatmapConnectedJSON(t, map[string]any{
			"user_id":              userID,
			"teleport_threshold_m": "Infinity",
		})
		if fault := checkDateLineTiles(userID, 50.0, prevParams, false); fault == "" {
			t.Errorf("negative control: checkDateLineTiles did not catch world-spanning fault in previous function")
		}

		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT prev_dateline"); err != nil {
			t.Fatalf("rollback savepoint: %v", err)
		}
	})
}

// Verifies consecutive jumps drop isolated points without creating false connections.
func TestMigration_HeatmapConnectedLines_ConsecutiveJumpsAndIsolatedPoints(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const z = 14
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	originX := env.XMin + 0.15*env.width()
	originY := (env.YMin + env.YMax) / 2.0
	scale := math.Cosh(math.Abs(originY) / 6378137.0)

	// Build a point sequence along X from cumulative step distances in real metres.
	pointsFromSteps := func(stepsM ...float64) ([]float64, []float64) {
		xs := make([]float64, len(stepsM)+1)
		ys := make([]float64, len(stepsM)+1)
		cur := originX
		xs[0], ys[0] = cur, originY
		for i, s := range stepsM {
			cur += s * scale
			xs[i+1], ys[i+1] = cur, originY
		}
		return xs, ys
	}

	cases := []struct {
		name           string
		stepsM         []float64
		wantPolylines  int
		wantPointCount []int // expected point counts from skadia_heatmap_track_lines
		forbiddenX     []float64
	}{
		{
			name:           "jump_after_first",
			stepsM:         []float64{500, 50, 50},
			wantPolylines:  1,
			wantPointCount: []int{3},
			forbiddenX:     []float64{0}, // first point vanishes
		},
		{
			name:           "jump_before_last",
			stepsM:         []float64{50, 50, 500},
			wantPolylines:  1,
			wantPointCount: []int{3},
			forbiddenX:     []float64{600}, // last point vanishes
		},
		{
			name:           "several_jumps_and_isolated_points",
			stepsM:         []float64{50, 450, 450, 450, 50},
			wantPolylines:  2,
			wantPointCount: []int{2, 2},
			forbiddenX:     []float64{500, 950}, // both isolated points vanish
		},
		{
			name:           "all_jumps",
			stepsM:         []float64{450, 450, 450},
			wantPolylines:  0,
			wantPointCount: nil,
		},
		{
			name:           "jumps_at_both_ends_and_middle",
			stepsM:         []float64{450, 50, 450, 450, 50, 450},
			wantPolylines:  2,
			wantPointCount: []int{2, 2},
			forbiddenX:     []float64{0, 950, 1900},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			userID := heatmapConnectedInsertUser(ctx, t, tx)
			actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
			xs, ys := pointsFromSteps(tc.stepsM...)

			rowID := heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
				`(SELECT ST_Transform(
					ST_MakeLine(ST_SetSRID(ST_MakePoint(p.x, p.y), 3857) ORDER BY p.ord),
					4326)
				  FROM unnest($6::float8[], $7::float8[]) WITH ORDINALITY AS p(x, y, ord))`,
				xs, ys)

			// Verify skadia_heatmap_track_lines directly.
			splitLines := heatmapConnectedReadMercLines(ctx, t, tx, `
				SELECT array_agg(ST_X(dp.geom) ORDER BY dp.path[1]),
				       array_agg(ST_Y(dp.geom) ORDER BY dp.path[1])
				FROM (
					SELECT row_number() OVER () AS idx, l.geom
					FROM heatmap_lines hl, LATERAL skadia_heatmap_track_lines(hl.geom_3857, 300) AS l(geom)
					WHERE hl.id = $1
				) s
				CROSS JOIN LATERAL ST_DumpPoints(s.geom) dp
				GROUP BY idx
				ORDER BY idx`, rowID)
			if len(splitLines) != len(tc.wantPointCount) {
				t.Fatalf("track_lines returned %d lines, want %d", len(splitLines), len(tc.wantPointCount))
			}
			for i, wantN := range tc.wantPointCount {
				if len(splitLines[i]) != wantN {
					t.Errorf("track_lines[%d] has %d points, want %d", i, len(splitLines[i]), wantN)
				}
			}

			// Verify MVT tile output.
			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              userID,
				"teleport_threshold_m": 300,
			})
			// Use z=12 so the entire test geometry (up to ~1900 m) fits in one tile.
			z12X, z12Y := lonLatToTile(-30.0, 48.0, 12)
			z12Env := heatmapConnectedTileEnvelope(12, z12X, z12Y)
			layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, 12, z12X, z12Y, params))
			f, ok := heatmapConnectedFeatureByActivity(layer, actID)
			if tc.wantPolylines == 0 {
				if ok {
					t.Fatalf("expected 0 features for all-jumps line, got %d polylines", len(f.Lines))
				}
				return
			}
			if !ok {
				t.Fatalf("expected feature with %d polylines, got none", tc.wantPolylines)
			}
			if len(f.Lines) != tc.wantPolylines {
				t.Fatalf("got %d polylines, want %d", len(f.Lines), tc.wantPolylines)
			}
			mercLines := heatmapConnectedFeatureLinesMerc(f, z12Env, layer.Extent)
			for _, offsetM := range tc.forbiddenX {
				fx := originX + offsetM*scale
				pt := heatmapConnectedMercPoint{X: fx, Y: originY}
				if d := heatmapConnectedPointToLinesDist(pt, mercLines); d < 100.0*scale {
					t.Errorf("isolated point at +%.0fm wrongly connected or present (dist=%.1fm)", offsetM, d/scale)
				}
			}
		})
	}
}

// Verifies repeated points, zero-length lines, empty tiles, and threshold parsing and clamping.
func TestMigration_HeatmapConnectedLines_EdgeInputsAndThresholdParsing(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	const z = 12
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx := (env.XMin + env.XMax) / 2.0
	cy := (env.YMin + env.YMax) / 2.0
	scale := math.Cosh(math.Abs(cy) / 6378137.0)

	// Empty tile: user has no lines at faraway tile.
	farX, farY := lonLatToTile(-150.0, -30.0, z)
	if mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, farX, farY, heatmapConnectedJSON(t, map[string]any{"user_id": userID})); len(mvt) != 0 {
		t.Errorf("empty tile returned %d bytes, want 0", len(mvt))
	}

	// Zero-length line (repeated identical points).
	zeroAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "hiking")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, zeroAct, "hiking", nil, "2026-06-01",
		`ST_GeomFromText('LINESTRING(-30.0 48.0, -30.0 48.0, -30.0 48.0)', 4326)`)

	// Diagonal line whose bounding box overlaps tile (z, x, y) while the line itself misses check_area.
	missAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "hiking")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, missAct, "hiking", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(
			ST_MakePoint($6 - 50000.0, $7 + 50000.0),
			ST_MakePoint($6 + 50000.0, $7 + 150000.0)
		), 3857), 4326)`, cx, cy)
	// A diagonal from south-west to north-east whose bbox contains (x, y) while staying > 25 km away.
	missDiagAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "hiking")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, missDiagAct, "hiking", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(
			ST_MakePoint($6 - 60000.0, $7 - 10000.0),
			ST_MakePoint($6 + 10000.0, $7 + 60000.0)
		), 3857), 4326)`, cx, cy)

	// Repeated consecutive points with 60 m flanks (< 100 m) and a 400 m jump in the middle.
	repAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "running")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, repAct, "running", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(ARRAY[
			ST_MakePoint($6 - 260.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 - 260.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 - 200.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 - 200.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 + 200.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 + 200.0 * $8, $7 + 600.0 * $8),
			ST_MakePoint($6 + 260.0 * $8, $7 + 600.0 * $8)
		]), 3857), 4326)`, cx, cy, scale)

	// Helper to insert a 4-point line with a controlled middle gap (using ST_Project for exact real metres).
	var centerLon, centerLat float64
	if err := tx.QueryRow(ctx,
		`SELECT ST_X(p), ST_Y(p) FROM (SELECT ST_Transform(ST_SetSRID(ST_MakePoint($1, $2), 3857), 4326) AS p) q`,
		cx, cy,
	).Scan(&centerLon, &centerLat); err != nil {
		t.Fatalf("tile center: %v", err)
	}
	insertGap := func(gapM, latShift float64) string {
		actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
		heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
			`(SELECT ST_MakeLine(ARRAY[
				ST_Project(ST_Project(c, $8 / 2.0, 3 * pi() / 2), 60.0, 3 * pi() / 2)::geometry,
				ST_Project(c, $8 / 2.0, 3 * pi() / 2)::geometry,
				ST_Project(c, $8 / 2.0, pi() / 2)::geometry,
				ST_Project(ST_Project(c, $8 / 2.0, pi() / 2), 60.0, pi() / 2)::geometry
			])
			FROM (SELECT ST_SetSRID(ST_MakePoint($6, $7), 4326)::geography AS c) s)`,
			centerLon, centerLat+latShift, gapM)
		return actID
	}

	gap95Act := insertGap(95.0, -0.010)
	gap105Act := insertGap(105.0, -0.005)
	gap2500Act := insertGap(2500.0, 0.005)

	polyCount := func(layer heatmapConnectedLayer, actID string) int {
		f, ok := heatmapConnectedFeatureByActivity(layer, actID)
		if !ok {
			return 0
		}
		return len(f.Lines)
	}

	// Values that must all behave like 2000 (split check skipped for non-date-line tracks).
	like2000 := []struct {
		name   string
		params string
	}{
		{"missing", fmt.Sprintf(`{"user_id":%q}`, userID)},
		{"empty_str", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":""}`, userID)},
		{"spaces", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":"   "}`, userID)},
		{"json_null", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":null}`, userID)},
		{"NaN", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":"NaN"}`, userID)},
		{"Infinity", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":"Infinity"}`, userID)},
		{"neg_Infinity", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":"-Infinity"}`, userID)},
		{"2000", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":2000}`, userID)},
		{"99999", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":99999}`, userID)},
	}
	for _, tc := range like2000 {
		t.Run("limit_"+tc.name, func(t *testing.T) {
			layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, tc.params))
			if got := polyCount(layer, zeroAct); got != 0 {
				t.Errorf("zero-length line rendered %d polylines, want 0", got)
			}
			if got := polyCount(layer, missDiagAct); got != 0 {
				t.Errorf("non-intersecting diagonal rendered %d polylines, want 0", got)
			}
			if got := polyCount(layer, repAct); got != 1 {
				t.Errorf("repeated-points line: got %d polylines, want 1", got)
			}
			if got := polyCount(layer, gap95Act); got != 1 {
				t.Errorf("95m gap: got %d polylines, want 1", got)
			}
			if got := polyCount(layer, gap105Act); got != 1 {
				t.Errorf("105m gap: got %d polylines, want 1", got)
			}
			if got := polyCount(layer, gap2500Act); got != 1 {
				t.Errorf("2500m gap at limit=2000 (split check skipped): got %d polylines, want 1", got)
			}
		})
	}

	// Contrast: 1999 DOES run the split check and splits the 2500 m gap.
	layer1999 := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y,
		fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":1999}`, userID)))
	if got := polyCount(layer1999, gap2500Act); got != 2 {
		t.Errorf("2500m gap at limit=1999: got %d polylines, want 2", got)
	}

	// Values below 100 must all behave like 100 (95 m kept, 105 m split, 400 m repeated-points split).
	like100 := []struct {
		name   string
		params string
	}{
		{"negative", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":-500}`, userID)},
		{"zero", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":0}`, userID)},
		{"50", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":50}`, userID)},
		{"100", fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":100}`, userID)},
	}
	for _, tc := range like100 {
		t.Run("limit_"+tc.name, func(t *testing.T) {
			layer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, tc.params))
			if got := polyCount(layer, zeroAct); got != 0 {
				t.Errorf("zero-length line rendered %d polylines, want 0", got)
			}
			if got := polyCount(layer, missDiagAct); got != 0 {
				t.Errorf("non-intersecting diagonal rendered %d polylines, want 0", got)
			}
			if got := polyCount(layer, repAct); got != 2 {
				t.Errorf("repeated-points line with 400m jump: got %d polylines, want 2", got)
			}
			if got := polyCount(layer, gap95Act); got != 1 {
				t.Errorf("95m gap at limit=100: got %d polylines, want 1", got)
			}
			if got := polyCount(layer, gap105Act); got != 2 {
				t.Errorf("105m gap at limit=100: got %d polylines, want 2", got)
			}
			if got := polyCount(layer, gap2500Act); got != 2 {
				t.Errorf("2500m gap at limit=100: got %d polylines, want 2", got)
			}
		})
	}

	// Non-numeric text must raise an error.
	for _, bad := range []string{"abc", "300m", "not-a-number"} {
		t.Run("invalid_"+bad, func(t *testing.T) {
			if _, err := tx.Exec(ctx, "SAVEPOINT bad_limit"); err != nil {
				t.Fatalf("savepoint: %v", err)
			}
			var mvt []byte
			err := tx.QueryRow(ctx, `SELECT heatmap_lines_mvt($1, $2, $3, $4::json)`,
				z, x, y, fmt.Sprintf(`{"user_id":%q,"teleport_threshold_m":%q}`, userID, bad)).Scan(&mvt)
			if err == nil {
				t.Errorf("teleport_threshold_m=%q succeeded, want error", bad)
			} else if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "22P02" {
				t.Errorf("teleport_threshold_m=%q err = %v, want invalid_text_representation (22P02)", bad, err)
			}
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT bad_limit"); err != nil {
				t.Fatalf("rollback savepoint: %v", err)
			}
		})
	}
}

// Verifies a 200 000-point line with jumps finishes within a 30s statement_timeout.
func TestMigration_HeatmapConnectedLines_VeryLongLinePerformance(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	const z = 12
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx := (env.XMin + env.XMax) / 2.0
	cy := (env.YMin + env.YMax) / 2.0
	scale := math.Cosh(math.Abs(cy) / 6378137.0)

	// Build a 200,000-point line in SQL with 3 jumps of ~500 m (at indices 50000, 100000, 150000).
	// Each segment oscillates by ~2 m per step inside the z12 tile.
	rowID := heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint(
					$6 + ((i / 50000) - 1.5) * (600.0 * $8) + ((i % 50000) % 200) * (1.0 * $8),
					$7 + (((i % 50000) / 200) - 125) * (2.0 * $8)
				), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 199999) AS i)`,
		cx, cy, scale)

	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '30s'`); err != nil {
		t.Fatalf("set statement_timeout: %v", err)
	}

	// Verify 2000 m limit (fast path).
	mvt2000 := heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, heatmapConnectedJSON(t, map[string]any{
		"user_id":              userID,
		"teleport_threshold_m": 2000,
	}))
	f2000, ok := heatmapConnectedFeatureByActivity(decodeHeatmapConnectedMVT(t, mvt2000), actID)
	if !ok || len(f2000.Lines) != 1 {
		t.Fatalf("200k points at limit 2000: present=%v polylines=%d, want 1", ok, len(f2000.Lines))
	}

	// Verify 300 m limit (split path): 3 jumps split into 4 polylines.
	mvt300 := heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, heatmapConnectedJSON(t, map[string]any{
		"user_id":              userID,
		"teleport_threshold_m": 300,
	}))
	f300, ok := heatmapConnectedFeatureByActivity(decodeHeatmapConnectedMVT(t, mvt300), actID)
	if !ok || len(f300.Lines) != 4 {
		t.Fatalf("200k points at limit 300: present=%v polylines=%d, want 4", ok, len(f300.Lines))
	}

	// Verify skadia_heatmap_track_lines directly on 200k points stays linear too.
	var splitCount, totalPts int
	if err := tx.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(ST_NPoints(l.geom)), 0)
		FROM heatmap_lines hl,
		     LATERAL skadia_heatmap_track_lines(hl.geom_3857, 300) AS l(geom)
		WHERE hl.id = $1`, rowID,
	).Scan(&splitCount, &totalPts); err != nil {
		t.Fatalf("skadia_heatmap_track_lines on 200k points: %v", err)
	}
	if splitCount != 4 || totalPts != 200000 {
		t.Errorf("skadia_heatmap_track_lines on 200k points: count=%d totalPts=%d, want 4 and 200000", splitCount, totalPts)
	}
}

// Verifies tile server role access, user isolation, SECURITY DEFINER, search_path and PUBLIC revoke.
func TestMigration_HeatmapConnectedLines_AccessAndSecurity(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tileRole := scopedTileRole(t, ctx, pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Verify function security attributes before switching role.
	oid := tileFunctionOID(ctx, t, tx, "public", "heatmap_lines_mvt")
	state := readTileFunctionState(ctx, t, tx, oid)
	if !state.secDef {
		t.Errorf("heatmap_lines_mvt is not SECURITY DEFINER")
	}
	if !slices.Contains(state.config, tileFunctionSearchPath) {
		t.Errorf("heatmap_lines_mvt proconfig = %v, want %q", state.config, tileFunctionSearchPath)
	}
	if state.publicExec {
		t.Errorf("PUBLIC has EXECUTE on heatmap_lines_mvt")
	}
	var tilesExec bool
	if err := tx.QueryRow(ctx, `SELECT has_function_privilege($1::name, $2::oid, 'EXECUTE')`, tileRole, oid).Scan(&tilesExec); err != nil {
		t.Fatalf("check tile role EXECUTE: %v", err)
	}
	if !tilesExec {
		t.Errorf("%s cannot execute heatmap_lines_mvt", tileRole)
	}
	assertCalledHelpersPinned(ctx, t, tx, "heatmap_lines_mvt", oid)

	// Insert two users with distinct lines in the same z14 tile.
	userA := heatmapConnectedInsertUser(ctx, t, tx)
	userB := heatmapConnectedInsertUser(ctx, t, tx)
	actA := heatmapConnectedInsertActivity(ctx, t, tx, userA, "cycling")
	actB := heatmapConnectedInsertActivity(ctx, t, tx, userB, "running")

	const z = 14
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx, cy := (env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0

	heatmapConnectedInsertLine4326(ctx, t, tx, userA, actA, "cycling", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(ST_MakePoint($6 - 100, $7), ST_MakePoint($6 + 100, $7)), 3857), 4326)`, cx, cy)
	heatmapConnectedInsertLine4326(ctx, t, tx, userB, actB, "running", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(ST_MakePoint($6 - 100, $7 + 50), ST_MakePoint($6 + 100, $7 + 50)), 3857), 4326)`, cx, cy)

	asTileServerRole(ctx, t, tx, tileRole)

	// Missing, blank, malformed, or unknown user_id yields an empty tile.
	for _, params := range []string{
		`{}`,
		`{"user_id":""}`,
		`{"user_id":"   "}`,
		`{"user_id":"not-a-uuid"}`,
		fmt.Sprintf(`{"user_id":%q}`, uuid.NewString()),
	} {
		mvt := heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params)
		if got := mvtFeatureProps(t, mvt, "heatmap_lines"); len(got) != 0 {
			t.Errorf("params %s as %s: got %d features, want 0", params, tileRole, len(got))
		}
	}

	// Each user sees only their own line, at both default and 300 m limits.
	for _, limit := range []float64{2000, 300} {
		for _, tc := range []struct {
			name   string
			userID string
			want   string
		}{
			{"userA", userA, actA},
			{"userB", userB, actB},
		} {
			params := heatmapConnectedJSON(t, map[string]any{
				"user_id":              tc.userID,
				"teleport_threshold_m": limit,
			})
			props := mvtFeatureProps(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params), "heatmap_lines")
			if len(props) != 1 {
				t.Errorf("%s limit=%.0f: got %d features, want 1", tc.name, limit, len(props))
				continue
			}
			if got, _ := props[0]["activity_id"].(string); got != tc.want {
				t.Errorf("%s limit=%.0f: got activity_id=%q, want %q", tc.name, limit, got, tc.want)
			}
		}
	}
}

// Verifies every tile filter matches the activity_id set of the previous function.
func TestMigration_HeatmapConnectedLines_FiltersMatchPreviousFunction(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	_, downSQL := migrationSQLFilesByTopic(t, "heatmap_connected_lines")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	tagA, tagB := uuid.NewString(), uuid.NewString()
	for _, tg := range []struct{ id, name string }{{tagA, "syn-tag-a"}, {tagB, "syn-tag-b"}} {
		if _, err := tx.Exec(ctx, `INSERT INTO tags (id, user_id, name) VALUES ($1, $2, $3)`, tg.id, userID, tg.name); err != nil {
			t.Fatalf("insert tag: %v", err)
		}
	}
	gear1, gear2 := uuid.NewString(), uuid.NewString()
	for _, g := range []struct{ id, name string }{{gear1, "Syn Bike 1"}, {gear2, "Syn Bike 2"}} {
		if _, err := tx.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, $3, 'bike', 'bike')`, g.id, userID, g.name); err != nil {
			t.Fatalf("insert gear: %v", err)
		}
	}

	const z = 12
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx, cy := (env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0

	type actSpec struct {
		sport       string
		sub         string
		date        string
		electric    bool
		commute     bool
		countries   []string
		tags        []string
		primaryGear string
		secondGear  string
	}
	specs := []actSpec{
		{"cycling", "road", "2026-01-10", false, true, []string{"DE"}, []string{tagA}, gear1, ""},
		{"cycling", "gravel_cycling", "2026-02-15", true, false, []string{"FR", "CH"}, []string{tagB}, gear2, ""},
		{"running", "trail", "2026-03-20", false, false, []string{"DE", "AT"}, []string{tagA, tagB}, gear1, gear2},
		{"hiking", "", "2026-04-25", false, false, []string{"IT"}, nil, "", ""},
		{"cycling", "gravel_cycling", "2026-05-30", true, true, []string{}, []string{tagB}, gear2, ""},
		{"running", "street", "2026-06-15", false, true, []string{"CH"}, nil, "", ""},
	}

	actIDs := make([]string, len(specs))
	for i, s := range specs {
		id := uuid.NewString()
		actIDs[i] = id
		var subPtr *string
		if s.sub != "" {
			sub := s.sub
			subPtr = &sub
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, sub_type, started_at, is_electric, is_commute, visited_country_codes, has_gps)
			VALUES ($1, $2, $3, $4, $5::date + time '09:00', $6, $7, $8, true)`,
			id, userID, s.sport, subPtr, s.date, s.electric, s.commute, s.countries,
		); err != nil {
			t.Fatalf("insert activity %d: %v", i, err)
		}
		for _, tg := range s.tags {
			if _, err := tx.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id) VALUES ($1, $2)`, id, tg); err != nil {
				t.Fatalf("insert activity_tag: %v", err)
			}
		}
		if s.primaryGear != "" {
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key) VALUES ($1, $2, $3, 'primary')`,
				userID, id, s.primaryGear,
			); err != nil {
				t.Fatalf("insert primary gear assignment: %v", err)
			}
		}
		if s.secondGear != "" {
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key) VALUES ($1, $2, $3, 'secondary')`,
				userID, id, s.secondGear,
			); err != nil {
				t.Fatalf("insert secondary gear assignment: %v", err)
			}
		}
		// Keep every line strictly inside bounds so both old and new bbox filters see the same rows.
		yOff := float64(i-2) * 200.0
		heatmapConnectedInsertLine4326(ctx, t, tx, userID, id, s.sport, subPtr, s.date,
			`ST_Transform(ST_SetSRID(ST_MakeLine(ST_MakePoint($6 - 200, $7), ST_MakePoint($6 + 200, $7)), 3857), 4326)`,
			cx, cy+yOff)
	}

	filterCases := []struct {
		name   string
		params map[string]any
		want   []int
	}{
		{"all", map[string]any{}, []int{0, 1, 2, 3, 4, 5}},
		{"sport_type", map[string]any{"sport_type": "cycling"}, []int{0, 1, 4}},
		{"sport_type_tuple", map[string]any{"sport_type": "cycling:gravel_cycling,running:trail"}, []int{1, 2, 4}},
		{"sub_type", map[string]any{"sub_type": "road,street"}, []int{0, 5}},
		{"date_from", map[string]any{"date_from": "2026-03-01"}, []int{2, 3, 4, 5}},
		{"date_to", map[string]any{"date_to": "2026-03-20"}, []int{0, 1, 2}},
		{"date_range", map[string]any{"date_from": "2026-02-01", "date_to": "2026-04-30"}, []int{1, 2, 3}},
		{"include_tags", map[string]any{"include_tags": tagA}, []int{0, 2}},
		{"exclude_tags", map[string]any{"exclude_tags": tagB}, []int{0, 3, 5}},
		{"include_gear", map[string]any{"include_gear": gear2}, []int{1, 4}},
		{"exclude_gear", map[string]any{"exclude_gear": gear1}, []int{1, 3, 4, 5}},
		{"country_codes", map[string]any{"country_codes": "DE,IT"}, []int{0, 2, 3}},
		{"is_electric_true", map[string]any{"is_electric": "true"}, []int{1, 4}},
		{"is_electric_false", map[string]any{"is_electric": "false"}, []int{0, 2, 3, 5}},
		{"is_commute_true", map[string]any{"is_commute": "true"}, []int{0, 4, 5}},
		{"is_commute_false", map[string]any{"is_commute": "false"}, []int{1, 2, 3}},
		{"combined", map[string]any{"is_electric": "true", "include_gear": gear2, "is_commute": "true", "sport_type": "cycling:gravel_cycling"}, []int{4}},
		{"overlap", map[string]any{"include_tags": tagA + "," + tagB, "exclude_tags": tagB}, []int{0}},
	}

	queryIDs := func(extra map[string]any) []string {
		t.Helper()
		p := map[string]any{"user_id": userID}
		maps.Copy(p, extra)
		props := mvtFeatureProps(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, heatmapConnectedJSON(t, p)), "heatmap_lines")
		var ids []string
		for _, pr := range props {
			if id, ok := pr["activity_id"].(string); ok {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		return ids
	}

	newResults := make(map[string][]string, len(filterCases))
	for _, fc := range filterCases {
		got := queryIDs(fc.params)
		newResults[fc.name] = got
		var lines []string
		if err := tx.QueryRow(ctx, `SELECT array_agg(activity_id::text ORDER BY activity_id)
            FROM skadia_filtered_map_lines($1) WHERE user_id = $2`, heatmapConnectedJSON(t, fc.params), userID).Scan(&lines); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, lines) {
			t.Errorf("filter %s: tile=%v, lines=%v", fc.name, got, lines)
		}
		var want []string
		for _, idx := range fc.want {
			want = append(want, actIDs[idx])
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("new function filter %s = %d ids, want %d ids", fc.name, len(got), len(want))
		}
	}

	upFilters, downFilters := migrationSQLFilesByTopic(t, "shared_map_line_filters")
	for _, migration := range []string{downFilters, upFilters} {
		if _, err := tx.Exec(ctx, migration); err != nil {
			t.Fatal(err)
		}
		for _, fc := range filterCases {
			if ids := queryIDs(fc.params); !slices.Equal(ids, newResults[fc.name]) {
				t.Errorf("shared filter migration changed %s: %v", fc.name, ids)
			}
		}
	}

	if _, err := tx.Exec(ctx, "SAVEPOINT prev_filters"); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down.sql: %v", err)
	}
	for _, fc := range filterCases {
		prev := queryIDs(fc.params)
		if !slices.Equal(newResults[fc.name], prev) {
			t.Errorf("filter %s: new=%v != previous=%v", fc.name, newResults[fc.name], prev)
		}
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT prev_filters"); err != nil {
		t.Fatalf("rollback savepoint: %v", err)
	}
}

// Verifies down restores previous functions and drops helpers, and up reapplies twice cleanly.
func TestMigration_HeatmapConnectedLines_DownAndUpIdempotent(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tileRole := scopedTileRole(t, ctx, pool)
	upSQL, downSQL := migrationSQLFilesByTopic(t, "heatmap_connected_lines")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	helpers := []string{
		"public.skadia_heatmap_planar_limit(geometry, double precision)",
		"public.skadia_heatmap_may_jump(geometry, double precision)",
		"public.skadia_heatmap_simplify(geometry, double precision)",
	}
	helperExists := func(sig string) bool {
		t.Helper()
		var reg *string
		if err := tx.QueryRow(ctx, `SELECT to_regprocedure($1)::text`, sig).Scan(&reg); err != nil {
			t.Fatalf("lookup %s: %v", sig, err)
		}
		return reg != nil
	}

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	actID := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	const z = 14
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx, cy := (env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, actID, "cycling", nil, "2026-06-01",
		`ST_Transform(ST_SetSRID(ST_MakeLine(ARRAY[
			ST_MakePoint($6 - 200, $7),
			ST_MakePoint($6 - 100, $7 + 60),
			ST_MakePoint($6,       $7 - 60),
			ST_MakePoint($6 + 100, $7 + 60),
			ST_MakePoint($6 + 200, $7)
		]), 3857), 4326)`, cx, cy)
	params := heatmapConnectedJSON(t, map[string]any{"user_id": userID})

	dateLineExpr := `ST_GeomFromText('LINESTRING(179.998 50, 179.999 50, -179.999 50, -179.998 50)', 4326)`
	countDateLineSplit := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM skadia_heatmap_track_lines(`+dateLineExpr+`, 2000)`).Scan(&n); err != nil {
			t.Fatalf("count date-line split: %v", err)
		}
		return n
	}

	// Precondition: up state is active.
	for _, h := range helpers {
		if !helperExists(h) {
			t.Fatalf("helper %s missing before down", h)
		}
	}
	if n := countDateLineSplit(); n != 2 {
		t.Fatalf("before down: date-line split = %d, want 2", n)
	}

	// Execute down.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}
	for _, h := range helpers {
		if helperExists(h) {
			t.Errorf("helper %s still exists after down", h)
		}
	}

	// Previous functions are restored and keep security settings.
	oid := tileFunctionOID(ctx, t, tx, "public", "heatmap_lines_mvt")
	downState := readTileFunctionState(ctx, t, tx, oid)
	if !downState.secDef || !slices.Contains(downState.config, tileFunctionSearchPath) || downState.publicExec {
		t.Errorf("after down: heatmap_lines_mvt state = %+v, want SECURITY DEFINER, pinned search_path, no PUBLIC EXECUTE", downState)
	}
	downLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params))
	if downLayer.Extent != 4096 {
		t.Errorf("after down: extent = %d, want 4096", downLayer.Extent)
	}
	if len(downLayer.Features) != 1 || len(downLayer.Features[0].Lines) != 4 {
		t.Errorf("after down: got %d features / %v polylines, want 1 feature split into 4 two-point pieces",
			len(downLayer.Features), func() int {
				if len(downLayer.Features) == 0 {
					return 0
				}
				return len(downLayer.Features[0].Lines)
			}())
	}
	if n := countDateLineSplit(); n != 1 {
		t.Errorf("after down: previous skadia_heatmap_track_lines date-line split = %d, want 1", n)
	}

	// Execute up twice in a row.
	for i := range 2 {
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("exec up.sql run %d: %v", i+1, err)
		}
	}
	for _, h := range helpers {
		if !helperExists(h) {
			t.Errorf("helper %s missing after up roundtrip", h)
		}
	}
	upState := readTileFunctionState(ctx, t, tx, tileFunctionOID(ctx, t, tx, "public", "heatmap_lines_mvt"))
	if !upState.secDef || !slices.Contains(upState.config, tileFunctionSearchPath) || upState.publicExec {
		t.Errorf("after up: heatmap_lines_mvt state = %+v, want SECURITY DEFINER, pinned search_path, no PUBLIC EXECUTE", upState)
	}
	var tilesExec bool
	if err := tx.QueryRow(ctx, `SELECT has_function_privilege($1::name, $2::oid, 'EXECUTE')`,
		tileRole, tileFunctionOID(ctx, t, tx, "public", "heatmap_lines_mvt")).Scan(&tilesExec); err != nil {
		t.Fatalf("check tile role EXECUTE after up: %v", err)
	}
	if !tilesExec {
		t.Errorf("after up: %s lost EXECUTE on heatmap_lines_mvt", tileRole)
	}
	upLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params))
	if upLayer.Extent != heatmapConnectedTileExtent {
		t.Errorf("after up: extent = %d, want %d", upLayer.Extent, heatmapConnectedTileExtent)
	}
	if len(upLayer.Features) != 1 || len(upLayer.Features[0].Lines) != 1 {
		t.Errorf("after up: expected 1 feature with 1 joined polyline, got %+v", upLayer.Features)
	}
	if n := countDateLineSplit(); n != 2 {
		t.Errorf("after up: skadia_heatmap_track_lines date-line split = %d, want 2", n)
	}
}

// Verifies two-point lines and lines lying directly on a tile border.
func TestMigration_HeatmapConnectedLines_TwoPointLineAndBorderLine(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := heatmapConnectedInsertUser(ctx, t, tx)
	const z = 14
	x, y := lonLatToTile(-30.0, 48.0, z)
	env := heatmapConnectedTileEnvelope(z, x, y)
	cx, cy := (env.XMin+env.XMax)/2.0, (env.YMin+env.YMax)/2.0
	var centerLon, centerLat float64
	if err := tx.QueryRow(ctx,
		`SELECT ST_X(p), ST_Y(p) FROM (SELECT ST_Transform(ST_SetSRID(ST_MakePoint($1, $2), 3857), 4326) AS p) q`,
		cx, cy,
	).Scan(&centerLon, &centerLat); err != nil {
		t.Fatalf("tile center: %v", err)
	}

	// Two-point line below 300 m (150 m) and two-point line above 300 m (450 m).
	short2Act := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, short2Act, "cycling", nil, "2026-06-01",
		`(SELECT ST_MakeLine(c::geometry, ST_Project(c, 150.0, pi()/2)::geometry)
		  FROM (SELECT ST_SetSRID(ST_MakePoint($6, $7), 4326)::geography AS c) s)`,
		centerLon, centerLat)

	long2Act := heatmapConnectedInsertActivity(ctx, t, tx, userID, "cycling")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, long2Act, "cycling", nil, "2026-06-01",
		`(SELECT ST_MakeLine(c::geometry, ST_Project(c, 450.0, pi()/2)::geometry)
		  FROM (SELECT ST_SetSRID(ST_MakePoint($6, $7 + 0.002), 4326)::geography AS c) s)`,
		centerLon, centerLat)

	// Line lying strictly along the east border (x = env.XMax) shared by (x, y) and (x+1, y).
	vertBorderAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "running")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, vertBorderAct, "running", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint($6, $7 + i * $8), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 4) AS i)`,
		env.XMax, env.YMin+0.25*env.height(), 0.125*env.height())

	// Line lying strictly along the south border (y = env.YMin) shared by (x, y) and (x, y+1).
	horizBorderAct := heatmapConnectedInsertActivity(ctx, t, tx, userID, "hiking")
	heatmapConnectedInsertLine4326(ctx, t, tx, userID, horizBorderAct, "hiking", nil, "2026-06-01",
		`(SELECT ST_Transform(
			ST_MakeLine(
				ST_SetSRID(ST_MakePoint($6 + i * $8, $7), 3857) ORDER BY i
			), 4326)
		  FROM generate_series(0, 4) AS i)`,
		env.XMin+0.25*env.width(), env.YMin, 0.125*env.width())

	for _, limit := range []float64{2000, 300} {
		params := heatmapConnectedJSON(t, map[string]any{
			"user_id":              userID,
			"teleport_threshold_m": limit,
		})

		mainLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y, params))
		eastLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x+1, y, params))
		southLayer := decodeHeatmapConnectedMVT(t, heatmapConnectedQueryMVT(ctx, t, tx, z, x, y+1, params))

		if f, ok := heatmapConnectedFeatureByActivity(mainLayer, short2Act); !ok || len(f.Lines) != 1 || len(f.Lines[0]) != 2 {
			t.Errorf("limit=%.0f: 150m 2-point line: ok=%v lines=%v, want 1 polyline of 2 points", limit, ok, f.Lines)
		}
		_, longPresent := heatmapConnectedFeatureByActivity(mainLayer, long2Act)
		wantLong := limit >= 2000
		if longPresent != wantLong {
			t.Errorf("limit=%.0f: 450m 2-point line present=%v, want %v", limit, longPresent, wantLong)
		}

		// Vertical border line must appear in both (x, y) at X~=8192 and (x+1, y) at X~=0.
		fvLeft, okL := heatmapConnectedFeatureByActivity(mainLayer, vertBorderAct)
		fvRight, okR := heatmapConnectedFeatureByActivity(eastLayer, vertBorderAct)
		if !okL || !okR || len(fvLeft.Lines) != 1 || len(fvRight.Lines) != 1 {
			t.Errorf("limit=%.0f: vertical border line missing or split (left=%v/%d right=%v/%d)",
				limit, okL, len(fvLeft.Lines), okR, len(fvRight.Lines))
		} else {
			for _, pt := range fvLeft.Lines[0] {
				if math.Abs(float64(pt.X-heatmapConnectedTileExtent)) > 1 {
					t.Errorf("limit=%.0f: vertical border in left tile X=%d, want ~%d", limit, pt.X, heatmapConnectedTileExtent)
				}
			}
			for _, pt := range fvRight.Lines[0] {
				if math.Abs(float64(pt.X)) > 1 {
					t.Errorf("limit=%.0f: vertical border in right tile X=%d, want ~0", limit, pt.X)
				}
			}
		}

		// Horizontal border line must appear in both (x, y) at Y~=8192 and (x, y+1) at Y~=0.
		fhTop, okT := heatmapConnectedFeatureByActivity(mainLayer, horizBorderAct)
		fhBot, okB := heatmapConnectedFeatureByActivity(southLayer, horizBorderAct)
		if !okT || !okB || len(fhTop.Lines) != 1 || len(fhBot.Lines) != 1 {
			t.Errorf("limit=%.0f: horizontal border line missing or split (top=%v/%d bottom=%v/%d)",
				limit, okT, len(fhTop.Lines), okB, len(fhBot.Lines))
		} else {
			for _, pt := range fhTop.Lines[0] {
				if math.Abs(float64(pt.Y-heatmapConnectedTileExtent)) > 1 {
					t.Errorf("limit=%.0f: horizontal border in top tile Y=%d, want ~%d", limit, pt.Y, heatmapConnectedTileExtent)
				}
			}
			for _, pt := range fhBot.Lines[0] {
				if math.Abs(float64(pt.Y)) > 1 {
					t.Errorf("limit=%.0f: horizontal border in bottom tile Y=%d, want ~0", limit, pt.Y)
				}
			}
		}
	}

	// Verify skadia_heatmap_track_lines directly on 2-point lines.
	var shortSplit, longSplit int
	if err := tx.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM (SELECT ST_MakeLine(c::geometry, ST_Project(c, 150.0, pi()/2)::geometry) AS g) s,
			                      LATERAL skadia_heatmap_track_lines(s.g, 300)),
			(SELECT count(*) FROM (SELECT ST_MakeLine(c::geometry, ST_Project(c, 450.0, pi()/2)::geometry) AS g) s,
			                      LATERAL skadia_heatmap_track_lines(s.g, 300))
		FROM (SELECT ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography AS c) base`,
		centerLon, centerLat,
	).Scan(&shortSplit, &longSplit); err != nil {
		t.Fatalf("track_lines 2-point check: %v", err)
	}
	if shortSplit != 1 || longSplit != 0 {
		t.Errorf("track_lines 2-point counts = (%d, %d), want (1, 0)", shortSplit, longSplit)
	}
}
