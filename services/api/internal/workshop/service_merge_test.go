package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func markedCareEdit(t *testing.T, op Operation) Operation {
	t.Helper()
	e, err := DecodeEffects(op)
	if err != nil {
		t.Fatal(err)
	}
	e.MergedEdit = true
	if op.Data, err = json.Marshal(e); err != nil {
		t.Fatal(err)
	}
	return op
}

func carePair(source, target, choice string) ConversionChoice {
	return ConversionChoice{Source: LegacyReference{operationRecord, source}, Target: LegacyReference{operationRecord, target}, Decision: choice}
}

func careMerge(t *testing.T, seq int, source, primary Target, choices ...ConversionChoice) Operation {
	t.Helper()
	return mergeTestOp(t, int64(seq), "merge-"+source.ID, serviceAt(seq), "merge", source, Effects{Merge: &Merge{PrimaryID: primary.ID, EventChoices: choices}})
}

func careTask(name string) ServiceChange {
	return ServiceChange{Task: &TaskDefinition{Name: name, Zone: "UTC", Start: serviceAt(0), Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 5}}}}
}

func careHistory(t *testing.T, targets ...Target) []Operation {
	t.Helper()
	var history []Operation
	for i, target := range targets {
		kind := "bike.chain"
		if target.Kind == GearTarget {
			kind = "bike.road"
		}
		history = append(history, mergeTestOp(t, int64(i+1), "create-"+target.ID, serviceAt(0), "create", target, mergeTestIdentity(target, kind)))
	}
	return history
}

func careProjection(t *testing.T, history []Operation) Projection {
	t.Helper()
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMergedServiceChangesAreCompleteAndOnlyUseConfirmedEvidence(t *testing.T) {
	for _, kind := range []string{PartTarget, GearTarget} {
		t.Run(kind, func(t *testing.T) {
			a, b, c := Target{kind, "a"}, Target{kind, "b"}, Target{kind, "c"}
			work := func(id, text string) ServiceChange {
				return ServiceChange{Event: &ServiceWork{TaskIDs: []string{id}, Description: text, Notes: text}}
			}
			h := append(careHistory(t, a, b, c),
				serviceOp(t, 4, "inspect", a, 1, careTask("Inspect"), ""),
				serviceOp(t, 5, "clean", b, 1, careTask("Clean"), ""),
				serviceOp(t, 6, "old", a, 2, work("inspect", "old"), ""),
				serviceOp(t, 7, "new", b, 3, work("clean", "new"), ""),
				serviceOp(t, 8, "other", c, 27, ServiceChange{Event: &ServiceWork{Description: "third"}}, ""),
				careMerge(t, 9, a, b, carePair("old", "new", "same")),
			)
			before := careProjection(t, h)
			if len(before.Services.Events) != 2 || len(before.Services.Events[0].TaskIDs) != 2 {
				t.Fatal(before.Services.Events)
			}
			for _, bad := range []Operation{
				serviceOp(t, 10, "edit", b, 4, work("clean", "x"), "old"),
				serviceOp(t, 10, "remove", b, 4, ServiceChange{}, "old"),
				serviceOp(t, 10, "edit", c, 4, work("clean", "x"), "new"),
			} {
				if _, err := Replay(append(h, bad)); err == nil {
					t.Fatalf("invalid edit accepted: %+v", bad)
				}
			}
			h = append(h, markedCareEdit(t, serviceOp(t, 10, "edit", b, 26, work("clean", ""), "new")))
			changed := careProjection(t, h)
			if e := changed.Services.Events[0]; e.ID != "new" || e.OperationID != "edit" || e.Description != "" || e.Notes != "" || !slices.Equal(e.TaskIDs, []string{"clean"}) {
				t.Fatalf("removed details returned: %+v", e)
			}
			if _, err := Replay(append(h, careMerge(t, 11, c, b))); err == nil {
				t.Fatal("later merge ignored corrected date")
			}
			for _, choice := range []string{"same", "separate"} {
				next := append(slices.Clone(h), careMerge(t, 11, c, b, carePair("other", "new", choice)), serviceOp(t, 12, "again", b, 3, work("inspect", "fixed"), "edit"))
				p := careProjection(t, next)
				if e := p.Services.Events[0]; e.ID != "new" || e.OperationID != "again" || e.Notes != "fixed" || !slices.Equal(e.TaskIDs, []string{"inspect"}) {
					t.Fatal(p.Services.Events)
				}
				p = careProjection(t, append(next, serviceOp(t, 13, "remove", b, 2, ServiceChange{}, "again")))
				if p.Services.Aliases["old"] != "new" || choice == "same" && (len(p.Services.Events) != 0 || p.Services.Aliases["other"] != "new") || choice == "separate" && (len(p.Services.Events) != 1 || p.Services.Events[0].ID != "other") {
					t.Fatalf("%s: %+v", choice, p.Services)
				}
			}
		})
	}
}

func TestMergedReadingsFollowCurrentSeriesAndPreserveSeparateValues(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	d := ServiceChange{Series: &SeriesDefinition{Name: "Length", Key: "length", Unit: "mm", Direction: Increasing}}
	point := func(series string, v float64) ServiceChange {
		return ServiceChange{Point: &ReadingValue{SeriesID: series, Value: &v}}
	}
	h := append(careHistory(t, a, b),
		serviceOp(t, 3, "left", a, 1, d, ""),
		serviceOp(t, 4, "right", b, 1, d, ""),
		serviceOp(t, 5, "p", a, 3, point("left", 5), ""),
		serviceOp(t, 6, "q", b, 3, point("right", 5), ""),
		serviceOp(t, 7, "extra", a, 4, point("left", 7), ""),
		serviceOp(t, 8, "revision", a, 4, point("left", 8), "extra"),
		careMerge(t, 9, a, b, carePair("p", "q", "same"), carePair("extra", "q", "separate")),
		markedCareEdit(t, serviceOp(t, 10, "adjust", b, 27, point("right", 9), "q")),
		serviceOp(t, 11, "adjust-extra", b, 2, point("right", 4), "revision"),
	)
	p := careProjection(t, h)
	if len(p.Services.Points) != 2 || p.Services.Points[0].ID != "extra" || p.Services.Points[0].Value != 4 || p.Services.Points[1].Value != 9 || p.Services.Points[1].OperationID != "adjust" {
		t.Fatal(p.Services.Points)
	}
	h = append(h, serviceOp(t, 12, "drop", b, 4, ServiceChange{}, "adjust"))
	p = careProjection(t, h)
	if len(p.Services.Points) != 1 || p.Services.Points[0].ID != "extra" || p.Services.Aliases["p"] != "q" {
		t.Fatal(p.Services)
	}
	if _, err := Replay(append(h, serviceOp(t, 13, "drop-series", b, 4, ServiceChange{}, "right"))); err == nil {
		t.Fatal("orphaned reading")
	}
}

func TestCareRejectsReferencesBeforeLaterMerge(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	for _, test := range []struct{ source, other Operation }{
		{serviceOp(t, 3, "task", a, 1, careTask("Inspect"), ""), serviceOp(t, 4, "work", b, 2, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}}}, "")},
		{serviceOp(t, 3, "series", a, 1, ServiceChange{Series: &SeriesDefinition{Name: "Length", Key: "length", Unit: "mm", Direction: Increasing}}, ""), serviceOp(t, 4, "point", b, 2, ServiceChange{Point: &ReadingValue{SeriesID: "series", Value: new(3.)}}, "")},
		{serviceOp(t, 3, "work", a, 1, ServiceChange{Event: &ServiceWork{Notes: "task"}}, ""), costOp(t, 4, "charge", b, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, Amount: "40", Currency: "EUR", Storage: true, ServiceID: "work"}}, "")},
	} {
		h := append(careHistory(t, a, b), test.source, test.other, careMerge(t, 5, a, b))
		if _, err := Replay(h); err == nil {
			t.Fatalf("later merge legitimized %s", test.other.ID)
		}
		old := append(h, serviceOp(t, 6, "other-task", b, 1, careTask("Clean"), ""),
			serviceOp(t, 7, "rename", b, 1, careTask("Oil"), "other-task"))
		if _, err := Replay(old); err == nil {
			t.Errorf("legacy correction legitimized earlier %s", test.other.ID)
		}
		// Once the merge is confirmed a backdated reference is valid.
		old[3], old[4] = old[4], old[3]
		old[3].Sequence, old[4].Sequence = 4, 5
		careProjection(t, old)
	}
}

func TestMergedImportedServicesPreserveOrderAndStartEvidence(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	raw := LegacyServices{Zone: "UTC", Intervals: []LegacyServiceInterval{
		{ID: "first", PartID: a.ID, Name: "First", Metric: Uses, Limit: 3, Recurring: new(true), LastServiceAt: serviceAt(3)},
		{ID: "second", PartID: a.ID, Name: "Second", Metric: Uses, Limit: 5, Recurring: new(true)},
	}, Events: []LegacyServiceEvent{
		{ID: "earlier", PartID: a.ID, IntervalID: "first", At: serviceAt(3)},
		{ID: "later", PartID: a.ID, At: serviceAt(3)},
	}}
	project := func(h []Operation, raw LegacyServices) (Projection, error) {
		return replayCareHistory(h, &Takeover{At: serviceAt(10), Evidence: LegacyEvidence{Services: raw}})
	}
	check := func(h []Operation) ServiceLedger {
		t.Helper()
		p, err := project(h, raw)
		if err != nil {
			t.Fatal(err)
		}
		return p.Services
	}
	interval := func(id string, at time.Time) ServiceChange {
		s := careTask(id)
		s.Task.Start = at
		s.Task.StartStated = true
		s.Legacy = &LegacyReference{legacyInterval, id}
		return s
	}
	ref := &LegacyReference{legacyEvent, "earlier"}
	work := ServiceChange{Event: &ServiceWork{TaskIDs: []string{LegacyTaskID("first")}, Notes: "updated"}, Legacy: ref}
	h := []Operation{careMerge(t, 1, a, b), markedCareEdit(t, serviceOp(t, 2, "edit", b, 3, work, ""))}
	s := check(h)
	if len(s.Events) != 2 || s.Events[0].ID != "earlier" || s.Events[0].OperationID != "edit" || s.Events[0].Target != b {
		t.Fatal(s.Events)
	}
	for _, bad := range []Operation{serviceOp(t, 3, "duplicate", b, 3, work, ""), serviceOp(t, 3, "other", Target{PartTarget, "other"}, 3, interval("first", serviceAt(1)), ""), serviceOp(t, 3, "missing", b, 3, interval("other", serviceAt(1)), "")} {
		if _, err := project(append(h, bad), raw); err == nil {
			t.Fatalf("invalid source %s", bad.ID)
		}
	}
	h = append(h, serviceOp(t, 3, "remove", b, 8, ServiceChange{Legacy: ref}, "edit"))
	s = check(h)
	if len(s.Events) != 1 || !s.Tasks[0].UnknownStart || !s.Tasks[1].UnknownStart {
		t.Fatalf("cached start returned: %+v", s)
	}
	h = append(h, serviceOp(t, 4, "first-edit", b, 2, interval("first", serviceAt(1)), ""), serviceOp(t, 5, "second-edit", b, 3, interval("second", serviceAt(2)), ""))
	s = check(h)
	for i, task := range s.Tasks {
		if task.Target != b || !task.StartStated || !task.Start.Equal(serviceAt(i+1)) {
			t.Fatal(task)
		}
	}
	h = []Operation{serviceOp(t, 1, "original", a, 1, interval("first", serviceAt(1)), ""), careMerge(t, 2, a, b), serviceOp(t, 3, "changed", b, 1, interval("first", serviceAt(2)), "original"), serviceOp(t, 4, "other", b, 2, interval("second", serviceAt(2)), "")}
	s = check(h)
	if len(s.Events) != 2 || s.Events[0].TaskIDs[0] != LegacyTaskID("first") || len(s.Tasks) != 2 || s.Tasks[0].OperationID != "changed" {
		t.Fatal(s)
	}
	if _, err := project([]Operation{serviceOp(t, 1, "wrong", b, 2, interval("first", serviceAt(1)), ""), careMerge(t, 2, a, b)}, raw); err == nil {
		t.Fatal("future merge legitimized correction")
	}
}

func TestOldPrimaryChangesKeepTheirMeaningUntilJointEdit(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	work := func(note string) ServiceChange { return ServiceChange{Event: &ServiceWork{Description: note}} }
	h := append(careHistory(t, a, b),
		serviceOp(t, 3, "left", a, 1, work("old"), ""),
		serviceOp(t, 4, "right", b, 2, work("new"), ""),
		costOp(t, 5, "fee-a", a, carePosting("left", "40"), ""),
		costOp(t, 6, "fee-b", b, carePosting("right", "40"), ""),
		careMerge(t, 7, a, b, carePair("left", "right", "same")),
		serviceOp(t, 8, "prior", b, 3, work("prior"), "right"))
	p := careProjection(t, h)
	if len(p.Services.Events) != 1 || p.Services.Events[0].Description != "prior\nold" || len(p.Costs.active) != 1 {
		t.Fatal(p.Services.Events, p.Costs)
	}
	reverse := costOp(t, 9, "old-reverse", b, CostChange{Decision: &CostDecision{PostingID: "fee-b", Action: ReverseCost}}, "")
	p = careProjection(t, append(slices.Clone(h), reverse))
	if len(p.Costs.active) != 1 || p.Costs.active["fee-a"].ServiceID != "right" {
		t.Fatal(p.Costs)
	}
	p = careProjection(t, append(h, markedCareEdit(t, serviceOp(t, 9, "edit", b, 3, work("edited"), "prior")), careDecision(t, 10, b, "fee-b", ReverseCost)))
	if len(p.Costs.active) != 0 || len(p.Services.Events) != 1 || p.Services.Events[0].Description != "edited" {
		t.Fatal(p.Services.Events, p.Costs)
	}
}

func replayCareHistory(h []Operation, legacy *Takeover) (Projection, error) {
	j, err := openJournal(h)
	if err != nil {
		return Projection{}, err
	}
	j.orderImports(legacy)
	p := Projection{Zone: "UTC", journal: j, Operations: j.active, Legacy: legacy}
	p.Assembly.Events = workAtConfirmation(j)
	for _, op := range j.active {
		if m := j.effects[op.ID].Merge; m != nil {
			p.transfers = append(p.transfers, m.transfer(op.Target))
		}
	}
	err = p.replayCare()
	return p, err
}

func TestMergedAssemblyWorkKeepsItsServiceUntilStepRemoved(t *testing.T) {
	a, b, c := Target{PartTarget, "a"}, Target{PartTarget, "b"}, Target{PartTarget, "c"}
	step := func(seq int64, id, prev string, tasks ...string) Operation {
		op := mergeTestOp(t, seq, id, serviceAt(4), "work", b, Effects{Actions: []AssemblyAction{{PartID: b.ID, ParentID: "parent", Kind: AssemblyRepair, Note: id, TaskIDs: tasks}}})
		op.Supersedes = prev
		if prev != "" {
			return markedCareEdit(t, op)
		}
		return op
	}
	h := []Operation{serviceOp(t, 1, "ta", a, 1, careTask("Inspect"), ""), serviceOp(t, 2, "tb", b, 1, careTask("Clean"), ""),
		serviceOp(t, 3, "left", a, 2, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"ta"}, Notes: "source"}}, ""),
		step(4, "step", "", "tb"), costOp(t, 5, "fee", a, carePosting("left", "40"), ""),
		careMerge(t, 6, a, b, carePair("left", "step:b", "same"))}
	base, err := replayCareHistory(h, nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := base.Corrections().History(h[3])
	if err != nil {
		t.Fatal(err)
	}
	var edit Effects
	if err := json.Unmarshal(view.EditData, &edit); err != nil {
		t.Fatal(err)
	}
	edit.Actions[0].TaskIDs = []string{"tb"}
	partial := mergeTestOp(t, 7, "partial", serviceAt(4), "work", b, edit)
	partial.Supersedes = "step"
	changes := []Operation{partial}
	if err := base.Corrections().Prepare(changes); err != nil {
		t.Fatal(err)
	}
	updated, err := replayCareHistory(append(slices.Clone(h), changes...), nil)
	if err != nil || len(updated.Services.Events) != 1 || updated.Services.Events[0].Notes != "step\nsource" {
		t.Errorf("lost shared notes: %v %+v", err, updated.Services.Events)
	}
	for _, selection := range [][]string{{"tb"}, {"ta"}, {"tb", "ta"}} {
		next := append(slices.Clone(h), step(7, "edit", "step", selection...), careMerge(t, 8, c, b),
			serviceOp(t, 9, "later", b, 5, careTask("Later"), ""))
		p, err := replayCareHistory(next, nil)
		if err != nil || len(p.Services.Events) != 1 {
			t.Fatal(err, p.Services.Events)
		}
		if e := p.Services.Events[0]; e.ID != "step:b" || e.OperationID != "edit" || !slices.Equal(e.TaskIDs, selection) || e.Notes != "edit" || p.Costs.active["fee"].ServiceID != e.ID {
			t.Errorf("selection %v became %+v, costs %+v", selection, e, p.Costs)
		}
	}
	h = append(h, step(7, "edit", "step", "tb", "ta"))
	h = append(h, markedCareEdit(t, serviceOp(t, 10, "remove", b, 5, ServiceChange{}, "edit")))
	if _, err := replayCareHistory(append(h, careDecision(t, 11, b, "fee", KeepCost)), nil); err == nil {
		t.Fatal("kept a cancelled assembly service charge")
	}
	p, err := replayCareHistory(append(h, careDecision(t, 11, b, "fee", ReverseCost)), nil)
	if err != nil || len(p.Services.Events) != 0 || len(p.Costs.active) != 0 {
		t.Fatal(err, p.Services.Events, p.Costs)
	}
}

func TestBilledAssemblyKeepsItsServiceOnPartialTaskRemoval(t *testing.T) {
	part := Target{PartTarget, "part"}
	step := func(seq int64, id, prev string, tasks ...string) Operation {
		op := mergeTestOp(t, seq, id, serviceAt(4), "work", part, Effects{Actions: []AssemblyAction{
			{PartID: part.ID, ParentID: "wheel", Kind: AssemblyRepair, Note: id, TaskIDs: tasks},
		}})
		op.Supersedes = prev
		return op
	}
	h := []Operation{
		serviceOp(t, 1, "inspect", part, 1, careTask("Inspect"), ""),
		serviceOp(t, 2, "clean", part, 1, careTask("Clean"), ""),
		step(3, "original", "", "inspect", "clean"),
		costOp(t, 4, "fee", part, carePosting("original:part", "40"), ""),
	}
	p, err := replayCareHistory(h, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []Operation{step(5, "partial", "original", "clean"), step(6, "note", "partial", "clean")} {
		added := []Operation{op}
		if err := p.Corrections().Prepare(added); err != nil {
			t.Fatal(err)
		}
		h = append(h, added...)
		p, err = replayCareHistory(h, nil)
		if err != nil || len(p.Services.Events) != 1 {
			t.Fatalf("editing billed assembly: %v %+v", err, p.Services.Events)
		}
		e := p.Services.Events[0]
		if e.ID != "original:part" || e.OperationID != op.ID || e.Notes != op.ID ||
			!slices.Equal(e.TaskIDs, []string{"clean"}) || p.Costs.active["fee"].ServiceID != e.ID {
			t.Fatalf("lost service or charge: %+v %+v", e, p.Costs)
		}
	}
}
