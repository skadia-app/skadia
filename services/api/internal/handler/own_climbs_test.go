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
	check := func(step string, end, gain float64) {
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
	}
	recompute := func() {
		t.Helper()
		if err := h.DB.RecomputeLiftStats(ctx, userID, id); err != nil {
			t.Fatal(err)
		}
	}
	allEnd, allGain := climbEnd+1500, 100+375.0

	check("before a lift is known", allEnd, allGain)
	var lift string
	if err := owner.QueryRow(context.Background(), `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $3, $4, 375, 0, 1500, 'high', true) RETURNING id`,
		id, liftStart, liftEnd, int(liftEnd.Sub(liftStart).Seconds())).Scan(&lift); err != nil {
		t.Fatal(err)
	}
	recompute()
	check("confirmed lift", climbEnd, 100)

	exec(`UPDATE activities SET exclude_lift_subtraction = true WHERE id = $1`, id)
	check("activity counts its lifts", allEnd, allGain)
	exec(`UPDATE activities SET exclude_lift_subtraction = false WHERE id = $1`, id)

	exec(`UPDATE activity_lift_candidates SET rejected_by_user = true, confirmed = false WHERE id = $1`, lift)
	recompute()
	check("rejected lift", allEnd, allGain)
}
