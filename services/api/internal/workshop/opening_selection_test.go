package workshop

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func openingHistory(t *testing.T, kind string, equal bool) ([]Operation, Target, Target) {
	t.Helper()
	source, primary := Target{kind, "a"}, Target{kind, "b"}
	typ := "bike.chain"
	if kind == GearTarget {
		typ = "bike.road"
	}
	b := 300000.
	merge := &Merge{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{MovingTimeS: "primary"}}
	if equal {
		b = 320000
	} else {
		merge.OpeningChoices[DistanceM] = "source"
	}
	at := counterAt(8)
	history := []Operation{
		mergeTestOp(t, 1, "a", counterAt(1), "create", source, mergeTestIdentity(source, typ)),
		mergeTestOp(t, 2, "b", counterAt(1), "create", primary, mergeTestIdentity(primary, typ)),
		mergeTestOp(t, 3, "old", at, "opening", source, Effects{Balances: map[Metric]float64{DistanceM: 325000}}),
		mergeTestOp(t, 4, "a1", at, "opening", source, Effects{Balances: map[Metric]float64{DistanceM: 320000, MovingTimeS: 3600}}),
		mergeTestOp(t, 5, "b1", at, "opening", primary, Effects{Balances: map[Metric]float64{DistanceM: b, MovingTimeS: 7200}}),
		mergeTestOp(t, 6, "share", at, "share", source, Effects{Since: counterAt(3), Balances: map[Metric]float64{DistanceM: 40000}}),
		mergeTestOp(t, 7, "merge", counterAt(12), "merge", source, Effects{Merge: merge}),
	}
	history[3].Supersedes = "old"
	return history, source, primary
}

func replayBalances(t *testing.T, history []Operation) Projection {
	t.Helper()
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func changeBalance(t *testing.T, history []Operation, target Target, id, prior string, amounts map[Metric]float64, answers map[Metric]LegacyReference) []Operation {
	t.Helper()
	kind := "opening"
	if amounts == nil {
		kind = "cancel"
	}
	op := mergeTestOp(t, int64(len(history)+1), id, counterAt(8), kind, target, Effects{Balances: amounts})
	op.Supersedes = prior
	added := []Operation{op}
	p := replayBalances(t, history)
	seen := map[Metric]bool{}
	err := p.PlanOpenings(added, func(_ Operation, metric Metric, options []OpeningAlternative) (LegacyReference, error) {
		seen[metric] = true
		if !slices.ContainsFunc(options, func(o OpeningAlternative) bool { return o.Reference == answers[metric] }) {
			t.Fatalf("unexpected alternatives for %s: %+v", metric, options)
		}
		return answers[metric], nil
	})
	if err != nil || len(seen) != len(answers) {
		t.Fatalf("opening decisions %v, want %v: %v", seen, answers, err)
	}
	return slices.Concat(history, added)
}

func TestOpeningCorrectionsRetainMetricChoice(t *testing.T) {
	for _, kind := range []string{GearTarget, PartTarget} {
		t.Run(kind, func(t *testing.T) {
			h, _, primary := openingHistory(t, kind, false)
			h = changeBalance(t, h, primary, "a2", "a1", map[Metric]float64{DistanceM: 310000, MovingTimeS: 4800}, nil)
			p := replayBalances(t, h)
			if p.Openings[primary][DistanceM].Value != 310000 || p.Openings[primary][MovingTimeS].Value != 7200 || p.Confirmed(primary, counterAt(3))[DistanceM] != 40000 {
				t.Fatalf("correction lost selection or shares: %v %v", p.Openings, p.shares)
			}
			h = changeBalance(t, h, primary, "a3", "a2", map[Metric]float64{DistanceM: 315000}, nil)
			h = changeBalance(t, h, primary, "undo", "a3", nil, map[Metric]LegacyReference{DistanceM: {operationRecord, "b1"}})
			p = replayBalances(t, h)
			if p.Openings[primary][DistanceM].Value != 300000 || p.Openings[primary][MovingTimeS].Value != 7200 || len(p.shares) != 0 {
				t.Fatalf("selected alternative: %v %v", p.Openings, p.shares)
			}
			h = changeBalance(t, h, primary, "undo-b", "b1", nil, nil)
			p = replayBalances(t, h)
			counts := countFor(t, UsageIndex{}.WithOpeningGaps(p), CounterQuery{Target: primary, Mode: Lifetime})
			if len(p.Openings) != 0 || !counts[DistanceM].HistoryGap || !counts[MovingTimeS].HistoryGap {
				t.Fatalf("cancelled versions reappeared: %v %v", p.Openings, counts)
			}
		})
	}
}

func TestOpeningEqualBalancesKeepConfirmedShares(t *testing.T) {
	h, _, primary := openingHistory(t, PartTarget, true)
	h = changeBalance(t, h, primary, "corrected", "b1", map[Metric]float64{DistanceM: 310000, MovingTimeS: 7200}, nil)
	restored := make([]Operation, len(h))
	for i, op := range h {
		mapped, err := RemapOperation(op, func(kind, id string) (string, error) { return "mapped-" + id, nil })
		if err != nil {
			t.Fatal(err)
		}
		restored[i] = mapped
	}
	primary.ID = "mapped-b"
	before := replayBalances(t, restored)
	if before.Openings[primary][DistanceM].Value != 310000 || before.Confirmed(primary, counterAt(3))[DistanceM] != 40000 {
		t.Fatal("lost source share on first correction or restore")
	}
	bad := changeBalance(t, restored, primary, "low", "corrected", map[Metric]float64{DistanceM: 30000, MovingTimeS: 7200}, nil)
	after := replayBalances(t, bad)
	if dep, ok := errors.AsType[*DependentOperationError](after.CheckShares(before, bad[len(restored):], UsageIndex{})); !ok || dep.OperationID != "share" {
		t.Fatal("accepted balance below the equivalent source's share")
	}
	bad[len(bad)-1].At = counterAt(9)
	if _, err := Replay(bad); err == nil {
		t.Fatal("moved the balance away from its share")
	}
	adjust := mergeTestOp(t, int64(len(bad)+1), "adjust", counterAt(9), "share", primary, Effects{Since: counterAt(3), Balances: map[Metric]float64{DistanceM: 25000}})
	adjust.Supersedes, adjust.RequestID = "share", "low"
	p := replayBalances(t, append(bad, adjust))
	if p.Confirmed(primary, counterAt(3))[DistanceM] != 25000 {
		t.Fatal("joint correction lost the confirmed share")
	}
}

func TestOpeningHiddenTakeoversAndNoneSurviveRestore(t *testing.T) {
	h, source, primary := openingHistory(t, GearTarget, false)
	legacy := Takeover{At: counterAt(5), Openings: []LegacyOpening{
		{DistanceM, Opening{Target: source, At: counterAt(5), Value: 270000, Source: "gear"}},
		{DistanceM, Opening{Target: primary, At: counterAt(5), Value: 290000, Source: "gear"}},
	}}
	takeover := mergeTestOp(t, 1, "takeover", legacy.At, "takeover", Target{"account", "owner"}, Effects{Legacy: &legacy, Zone: "UTC"})
	takeover.Source = "legacy"
	for i := range h {
		h[i].Sequence++
	}
	h = append([]Operation{takeover}, h...)
	withLegacy := changeBalance(t, h, primary, "withdraw", "a1", nil, map[Metric]LegacyReference{DistanceM: {GearTarget, "a"}})
	for i, op := range withLegacy {
		mapped, err := RemapOperation(op, func(kind, id string) (string, error) { return "new-" + id, nil })
		if err != nil {
			t.Fatal(err)
		}
		withLegacy[i] = mapped
	}
	if got := replayBalances(t, withLegacy).Openings[Target{GearTarget, "new-b"}][DistanceM]; got.Value != 270000 || !got.At.Equal(legacy.At) {
		t.Fatalf("mapped takeover: %v", got)
	}
	h = changeBalance(t, h, primary, "withdraw", "a1", nil, map[Metric]LegacyReference{DistanceM: noOpening})
	h = changeBalance(t, h, primary, "b2", "b1", map[Metric]float64{DistanceM: 330000, MovingTimeS: 7900}, nil)
	p := replayBalances(t, h)
	if p.Openings[primary][MovingTimeS].Value != 7900 {
		t.Fatalf("excluded balance reappeared %v", p.Openings)
	}
	usage := counterIndex(t, []Assignment{counterRow(10, primary.ID, 30000)})
	distance := func(p Projection) Counter {
		return countFor(t, usage.WithOpeningGaps(p), CounterQuery{Target: primary, Mode: Lifetime, Openings: p.Openings[primary]})[DistanceM]
	}
	d := distance(p)
	if d.Value != 30000 || d.Certainty != CertaintyMinimum || !d.HistoryGap {
		t.Fatalf("expected known uses only: %+v", d)
	}
	h = changeBalance(t, h, primary, "new", "", map[Metric]float64{DistanceM: 340000}, nil)
	if d := distance(replayBalances(t, h)); d.Value != 370000 || d.HistoryGap {
		t.Fatal("new explicit opening did not close the gap")
	}
	h = changeBalance(t, h, primary, "cancel-new", "new", nil, nil)
	if d := distance(replayBalances(t, h)); d.Value != 30000 || !d.HistoryGap {
		t.Fatal("a previously excluded balance reappeared")
	}
}

func TestOpeningMultipleMergesAndAtomicReplacement(t *testing.T) {
	h, _, primary := openingHistory(t, PartTarget, false)
	h = changeBalance(t, h, primary, "a2", "a1", map[Metric]float64{DistanceM: 310000}, nil)
	third := Target{PartTarget, "c"}
	h = append(h,
		mergeTestOp(t, 9, "c", counterAt(2), "create", third, mergeTestIdentity(third, "bike.chain")),
		mergeTestOp(t, 10, "c1", counterAt(8), "opening", third, Effects{Balances: map[Metric]float64{DistanceM: 310000}}),
		mergeTestOp(t, 11, "merge-c", counterAt(13), "merge", third, Effects{Merge: &Merge{PrimaryID: primary.ID}}),
	)
	undo := mergeTestOp(t, 12, "cancel", counterAt(7), "cancel", primary, Effects{})
	change := mergeTestOp(t, 13, "b2", counterAt(6), "opening", primary, Effects{Balances: map[Metric]float64{DistanceM: 270000, MovingTimeS: 7200}})
	undo.Supersedes, change.Supersedes, change.RequestID = "a2", "b1", undo.RequestID
	added := []Operation{undo, change}
	before := replayBalances(t, h)
	if err := before.PlanOpenings(added, func(_ Operation, m Metric, choices []OpeningAlternative) (LegacyReference, error) {
		if m != DistanceM || len(choices) != 3 || choices[0].Reference.ID != "b2" || choices[0].Value != 270000 || choices[1].Reference.ID != "c1" || choices[2].Reference != noOpening {
			t.Fatalf("stale or missing alternatives: %v", choices)
		}
		return choices[0].Reference, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := replayBalances(t, slices.Concat(h, added)).Openings[primary][DistanceM]; got.Value != 270000 {
		t.Fatalf("new choice lost %v", got)
	}
	for _, stale := range []LegacyReference{{operationRecord, "b1"}, {operationRecord, "old"}, {operationRecord, "unknown"}, {PartTarget, "c"}} {
		e := Effects{OpeningSelection: &OpeningSelection{Replacements: map[Metric]LegacyReference{DistanceM: stale}}}
		added[0].Data, _ = json.Marshal(e)
		if _, err := Replay(slices.Concat(h, added)); err == nil {
			t.Fatalf("accepted stale selection %v", stale)
		}
	}
}

func TestOpeningCorrectionChecksCoveredActivities(t *testing.T) {
	h, _, primary := openingHistory(t, GearTarget, false)
	before := replayBalances(t, h)
	usage := counterIndex(t, []Assignment{counterRow(4, primary.ID, 60000), counterRow(9, primary.ID, 30000)})
	h = changeBalance(t, h, primary, "b2", "b1", map[Metric]float64{DistanceM: 280000, MovingTimeS: 7200}, nil)
	h = changeBalance(t, h, primary, "undo", "a1", nil, map[Metric]LegacyReference{DistanceM: {operationRecord, "b2"}})
	for _, tc := range []struct {
		at     int
		amount float64
		want   []string
	}{{8, 280000, nil}, {10, 280000, []string{"9"}}, {3, 280000, []string{"4"}}, {8, 50000, []string{"4"}}} {
		h[len(h)-2].At = counterAt(tc.at)
		h[len(h)-2].Data, _ = json.Marshal(Effects{OpeningSelection: &OpeningSelection{}, Balances: map[Metric]float64{DistanceM: tc.amount, MovingTimeS: 7200}})
		p := replayBalances(t, h)
		if got := p.OpeningConflicts(before, usage, primary, DistanceM); !slices.Equal(got, tc.want) {
			t.Errorf("at %d value %.f: activities %v, want %v", tc.at, tc.amount, got, tc.want)
		}
	}
}

func TestOpeningMergeUsesOnlySelectedShares(t *testing.T) {
	h, _, primary := openingHistory(t, PartTarget, false)
	merge := h[len(h)-1]
	e, err := DecodeEffects(merge)
	if err != nil {
		t.Fatal(err)
	}
	h = h[:len(h)-1]
	h = append(h, mergeTestOp(t, 7, "primary-share", counterAt(8), "share", primary, Effects{
		Since: counterAt(4), Balances: map[Metric]float64{DistanceM: 50000, MovingTimeS: 3500},
	}))
	merge.Sequence++
	old := replayBalances(t, slices.Concat(h, []Operation{merge}))
	if old.Confirmed(primary, counterAt(4))[DistanceM] != 50000 {
		t.Fatal("changed the archived projection")
	}
	marked := e.Merge.Effects()
	if marked.OpeningSelection == nil {
		t.Fatal("primary shares would remain in force")
	}
	merge.Data, _ = json.Marshal(marked)
	after := replayBalances(t, slices.Concat(h, []Operation{merge}))
	if after.Confirmed(primary, counterAt(3))[DistanceM] != 40000 || after.Confirmed(primary, counterAt(4))[MovingTimeS] != 3500 {
		t.Fatalf("lost selected shares: %v", after.shares)
	}
	if _, found := after.Confirmed(primary, counterAt(4))[DistanceM]; found {
		t.Fatal("retained discarded primary share")
	}
	delete(marked.Merge.OpeningChoices, DistanceM)
	merge.Data, _ = json.Marshal(marked)
	if _, err := Replay(append(h, merge)); err == nil {
		t.Fatal("accepted a marker without the corresponding choice")
	}
}

func TestOpeningSelectionCannotBeInjectedOrLoseNewShares(t *testing.T) {
	h, _, primary := openingHistory(t, PartTarget, false)
	p := replayBalances(t, h)
	cancel := mergeTestOp(t, 8, "cancel", counterAt(8), "cancel", primary, Effects{OpeningSelection: &OpeningSelection{Replacements: map[Metric]LegacyReference{DistanceM: noOpening}}})
	cancel.Supersedes = "a1"
	if err := p.PlanOpenings([]Operation{cancel}, nil); err == nil {
		t.Fatal("accepted a client-supplied selection")
	}
	h = append(h, cancel)
	share := mergeTestOp(t, 9, "no-balance", counterAt(8), "share", primary, Effects{Since: counterAt(3), Balances: map[Metric]float64{DistanceM: 10000}})
	if _, err := Replay(append(h, share)); err == nil {
		t.Fatal("silently ignored a share without an opening")
	}
}

func TestOpeningMergeRechecksExistingShareAgainstCombinedUsage(t *testing.T) {
	h, _, primary := openingHistory(t, GearTarget, true)
	// The original primary had only a short ride since the counter start.
	// Combining the evidence adds one that exceeds the unchanged share.
	h[5].Target = primary
	before := replayBalances(t, h[:6])
	after := replayBalances(t, h)
	usage := counterIndex(t, []Assignment{counterRow(4, primary.ID, 30000), counterRow(5, primary.ID, 20000)})
	err := after.CheckShares(before, h[6:], usage)
	if dep, ok := errors.AsType[*DependentOperationError](err); !ok || dep.OperationID != "share" {
		t.Fatalf("combined readings exceed the share: %v", err)
	}
}

func TestOpeningDiscardedShareCannotReturnWithAnotherMerge(t *testing.T) {
	h, source, primary := openingHistory(t, PartTarget, false)
	first := &Merge{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{DistanceM: "primary", MovingTimeS: "primary"}}
	h[6] = mergeTestOp(t, 7, "merge", counterAt(12), "merge", source, Effects{Merge: first})
	if got := replayBalances(t, h).Confirmed(primary, counterAt(3)); len(got) != 0 {
		t.Fatalf("unexpected share after first merge: %v", got)
	}
	third := Target{PartTarget, "c"}
	h = append(h,
		mergeTestOp(t, 8, "c", counterAt(2), "create", third, mergeTestIdentity(third, "bike.chain")),
		mergeTestOp(t, 9, "c1", counterAt(8), "opening", third, Effects{Balances: map[Metric]float64{DistanceM: 320000}}),
	)
	second := &Merge{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{DistanceM: "source"}}
	merge := mergeTestOp(t, 10, "merge-c", counterAt(13), "merge", third, Effects{Merge: second})
	if got := replayBalances(t, append(h, merge)).Confirmed(primary, counterAt(3)); got[DistanceM] != 40000 {
		t.Fatalf("changed unmarked journal: %v", got)
	}
	h = append(h, mergeTestOp(t, 10, "merge-c", counterAt(13), "merge", third, second.Effects()))
	if got := replayBalances(t, h).Confirmed(primary, counterAt(3)); len(got) != 0 {
		t.Errorf("discarded share applied to another opening: %v", got)
	}
	h[6] = mergeTestOp(t, 7, "merge", counterAt(12), "merge", source, first.Effects())
	if got := replayBalances(t, h).Confirmed(primary, counterAt(3)); len(got) != 0 {
		t.Errorf("discarded share applied after two new merges: %v", got)
	}
	h = changeBalance(t, h, primary, "c2", "c1", map[Metric]float64{DistanceM: 321000}, nil)
	if got := replayBalances(t, h).Confirmed(primary, counterAt(3)); len(got) != 0 {
		t.Fatalf("discarded share applied after correction: %v", got)
	}
	h = changeBalance(t, h, primary, "cancel-c", "c2", nil, map[Metric]LegacyReference{DistanceM: {operationRecord, "a1"}})
	if got := replayBalances(t, h).Confirmed(primary, counterAt(3)); got[DistanceM] != 40000 {
		t.Fatalf("explicit reselection lost the original share: %v", got)
	}
}

func discardedDistance(t *testing.T) (Projection, Target, UsageIndex) {
	t.Helper()
	source, primary := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	h := []Operation{
		mergeTestOp(t, 1, "a", counterAt(1), "create", source, mergeTestIdentity(source, "bike.chain")),
		mergeTestOp(t, 2, "b", counterAt(1), "create", primary, mergeTestIdentity(primary, "bike.chain")),
		mergeTestOp(t, 3, "a1", counterAt(8), "opening", source, Effects{Balances: map[Metric]float64{DistanceM: 320000}}),
		mergeTestOp(t, 4, "merge", counterAt(11), "merge", source, (&Merge{PrimaryID: primary.ID}).Effects()),
	}
	h = changeBalance(t, h, primary, "withdraw", "a1", nil, nil)
	// Cancellation time differs from the original opening at 08:00.
	h[len(h)-1].At = counterAt(12)
	usage := counterIndex(t, []Assignment{counterRow(10, "bike", 30000)}, Span{PartID: primary.ID, GearID: "bike", Position: "drive", Start: counterAt(2)})
	return replayBalances(t, h), primary, usage
}

func TestOpeningDiscardPreservesMaintenanceGap(t *testing.T) {
	p, primary, usage := discardedDistance(t)
	task := MaintenanceTask{ID: "chain", Target: primary, Start: counterAt(2), Zone: "UTC", Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 100000}}}
	for _, tc := range []struct {
		hour int
		want DueState
	}{{7, Unclear}, {8, Current}, {9, Current}} {
		event := ServiceEvent{ID: "service", Target: primary, At: counterAt(tc.hour), TaskIDs: []string{task.ID}}
		status, err := evaluateTasks(t, usage, p, counterAt(13), []MaintenanceTask{task}, event)
		if err != nil {
			t.Fatal(err)
		}
		c := status[0].Conditions[0]
		if status[0].State != tc.want || c.HistoryGap != (tc.want == Unclear) || c.Complete != (tc.want == Current) || c.Value != 30000 || c.Minimum != 30000 {
			t.Errorf("interval from %d: %+v", tc.hour, status[0])
		}
	}
}

func TestOpeningDiscardBoundsMountAndRotationCounters(t *testing.T) {
	p, part, usage := discardedDistance(t)
	x := usage.WithOpeningGaps(p)
	for _, tc := range []struct {
		mode           CounterMode
		hour           int
		gear, position string
		gap            bool
	}{
		{Running, 2, "", "", true},
		{Running, 7, "bike", "drive", true},
		{Running, 8, "bike", "drive", false},
		{Running, 9, "", "", false},
		{Period, 2, "", "", false},
	} {
		q := CounterQuery{Target: part, Mode: tc.mode, Start: counterAt(tc.hour), GearID: tc.gear, Position: tc.position}
		totals := countFor(t, x, q)
		if d := totals[DistanceM]; d.HistoryGap != tc.gap || d.Complete == tc.gap || d.Value != 30000 || d.Minimum != 30000 {
			t.Errorf("%+v: distance %+v", tc, d)
		}
		if !totals[Uses].Complete || !totals[UseDays].Complete {
			t.Errorf("distance gap leaked to other metrics: %+v", totals)
		}
	}
	q := CounterQuery{Target: part, Mode: Lifetime}
	if d := countFor(t, x, q)[DistanceM]; d.Certainty != CertaintyMinimum || d.Value != 30000 || !d.HistoryGap {
		t.Errorf("lifetime after discard: %+v", d)
	}
	if d := countFor(t, usage, q)[DistanceM]; !d.Complete {
		t.Errorf("modified the original usage index: %+v", d)
	}
	q.Openings = map[Metric]Opening{DistanceM: {Target: part, Source: "preview", At: counterAt(8), Value: 300000}}
	if d := countFor(t, x, q)[DistanceM]; !d.Complete || d.Value != 330000 {
		t.Errorf("preview should count the selected alternative: %+v", d)
	}
}
