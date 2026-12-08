package database

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestListActivitiesValueReviewFilter covers the open-review filter against
// the real table: open is listed, acknowledged and absent rows are not, the
// count matches, and a multisport child is not listed (the list only returns
// top-level activities).
func TestListActivitiesValueReviewFilter(t *testing.T) {
	e := newVTEnv(t)

	insert := func(parent *string) string {
		var id string
		if err := e.pool.QueryRow(e.ctx, `
			INSERT INTO activities (user_id, sport_type, title, started_at, parent_id)
			VALUES ($1, 'hiking', 'Synthetic', now(), $2) RETURNING id`, e.user, parent).Scan(&id); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return id
	}
	reviewMetric := func(id, metric string, state *string) {
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
		        VALUES ($1, $2, $3, $4)`, id, e.user, metric, state)
	}
	review := func(id string, state *string) { reviewMetric(id, "distance", state) }
	split := func(id string, failedCode *string) {
		e.exec(`INSERT INTO activity_value_transitions
		            (activity_id, user_id, metric, target_source, failed_code, split_at, split_activity_id)
		        VALUES ($1, $2, 'elevation', 'dem', $3, now(), gen_random_uuid())`, id, e.user, failedCode)
	}
	open, ack := "open", "acknowledged"

	hintOpen := insert(nil)
	review(hintOpen, &open)
	hintAck := insert(nil)
	review(hintAck, &ack)
	hidden := insert(nil) // hidden hint: row exists, NULL review state
	review(hidden, nil)
	_ = insert(nil) // no row
	parent := insert(nil)
	child := insert(&parent)
	review(child, &open)
	// The open elevation row of a pending split is its interim fallback.
	splitPending := insert(nil)
	reviewMetric(splitPending, "elevation", &open)
	split(splitPending, nil)
	// A pending split does not hide an open row of another metric.
	splitOther := insert(nil)
	reviewMetric(splitOther, "elevation", &open)
	review(splitOther, &open)
	split(splitOther, nil)
	// A failed split no longer hides the elevation row.
	failed := "coverage_partial"
	splitFailed := insert(nil)
	reviewMetric(splitFailed, "elevation", &open)
	split(splitFailed, &failed)

	list, err := e.db.ListActivities(e.ctx, e.user, "", 50, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	got := map[string]bool{}
	for _, a := range list.Activities {
		got[a.ID] = true
	}
	want := map[string]bool{hintOpen: true, splitOther: true, splitFailed: true}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v (not the pending split %s)", got, want, splitPending)
	}
	if list.Total != 3 {
		t.Errorf("total = %d, want 3", list.Total)
	}
}
