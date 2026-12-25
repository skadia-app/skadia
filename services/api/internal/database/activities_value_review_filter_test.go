package database

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// TestListActivitiesValueReviewFilter covers the open-review filter against
// the real table: open is listed, acknowledged and absent rows are not, the
// count matches, and the visible parent of a multisport child with an open
// item is listed (the child itself is not, the list only returns top-level
// activities).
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
	want := map[string]bool{hintOpen: true, parent: true, splitOther: true, splitFailed: true}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v (not the pending split %s)", got, want, splitPending)
	}
	if list.Total != 4 {
		t.Errorf("total = %d, want 4", list.Total)
	}
	// None of the open items is an automatic correction.
	if list.ValueReviewOpenAuto == nil || *list.ValueReviewOpenAuto != 0 {
		t.Errorf("open automatic corrections = %v, want 0", list.ValueReviewOpenAuto)
	}
	// An open automatic correction counts; an acknowledged one, a user
	// decision and an availability fallback do not.
	decided := func(origin, review, reason string) {
		id := insert(nil)
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, review_state, reason_code)
		        VALUES ($1, $2, 'distance', 'gps', $3, $4, NULLIF($5, ''))`, id, e.user, origin, review, reason)
	}
	decided("auto", open, "")
	decided("device_rule", open, "")
	decided("auto", ack, "")
	decided("user", ack, "")
	decided("auto", open, "source_unavailable")
	list, err = e.db.ListActivities(e.ctx, e.user, "", 50, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if list.ValueReviewOpenAuto == nil || *list.ValueReviewOpenAuto != 2 {
		t.Errorf("open automatic corrections = %v, want 2", list.ValueReviewOpenAuto)
	}
	// A follow-up page does not count again.
	first, err := e.db.ListActivities(e.ctx, e.user, "", 1, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if first.NextCursor == "" || first.ValueReviewOpenAuto == nil {
		t.Fatalf("first page: cursor %q, count %v, want both", first.NextCursor, first.ValueReviewOpenAuto)
	}
	next, err := e.db.ListActivities(e.ctx, e.user, first.NextCursor, 1, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(next.Activities) == 0 || next.ValueReviewOpenAuto != nil {
		t.Errorf("follow-up page: %d activities, count %v, want activities without a count", len(next.Activities), next.ValueReviewOpenAuto)
	}
	// Another user's open automatic correction does not count; one of a
	// hidden part (a multisport part) counts on its own.
	other := vcUser(t, e.ctx, e.pool)
	var otherAct string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, title, started_at)
		VALUES ($1, 'hiking', 'Synthetic', now()) RETURNING id`, other).Scan(&otherAct); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, review_state)
	        VALUES ($1, $2, 'distance', 'gps', 'auto', 'open')`, otherAct, other)
	autoPart := insert(&parent)
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, review_state)
	        VALUES ($1, $2, 'distance', 'gps', 'auto', 'open')`, autoPart, e.user)
	list, err = e.db.ListActivities(e.ctx, e.user, "", 50, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if list.ValueReviewOpenAuto == nil || *list.ValueReviewOpenAuto != 3 {
		t.Errorf("open automatic corrections with a part and another user's = %v, want 3", list.ValueReviewOpenAuto)
	}
	// Without the filter the count is not computed.
	all, err := e.db.ListActivities(e.ctx, e.user, "", 1, "started_at", "desc", model.ActivityFilters{})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if all.ValueReviewOpenAuto != nil {
		t.Errorf("open automatic corrections without the filter = %v, want absent", *all.ValueReviewOpenAuto)
	}
}

// vrParts builds the hidden parts of visible activities: a multisport child, a
// recording-group secondary (with a child of its own) and a fusion source.
type vrParts struct {
	e *vtEnv
}

func (p vrParts) activity(user string, parent *string, secondary bool) string {
	p.e.t.Helper()
	var id string
	if err := p.e.pool.QueryRow(p.e.ctx, `
		INSERT INTO activities (user_id, sport_type, title, started_at, parent_id, is_group_secondary)
		VALUES ($1, 'hiking', 'Synthetic', now(), $2, $3) RETURNING id`, user, parent, secondary).Scan(&id); err != nil {
		p.e.t.Fatalf("insert activity: %v", err)
	}
	return id
}

func (p vrParts) open(user, id string) {
	p.e.t.Helper()
	p.e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
	          VALUES ($1, $2, 'distance', 'open')`, id, user)
}

func (p vrParts) group(members ...string) {
	p.e.t.Helper()
	var groupID string
	if err := p.e.pool.QueryRow(p.e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, p.e.user).Scan(&groupID); err != nil {
		p.e.t.Fatalf("group: %v", err)
	}
	p.e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	          SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, members)
}

func (p vrParts) fuse(user, merged, source string) {
	p.e.t.Helper()
	p.e.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
	          VALUES ($1, $2, 'distance_m', $3), ($1, $2, 'elapsed_time_s', $3)`, merged, source, user)
}

// TestListActivitiesValueReviewFilter_HiddenParts: an open item on a hidden
// part lists the visible activity once; the part itself, activities whose
// parts are all clean and another user's data never appear.
func TestListActivitiesValueReviewFilter_HiddenParts(t *testing.T) {
	e := newVTEnv(t)
	p := vrParts{e: e}
	other := vcUser(t, e.ctx, e.pool)

	// Multisport parent, two children with open items: listed once.
	multi := p.activity(e.user, nil, false)
	for range 2 {
		p.open(e.user, p.activity(e.user, &multi, false))
	}
	// Recording group: the open item sits on the secondary.
	groupPrimary := p.activity(e.user, nil, false)
	groupSecondary := p.activity(e.user, nil, true)
	p.group(groupPrimary, groupSecondary)
	p.open(e.user, groupSecondary)
	// Recording group: the open item sits on a child of the secondary.
	childGroupPrimary := p.activity(e.user, nil, false)
	childGroupSecondary := p.activity(e.user, nil, true)
	p.group(childGroupPrimary, childGroupSecondary)
	p.open(e.user, p.activity(e.user, &childGroupSecondary, false))
	// Fusion: the open item sits on a source hidden under the merged activity.
	merged := p.activity(e.user, nil, false)
	source := p.activity(e.user, nil, false)
	p.fuse(e.user, merged, source)
	p.open(e.user, source)
	// A legacy fusion source also hangs under the merged activity by parent_id.
	legacyMerged := p.activity(e.user, nil, false)
	legacySource := p.activity(e.user, &legacyMerged, false)
	p.fuse(e.user, legacyMerged, legacySource)
	p.open(e.user, legacySource)
	// Clean parts, and acknowledged items on parts: not listed.
	cleanMulti := p.activity(e.user, nil, false)
	p.activity(e.user, &cleanMulti, false)
	ackMulti := p.activity(e.user, nil, false)
	ackChild := p.activity(e.user, &ackMulti, false)
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
	        VALUES ($1, $2, 'distance', 'acknowledged')`, ackChild, e.user)
	// Another user's open item must neither list nor count here, even on a
	// part that a (forged) membership row of this user's activity points at.
	foreignMulti := p.activity(other, nil, false)
	p.open(other, p.activity(other, &foreignMulti, false))
	trap := p.activity(e.user, nil, false)
	foreignSource := p.activity(other, nil, false)
	p.open(other, foreignSource)
	e.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
	        VALUES ($1, $2, 'distance_m', $3)`, trap, foreignSource, other)

	list, err := e.db.ListActivities(e.ctx, e.user, "", 50, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	got := map[string]int{}
	for _, a := range list.Activities {
		got[a.ID]++
	}
	want := map[string]int{
		multi: 1, groupPrimary: 1, childGroupPrimary: 1, merged: 1, legacyMerged: 1,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	if list.Total != len(want) {
		t.Errorf("total = %d, want %d", list.Total, len(want))
	}
	// The list filter runs from the open items to the visible activities; the
	// parts form (used for bulk scopes) runs the other way. Both must agree.
	rows, err := e.pool.Query(e.ctx, `
		SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND a.parent_id IS NULL AND NOT a.is_group_secondary
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships fm WHERE fm.source_id = a.id)
		  AND EXISTS (
			SELECT 1 FROM (`+valueReviewPartsSQL("a.id", "a.user_id")+`) part
			JOIN activity_value_decisions d ON d.activity_id = part.id
			WHERE d.user_id = a.user_id AND d.review_state = 'open')`, e.user)
	if err != nil {
		t.Fatalf("parts form: %v", err)
	}
	fromParts := map[string]int{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		fromParts[id]++
	}
	rows.Close()
	if !maps.Equal(fromParts, want) {
		t.Errorf("parts form selects %v, list selects %v", fromParts, want)
	}
	otherList, err := e.db.ListActivities(e.ctx, other, "", 50, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities other: %v", err)
	}
	gotOther := map[string]bool{}
	for _, a := range otherList.Activities {
		gotOther[a.ID] = true
	}
	// The forged membership row names an activity of another account as the
	// result, so it does not hide foreignSource from its owner.
	if !maps.Equal(gotOther, map[string]bool{foreignMulti: true, foreignSource: true}) {
		t.Fatalf("other user listed %v", gotOther)
	}
}

// TestValueBulkSelectionCoversHiddenParts: a bulk selection by activity id
// reaches the open items of the hidden parts of the selected activities, and
// only those; without ids it reaches every item of the user.
func TestValueBulkSelectionCoversHiddenParts(t *testing.T) {
	e := newVTEnv(t)
	p := vrParts{e: e}
	other := vcUser(t, e.ctx, e.pool)
	metrics := []valuecheck.Metric{valuecheck.MetricDistance}

	multi := p.activity(e.user, nil, false)
	child := p.activity(e.user, &multi, false)
	p.open(e.user, child)
	primary := p.activity(e.user, nil, false)
	secondary := p.activity(e.user, nil, true)
	p.group(primary, secondary)
	p.open(e.user, secondary)
	merged := p.activity(e.user, nil, false)
	source := p.activity(e.user, nil, false)
	p.fuse(e.user, merged, source)
	p.open(e.user, source)
	unrelated := p.activity(e.user, nil, false)
	p.open(e.user, unrelated)
	foreign := p.activity(other, nil, false)
	p.open(other, foreign)
	// A part of another user's activity is out of reach of this user's ids.
	trap := p.activity(e.user, nil, false)
	foreignSource := p.activity(other, nil, false)
	p.open(other, foreignSource)
	e.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
	        VALUES ($1, $2, 'distance_m', $3)`, trap, foreignSource, other)

	sel := func(ids ...string) ValueBulkSelection {
		return ValueBulkSelection{UserID: e.user, Action: ValueBulkAcknowledge, Metrics: metrics, ActivityIDs: ids}
	}
	// Acknowledge acts on automatic corrections; the rows here are hints
	// without a decision, so use the hint action.
	hint := func(s ValueBulkSelection) ValueBulkSelection { s.Action = ValueBulkIgnore; return s }

	count := func(s ValueBulkSelection) int64 {
		n, err := e.db.CountValueBulkActivities(e.ctx, hint(s))
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	batch := func(s ValueBulkSelection) map[string]bool {
		items, err := e.db.ValueBulkBatch(e.ctx, hint(s), "", 100)
		if err != nil {
			t.Fatalf("batch: %v", err)
		}
		out := map[string]bool{}
		for _, it := range items {
			out[it.ActivityID] = true
		}
		return out
	}

	if n := count(sel()); n != 4 {
		t.Errorf("all = %d, want 4 (the user's own items only)", n)
	}
	if n := count(sel(multi, primary, merged)); n != 3 {
		t.Errorf("visible ids = %d, want 3", n)
	}
	if got := batch(sel(multi, primary, merged)); !maps.Equal(got, map[string]bool{child: true, secondary: true, source: true}) {
		t.Errorf("batch %v", got)
	}
	if got := batch(sel(multi)); !maps.Equal(got, map[string]bool{child: true}) {
		t.Errorf("batch of one parent %v", got)
	}
	// Selecting a part directly keeps working.
	if got := batch(sel(child, unrelated)); !maps.Equal(got, map[string]bool{child: true, unrelated: true}) {
		t.Errorf("batch of parts %v", got)
	}
	if n := count(sel(trap)); n != 0 {
		t.Errorf("another user's part reached through a membership: %d", n)
	}
}
