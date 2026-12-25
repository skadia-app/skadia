package importer

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	indoorWarmUpS, indoorPhaseS, indoorHardPhases = 60, 50, 12
	indoorDurationS                               = indoorWarmUpS + 2*indoorHardPhases*indoorPhaseS
)

// indoorData is a synthetic indoor session: a warm-up, then hard and easy phases
// of the same length. It has power and distance; altitude rises evenly.
func indoorData(sport, hash string, altitude bool) *model.ActivityData {
	d := &model.ActivityData{
		FileHash: hash, FileFormat: "fit", SportType: sport, IsIndoor: true,
		StartedAt: ivStart, EndedAt: ivStart.Add(indoorDurationS * time.Second),
		ElapsedTimeS: indoorDurationS, MovingTimeS: indoorDurationS, DistanceM: indoorDurationS * 3,
	}
	for s := 0; s <= indoorDurationS; s++ {
		power := int16(130)
		if s >= indoorWarmUpS && (s-indoorWarmUpS)/indoorPhaseS%2 == 0 {
			power = 310
		}
		p := model.StreamPoint{
			Time: ivStart.Add(time.Duration(s) * time.Second), PowerW: new(power),
			SpeedMS: new(3.0), DistanceM: new(float64(s) * 3),
		}
		if altitude {
			p.AltitudeM = new(100 + float64(s)*0.25)
		}
		d.Streams = append(d.Streams, p)
	}
	return d
}

// detectionRules creates one notifying rule per condition; ruleApplied reports
// whether one of them applied to an import.
func (e *ivEnv) detectionRules(conditions ...string) {
	e.t.Helper()
	for _, c := range conditions {
		e.exec(`INSERT INTO automation_rules (user_id, name, trigger_event, is_active, conditions, actions)
			VALUES ($1, $2, 'on_enrichment_complete', true, $2::text::jsonb, '[{"action":"notify","params":{"template":"Synthetic"}}]')`, e.user, c)
	}
}

func (e *ivEnv) ruleApplied(condition string) bool {
	e.t.Helper()
	return e.count(`SELECT times_applied FROM automation_rules WHERE user_id = $1 AND conditions = $2::text::jsonb`, e.user, condition) > 0
}

func (e *ivEnv) count(sql string, args ...any) (n int) {
	e.t.Helper()
	if err := e.db.Pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%q: %v", sql, err)
	}
	return n
}

func condition(field, op, value string) string {
	return fmt.Sprintf(`[{"field": %q, "op": %q, "value": %s}]`, field, op, value)
}

// Intervals and climbs do not need positions, so an indoor recording gets them,
// and rules about them and about what an indoor recording cannot have apply.
func TestImportWithoutGPS_Detections(t *testing.T) {
	intervals := condition("has_structured_intervals", "eq", "true")
	noIntervals := condition("has_structured_intervals", "eq", "false")
	climbs := condition("climb_count", "gt", "0")
	noClimbs := condition("climb_count", "eq", "0")
	// Nothing here can exist without positions.
	positions := []string{
		condition("stop_count", "eq", "0"), condition("has_summit", "eq", "false"), condition("has_lift", "eq", "false"),
		condition("detected_lap_count", "eq", "0"), condition("border_crossing_count", "eq", "0"),
	}
	for name, tc := range map[string]struct {
		data            *model.ActivityData
		off             bool // stops and intervals switched off
		applied, silent []string
	}{
		"interval session":           {data: indoorData("cycling", "indoor-ride", false), applied: []string{intervals, noClimbs}, silent: []string{noIntervals, climbs}},
		"treadmill with altitude":    {data: indoorData("running", "treadmill", true), applied: []string{climbs}, silent: []string{noClimbs}},
		"treadmill without altitude": {data: indoorData("running", "treadmill-flat", false), applied: []string{noClimbs}, silent: []string{climbs}},
		"no points": {
			data:    &model.ActivityData{FileHash: "no-points", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Hour), ElapsedTimeS: 3600},
			applied: []string{noIntervals, noClimbs}, silent: []string{intervals, climbs},
		},
		// What was not looked for remains unknown.
		"switched off": {data: indoorData("cycling", "indoor-off", false), off: true, applied: []string{noClimbs}, silent: []string{intervals, noIntervals}},
		"pool":         {data: indoorData("swimming", "pool", false), off: true, silent: []string{intervals, noIntervals, climbs, noClimbs}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			if tc.off {
				e.exec(`INSERT INTO user_enrichment_settings (user_id, enable_stop_detection, enable_interval_detection) VALUES ($1, false, false)`, e.user)
			}
			e.detectionRules(append([]string{intervals, noIntervals, climbs, noClimbs}, positions...)...)
			id, _ := e.importNew(tc.data, StrategySkip)
			for _, c := range append(tc.applied, positions...) {
				if !e.ruleApplied(c) {
					t.Errorf("rule %s did not apply", c)
				}
			}
			for _, c := range tc.silent {
				if e.ruleApplied(c) {
					t.Errorf("rule %s applied", c)
				}
			}
			if t.Failed() {
				var blocked []string
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT rule_unavailable_sources FROM activities WHERE id = $1`, id).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				t.Logf("unavailable sources: %v", blocked)
			}
		})
	}
}

// A file without GPS that replaces one with GPS leaves nothing behind that came
// from the positions, also with every detection switched off.
func TestImportWithoutGPS_ReplacesRecordingWithGPS(t *testing.T) {
	e := newIVEnv(t)
	outdoor := indoorData("cycling", "replaced", false)
	outdoor.HasGPS, outdoor.IsIndoor = true, false
	outdoor.StartLat, outdoor.StartLng = ivLat0, ivLng0
	for i := range outdoor.Streams {
		p := &outdoor.Streams[i]
		p.Lat, p.Lng = new(ivLat0+*p.DistanceM/geo.MetersPerDegreeLat), new(ivLng0+1e-6*math.Sin(float64(i)))
		if i%60 == 0 {
			outdoor.TrackPoints = append(outdoor.TrackPoints, model.TrackPoint{Lat: *p.Lat, Lng: *p.Lng})
		}
	}
	id, _ := e.importNew(outdoor, StrategySkip)
	e.exec(`INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s) VALUES ($1, $2, $2::timestamptz + interval '1 minute', 60)`, id, ivStart)
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $2::timestamptz + interval '5 minutes', 300, 100, 0, 200, 'high', true)`, id, ivStart)
	e.exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, lat, lng) VALUES
		($1, 'summit', 'Synthetic Peak', 'N', 990000000001, 1, 1), ($1, 'settlement', 'Synthetic Village', 'N', 990000000002, 1, 1)`, id)
	e.exec(`INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges)
		VALUES ($1, 'surface', 'synthetic', 100, 80, '[{"from":1,"to":4}]')`, id)
	e.exec(`INSERT INTO activity_detected_laps (activity_id, lap_number, start_time, end_time, elapsed_time_s)
		VALUES ($1, 1, $2, $2::timestamptz + interval '1 minute', 60)`, id, ivStart)
	var segment string
	if err := e.db.Pool.QueryRow(e.ctx, `INSERT INTO segments (created_by, name, sport_group, segment_type) VALUES ($1, 'synthetic', 'bike', 'standard') RETURNING id`, e.user).Scan(&segment); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.exec(`DELETE FROM segments WHERE id = $1`, segment) })
	e.exec(`INSERT INTO segment_versions (segment_id, version_number, track, valid_from)
		VALUES ($1, 1, ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)', 4326), '2000-01-01')`, segment)
	e.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type, in_leaderboard)
		SELECT $1, id, $2, $3, $4, 60, 'cycling', 'generic', false FROM segment_versions WHERE segment_id = $1`, segment, id, e.user, ivStart)
	left := func() (tables []string) {
		t.Helper()
		for _, table := range []string{"activity_stops", "activity_lift_candidates", "activity_geo_tags", "activity_enrichments", "activity_detected_laps", "segment_efforts"} {
			where := ""
			if table == "segment_efforts" {
				where = " AND superseded_at IS NULL"
			}
			if e.count(`SELECT count(*) FROM `+table+` WHERE activity_id = $1`+where, id) > 0 {
				tables = append(tables, table)
			}
		}
		return tables
	}
	if got := left(); len(got) != 6 {
		t.Fatalf("thin fixture: only %v", got)
	}
	e.exec(`INSERT INTO user_enrichment_settings (user_id, enable_stop_detection, enable_lift_detection, enable_lap_detection, enable_summit_detection, enable_surface_detection)
		VALUES ($1, false, false, false, false, false)
		ON CONFLICT (user_id) DO UPDATE SET enable_stop_detection = false, enable_lift_detection = false, enable_lap_detection = false,
			enable_summit_detection = false, enable_surface_detection = false`, e.user)

	if replaced, _ := e.importNew(indoorData("cycling", "replaced", false), StrategyReplaceAll); replaced != id {
		t.Fatalf("activity %s instead of %s was written", replaced, id)
	}
	if got := left(); len(got) != 0 {
		t.Errorf("results of the replaced recording left in %v", got)
	}
	if n := e.count(`SELECT count(*) FROM activity_intervals WHERE activity_id = $1`, id); n == 0 {
		t.Error("no intervals from the new recording")
	}
}
