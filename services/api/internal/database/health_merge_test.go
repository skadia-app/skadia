package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := range n {
			out = append(out, append(append(append([]int{}, p[:i]...), n-1), p[i:]...))
		}
	}
	return out
}

func TestMonitoringOxygenPair(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	at := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	type reading struct{ pct, confidence *int16 }
	readings := []reading{{new(int16(88)), new(int16(3))}, {new(int16(96)), nil}, {new(int16(96)), new(int16(1))}, {nil, nil}}
	for _, order := range permutations(len(readings)) {
		uid := insertHealthTestUser(t, db, "UTC")
		for _, i := range order {
			if err := db.InsertMonitoringSamples(t.Context(), []model.MonitoringSample{{UserID: uid, TS: at, HeartRate: new(int16(60)), SpO2Pct: readings[i].pct, SpO2Confidence: readings[i].confidence}}); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := db.GetMonitoringSamples(t.Context(), uid, at, at)
		if err != nil || len(rows) != 1 || *rows[0].SpO2Pct != 96 || rows[0].SpO2Confidence == nil || *rows[0].SpO2Confidence != 1 {
			t.Errorf("order %v: %+v %v", order, rows, err)
		}
	}
}
