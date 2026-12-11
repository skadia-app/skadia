package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func (e *vtEnv) carryOver(from, to string) bool {
	e.t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // committed below
	ok, err := CarryOverDistanceDecisionTx(e.ctx, tx, from, to)
	if err != nil {
		e.t.Fatalf("CarryOverDistanceDecisionTx: %v", err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		e.t.Fatalf("commit: %v", err)
	}
	return ok
}

func TestCarryOverDistanceDecision(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)

	// device_rule: source, origin and rule device travel, file values do not.
	src := e.activity(vtAct{deviceID: dev})
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	e.apply(src, TotalsOptions{File: vtNotableDistance(ref)})
	if d := e.rows(src)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" {
		t.Fatalf("setup: source decision %s", vtDecision(d))
	}
	dst := e.activity(vtAct{})
	if !e.carryOver(src, dst) {
		t.Fatal("device_rule decision not carried over")
	}
	d := e.rows(dst)[valuecheck.MetricDistance]
	if vtDecision(d) != "device_rule/gps" || d.Decision.RuleDeviceID != dev || d.FileValue != nil || d.Version != 0 {
		t.Fatalf("carried row %+v decision %s", d, vtDecision(d))
	}
	if len(e.rows(dst)) != 1 {
		t.Fatalf("only the distance row is carried over: %d rows", len(e.rows(dst)))
	}

	// No decision: nothing to carry.
	plain := e.activity(vtAct{})
	e.apply(plain, TotalsOptions{File: vtPlausible(ref)})
	if e.carryOver(plain, e.activity(vtAct{})) {
		t.Fatal("row without decision carried over")
	}

	// group: points at a sibling, never carried.
	sib := e.activity(vtAct{})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{plain, sib})
	e.apply(sib, TotalsOptions{File: vtPlausible(ref)})
	e.apply(plain, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	if e.carryOver(plain, e.activity(vtAct{})) {
		t.Fatal("group decision carried over")
	}
}

// A child's decision change re-aggregates the multisport parent.
func TestApplyActivityTotals_MultisportChildDecisionUpdatesParent(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	parent := e.activity(vtAct{noStream: true})
	c1 := e.activity(vtAct{parentID: parent})
	c2 := e.activity(vtAct{parentID: parent})
	e.setSwitch(false)
	e.apply(c1, TotalsOptions{File: vtNotableDistance(ref)})
	e.apply(c2, TotalsOptions{File: vtPlausible(ref)})
	sum := func() float64 { return *e.cols(c1).DistanceM + *e.cols(c2).DistanceM }
	if p := e.cols(parent); !vtNear(p.DistanceM, sum()) {
		t.Fatalf("parent %v, children sum %.3f", p.DistanceM, sum())
	}
	before := *e.cols(c1).DistanceM

	ch := e.apply(c1, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})
	if !ch.EffectiveChanged || ch.ParentID != parent {
		t.Fatalf("child change %+v", ch)
	}
	if vtNear(e.cols(c1).DistanceM, before) {
		t.Fatal("setup: decision did not change the child")
	}
	if p := e.cols(parent); !vtNear(p.DistanceM, sum()) {
		t.Fatalf("parent %v after child decision, children sum %.3f", p.DistanceM, sum())
	}
	// The parent itself is never checked.
	if len(e.rows(parent)) != 0 {
		t.Fatal("parent got value rows")
	}
}
