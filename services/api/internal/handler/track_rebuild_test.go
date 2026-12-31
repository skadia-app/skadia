package handler

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// trStale stores results that no point of the activity supports.
func (e *rvtEnv) trStale(id string) {
	e.t.Helper()
	e.exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, lat, lng)
		VALUES ($1, 'summit', 'Synthetic Peak', 'N', 990000000001, 1, 1)`, id)
	e.exec(`INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges)
		VALUES ($1, 'surface', 'synthetic', 100, 80, '[{"from":1,"to":4}]')`, id)
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $2::timestamptz + interval '5 minutes', 300, 100, 0, 200, 'high', true)`, id, rvtStart)
	e.exec(`UPDATE activities SET lift_count = 1, visited_country_codes = '{ZZ}', start_city = 'Synthetic City', start_country_code = 'ZZ' WHERE id = $1`, id)
	e.exec(`DELETE FROM heatmap_lines WHERE activity_id = $1`, id)
	e.exec(`DELETE FROM heatmap_points WHERE activity_id = $1`, id)
}

// trLeft counts what is left of trStale.
func (e *rvtEnv) trLeft(id string) int {
	e.t.Helper()
	return e.srCount(`SELECT
		(SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1 AND name = 'Synthetic Peak') +
		(SELECT count(*) FROM activity_enrichments WHERE activity_id = $1 AND type = 'synthetic') +
		(SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1) +
		(SELECT count(*) FROM activities WHERE id = $1 AND (lift_count > 0 OR 'ZZ' = ANY(visited_country_codes) OR start_city IS NOT NULL))`, id)
}

func (e *rvtEnv) trQueueRebuild(id string) {
	e.t.Helper()
	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, rebuild_track_at) VALUES ($1, $2, clock_timestamp())
		ON CONFLICT (activity_id) DO UPDATE SET requested_at = clock_timestamp(), rebuild_track_at = clock_timestamp()`, id, e.userID)
	if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
		e.t.Fatal(err)
	}
}

func newTREnv(t *testing.T) (*rvtEnv, string) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	e.exec(`UPDATE user_enrichment_settings SET enable_stop_detection = true, enable_ascent_detection = true,
		enable_lap_detection = true, enable_lift_detection = true WHERE user_id = $1`, e.userID)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	e.srDrain()
	return e, id
}

// A recompute alone keeps what the track gave. With the request it is renewed,
// also after a process that ended in between, and the request ends.
func TestTrackRebuild_RenewsTrackResultsOnce(t *testing.T) {
	e, id := newTREnv(t)
	e.ecSegment(300, 1200)
	e.trStale(id)
	stale := e.trLeft(id)

	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`, id, e.userID)
	if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
		t.Fatal(err)
	}
	e.srRun()
	if n := e.trLeft(id); n != stale {
		t.Fatalf("a recompute without the request left %d of %d stale results", n, stale)
	}

	e.trQueueRebuild(id)
	rebuilds := 0
	srSetHook(t, func(stage, _ string) error {
		if stage != "rebuilt" {
			return nil
		}
		if rebuilds++; rebuilds == 1 {
			return errors.New("synthetic failure after the rebuild")
		}
		return nil
	})
	e.srRun()
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND rebuild_track_at IS NOT NULL`, id); n != 1 {
		t.Fatalf("the failed run ended the request")
	}
	e.trStale(id)
	e.srDrain()
	if rebuilds != 2 || e.srQueued() != 0 {
		t.Fatalf("%d rebuilds, %d queue rows; want 2 and 0", rebuilds, e.srQueued())
	}
	if n := e.trLeft(id); n != 0 {
		t.Errorf("%d stale results left", n)
	}
	if n := e.srCount(`SELECT count(*) FROM heatmap_lines WHERE activity_id = $1`, id); n == 0 {
		t.Error("heatmap not rebuilt")
	}
	if got := e.srSnapshot(id); len(got.Efforts) != 1 || len(got.Climbs) == 0 {
		t.Errorf("segment efforts and climbs after the rebuild: %+v", got)
	}
}

// Without positions nothing that needs a track is left. Climbs and intervals
// come from the remaining altitude, distance and heart rate.
func TestTrackRebuild_WithoutPositions(t *testing.T) {
	e, id := newTREnv(t)
	e.ecSegment(300, 1200)
	e.trQueueRebuild(id)
	e.srDrain()
	if got := e.srSnapshot(id); len(got.Efforts) != 1 || len(got.Climbs) == 0 {
		t.Fatalf("thin fixture: %+v", got)
	}

	e.exec(`UPDATE activity_streams SET lat = NULL, lng = NULL WHERE activity_id = $1`, id)
	e.trStale(id)
	e.trQueueRebuild(id)
	e.srDrain()

	got := e.srSnapshot(id)
	if len(got.Efforts)+len(got.Stops)+len(got.Laps) != 0 {
		t.Errorf("results without a track: %+v", got)
	}
	if len(got.Climbs) == 0 {
		t.Error("no climbs from the remaining altitude and distance")
	}
	if n := e.trLeft(id); n != 0 {
		t.Errorf("%d stale results left", n)
	}
	if n := e.srCount(`SELECT (SELECT count(*) FROM activity_tracks WHERE activity_id = $1) + (SELECT count(*) FROM heatmap_lines WHERE activity_id = $1)
		+ (SELECT count(*) FROM activities WHERE id = $1 AND (has_gps OR start_location IS NOT NULL))`, id); n != 0 {
		t.Errorf("track, heatmap or position left")
	}
	if e.srQueued() != 0 {
		t.Error("queue not empty")
	}
}

// The lifts that a trim cuts off leave the totals, also where no detection
// follows. A lift that stays does not refer to a removed effort. A sport without
// lifts keeps none.
func TestTrackRebuild_LiftTotalsWithoutDetection(t *testing.T) {
	for name, tc := range map[string]struct {
		change       string
		counted, own int
	}{
		"detection off": {`UPDATE user_enrichment_settings SET enable_lift_detection = false WHERE user_id = (SELECT user_id FROM activities WHERE id = $1)`, 1, 2},
		"virtual":       {`UPDATE activities SET is_virtual = true WHERE id = $1`, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			e, id := newTREnv(t)
			for _, at := range []int{600, 3000} {
				e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
					VALUES ($1, $2, $3, 200, 100, 0, 200, 'high', true)`, id, ewtAt(at), ewtAt(at+200))
			}
			e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed, source, segment_effort_id)
				VALUES ($1, $2, $3, 200, 100, 0, 200, 'high', true, 'osm', gen_random_uuid())`, id, ewtAt(900), ewtAt(1100))
			if err := e.h.DB.RecomputeLiftStats(e.ctx, e.userID, id); err != nil {
				t.Fatal(err)
			}
			e.exec(tc.change, id)
			e.srDrain()
			lifts := func() int {
				return e.srCount(`SELECT lift_count FROM activities WHERE id = $1 AND lift_ascent_m = 100 * lift_count`, id)
			}
			if n := lifts(); n != 2 {
				t.Fatalf("thin fixture: %d lifts counted", n)
			}

			e.ewtTrim(id, 0, 1800)
			e.srDrain()
			if n := lifts(); n != tc.counted {
				t.Errorf("%d lifts counted after the trim, want %d", n, tc.counted)
			}
			if n := e.srCount(`SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND confirmed AND segment_effort_id IS NULL`, id); n != tc.own {
				t.Errorf("%d confirmed lifts without a removed effort, want %d", n, tc.own)
			}
		})
	}
}

// trCoverage gives the process coverage grids over the tile of the test
// walk: forest north of a latitude, a protection class everywhere.
func (e *rvtEnv) trCoverage(forestNorthOf float64) {
	e.t.Helper()
	const rows = 1000
	h := coverage.FCOVHeader{
		Magic: [4]byte{'F', 'C', 'O', 'V'}, ResM: 100, Rows: rows, Cols: 1,
		MinLat: -49, MinLon: -128, MaxLat: -48, MaxLon: -127,
	}
	forest, protected := make([]uint8, rows), make([]uint8, rows)
	for row := range forest {
		if float64(h.MinLat)+(float64(row)+0.5)/rows > forestNorthOf {
			forest[row] = 1
		}
		protected[row] = 2
	}
	dir := e.t.TempDir()
	for layer, cells := range map[string][]uint8{coverage.LayerForest: forest, coverage.LayerProtected: protected} {
		if err := coverage.WriteFCOV(filepath.Join(dir, layer, "-49_-128.bin"), h, cells); err != nil {
			e.t.Fatalf("write coverage file: %v", err)
		}
	}
	handle := coverage.NewReloadable(dir, 16)
	e.t.Cleanup(handle.Close)
	e.h.CoverageReader = handle
}

// trShares returns the stored forest and protected shares of an activity
// that was analysed without routing tiles.
func (e *rvtEnv) trShares(id string) (forest, protected float64) {
	e.t.Helper()
	err := e.pool.QueryRow(e.ctx, `
		SELECT (SELECT percentage FROM activity_enrichments WHERE activity_id = $1 AND category = 'forest_pct'),
		       (SELECT percentage FROM activity_enrichments WHERE activity_id = $1 AND category = 'protected_pct')
		FROM activity_enrichment_meta WHERE activity_id = $1 AND path = 'sql'`, id).Scan(&forest, &protected)
	if err != nil {
		e.t.Fatalf("read the shares of a fallback result: %v", err)
	}
	return forest, protected
}

// Without routing tiles a rebuild measures the forest and the protected share
// with the coverage grids of the process, and so does a recompute of the
// activity. Only the shown track is measured: the part a trim hides does not
// count.
func TestTrackRebuild_MeasuresSharesOfTheShownTrack(t *testing.T) {
	e, id := newTREnv(t)
	const wayID = -8303001
	e.exec(`INSERT INTO osm_ways (osm_id, highway, surface, geom) VALUES ($1, 'path', 'gravel',
		ST_SetSRID(ST_MakeLine(ST_MakePoint($2::float8, $3::float8), ST_MakePoint($2::float8, $3::float8 + 0.04)), 4326))`,
		wayID, rvtLng0, rvtLat0)
	t.Cleanup(func() { e.exec(`DELETE FROM osm_ways WHERE osm_id = $1`, wayID) })
	// The walk leads 4290 m north. The forest begins after 2780 m; the first
	// half hour of the walk ends after 1950 m.
	e.trCoverage(rvtLat0 + 0.025)

	e.trQueueRebuild(id)
	e.srDrain()
	forest, protected := e.trShares(id)
	if forest < 25 || forest > 45 || protected != 100 {
		t.Fatalf("shares after the rebuild = %v and %v, want about a third forest and 100 protected", forest, protected)
	}

	// The summary returns the share as it was measured.
	data, err := e.h.DB.GetOwnedTrackSummary(e.ctx, e.userID, id, true, true)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := buildTrackSummary(data.Enrichments, data.GeoTags, data.EnrichmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if summary.ForestPct == nil || *summary.ForestPct != forest || summary.ProtectedPct == nil || *summary.ProtectedPct != 100 ||
		summary.GraphSnapUsed == nil || *summary.GraphSnapUsed {
		t.Errorf("summary = %+v, want the stored shares %v and 100 of a fallback result", summary, forest)
	}

	e.exec(`DELETE FROM activity_enrichments WHERE activity_id = $1 AND category IN ('forest_pct', 'protected_pct')`, id)
	// The stages of a recompute of the whole activity, entered after its
	// capability check: the test database has no imported map.
	r := activityRecompute{h: e.h, activityID: id, userID: e.userID, scope: recomputeScopeFlags{allScope: true, doGeoData: true}}
	act, err := r.reload(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.enrichFromTotals(e.ctx, storedEnrichmentData(act)); err != nil {
		t.Fatal(err)
	}
	if got, gotProtected := e.trShares(id); got != forest || gotProtected != 100 {
		t.Errorf("shares after a recompute = %v and %v, want %v and 100 again", got, gotProtected, forest)
	}

	e.ewtTrim(id, 0, 1800)
	e.srDrain()
	if got, gotProtected := e.trShares(id); got != 0 || gotProtected != 100 {
		t.Errorf("shares of the trimmed track = %v and %v, want a measured 0 and 100", got, gotProtected)
	}
}
