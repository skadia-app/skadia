package handler

import (
	"errors"
	"testing"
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
