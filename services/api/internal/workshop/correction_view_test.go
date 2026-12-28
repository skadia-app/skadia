package workshop

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestHistoryIdentifiesOnlyTheSelectedShareMetrics(t *testing.T) {
	h, source, primary := openingHistory(t, PartTarget, true)
	share := mergeTestOp(t, 6, "share", counterAt(8), "share", source, Effects{
		Since: counterAt(3), Balances: map[Metric]float64{DistanceM: 40000, MovingTimeS: 600}})
	h[5] = share
	check := func(want []Metric) {
		t.Helper()
		p := replayBalances(t, h)
		op, err := p.Corrections().History(share)
		if err != nil || op.EditTarget == nil || *op.EditTarget != primary || op.Target != source {
			t.Fatalf("share target: %+v %v", op, err)
		}
		data, err := json.Marshal(op)
		var got Operation
		if err != nil || json.Unmarshal(data, &got) != nil || got.ActiveShareMetrics == nil || !slices.Equal(got.ActiveShareMetrics, want) {
			t.Fatalf("active metrics: %s %v", data, err)
		}
	}
	check([]Metric{DistanceM})
	h = changeBalance(t, h, primary, "undo", "b1", map[Metric]float64{MovingTimeS: 7200}, map[Metric]LegacyReference{DistanceM: noOpening})
	check([]Metric{})
}

func TestMergedShareCannotReplaceStatus(t *testing.T) {
	h, _, primary := openingHistory(t, PartTarget, true)
	status := mergeTestOp(t, 8, "status", counterAt(13), "status", primary, Effects{State: "retired"})
	h = append(h, status)
	p := replayBalances(t, h)
	share := mergeTestOp(t, 9, "bad", counterAt(8), "share", primary, Effects{Since: counterAt(4), Balances: map[Metric]float64{DistanceM: 10000}})
	share.Supersedes = status.ID
	if err := p.Corrections().Prepare([]Operation{share}); err == nil {
		t.Fatal("allowed unrelated correction")
	}
	if _, err := Replay(append(h, share)); err == nil {
		t.Fatal("restored unrelated correction")
	}
}

func TestHistoryEditsAssemblyWithAllConfirmedTasks(t *testing.T) {
	target := Target{PartTarget, "a"}
	op := mergeTestOp(t, 1, "step", serviceAt(4), "work", target, Effects{Actions: []AssemblyAction{
		{PartID: "a", ParentID: "parent", Kind: AssemblyRepair, TaskIDs: []string{"one"}},
		{PartID: "b", ParentID: "parent", Kind: AssemblyRepair, TaskIDs: []string{"other"}},
	}})
	j, err := openJournal([]Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	p := Projection{journal: j, Services: ServiceLedger{Events: []ServiceEvent{
		{ID: "step:a", OperationID: op.ID, Target: target, TaskIDs: []string{"one", "two"}},
		{ID: "step:b", OperationID: op.ID, Target: Target{PartTarget, "b"}, TaskIDs: []string{"other"}},
	}}}
	view, err := p.Corrections().History(op)
	var data Effects
	if err != nil || json.Unmarshal(view.EditData, &data) != nil || len(data.Actions) != 2 ||
		!slices.Equal(data.Actions[0].TaskIDs, []string{"one", "two"}) || !slices.Equal(data.Actions[1].TaskIDs, []string{"other"}) ||
		!slices.Equal(j.effects[op.ID].Actions[0].TaskIDs, []string{"one"}) {
		t.Fatalf("assembly edit: %s %v", view.EditData, err)
	}
}

func TestReversedPostingIsNotEvidenceForUnrelatedMerge(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	fee := costOp(t, 3, "fee", b, carePosting("", "40"), "")
	h := append(careHistory(t, a, b), fee, careDecision(t, 4, b, fee.ID, ReverseCost), careMerge(t, 5, a, b))
	p := careProjection(t, h)
	row, err := p.Corrections().History(fee)
	if err != nil || !row.Final || row.EvidenceOnly {
		t.Fatalf("reversed posting: %+v %v", row, err)
	}
}
