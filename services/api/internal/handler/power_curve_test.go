package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// insertPowerSamples stores one sample per second; a negative value stores a
// point without power.
func insertPowerSamples(t *testing.T, db *database.DB, activityID string, start time.Time, watts []int16) {
	t.Helper()
	points := make([]model.StreamPoint, len(watts))
	for i, w := range watts {
		points[i].Time = start.Add(time.Duration(i) * time.Second)
		if w >= 0 {
			points[i].PowerW = &w
		}
	}
	if err := db.InsertStreams(t.Context(), activityID, points); err != nil {
		t.Fatal(err)
	}
}

// powerCurve reads the cycling power curve of March 2026.
func powerCurve(t *testing.T, h *Handler, account string) map[int]float64 {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stats/power-curve?from=2026-03-01&to=2026-03-31&sport_type=cycling", nil)
	rec := httptest.NewRecorder()
	h.GetPowerCurve(rec, withUserCtx(req, account))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
	}
	var resp model.PowerCurveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[int]float64{}
	for _, p := range resp.Points {
		got[p.DurationS] = p.PowerW
	}
	return got
}

// Freewheeling keeps its place in time, whether it is stored as 0 W or was
// dropped by an earlier import, and samples of two activities never share a
// window.
func TestGetPowerCurveCountsFreewheeling(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	block := func(coasting int16) []int16 {
		watts := make([]int16, 90)
		for i := range watts {
			watts[i] = 300
			if i >= 30 && i < 60 {
				watts[i] = coasting
			}
		}
		return watts
	}
	for name, coasting := range map[string]int16{"recorded zeros": 0, "dropped zeros": -1} {
		t.Run(name, func(t *testing.T) {
			account := detectedLapReadAccount(t, pool)
			start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
			for day := range 2 {
				at := start.AddDate(0, 0, day)
				insertPowerSamples(t, db, detectedLapReadActivity(t, pool, account, at), at, block(coasting))
			}
			// A recording without a working power meter adds nothing.
			at := start.AddDate(0, 0, 3)
			insertPowerSamples(t, db, detectedLapReadActivity(t, pool, account, at), at, make([]int16, 200))

			got := powerCurve(t, h, account)
			want := map[int]float64{1: 300, 5: 300, 10: 300, 30: 300, 60: 150}
			if len(got) != len(want) {
				t.Fatalf("points = %v, want %v", got, want)
			}
			for duration, watts := range want {
				if got[duration] != watts {
					t.Errorf("%d s = %v W, want %v W", duration, got[duration], watts)
				}
			}
		})
	}
}

// Only the window a trim leaves counts, and in a merged activity the points of
// a device without a power meter are no freewheeling.
func TestGetPowerCurveFollowsActivity(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

	t.Run("trimmed", func(t *testing.T) {
		account := detectedLapReadAccount(t, pool)
		watts := make([]int16, 60)
		for i := range watts {
			watts[i] = 200
			if i >= 30 {
				watts[i] = 900
			}
		}
		id := detectedLapReadActivity(t, pool, account, start)
		insertPowerSamples(t, db, id, start, watts)
		if _, err := pool.Exec(t.Context(), `UPDATE activities SET ended_at = $2 WHERE id = $1`, id, start.Add(29*time.Second)); err != nil {
			t.Fatal(err)
		}
		if got := powerCurve(t, h, account); got[1] != 200 || got[30] != 200 || got[60] != 0 {
			t.Errorf("curve = %v, want 200 W up to 30 s", got)
		}
	})
	t.Run("merged", func(t *testing.T) {
		account := detectedLapReadAccount(t, pool)
		watts := make([]int16, 61)
		for i := range watts {
			watts[i] = 250
			if i%2 == 1 {
				watts[i] = -1
			}
		}
		id := detectedLapReadActivity(t, pool, account, start)
		insertPowerSamples(t, db, id, start, watts)
		if got := powerCurve(t, h, account); got[60] >= 130 {
			t.Errorf("single recording: 60 s = %v W, want about half", got[60])
		}
		if _, err := pool.Exec(t.Context(), `UPDATE activities SET source = 'fusion' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if got := powerCurve(t, h, account); got[60] != 250 {
			t.Errorf("merged activity: 60 s = %v W, want 250", got[60])
		}
	})
}
