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

// Without positions nothing that needs a track is left.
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

	if got := e.srSnapshot(id); len(got.Efforts)+len(got.Stops)+len(got.Climbs)+len(got.Laps)+len(got.Intervals) != 0 {
		t.Errorf("results without a track: %+v", got)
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
