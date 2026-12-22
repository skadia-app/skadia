package handler

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Trimming, discarding the trim and splitting change the effort that aerobic
// decoupling describes, also for an activity without an original file.
func TestWindowEditsUpdateAerobicDecoupling(t *testing.T) {
	f := newEditWindowFixture(t)
	const seconds = 2 * 3600
	end := editWindowBase.Add((seconds - 1) * time.Second)
	id := uuid.NewString()
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, aerobic_decoupling)
		VALUES ($1, $2, 'cycling', $3, $4, $5, 99)`, id, f.userID, editWindowBase, end, seconds-1); err != nil {
		t.Fatal(err)
	}
	pts := make([]model.StreamPoint, seconds)
	for i := range pts {
		bpm := int16(120)
		if i >= 2100 {
			bpm = 150
		}
		pts[i] = model.StreamPoint{Time: editWindowBase.Add(time.Duration(i) * time.Second), PowerW: new(int16(200)), HeartRate: new(bpm)}
	}
	if err := f.h.DB.InsertStreams(t.Context(), id, pts); err != nil {
		t.Fatal(err)
	}
	check := func(when, id string, want *float64) {
		t.Helper()
		var got *float64
		if err := f.pool.QueryRow(t.Context(), `SELECT aerobic_decoupling FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		switch {
		case got == nil && want == nil:
		case got == nil || want == nil:
			t.Errorf("%s: has a value = %t, want %t", when, got != nil, want != nil)
		case math.Abs(*got-*want) > 0.3:
			t.Errorf("%s: %.2f, want %.2f", when, *got, *want)
		}
	}

	f.postEdit(t, "trim", id, map[string]string{"trim_end": editWindowBase.Add(30 * time.Minute).Format(time.RFC3339)})
	check("trimmed to 30 minutes", id, nil)
	f.discardEdits(t, id)
	check("trim discarded", id, new(9.1))

	// The split cuts into the values stored before this trim, so the discard
	// has to derive them again.
	f.postEdit(t, "trim", id, map[string]string{"trim_start": editWindowBase.Add(45 * time.Minute).Format(time.RFC3339)})
	var resp struct {
		NewActivityID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": editWindowBase.Add(time.Hour).Format(time.RFC3339)}), &resp); err != nil {
		t.Fatal(err)
	}
	check("second part", resp.NewActivityID, new(0.0))
	check("trimmed first part", id, nil)
	f.discardEdits(t, id)
	check("first part, trim discarded", id, new(20.0))

	// Edited heart rates: 135 bpm in the second half.
	if _, err := f.pool.Exec(t.Context(), `UPDATE activity_streams SET heart_rate = 135 WHERE activity_id = $1 AND heart_rate = 150`, id); err != nil {
		t.Fatal(err)
	}
	if err := f.h.recalcActivityMetricsFromStreams(t.Context(), id, f.userID); err != nil {
		t.Fatal(err)
	}
	check("edited heart rate", id, new(11.1))
}
