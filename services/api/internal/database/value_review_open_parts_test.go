package database

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// vrOpenParts reads ValueReviewOpenParts as part id → "kind:metric,metric".
func vrOpenParts(t *testing.T, e *vtEnv, user, id string) map[string]string {
	t.Helper()
	parts, err := e.db.ValueReviewOpenParts(e.ctx, user, id)
	if err != nil {
		t.Fatalf("ValueReviewOpenParts: %v", err)
	}
	if parts == nil {
		t.Fatalf("ValueReviewOpenParts returned nil, want an empty list")
	}
	out := map[string]string{}
	for _, p := range parts {
		if _, dup := out[p.ActivityID]; dup {
			t.Fatalf("part %s returned twice", p.ActivityID)
		}
		if p.SportType == "" || p.StartedAt.IsZero() {
			t.Errorf("part %s without sport type or start: %+v", p.ActivityID, p)
		}
		out[p.ActivityID] = string(p.Kind) + ":" + strings.Join(p.Metrics, ",")
	}
	return out
}

// TestValueReviewOpenParts: the parts listed for an activity are exactly its
// hidden parts with open items, with their kind and open metrics; acknowledged
// items, the interim elevation row of a pending split, the activity's own
// items and another user's data are not.
func TestValueReviewOpenParts(t *testing.T) {
	e := newVTEnv(t)
	p := vrParts{e: e}
	other := vcUser(t, e.ctx, e.pool)
	openMetric := func(id, metric string) {
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
		        VALUES ($1, $2, $3, 'open')`, id, e.user, metric)
	}
	split := func(id string, failedCode *string) {
		e.exec(`INSERT INTO activity_value_transitions
		            (activity_id, user_id, metric, target_source, failed_code, split_at, split_activity_id)
		        VALUES ($1, $2, 'elevation', 'dem', $3, now(), gen_random_uuid())`, id, e.user, failedCode)
	}

	// Multisport: two parts with open items (one with two metrics), one
	// acknowledged, one clean, one whose only open row is the interim
	// elevation row of a pending split, one whose split failed. The parent's
	// own item is not a part.
	multi := p.activity(e.user, nil, false)
	p.open(e.user, multi)
	childA := p.activity(e.user, &multi, false)
	p.open(e.user, childA)
	childB := p.activity(e.user, &multi, false)
	openMetric(childB, "moving_time")
	openMetric(childB, "elevation")
	childAck := p.activity(e.user, &multi, false)
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
	        VALUES ($1, $2, 'distance', 'acknowledged')`, childAck, e.user)
	p.activity(e.user, &multi, false)
	childSplit := p.activity(e.user, &multi, false)
	openMetric(childSplit, "elevation")
	split(childSplit, nil)
	failed := "coverage_partial"
	childSplitFailed := p.activity(e.user, &multi, false)
	openMetric(childSplitFailed, "elevation")
	split(childSplitFailed, &failed)

	if got, want := vrOpenParts(t, e, e.user, multi), map[string]string{
		childA:           "multisport_child:distance",
		childB:           "multisport_child:elevation,moving_time",
		childSplitFailed: "multisport_child:elevation",
	}; !maps.Equal(got, want) {
		t.Errorf("multisport parts %v, want %v", got, want)
	}

	// Recording group: the secondary and a multisport part of it.
	primary := p.activity(e.user, nil, false)
	secondary := p.activity(e.user, nil, true)
	cleanSecondary := p.activity(e.user, nil, true)
	p.group(primary, secondary, cleanSecondary)
	p.open(e.user, secondary)
	secondaryChild := p.activity(e.user, &secondary, false)
	p.open(e.user, secondaryChild)
	if got, want := vrOpenParts(t, e, e.user, primary), map[string]string{
		secondary:      "group_secondary:distance",
		secondaryChild: "group_secondary_child:distance",
	}; !maps.Equal(got, want) {
		t.Errorf("group parts %v, want %v", got, want)
	}

	// Fusion: a source, and a legacy source that also hangs under the merged
	// activity by parent_id (returned once, as a fusion source).
	merged := p.activity(e.user, nil, false)
	source := p.activity(e.user, nil, false)
	p.fuse(e.user, merged, source)
	p.open(e.user, source)
	legacySource := p.activity(e.user, &merged, false)
	p.fuse(e.user, merged, legacySource)
	p.open(e.user, legacySource)
	if got, want := vrOpenParts(t, e, e.user, merged), map[string]string{
		source:       "fusion_source:distance",
		legacySource: "fusion_source:distance",
	}; !maps.Equal(got, want) {
		t.Errorf("fusion parts %v, want %v", got, want)
	}

	// A plain activity with an own item has no parts.
	plain := p.activity(e.user, nil, false)
	p.open(e.user, plain)
	if got := vrOpenParts(t, e, e.user, plain); len(got) != 0 {
		t.Errorf("plain activity parts %v, want none", got)
	}

	// Another user's open items never appear: not through a forged
	// membership row of this user's activity, not through another user's
	// child under this user's activity, not when another user asks for this
	// user's activity.
	trap := p.activity(e.user, nil, false)
	foreignSource := p.activity(other, nil, false)
	p.open(other, foreignSource)
	e.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
	        VALUES ($1, $2, 'distance_m', $3)`, trap, foreignSource, other)
	foreignChild := p.activity(other, &trap, false)
	p.open(other, foreignChild)
	if got := vrOpenParts(t, e, e.user, trap); len(got) != 0 {
		t.Errorf("trap parts %v, want none", got)
	}
	if got := vrOpenParts(t, e, other, multi); len(got) != 0 {
		t.Errorf("other user reads parts of this user's activity: %v", got)
	}

	// The list filter and the parts agree: every listed activity has an own
	// open item or open parts, and every activity with open parts is listed.
	list, err := e.db.ListActivities(e.ctx, e.user, "", 100, "started_at", "desc", model.ActivityFilters{ValueReview: "open"})
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	var listed []string
	for _, a := range list.Activities {
		listed = append(listed, a.ID)
	}
	ownOpen := map[string]bool{multi: true, plain: true}
	for _, id := range listed {
		if !ownOpen[id] && len(vrOpenParts(t, e, e.user, id)) == 0 {
			t.Errorf("listed %s has neither an own open item nor open parts", id)
		}
	}
	for _, id := range []string{multi, primary, merged} {
		if !slices.Contains(listed, id) {
			t.Errorf("%s has open parts but is not listed (%v)", id, listed)
		}
	}
	if slices.Contains(listed, trap) {
		t.Errorf("trap listed")
	}
}
