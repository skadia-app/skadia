package handler

import (
	"math"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// lmAltitude gives the recording of newTREnv an altitude in which a lift goes up
// 360 m from second 660 to second 840. Before it the way leads 60 m down to the
// lift, after it 60 m away from it. The altitude is noisy.
func (e *rvtEnv) lmAltitude(id string) {
	e.t.Helper()
	e.exec(`UPDATE activity_streams s
		SET altitude_m = 1000 - GREATEST(0, LEAST(t.s, 660) - 600) + 2 * GREATEST(0, LEAST(t.s, 840) - 660)
		                 - GREATEST(0, LEAST(t.s, 900) - 840) + 0.4 * (t.s::int % 2)
		FROM (SELECT time, extract(epoch FROM time - $2::timestamptz) AS s FROM activity_streams WHERE activity_id = $1) t
		WHERE s.activity_id = $1 AND s.time = t.time`, id, rvtStart)
}

// lmLift stores a lift from map data along the recording from second 660 to
// second 840 and returns its segment and version. The map no longer has it.
func (e *rvtEnv) lmLift(id string) (segment, version string) {
	e.t.Helper()
	segment, version = uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO segments (id, name, segment_type, osm_lift_id, created_by) VALUES ($1, 'synthetic lift', 'lift', 9000000004201, $2)`, segment, e.userID)
	e.t.Cleanup(func() { e.exec(`DELETE FROM segments WHERE id = $1`, segment) })
	e.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		SELECT $1, $2, 1, ST_MakeLine(ST_SetSRID(ST_MakePoint(lng, lat), 4326) ORDER BY time), CURRENT_DATE, $3
		FROM activity_streams WHERE activity_id = $4 AND time BETWEEN $5 AND $6 AND lat IS NOT NULL`,
		version, segment, e.userID, id, ewtAt(660), ewtAt(840))
	return segment, version
}

type lmMeters struct{ ascent, descent float64 }

func (e *rvtEnv) lmMetersOf(sql string, args ...any) lmMeters {
	e.t.Helper()
	var m lmMeters
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&m.ascent, &m.descent); err != nil {
		e.t.Fatal(err)
	}
	return m
}

// near allows for the smoothing of the altitude, which rounds off the corners of
// this steep recording.
func (m lmMeters) near(ascent, descent float64) bool {
	return math.Abs(m.ascent-ascent) < 25 && math.Abs(m.descent-descent) < 25
}

// The meters of stored lift rides are calculated again from the recording. The
// rides and the decisions of the user stay, whatever the detection would say
// today: here it has no map data, the map lost the lift, and it can be off.
func TestStreamRecompute_CalculatesStoredLiftMeters(t *testing.T) {
	e, id := newTREnv(t)
	e.lmAltitude(id)
	segment, version := e.lmLift(id)
	confirmed, open := uuid.NewString(), uuid.NewString()
	for effort, from := range map[string]int{confirmed: 600, open: 1200} {
		e.exec(`INSERT INTO segment_efforts (id, activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s, distance_m,
			elevation_gain_m, sport_type, in_leaderboard, is_lift_segment_match, is_method_a_only)
			VALUES ($1, $2, $3, $4, $5, $6, 300, 900, 240, 'alpine_skiing', false, true, true)`,
			effort, id, segment, version, e.userID, ewtAt(from))
	}
	// A ride with an effort, one restored without its effort, one nobody
	// reviewed and one the user rejected. Older versions stored the height
	// between the ends of the window and no descent.
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, source, confirmed, rejected_by_user, segment_effort_id)
		VALUES ($1, $2, $3, 300, 240, 0, 900, 'high', 'osm', true, false, $4),
		       ($1, $5, $6, 120, 999, 0, 500, 'high', 'heuristic', true, false, NULL),
		       ($1, $7, $8, 300, 240, 0, 900, 'high', 'osm', false, false, $9),
		       ($1, $10, $11, 60, 999, 0, 200, 'high', 'heuristic', false, true, NULL)`,
		id, ewtAt(600), ewtAt(900), confirmed, ewtAt(700), ewtAt(820), ewtAt(1200), ewtAt(1500), open, ewtAt(845), ewtAt(895))

	const rides = `SELECT id::text || started_at || ended_at || duration_s || distance_m || confidence || source || confirmed || rejected_by_user || COALESCE(segment_effort_id::text, '-')
		FROM activity_lift_candidates WHERE activity_id = $1 ORDER BY id`
	const efforts = `SELECT id::text || started_at || elapsed_time_s || distance_m || is_method_a_only FROM segment_efforts WHERE activity_id = $1 ORDER BY id`
	const lines = `SELECT id::text FROM heatmap_lines WHERE activity_id = $1 ORDER BY id`
	before := [][]string{e.srRows(rides, id), e.srRows(efforts, id), e.srRows(lines, id)}
	if len(before[0]) != 4 || len(before[1]) != 2 {
		t.Fatalf("thin fixture: %d rides, %d efforts", len(before[0]), len(before[1]))
	}

	for _, tc := range []struct{ name, setup string }{
		{"detection on", `UPDATE activities SET lift_detection_osm_override = NULL WHERE id = $1`},
		{"detection off for the activity", `UPDATE activities SET lift_detection_osm_override = false, lift_detection_heuristic_override = false WHERE id = $1`},
		{"detection off for the account", `UPDATE user_enrichment_settings SET enable_lift_detection = false WHERE user_id = (SELECT user_id FROM activities WHERE id = $1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := *e
			e.t = t
			e.exec(tc.setup, id)
			e.exec(`UPDATE activity_lift_candidates SET ascent_m = 240, descent_m = 0, meters_due_at = DEFAULT WHERE activity_id = $1`, id)
			e.exec(`UPDATE segment_efforts SET elevation_gain_m = 240 WHERE activity_id = $1`, id)
			e.exec(`UPDATE activities SET lift_count = 2, lift_duration_s = 420, lift_distance_m = 1400, lift_ascent_m = 480, lift_descent_m = 0 WHERE id = $1`, id)

			if n, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil || n == 0 {
				t.Fatalf("the sweep started %d jobs, %v", n, err)
			}
			e.srDrain()

			after := [][]string{e.srRows(rides, id), e.srRows(efforts, id), e.srRows(lines, id)}
			for i, what := range []string{"rides", "efforts", "map lines"} {
				if !slices.Equal(before[i], after[i]) {
					t.Errorf("the %s changed:\n%v\n%v", what, before[i], after[i])
				}
			}
			const ride = `SELECT ascent_m, descent_m FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`
			for _, want := range []struct {
				name            string
				start           int
				ascent, descent float64
			}{
				{"with an effort", 600, 360, 0},
				{"without its effort", 700, 240, 0},
				{"not reviewed", 1200, 0, 0},
				{"rejected", 845, 0, 50},
			} {
				if m := e.lmMetersOf(ride, id, ewtAt(want.start)); !m.near(want.ascent, want.descent) {
					t.Errorf("ride %s: %+v, want %.0f up and %.0f down", want.name, m, want.ascent, want.descent)
				}
			}
			if m := e.lmMetersOf(`SELECT (SELECT elevation_gain_m FROM segment_efforts WHERE id = $1), (SELECT elevation_gain_m FROM segment_efforts WHERE id = $2)`, confirmed, open); !m.near(360, 0) {
				t.Errorf("ascent of the efforts = %+v, want 360 and 0", m)
			}
			if m := e.lmMetersOf(`SELECT lift_ascent_m, lift_descent_m FROM activities WHERE id = $1 AND lift_count = 2 AND lift_duration_s = 420 AND lift_distance_m = 1400`, id); !m.near(600, 0) {
				t.Errorf("totals = %+v, want 600 up and 0 down", m)
			}
			if n := e.srCount(`SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND meters_due_at IS NOT NULL`, id); n != 0 || e.srQueued() != 0 {
				t.Errorf("%d rides still due, %d activities queued", n, e.srQueued())
			}
			if n, err := e.h.DB.CountDerivedRecompute(e.ctx, e.userID); err != nil || n != 0 {
				t.Errorf("%d activities left, %v", n, err)
			}
		})
	}
}

// During an update a process of the older version can still take the job. It
// ends it without the lift meters, because it does not know them, and it can
// store rides of its own. Both are made up for.
func TestStreamRecompute_LiftMetersOutliveAnOlderProcess(t *testing.T) {
	e, id := newTREnv(t)
	e.lmAltitude(id)
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $3, 180, 999, 0, 800, 'high', true)`, id, ewtAt(660), ewtAt(840))
	for range 2 {
		if n, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil || n == 0 || e.srRunningJobs() != 1 {
			t.Fatalf("the sweep started %d jobs (%d running), %v", n, e.srRunningJobs(), err)
		}
		// What the older process does with the job.
		e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
		e.exec(`UPDATE background_jobs SET status = 'completed', finished_at = now() WHERE user_id = $1 AND status = 'running'`, e.userID)
	}
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.srDrain()
	const ride = `SELECT ascent_m, descent_m FROM activity_lift_candidates WHERE activity_id = $1`
	if m := e.lmMetersOf(ride, id); !m.near(360, 0) {
		t.Errorf("ride = %+v, want 360 up", m)
	}
}
