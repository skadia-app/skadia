//go:build integration

package enrichment

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Stage 1 follows the activity window and clears a value that no longer holds.
func TestRunStage1StoresAerobicDecoupling(t *testing.T) {
	pool := stage1TestPool(t)
	db := &database.DB{Pool: pool}
	userID := stage1TestUser(t, pool)
	id := stage1TestActivity(t, pool, userID)
	read := func() *float64 {
		t.Helper()
		var v *float64
		if err := pool.QueryRow(t.Context(), `SELECT aerobic_decoupling FROM activities WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	run := func(streams []model.StreamPoint, end time.Time) {
		t.Helper()
		data := &model.ActivityData{SportType: "cycling", StartedAt: decouplingStart, EndedAt: end, Streams: streams}
		RunStage1(t.Context(), db, userID, id, data, false, true, TrackSources{}, true, &Stage1Deps{Weather: &fakeWeather{}, Geocoder: &fakeGeocoder{}})
	}
	end := decouplingStart.Add(time.Hour)
	// A hard sprint follows the window that a trim left.
	pts := effort(2*3600, func(s int) (int16, int16) {
		if s > 3600 {
			return int16(s % 2 * 900), 180
		}
		return steady(3600)(s)
	})
	run(pts, end)
	if v := read(); v == nil || math.Abs(*v-21.875) > 0.3 {
		t.Fatalf("stored value = %v, want 21.9", v)
	}
	run(nil, end)
	if v := read(); v == nil {
		t.Error("enrichment without a stream cleared the value")
	}
	run(pts, pts[len(pts)-1].Time)
	if v := read(); v != nil {
		t.Errorf("uneven effort keeps %v, want none", *v)
	}
}
