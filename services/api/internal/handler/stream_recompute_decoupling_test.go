package handler

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The background job derives aerobic decoupling from the stored streams within
// the activity's window, also for an activity without an original file. So does a
// merge, whose points without power never stand for 0 W.
func TestStreamRecompute_AerobicDecoupling(t *testing.T) {
	f := newEditWindowFixture(t)
	const seconds = 3600
	for name, c := range map[string]struct {
		points  int
		seconds int
		merged  bool
		stored  float64
		want    *float64
	}{
		"steady effort":    {seconds, seconds, false, 99, new(20.0)},
		"too short":        {seconds / 2, seconds, false, 99, nil},
		"trimmed":          {seconds, seconds / 2, false, 99, nil},
		"merged":           {seconds, seconds, true, 99, new(20.0)},
		"without a stream": {0, seconds, false, 7.5, new(7.5)},
	} {
		id := uuid.NewString()
		if _, err := f.pool.Exec(t.Context(), `
			INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, aerobic_decoupling, source)
			VALUES ($1, $2, 'cycling', $3, $4, $5, $6, CASE WHEN $7 THEN 'fusion' END)`,
			id, f.userID, editWindowBase, editWindowBase.Add(time.Duration(c.seconds)*time.Second), c.seconds, c.stored, c.merged); err != nil {
			t.Fatal(err)
		}
		pts := make([]model.StreamPoint, c.points)
		for i := range pts {
			bpm := int16(120)
			if i >= 2100 {
				bpm = 150
			}
			pts[i] = model.StreamPoint{Time: editWindowBase.Add(time.Duration(i) * time.Second), PowerW: new(int16(200)), HeartRate: new(bpm)}
			if c.merged && i%2 == 1 {
				pts[i].PowerW = nil
			}
		}
		if len(pts) > 0 {
			if err := f.h.DB.InsertStreams(t.Context(), id, pts); err != nil {
				t.Fatal(err)
			}
		}
		if c.merged {
			if !f.h.recomputeFusionEfforts(t.Context(), f.userID, id) {
				t.Fatalf("%s: not recomputed", name)
			}
		} else if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got *float64
		if err := f.pool.QueryRow(t.Context(), `SELECT aerobic_decoupling FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (c.want == nil) || got != nil && math.Abs(*got-*c.want) > 0.3 {
			t.Errorf("%s: value stored = %v, want %v", name, got != nil, c.want != nil)
		}
	}
}
