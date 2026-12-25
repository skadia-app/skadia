package handler

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// Average, maximum and normalized power, variability index and efficiency
// factor of a trimmed or split activity describe the points it keeps.
func TestEditedActivityPower(t *testing.T) {
	const part = 600
	watts := make([]int, 2*part+1)
	for i := range watts {
		watts[i] = 100
		if i > part {
			watts[i] = 300
		}
	}
	cut := editWindowBase.Add(part * time.Second)
	f := newEditWindowFixture(t)

	type power struct{ avg, highest, normalized, variability float64 }
	stored := func(t *testing.T, id string) (p power) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `
			SELECT COALESCE(avg_power_w, -1), COALESCE(max_power_w, -1), COALESCE(normalized_power_w, -1), COALESCE(variability_index, -1)
			FROM activities WHERE id = $1`, id).Scan(&p.avg, &p.highest, &p.normalized, &p.variability); err != nil {
			t.Fatal(err)
		}
		return p
	}
	check := func(t *testing.T, label, id string, want float64) {
		t.Helper()
		got := stored(t, id)
		if math.Abs(got.avg-want) > 1 || math.Abs(got.normalized-want) > 1 || math.Abs(got.highest-want) > 0.01 {
			t.Errorf("%s: power = %+v, want %.0f", label, got, want)
		}
	}
	recompute := func(t *testing.T, id string) {
		t.Helper()
		if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); err != nil {
			t.Fatal(err)
		}
	}
	// spoil stores values of another range, as earlier versions left them.
	spoil := func(t *testing.T, id string) {
		t.Helper()
		if _, err := f.pool.Exec(t.Context(), `
			UPDATE activities SET avg_heart_rate = 100, avg_power_w = 210, max_power_w = 222, normalized_power_w = NULL,
			                      variability_index = 1.5, efficiency_factor = 9 WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("split", func(t *testing.T) {
		first := f.importedFile(t, "tcx", powerTCXFile(watts))
		second := f.splitAt(t, first, cut)
		for _, p := range []struct {
			id   string
			want float64
		}{{first, 100}, {second, 300}} {
			check(t, "split", p.id, p.want)
			spoil(t, p.id)
			recompute(t, p.id)
			check(t, "background job", p.id, p.want)
			var efficiency float64
			if err := f.pool.QueryRow(t.Context(), `SELECT efficiency_factor FROM activities WHERE id = $1`, p.id).Scan(&efficiency); err != nil {
				t.Fatal(err)
			}
			if math.Abs(efficiency-p.want/100) > 0.01 {
				t.Errorf("efficiency factor = %v, want %v", efficiency, p.want/100)
			}
			if got := stored(t, p.id).variability; math.Abs(got-1) > 0.01 {
				t.Errorf("variability index = %v, want 1", got)
			}
			f.reprocess(t, p.id, "metrics")
			check(t, "recompute", p.id, p.want)
		}
	})

	// The part without pedalling has 0 W, not the values of the whole recording.
	descent := slices.Clone(watts)
	for i := range descent {
		descent[i] = 250
		if i >= part {
			descent[i] = 0
		}
	}
	climb := slices.Clone(descent)
	slices.Reverse(climb)
	checkCoasting := func(t *testing.T, label, id string) {
		t.Helper()
		var efficiency *float64
		if err := f.pool.QueryRow(t.Context(), `SELECT efficiency_factor FROM activities WHERE id = $1`, id).Scan(&efficiency); err != nil {
			t.Fatal(err)
		}
		if got := stored(t, id); got != (power{0, 0, -1, -1}) || efficiency != nil {
			t.Errorf("%s: power = %+v, efficiency factor = %v, want 0 W and no other value", label, got, efficiency)
		}
	}
	t.Run("split with a descent", func(t *testing.T) {
		for name, c := range map[string]struct {
			watts  []int
			second bool // the second part is the descent
		}{"second part": {descent, true}, "first part": {climb, false}} {
			id := f.importedFile(t, "tcx", powerTCXFile(c.watts))
			spoil(t, id)
			second := f.splitAt(t, id, cut)
			if c.second {
				id = second
			}
			recompute(t, id)
			checkCoasting(t, name, id)
			if !c.second { // the second part holds no points that show a power meter
				spoil(t, id)
				recompute(t, id)
				checkCoasting(t, name+" background job", id)
			}
		}
	})

	// Without a readable window the stored totals stay and climbs and intervals
	// are not detected. The rest is recalculated.
	t.Run("unreadable trim", func(t *testing.T) {
		id := f.importedFile(t, "tcx", powerTCXFile(watts))
		f.postEdit(t, "trim", id, map[string]string{"trim_start": cut.Format(time.RFC3339)})
		if _, err := f.pool.Exec(t.Context(), `
			UPDATE activity_edits SET edit_data = jsonb_set(edit_data, '{trim_start}', '"unknown"') WHERE activity_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		spoil(t, id)
		if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); !errors.Is(err, editor.ErrInvalidEditWindow) {
			t.Errorf("error = %v, want that of the window", err)
		}
		if got := stored(t, id); got != (power{210, 222, -1, -1}) {
			t.Errorf("power = %+v, want the stored totals and no variability index", got)
		}
	})

	for name, earlier := range map[string]bool{"trim": false, "trim that did not record the normalized power": true} {
		t.Run(name, func(t *testing.T) {
			id := f.importedFile(t, "tcx", powerTCXFile(watts))
			// Without its file, a trim can only restore what it recorded: here
			// the totals of the device, which describe the whole recording.
			if _, err := f.pool.Exec(t.Context(), `
				UPDATE activities SET file_id = NULL, avg_power_w = 200, max_power_w = 300, normalized_power_w = 253 WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			recompute(t, id)
			whole := stored(t, id)
			f.postEdit(t, "trim", id, map[string]string{"trim_start": cut.Format(time.RFC3339)})
			check(t, "trim", id, 300)
			if earlier {
				if _, err := f.pool.Exec(t.Context(), `
					UPDATE activity_edits SET edit_data = edit_data #- '{original,normalized_power_w}' WHERE activity_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			f.discardEdits(t, id)
			recompute(t, id)
			got := stored(t, id)
			if math.Abs(got.avg-whole.avg) > 1 || math.Abs(got.normalized-whole.normalized) > 1 || got.highest != whole.highest ||
				math.Abs(got.variability-whole.variability) > 0.01 {
				t.Errorf("after discarding = %+v, want %+v", got, whole)
			}
		})
	}
}
