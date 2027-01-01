package database

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The activity page shows the computed values, so the detail read has to
// deliver every one of them.
func TestGetActivityReadsComputedMetrics(t *testing.T) {
	setup, user := activitiesParentTestDB(t)
	start := time.Date(2032, 4, 1, 8, 0, 0, 0, time.UTC)
	activity, err := setup.InsertActivity(t.Context(), user, &model.ActivityData{
		StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600, SportType: "cycling",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setup.Pool.Exec(t.Context(), `UPDATE activities SET
		computed_tss = 71, computed_np_w = 213, computed_ngp_mps = 3.4, tss_method = 'power_np', computed_if = 0.85,
		variability_index = 1.07, efficiency_factor = 1.45, aerobic_decoupling = 3.2
		WHERE id = $1`, activity.ID); err != nil {
		t.Fatal(err)
	}

	db := strictDB(t)
	read := func() *model.Activity {
		t.Helper()
		got, err := db.GetActivity(dbaccount.As(t.Context(), user), activity.ID)
		if err != nil || got == nil {
			t.Fatalf("GetActivity = %v, %v", got, err)
		}
		return got
	}
	check := func(name string, got *float64, want float64) {
		t.Helper()
		if got == nil || *got != want {
			t.Errorf("%s = %v, want %v", name, shownValue(got), want)
		}
	}
	steadiness := func(got *model.Activity) {
		t.Helper()
		check("variability index", got.VariabilityIndex, 1.07)
		check("efficiency factor", got.EfficiencyFactor, 1.45)
		check("aerobic decoupling", got.AerobicDecoupling, 3.2)
	}

	got := read()
	check("computed TSS", got.ComputedTSS, 71)
	check("computed NP", got.ComputedNPW, 213)
	check("computed NGP", got.ComputedNGPMps, 3.4)
	check("computed IF", got.ComputedIF, 0.85)
	if got.TSSMethod == nil || *got.TSSMethod != "power_np" {
		t.Errorf("TSS method = %v, want power_np", shownValue(got.TSSMethod))
	}
	steadiness(got)
	if got.LoadRecomputePending {
		t.Error("load pending without a queued recompute")
	}

	// While a new load is due, the previous one stays and the answer says so.
	job := uuid.NewString()
	for _, due := range []struct{ name, start, end string }{
		{"queued", `INSERT INTO activity_derived_recompute_queue (activity_id, user_id) SELECT id, user_id FROM activities WHERE id = $1`,
			`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`},
		// After a merge the row waits for the merging process.
		{"merged", `INSERT INTO activity_derived_recompute_queue (activity_id, user_id, retry_at)
			SELECT id, user_id, now() + interval '10 minutes' FROM activities WHERE id = $1`,
			`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`},
		{"other sport", `INSERT INTO activity_sport_changes (activity_id, moving_time) VALUES ($1, false)`,
			`DELETE FROM activity_sport_changes WHERE activity_id = $1`},
		{"new thresholds", `INSERT INTO background_jobs (id, user_id, job_type, status)
			SELECT '` + job + `', user_id, '` + JobTypeLoadRecompute + `', 'running' FROM activities WHERE id = $1`,
			`UPDATE background_jobs SET status = 'completed' WHERE id = '` + job + `' AND user_id = (SELECT user_id::text FROM activities WHERE id = $1)`},
	} {
		for _, step := range []struct {
			sql  string
			want bool
		}{{due.start, true}, {due.end, false}} {
			if _, err := setup.Pool.Exec(t.Context(), step.sql, activity.ID); err != nil {
				t.Fatal(due.name, err)
			}
			got = read()
			check("TSS, "+due.name, got.ComputedTSS, 71)
			if got.LoadRecomputePending != step.want {
				t.Errorf("%s: load pending = %t, want %t", due.name, got.LoadRecomputePending, step.want)
			}
		}
	}

	// A load that belongs to values being replaced is not shown, as in the
	// training load curve.
	for _, source := range []string{"load", "totals"} {
		if _, err := setup.Pool.Exec(t.Context(),
			`UPDATE activities SET rule_unavailable_sources = ARRAY[$2] WHERE id = $1`, activity.ID, source); err != nil {
			t.Fatal(err)
		}
		got = read()
		if got.ComputedTSS != nil || got.ComputedNPW != nil || got.ComputedNGPMps != nil || got.ComputedIF != nil || got.TSSMethod != nil {
			t.Errorf("pending %s: load = %v %v %v %v %v, want none", source, shownValue(got.ComputedTSS),
				shownValue(got.ComputedNPW), shownValue(got.ComputedNGPMps), shownValue(got.ComputedIF), shownValue(got.TSSMethod))
		}
		steadiness(got)
	}
}

// shownValue makes a failure message show the value, not the address.
func shownValue[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
