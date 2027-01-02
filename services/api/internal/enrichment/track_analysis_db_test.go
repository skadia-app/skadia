package enrichment

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The track-analysis fixtures lie on one west-east line far from any other
// test geometry. It is about 109 m long, so the resampling at 10 m or less
// yields a dozen points or more.
const (
	trackTestLat    = 12.3
	trackTestWestLn = -140.5
	trackTestEastLn = -140.499
	trackTestLine   = "LINESTRING(-140.5 12.3, -140.499 12.3)"
)

var bothTrackAnalyses = &model.EnrichmentSettings{EnableSurfaceDetection: true, EnableDifficultyScales: true}

type storedEnrichment struct {
	percentage float64
	hasRanges  bool
}

// insertTrackAnalysisActivity creates a user and an activity; track is the WKT
// of its track, or "" for an activity without one.
func insertTrackAnalysisActivity(t *testing.T, pool *pgxpool.Pool, track string) string {
	t.Helper()
	ctx := context.Background()
	userID := liftTestUser(t, pool)
	activityID := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash)
		VALUES ($1, $2, 'hiking', $3, $4, $5)
	`, activityID, userID, now, now.Add(time.Hour), uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if track != "" {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_tracks (activity_id, track_full, point_count)
			VALUES ($1, ST_GeomFromText($2, 4326), 2)
		`, activityID, track); err != nil {
			t.Fatalf("insert track: %v", err)
		}
	}
	return activityID
}

// insertTrackTestWay stores one way and removes it after the test. columns and
// values name further columns of osm_ways.
func insertTrackTestWay(t *testing.T, pool *pgxpool.Pool, osmID int64, wkt, highway, extraColumns, extraValues string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO osm_ways (osm_id, highway, geom`+extraColumns+`)
		VALUES ($1, $2, ST_GeomFromText($3, 4326)`+extraValues+`)
	`, osmID, highway, wkt); err != nil {
		t.Fatalf("insert way: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = $1`, osmID)
	})
}

func readStoredEnrichments(t *testing.T, pool *pgxpool.Pool, activityID string) map[string]storedEnrichment {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT category, type, percentage, ranges IS NOT NULL
		FROM activity_enrichments WHERE activity_id = $1`, activityID)
	if err != nil {
		t.Fatalf("read enrichments: %v", err)
	}
	defer rows.Close()
	out := map[string]storedEnrichment{}
	for rows.Next() {
		var category, typ string
		var e storedEnrichment
		if err := rows.Scan(&category, &typ, &e.percentage, &e.hasRanges); err != nil {
			t.Fatalf("scan enrichment: %v", err)
		}
		out[category+"/"+typ] = e
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read enrichments: %v", err)
	}
	return out
}

// readEnrichmentRows returns every stored row of an activity with its whole
// content, one text per row.
func readEnrichmentRows(t *testing.T, pool *pgxpool.Pool, activityID string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT concat_ws('|', category, type, percentage, coalesce(length_m::text, '-'), coalesce(ranges::text, '-'))
		FROM activity_enrichments WHERE activity_id = $1 ORDER BY category, type`, activityID)
	if err != nil {
		t.Fatalf("read enrichment rows: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read enrichment rows: %v", err)
	}
	return out
}

func readEnrichmentPath(t *testing.T, pool *pgxpool.Pool, activityID string) string {
	t.Helper()
	var path *string
	if err := pool.QueryRow(context.Background(), `
		SELECT (SELECT path FROM activity_enrichment_meta WHERE activity_id = $1)`, activityID).Scan(&path); err != nil {
		t.Fatalf("read enrichment meta: %v", err)
	}
	if path == nil {
		return ""
	}
	return *path
}

func requireNoShares(t *testing.T, got map[string]storedEnrichment) {
	t.Helper()
	for _, key := range []string{"forest_pct/", "protected_pct/"} {
		if e, ok := got[key]; ok {
			t.Errorf("%s stored as %.1f, want no entry", key, e.percentage)
		}
	}
}

func requirePercentage(t *testing.T, got map[string]storedEnrichment, key string, want float64) {
	t.Helper()
	e, ok := got[key]
	if !ok {
		t.Fatalf("%s missing in %v", key, got)
	}
	if math.Abs(e.percentage-want) > 0.01 {
		t.Errorf("%s = %.3f, want %.3f", key, e.percentage, want)
	}
}

// Without a coverage reader the fallback has no source for forest and
// protected areas. It stores no share for them, also when the way still
// carries values in its old columns: these are not read. The outline of a square
// is no way one takes, although it is nearer.
func TestTrackAnalysisSQL_StoresNoForestOrProtectedShare(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	insertTrackTestWay(t, pool, -8300001, "LINESTRING(-140.5 12.30003, -140.499 12.30003)", "path",
		", surface, sac_scale, forest_pct, protected_area", ", 'gravel', 'mountain_hiking', 80, 1")
	insertTrackTestWay(t, pool, -8300004, "LINESTRING(-140.5 12.3, -140.499 12.3, -140.499 12.299, -140.5 12.3)", "pedestrian",
		", surface, tags", `, 'paving_stones', '{"area":"yes"}'`)

	if err := enrichTrackAnalysisSQL(context.Background(), db, nil, activityID, bothTrackAnalyses); err != nil {
		t.Fatalf("enrichTrackAnalysisSQL: %v", err)
	}

	got := readStoredEnrichments(t, pool, activityID)
	requireNoShares(t, got)
	requirePercentage(t, got, "surface/gravel", 100)
	requirePercentage(t, got, "highway/path", 100)
	requirePercentage(t, got, "sac_scale/T2", 100)
	if path := readEnrichmentPath(t, pool, activityID); path != "sql" {
		t.Errorf("enrichment path = %q, want sql", path)
	}
}

// A fallback result replaces an earlier one completely, shares and ranges
// included. The meta row it leaves keeps the regular backfill from picking the
// activity again. A failed fallback leaves the earlier result as it was.
func TestTrackAnalysisSQL_ReplacesEarlierResult(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	insertTrackTestWay(t, pool, -8300002, trackTestLine, "path", ", surface", ", 'gravel'")
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges) VALUES
			($1, 'forest_pct', '', 61.5, NULL, '[{"from":0,"to":3}]'),
			($1, 'protected_pct', '', 12, NULL, NULL),
			($1, 'surface', 'asphalt', 100, 110, '[{"from":0,"to":11}]')`, activityID); err != nil {
		t.Fatalf("insert earlier result: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
		VALUES ($1, 'graph', $2)`, activityID, surfaceResampleM); err != nil {
		t.Fatalf("insert earlier meta: %v", err)
	}

	earlier := readEnrichmentRows(t, pool, activityID)
	if len(earlier) != 3 {
		t.Fatalf("earlier result = %v, want three rows", earlier)
	}

	failing := &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO activity_enrichment_meta")}
	err := enrichTrackAnalysisSQL(ctx, failing, nil, activityID, bothTrackAnalyses)
	if err == nil || !strings.Contains(err.Error(), "enrichment meta") {
		t.Fatalf("enrichTrackAnalysisSQL with a failing meta write: err = %v, want the meta write to fail", err)
	}
	if kept := readEnrichmentRows(t, pool, activityID); !slices.Equal(kept, earlier) {
		t.Errorf("earlier result after a failed fallback = %v, want it unchanged: %v", kept, earlier)
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "graph" {
		t.Errorf("enrichment path after a failed fallback = %q, want graph", path)
	}

	if err := enrichTrackAnalysisSQL(ctx, &database.DB{Pool: pool}, nil, activityID, bothTrackAnalyses); err != nil {
		t.Fatalf("enrichTrackAnalysisSQL: %v", err)
	}
	got := readStoredEnrichments(t, pool, activityID)
	requireNoShares(t, got)
	requirePercentage(t, got, "surface/gravel", 100)
	for key, e := range got {
		if e.hasRanges {
			t.Errorf("%s kept ranges after the fallback", key)
		}
	}
	if _, ok := got["surface/asphalt"]; ok {
		t.Error("earlier surface entry survived the fallback")
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "sql" {
		t.Errorf("enrichment path = %q, want sql", path)
	}
}

func TestTrackAnalysisSQL_DifficultyOnly(t *testing.T) {
	pool := testdb.Open(t)
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	insertTrackTestWay(t, pool, -8300003, trackTestLine, "path",
		", surface, sac_scale, forest_pct, protected_area", ", 'gravel', 'mountain_hiking', 80, 1")

	settings := &model.EnrichmentSettings{EnableDifficultyScales: true}
	if err := enrichTrackAnalysisSQL(context.Background(), &database.DB{Pool: pool}, nil, activityID, settings); err != nil {
		t.Fatalf("enrichTrackAnalysisSQL: %v", err)
	}

	got := readStoredEnrichments(t, pool, activityID)
	requirePercentage(t, got, "sac_scale/T2", 100)
	if len(got) != 1 {
		t.Errorf("stored entries = %v, want the difficulty scale only", got)
	}
}

// The fallback reads a via-ferrata grade like the graph path: a valid grade
// counts on any way, and "unknown" stands only on a via ferrata whose grade is
// missing or unreadable. Each track point counts for one of the two at most,
// and every share relates to all track points, also those without a way.
func TestTrackAnalysisSQL_StoresKnownViaFerrataGrade(t *testing.T) {
	pool := testdb.Open(t)
	// A track of about 1088 m, apart from the other fixtures.
	const west, east = -140.52, -140.51
	stretch := func(from, to float64) string {
		at := func(f float64) float64 { return west + f*(east-west) }
		return fmt.Sprintf("LINESTRING(%.7f 12.3, %.7f 12.3)", at(from), at(to))
	}
	activityID := insertTrackAnalysisActivity(t, pool, stretch(0, 1))
	// Four ways of different length. Between the second and the third the
	// track has no way for a fifth of its length.
	insertTrackTestWay(t, pool, -8300011, stretch(0, 0.20), "via_ferrata", ", via_ferrata_scale, mtb_scale", ", '3', '2'")
	insertTrackTestWay(t, pool, -8300012, stretch(0.20, 0.35), "via_ferrata", "", "")
	insertTrackTestWay(t, pool, -8300013, stretch(0.55, 0.65), "via_ferrata", ", via_ferrata_scale", ", 'steep'")
	insertTrackTestWay(t, pool, -8300014, stretch(0.65, 1), "path", ", via_ferrata_scale, sac_scale", ", '2', 'mountain_hiking'")

	if err := enrichTrackAnalysisSQL(context.Background(), &database.DB{Pool: pool}, nil, activityID, bothTrackAnalyses); err != nil {
		t.Fatalf("enrichTrackAnalysisSQL: %v", err)
	}

	got := readStoredEnrichments(t, pool, activityID)
	graded, onPath, unknown := got["vf_scale/K3"].percentage, got["vf_scale/K2"].percentage, got["vf_unknown/"].percentage
	// A track point stands for just under one percent, so a point more or
	// less at a border stays within the tolerance. Points of the gap within
	// the match tolerance of a way still count for it: twice 25 m of 1088 m.
	const tolerance = 2.0
	gapMatched := 2 * surfaceMatchToleranceM / 1088 * 100
	for _, share := range []struct {
		name      string
		got, want float64
	}{
		{"K3", graded, 20},
		{"K2", onPath, 35},
		{"unknown", unknown, 15 + 10 + gapMatched},
		// The rest of the gap has no way; it lowers the sum, not the base.
		{"K3 + K2 + unknown", graded + onPath + unknown, 80 + gapMatched},
	} {
		if math.Abs(share.got-share.want) > tolerance {
			t.Errorf("%s = %.2f, want %.2f (+/- %.1f) in %v", share.name, share.got, share.want, tolerance, got)
		}
	}
	// The other scales still count the points of their own way.
	requirePercentage(t, got, "mtb_scale/S2", graded)
	requirePercentage(t, got, "sac_scale/T2", onPath)
	for key := range got {
		if strings.HasPrefix(key, "vf_scale/") && key != "vf_scale/K3" && key != "vf_scale/K2" {
			t.Errorf("unexpected %s in %v", key, got)
		}
	}
}

// An activity without a track yields no entry. The meta row is written all the
// same, so the result counts as computed.
func TestTrackAnalysisSQL_NoResultStillWritesMeta(t *testing.T) {
	pool := testdb.Open(t)
	activityID := insertTrackAnalysisActivity(t, pool, "")

	if err := enrichTrackAnalysisSQL(context.Background(), &database.DB{Pool: pool}, nil, activityID, bothTrackAnalyses); err != nil {
		t.Fatalf("enrichTrackAnalysisSQL: %v", err)
	}

	if got := readStoredEnrichments(t, pool, activityID); len(got) != 0 {
		t.Errorf("stored entries = %v, want none", got)
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "sql" {
		t.Errorf("enrichment path = %q, want sql", path)
	}
}

// trackTestStream follows the fixture line with a point about every 5 m.
func trackTestStream() []EnrichmentStreamPoint {
	const n = 23
	stream := make([]EnrichmentStreamPoint, n)
	for i := range n {
		lng := trackTestWestLn + (trackTestEastLn-trackTestWestLn)*float64(i)/float64(n-1)
		stream[i] = EnrichmentStreamPoint{Lat: new(trackTestLat), Lng: &lng}
	}
	return stream
}

// trackTestGraph holds one gravel path under the fixture line.
func trackTestGraph(forestPct int) *graph.Graph {
	return graph.BuildFromWays([]graph.RawWay{{
		OSMID: 1,
		Coords: []graph.Coord{
			{Lat: trackTestLat, Lon: trackTestWestLn - 0.001},
			{Lat: trackTestLat, Lon: trackTestEastLn + 0.001},
		},
		Tags:       graph.RawTags{Highway: "path", Surface: "gravel"},
		Enrichment: graph.RawEnrichment{ForestPct: forestPct},
	}}, nil)
}

func TestTrackAnalysisGraph_EmptyResampledTrackReplacesEarlierResult(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	g := trackTestGraph(60)
	graphAt := func(float64, float64) *graph.Graph { return g }
	point := trackTestStream()[0]
	for name, stream := range map[string][]EnrichmentStreamPoint{
		"one visible point": {point},
		"stationary GPS":    {point, point},
	} {
		t.Run(name, func(t *testing.T) {
			activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
			if err := enrichTrackAnalysisGraph(ctx, db, graphAt, activityID, trackTestStream(), bothTrackAnalyses); err != nil {
				t.Fatalf("initial track analysis: %v", err)
			}
			earlier := readStoredEnrichments(t, pool, activityID)
			requirePercentage(t, earlier, "forest_pct/", 60)
			requirePercentage(t, earlier, "protected_pct/", 0)
			requirePercentage(t, earlier, "surface/gravel", 100)
			if _, err := pool.Exec(ctx, `UPDATE activity_enrichment_meta
				SET computed_at = '2000-01-01' WHERE activity_id = $1`, activityID); err != nil {
				t.Fatalf("date earlier result: %v", err)
			}

			if err := enrichTrackAnalysisGraph(ctx, db, graphAt, activityID, stream, bothTrackAnalyses); err != nil {
				t.Fatalf("reanalyze empty track: %v", err)
			}
			if got := readStoredEnrichments(t, pool, activityID); len(got) != 0 {
				t.Errorf("stored entries = %v, want none for the visible track", got)
			}
			var refreshed bool
			if err := pool.QueryRow(ctx, `SELECT path = 'graph' AND computed_at > '2000-01-01'
				FROM activity_enrichment_meta WHERE activity_id = $1`, activityID).Scan(&refreshed); err != nil {
				t.Fatalf("read updated meta: %v", err)
			}
			if !refreshed {
				t.Error("empty result did not refresh graph metadata")
			}
		})
	}
}

func TestTrackAnalysisGraph_EmptyResampledTrackRollsBackOnFailure(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	g := trackTestGraph(60)
	graphAt := func(float64, float64) *graph.Graph { return g }
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	if err := enrichTrackAnalysisGraph(ctx, &database.DB{Pool: pool}, graphAt, activityID, trackTestStream(), bothTrackAnalyses); err != nil {
		t.Fatalf("initial track analysis: %v", err)
	}
	earlier := readEnrichmentRows(t, pool, activityID)
	if len(earlier) == 0 {
		t.Fatal("initial track analysis stored no rows")
	}

	failing := &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO activity_enrichment_meta")}
	err := enrichTrackAnalysisGraph(ctx, failing, graphAt, activityID, trackTestStream()[:1], bothTrackAnalyses)
	if err == nil || !strings.Contains(err.Error(), "enrichment meta") {
		t.Fatalf("reanalyze empty track with failing meta: err = %v, want meta write failure", err)
	}
	if got := readEnrichmentRows(t, pool, activityID); !slices.Equal(got, earlier) {
		t.Errorf("rows after failed reanalysis = %v, want unchanged %v", got, earlier)
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "graph" {
		t.Errorf("enrichment path = %q, want graph", path)
	}
}

// The graph path measures a share once a stretch of the track lies on a way.
// Without one it stores no share, while surfaces and the meta row stay.
func TestTrackAnalysisGraph_StoresSharesOnlyWhenMeasured(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	everywhere := func(g *graph.Graph) func(lat, lng float64) *graph.Graph {
		return func(float64, float64) *graph.Graph { return g }
	}
	// One centimetre before the end: only the last resampled point qualifies.
	const lastPointFrom = trackTestEastLn - 1e-7

	cases := []struct {
		name        string
		graphAt     func(lat, lng float64) *graph.Graph
		wantShares  bool
		wantForest  float64
		wantSurface map[string]bool
		wantHighway map[string]bool
		// Entries of a way matched at a single point: they cover no stretch.
		wantNoRanges map[string]bool
	}{
		{
			name:        "no way matched",
			graphAt:     func(float64, float64) *graph.Graph { return nil },
			wantSurface: map[string]bool{"surface/offroad": true},
			wantHighway: map[string]bool{"highway/offroad": true},
		},
		{
			name: "way matched at the last point only",
			graphAt: func(_, lng float64) *graph.Graph {
				if lng < lastPointFrom {
					return nil
				}
				return trackTestGraph(60)
			},
			wantSurface:  map[string]bool{"surface/offroad": true, "surface/gravel": true},
			wantHighway:  map[string]bool{"highway/offroad": true, "highway/path": true},
			wantNoRanges: map[string]bool{"surface/gravel": true, "highway/path": true},
		},
		{
			name:        "ways without forest",
			graphAt:     everywhere(trackTestGraph(0)),
			wantShares:  true,
			wantForest:  0,
			wantSurface: map[string]bool{"surface/gravel": true},
			wantHighway: map[string]bool{"highway/path": true},
		},
		{
			name:        "ways in forest",
			graphAt:     everywhere(trackTestGraph(60)),
			wantShares:  true,
			wantForest:  60,
			wantSurface: map[string]bool{"surface/gravel": true},
			wantHighway: map[string]bool{"highway/path": true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			activityID := insertTrackAnalysisActivity(t, pool, "")
			if err := enrichTrackAnalysisGraph(ctx, db, tc.graphAt, activityID, trackTestStream(), bothTrackAnalyses); err != nil {
				t.Fatalf("enrichTrackAnalysisGraph: %v", err)
			}

			got := readStoredEnrichments(t, pool, activityID)
			if tc.wantShares {
				requirePercentage(t, got, "forest_pct/", tc.wantForest)
				requirePercentage(t, got, "protected_pct/", 0)
			} else {
				requireNoShares(t, got)
			}
			// Surfaces and way types cover the whole track in every case, each
			// with its stretches.
			for prefix, want := range map[string]map[string]bool{"surface/": tc.wantSurface, "highway/": tc.wantHighway} {
				var sum float64
				for key, e := range got {
					if !strings.HasPrefix(key, prefix) {
						continue
					}
					if !want[key] {
						t.Errorf("unexpected %s in %v", key, got)
					}
					if e.hasRanges == tc.wantNoRanges[key] {
						t.Errorf("%s: has ranges = %v, want %v", key, e.hasRanges, !tc.wantNoRanges[key])
					}
					sum += e.percentage
				}
				for key := range want {
					if _, ok := got[key]; !ok {
						t.Errorf("%s missing in %v", key, got)
					}
				}
				if math.Abs(sum-100) > 0.01 {
					t.Errorf("%s shares add up to %.3f, want 100", prefix, sum)
				}
			}
			if path := readEnrichmentPath(t, pool, activityID); path != "graph" {
				t.Errorf("enrichment path = %q, want graph", path)
			}
		})
	}
}
