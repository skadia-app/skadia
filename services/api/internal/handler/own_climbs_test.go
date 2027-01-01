package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// An activity climbs on its own up to a lift, rides it and goes down again.
func TestClimbsLeaveOutLifts(t *testing.T) {
	owner := testdb.Open(t)
	pool, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}, Config: &HandlerConfig{DeploymentProfile: "full"}}
	fixture := &database.DB{Pool: owner}
	userID := insertTestUser(t, owner)
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), userID), userID, false)
	id := insertMinimalActivity(t, fixture, userID)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var start time.Time
	if err := owner.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE id = $1`, id).Scan(&start); err != nil {
		t.Fatal(err)
	}

	var points []model.StreamPoint
	now, distance, altitude := start, 0.0, 800.0
	leg := func(seconds int, speed, gradientPct float64) (from, to time.Time) {
		from = now
		for range seconds / 5 {
			now = now.Add(5 * time.Second)
			distance += speed * 5
			altitude += speed * 5 * gradientPct / 100
			points = append(points, model.StreamPoint{
				Time: now, SpeedMS: new(speed), DistanceM: new(distance), AltitudeM: new(altitude),
			})
		}
		return from, now
	}
	leg(200, 4, 0)
	leg(500, 2, 10) // 1000 m
	climbEnd := distance
	liftStart, _ := leg(300, 2.5, 25)
	leg(120, 0, 0) // the lift stands still
	_, liftEnd := leg(300, 2.5, 25)
	leg(600, 8, -9)
	insertStreams(t, fixture, id, points)
	exec(`UPDATE activities SET sport_type = 'cycling', ended_at = $2, elapsed_time_s = $3, moving_time_s = 1900 WHERE id = $1`,
		id, now, int(now.Sub(start).Seconds()))
	if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, id, enrichment.StreamEnrichmentSettings{EnableAscentDetection: true, FailOnModuleError: true}); err != nil {
		t.Fatal(err)
	}

	type detail struct {
		LiftMovingTimeS *int `json:"lift_moving_time_s"`
	}
	get := func(handle http.HandlerFunc, into any) {
		t.Helper()
		rec := httptest.NewRecorder()
		handle(rec, injectChiURLParam(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil), "id", id))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, end, gain float64, movingInLift int) {
		t.Helper()
		var got []model.Climb
		get(h.GetActivityClimbs, &got)
		if len(got) != 1 || math.Abs(got[0].EndDistanceM-end) > 40 || math.Abs(got[0].ElevationGainM-gain) > 10 {
			t.Errorf("%s: climbs = %+v, want one that ends at %.0f m with %.0f m of ascent", step, got, end, gain)
			return
		}
		batch, err := h.DB.GetActivitiesAsMapBatch(ctx, userID, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		single, err := h.DB.GetOwnedRuleInput(ctx, userID, id)
		if err != nil {
			t.Fatal(err)
		}
		// A request can name the activity in another notation.
		for name, tc := range map[string]struct {
			id    string
			input map[string]any
		}{"batch": {id, batch[id]}, "single": {strings.ToUpper(id), single}} {
			input := tc.input
			if err := database.LeaveLiftsOutOfClimbs(ctx, pool, userID, map[string]map[string]any{tc.id: input}); err != nil {
				t.Fatal(err)
			}
			if input["climb_count"] != 1 || got[0].Category != string(rune('0'+input["climb_category_max"].(int))) || input["has_hc_climb"] != false {
				t.Errorf("%s: %s rule input = %v climbs, category %v; the table shows %+v",
					step, name, input["climb_count"], input["climb_category_max"], got[0])
			}
		}
		var activity detail
		get(h.GetActivity, &activity)
		if movingInLift == 0 && activity.LiftMovingTimeS != nil ||
			movingInLift > 0 && (activity.LiftMovingTimeS == nil || math.Abs(float64(*activity.LiftMovingTimeS-movingInLift)) > 10) {
			t.Errorf("%s: moving time in lifts = %v, want %d s", step, activity.LiftMovingTimeS, movingInLift)
		}
	}
	recompute := func() {
		t.Helper()
		if err := h.DB.RecomputeLiftStats(ctx, userID, id); err != nil {
			t.Fatal(err)
		}
	}
	allEnd, allGain := climbEnd+1500, 100+375.0

	check("before a lift is known", allEnd, allGain, 0)
	var lift string
	if err := owner.QueryRow(context.Background(), `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $3, $4, 375, 0, 1500, 'high', true) RETURNING id`,
		id, liftStart, liftEnd, int(liftEnd.Sub(liftStart).Seconds())).Scan(&lift); err != nil {
		t.Fatal(err)
	}
	recompute()
	check("confirmed lift", climbEnd, 100, 600)

	exec(`UPDATE activities SET exclude_lift_subtraction = true WHERE id = $1`, id)
	check("activity counts its lifts", allEnd, allGain, 600)
	exec(`UPDATE activities SET exclude_lift_subtraction = false WHERE id = $1`, id)

	exec(`UPDATE activity_lift_candidates SET rejected_by_user = true, confirmed = false WHERE id = $1`, lift)
	recompute()
	check("rejected lift", allEnd, allGain, 0)
}

// The average speed without lifts divides by the moving time minus that of the
// lifts. What is left must be the time of the own way, whatever the moving time
// of the activity comes from.
func TestLiftMovingTimeFitsTheMovingTime(t *testing.T) {
	owner := testdb.Open(t)
	pool, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}, Config: &HandlerConfig{DeploymentProfile: "full"}}
	fixture := &database.DB{Pool: owner}
	userID := insertTestUser(t, owner)
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), userID), userID, false)

	const own = 1200
	for _, tc := range []struct {
		name, origin  string
		timer, moving int
		events        bool
		decision      string
	}{
		// 1200 s of own way, 300 s and 200 s in the moving lift, 90 s in the
		// standing one and a pause of 120 s in which the lift goes on.
		{name: "device timer", origin: "device_session", timer: 1790, moving: 1790, events: true},
		{name: "device timer without events", origin: "device_session", moving: 1790},
		{name: "device timer of unknown origin", timer: 1790, moving: 1790, events: true},
		{name: "movement below the device timer", origin: "stream_min", timer: 1910, moving: 1820, events: true},
		{name: "movement", origin: "parser_derived", moving: 1820},
		{name: "derived from the recording", origin: "device_session", timer: 1910, moving: 1700, events: true, decision: "recording"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertMinimalActivity(t, fixture, userID)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			var start time.Time
			if err := owner.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE id = $1`, id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			var points []model.StreamPoint
			now, distance := start, 0.0
			leg := func(seconds int, speed float64) time.Time {
				for range seconds / 5 {
					now = now.Add(5 * time.Second)
					distance += speed * 5
					points = append(points, model.StreamPoint{
						Time: now, SpeedMS: new(speed), DistanceM: new(distance), Lat: new(40 + distance/111_195), Lng: new(20.0),
					})
				}
				return now
			}
			liftStart := leg(own/2, 5)
			leg(150, 5)
			leg(90, 0)
			leg(150, 5)
			pauseStart := now
			now, distance = now.Add(115*time.Second), distance+115*5
			pauseEnd := leg(5, 5)
			liftEnd := leg(200, 5)
			leg(own/2, 5)
			insertStreams(t, fixture, id, points)
			elapsed := int(now.Sub(start).Seconds())
			exec(`UPDATE activities SET sport_type = 'cycling', ended_at = $2, elapsed_time_s = $3, timer_time_s = NULLIF($4, 0), moving_time_s = $5 WHERE id = $1`,
				id, now, elapsed, tc.timer, tc.moving)
			exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
			if tc.origin != "" {
				exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, file_origin)
					VALUES ($1, $2, 'moving_time', COALESCE(NULLIF($3, ''), 'file'), 'user', $4)`, id, userID, tc.decision, tc.origin)
			}
			if tc.events {
				exec(`INSERT INTO activity_events (activity_id, timestamp, event, event_type) VALUES ($1, $2, 0, 4), ($1, $3, 0, 0)`,
					id, pauseStart, pauseEnd)
			}
			exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
				VALUES ($1, $2, $3, $4, 375, 0, 3100, 'high', true)`, id, liftStart, liftEnd, int(liftEnd.Sub(liftStart).Seconds()))
			if err := h.DB.RecomputeLiftStats(ctx, userID, id); err != nil {
				t.Fatal(err)
			}

			answer := func(method, body string, handle http.HandlerFunc) {
				t.Helper()
				rec := httptest.NewRecorder()
				handle(rec, injectChiURLParam(httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader(body)), "id", id))
				var got model.Activity
				if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
					t.Fatalf("%s: status %d, %v: %s", method, rec.Code, err, rec.Body)
				}
				if got.LiftMovingTimeS == nil || got.MovingTimeS == nil {
					t.Fatalf("%s: moving time %v, in lifts %v", method, got.MovingTimeS, got.LiftMovingTimeS)
				}
				if left := *got.MovingTimeS - *got.LiftMovingTimeS; *got.MovingTimeS != tc.moving || left < own-15 || left > own+15 {
					t.Errorf("%s: %d s of %d s are left without the lift, want %d s", method, left, *got.MovingTimeS, own)
				}
			}
			answer(http.MethodGet, "", h.GetActivity)
			// The page replaces its data with the answer to an edit.
			answer(http.MethodPatch, `{"visibility":"private"}`, h.UpdateActivity)
		})
	}
}
