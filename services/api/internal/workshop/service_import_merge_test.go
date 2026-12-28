package workshop

import (
	"slices"
	"testing"
)

func TestMarkedImportRequiresPermanentRemoval(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	raw := LegacyServices{
		Zone:      "UTC",
		Intervals: []LegacyServiceInterval{{ID: "interval", PartID: a.ID, Name: "Clean", Metric: Uses, Limit: 5, Recurring: new(true)}},
		Events:    []LegacyServiceEvent{{ID: "entry", PartID: a.ID, At: serviceAt(2)}},
	}
	legacy := &Takeover{At: serviceAt(6), Evidence: LegacyEvidence{Services: raw}}
	for _, s := range []ServiceChange{
		{Event: &ServiceWork{Notes: "corrected"}, Legacy: &LegacyReference{legacyEvent, "entry"}},
		{Task: careTask("Check").Task, Legacy: &LegacyReference{legacyInterval, "interval"}},
	} {
		h := []Operation{careMerge(t, 1, a, b), markedCareEdit(t, serviceOp(t, 2, "edit", b, 2, s, ""))}
		cancel := serviceOp(t, 3, "cancel", b, 2, ServiceChange{}, "edit")
		for _, bad := range []Operation{cancel, markedCareEdit(t, cancel)} {
			if _, err := replayCareHistory(append(h, bad), legacy); err == nil {
				t.Errorf("generic cancellation revived %s", s.Legacy.Kind)
			}
		}
		drop := markedCareEdit(t, serviceOp(t, 3, "remove", b, 2, ServiceChange{Legacy: s.Legacy}, "edit"))
		if _, err := replayCareHistory(append(h, drop, serviceOp(t, 4, "revive", b, 2, s, "remove")), legacy); err == nil {
			t.Errorf("replaced a permanent removal of %s", s.Legacy.Kind)
		}
		p, err := replayCareHistory(append(h, drop, serviceOp(t, 4, "later", b, 4, careTask("Later"), "")), legacy)
		if err != nil || s.Event != nil && len(p.Services.Events) != 0 || s.Task != nil && len(p.Services.Tasks) != 1 {
			t.Fatalf("source removal: %v %+v", err, p.Services)
		}
		// Old journals allowed taking back the correction on its original part.
		original := serviceOp(t, 1, "edit", a, 2, s, "")
		if _, err := replayCareHistory([]Operation{original, careMerge(t, 2, a, b), cancel}, legacy); err == nil {
			t.Errorf("unmarked cancellation on the new target revived %s", s.Legacy.Kind)
		}
		cancel.Target = a
		p, err = replayCareHistory([]Operation{original, cancel}, legacy)
		if err != nil || len(p.Services.Events) != 1 || p.Services.Events[0].OperationID != "" || len(p.Services.Tasks) != 1 || p.Services.Tasks[0].OperationID != "" {
			t.Fatalf("historical cancellation: %v %+v", err, p.Services)
		}
	}
}

func TestImportedServiceOrderLeavesOtherPlacementsAndMountsIntact(t *testing.T) {
	a, b, bike := Target{PartTarget, "a"}, Target{PartTarget, "b"}, Target{GearTarget, "bike"}
	legacy := &Takeover{At: serviceAt(6), Inventory: []Identity{
		*mergeTestIdentity(a, "bike.chain").Identity,
		*mergeTestIdentity(b, "bike.chain").Identity,
		*mergeTestIdentity(bike, "bike.road").Identity,
	}, Evidence: LegacyEvidence{Services: LegacyServices{Events: []LegacyServiceEvent{{ID: "entry", PartID: a.ID, At: serviceAt(2)}}}}}
	initial := mergeTestOp(t, 1, "initial", legacy.At, "takeover", Target{"account", "owner"}, Effects{Legacy: legacy, Zone: "UTC"})
	initial.Source = "legacy"
	mount := mergeTestOp(t, 2, "mount", serviceAt(2), "move", b, Effects{Moves: []Move{{PartID: b.ID, GearID: bike.ID, Slot: "chain"}}})
	native := serviceOp(t, 4, "native", b, 2, ServiceChange{Event: &ServiceWork{Notes: "Clean"}}, "")
	native.BeforeID = mount.ID
	h := []Operation{initial, mount, careMerge(t, 3, a, b), native}
	before := careProjection(t, h)
	edit := []Operation{serviceOp(t, 5, "edit", b, 2, ServiceChange{Event: &ServiceWork{Notes: "Inspect"}, Legacy: &LegacyReference{legacyEvent, "entry"}}, "")}
	if err := before.Corrections().Prepare(edit); err != nil {
		t.Fatal(err)
	}
	h = append(h, edit...)
	after := careProjection(t, h)
	if len(after.Timeline.Direct) != 1 || !slices.Equal(after.Timeline.Direct, before.Timeline.Direct) || !slices.Equal(after.Timeline.Effective, before.Timeline.Effective) {
		t.Fatalf("changed mounting: %+v -> %+v", before.Timeline, after.Timeline)
	}
	for i, op := range after.Operations {
		if i > 0 && compareBoundary(after.Operations[i-1].At, after.Operations[i-1].Order, op.At, op.Order) >= 0 {
			t.Fatalf("ambiguous rank for %s", op.ID)
		}
		if op.ID == "edit" {
			if op.Order != -1 {
				t.Fatalf("lost imported rank %d", op.Order)
			}
			continue
		}
		j := slices.IndexFunc(before.Operations, func(old Operation) bool { return old.ID == op.ID })
		if j < 0 || before.Operations[j].Order != op.Order {
			t.Fatalf("moved %s", op.ID)
		}
	}
	cancel := serviceOp(t, 6, "cancel", b, 2, ServiceChange{}, "edit")
	if err := after.Corrections().Prepare([]Operation{cancel}); err == nil {
		t.Fatal("write allowed generic cancellation")
	}
	if _, err := Replay(append(h, cancel)); err == nil {
		t.Fatal("restore allowed generic cancellation")
	}
}

func TestImportOrderAgreesWithHistoryAndExplicitAnchors(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	raw := LegacyServices{Events: []LegacyServiceEvent{{ID: "first", PartID: a.ID, At: serviceAt(2)}, {ID: "second", PartID: a.ID, At: serviceAt(2)}}}
	legacy := &Takeover{At: serviceAt(6), Evidence: LegacyEvidence{Services: raw}}
	edit := func(seq int, id, source, prev string) Operation {
		return markedCareEdit(t, serviceOp(t, seq, id, b, 2, ServiceChange{Event: &ServiceWork{Notes: id}, Legacy: &LegacyReference{legacyEvent, source}}, prev))
	}
	h := []Operation{careMerge(t, 1, a, b), serviceOp(t, 2, "native", b, 2, ServiceChange{Event: &ServiceWork{Notes: "clean"}}, ""),
		edit(3, "two", "second", ""), edit(4, "one", "first", "")}
	check := func(history []Operation, expected ...string) {
		t.Helper()
		p, err := replayCareHistory(history, legacy)
		if err != nil {
			t.Fatal(err)
		}
		var ops, events []string
		ranks := map[string]int64{}
		for _, op := range p.Operations {
			if op.Kind == "service" {
				ops = append(ops, op.ID)
				ranks[op.ID] = op.Order
			}
		}
		for i, event := range p.Services.Events {
			events = append(events, event.OperationID)
			if ranks[event.OperationID] != event.Order || i > 0 && p.Services.Events[i-1].Order >= event.Order {
				t.Errorf("inconsistent ranks: %v %+v", ranks, p.Services.Events)
			}
		}
		if !slices.Equal(ops, expected) || !slices.Equal(events, expected) {
			t.Errorf("expected %v, history %v, services %v", expected, ops, events)
		}
	}
	check(h, "one", "two", "native")
	before := serviceOp(t, 5, "earlier", b, 2, ServiceChange{Event: &ServiceWork{Notes: "earlier"}}, "")
	before.BeforeID = "two"
	h = append(h, before)
	check(h, "one", "earlier", "two", "native")
	h = append(h, edit(6, "again", "second", "two"))
	check(h, "one", "earlier", "again", "native")
	reorder := edit(7, "move", "first", "one")
	reorder.BeforeID = "again"
	check(append(h, reorder), "earlier", "move", "again", "native")
}

func TestMergedImportStartUsesSurvivingServiceImmediately(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	raw := LegacyServices{Zone: "UTC",
		Intervals: []LegacyServiceInterval{{ID: "check", PartID: a.ID, Name: "Check", Metric: Uses, Limit: 3, Recurring: new(true), LastServiceAt: serviceAt(2)}},
		Events:    []LegacyServiceEvent{{ID: "log", PartID: a.ID, IntervalID: "check", At: serviceAt(2)}},
	}
	legacy := &Takeover{At: serviceAt(6), Evidence: LegacyEvidence{Services: raw}}
	choice := ConversionChoice{Source: LegacyReference{legacyEvent, "log"}, Target: LegacyReference{operationRecord, "work"}, Decision: "same"}
	for _, hour := range []int{1, 3} {
		h := []Operation{serviceOp(t, 1, "work", b, hour, ServiceChange{Event: &ServiceWork{Notes: "Check"}}, ""), careMerge(t, 2, a, b, choice)}
		for _, history := range [][]Operation{h, append(h, serviceOp(t, 3, "later", b, 6, careTask("Later"), ""))} {
			p, err := replayCareHistory(history, legacy)
			if err != nil {
				t.Errorf("surviving hour %d: %v", hour, err)
				continue
			}
			i := slices.IndexFunc(p.Services.Tasks, func(a ServiceTask) bool { return a.ID == LegacyTaskID("check") })
			if i < 0 || !p.Services.Tasks[i].Start.Equal(serviceAt(hour)) || p.Services.Tasks[i].StartStated || p.Services.Tasks[i].UnknownStart {
				t.Errorf("surviving hour %d: %+v", hour, p.Services.Tasks)
			}
		}
	}
}

func TestMergedRecurringImportKeepsEarlierConfirmedStart(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	legacy := &Takeover{At: serviceAt(6), Evidence: LegacyEvidence{Services: LegacyServices{
		Intervals: []LegacyServiceInterval{{ID: "interval", PartID: b.ID, Name: "Clean", Metric: Uses, Limit: 5, Recurring: new(true)}},
	}}}
	left, right := careTask("Clean"), careTask("Clean")
	left.Task.Key, left.Task.Start, left.Task.StartStated = "clean", serviceAt(1), true
	right.Task.Key, right.Task.Start, right.Task.StartStated = "clean", serviceAt(3), true
	right.Legacy = &LegacyReference{legacyInterval, "interval"}
	h := []Operation{
		serviceOp(t, 1, "task", a, 1, left, ""),
		serviceOp(t, 2, "work", a, 2, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}}}, ""),
		serviceOp(t, 3, "import", b, 3, right, ""),
		careMerge(t, 4, a, b),
		serviceOp(t, 5, "later", b, 6, careTask("Other"), ""),
	}
	for _, end := range []int{4, 5} {
		p, err := replayCareHistory(h[:end], legacy)
		if err != nil {
			t.Fatal(err)
		}
		task := p.Services.Tasks[0]
		if task.ID != LegacyTaskID("interval") || !task.Start.Equal(serviceAt(1)) || !task.StartStated {
			t.Fatalf("lost confirmed start: %+v", task)
		}
	}
}

func TestMergedImportStartFromEarlierLogExpiresWithWork(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	legacy := &Takeover{At: serviceAt(6), Evidence: LegacyEvidence{Services: LegacyServices{
		Intervals: []LegacyServiceInterval{
			{ID: "source", PartID: a.ID, Name: "Clean", Metric: Uses, Limit: 5, Recurring: new(true)},
			{ID: "primary", PartID: b.ID, Name: "Clean", Metric: Uses, Limit: 5, Recurring: new(true)},
		},
		Events: []LegacyServiceEvent{{ID: "work", PartID: a.ID, IntervalID: "source", At: serviceAt(2)}},
	}}}
	left, right := careTask("Clean"), careTask("Clean")
	left.Task.Key, left.Task.UnknownStart = "clean", true
	right.Task.Key, right.Task.Start, right.Task.StartStated = "clean", serviceAt(3), true
	left.Legacy = &LegacyReference{legacyInterval, "source"}
	intervals := legacy.Evidence.Services.Intervals
	for _, imported := range []bool{false, true} {
		if imported {
			legacy.Evidence.Services.Intervals = intervals
			right.Legacy = &LegacyReference{legacyInterval, "primary"}
		} else {
			legacy.Evidence.Services.Intervals = intervals[:1]
		}
		h := []Operation{
			serviceOp(t, 1, "left", a, 1, left, ""),
			serviceOp(t, 2, "right", b, 3, right, ""),
			careMerge(t, 3, a, b),
			markedCareEdit(t, serviceOp(t, 4, "remove", b, 2, ServiceChange{Legacy: &LegacyReference{legacyEvent, "work"}}, "")),
		}
		for i, hour := range []int{2, 3} {
			p, err := replayCareHistory(h[:3+i], legacy)
			if err != nil || len(p.Services.Tasks) != 1 || !p.Services.Tasks[0].Start.Equal(serviceAt(hour)) || p.Services.Tasks[0].StartStated != (i == 1) {
				t.Errorf("imported target %v, expected start at %d: %v %+v", imported, hour, err, p.Services.Tasks)
			}
		}
		c := Target{PartTarget, "c"}
		third := careTask("Clean")
		third.Task.Key, third.Task.Start, third.Task.StartStated = "clean", serviceAt(4), true
		chain := append(h[:3:3], serviceOp(t, 4, "third", c, 4, third, ""), careMerge(t, 5, c, b),
			markedCareEdit(t, serviceOp(t, 6, "remove", b, 2, ServiceChange{Legacy: &LegacyReference{legacyEvent, "work"}}, "")))
		p, err := replayCareHistory(chain, legacy)
		if err != nil || len(p.Services.Tasks) != 1 || !p.Services.Tasks[0].Start.Equal(serviceAt(3)) || !p.Services.Tasks[0].StartStated {
			t.Errorf("imported target %v, lost confirmed start after second merge: %v %+v", imported, err, p.Services.Tasks)
		}
	}
}
