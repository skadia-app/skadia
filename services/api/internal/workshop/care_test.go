package workshop

import (
	"testing"
	"time"
)

func TestWorkshopReplayServiceWithCostAndReading(t *testing.T) {
	part := Target{PartTarget, "chain"}
	task := serviceOp(t, 1, "inspect", part, 1, ServiceChange{Task: &TaskDefinition{Name: "Inspect", Zone: "UTC", Start: serviceAt(1), Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 1000}}}}, "")
	series := serviceOp(t, 2, "length", part, 1, ServiceChange{Series: &SeriesDefinition{Name: "Elongation", Key: "chain_elongation", Unit: "%", Direction: Increasing, Limit: new(0.5)}}, "")
	point := serviceOp(t, 3, "reading", part, 2, ServiceChange{Point: &ReadingValue{SeriesID: series.ID, Value: new(0.6)}}, "")
	event := serviceOp(t, 4, "service", part, 3, ServiceChange{Event: &ServiceWork{TaskIDs: []string{task.ID}}}, "")
	posting := costOp(t, 5, "labour", part, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, Amount: "40", Currency: "EUR", Storage: true, ServiceID: event.ID}}, "")
	ops := []Operation{task, series, point, event, posting}
	p, err := Replay(ops)
	if err != nil {
		t.Fatal(err)
	}
	p.Zone = "UTC"
	view := serviceViewFor(t, p.Services, p, NewUsageIndex(nil, time.UTC))
	if len(view.Tasks) != 1 || view.Tasks[0].LastServiceID != event.ID || len(view.Measurements) != 1 || !view.Measurements[0].Warning || p.Costs.active[posting.ID].Amount != "40" {
		t.Fatalf("inconsistent effects %+v", view)
	}
	// Events can only be cancelled together with a decision about their charge.
	cancel := serviceOp(t, 6, "cancel", part, 6, ServiceChange{}, event.ID)
	if _, err := Replay(append(ops, cancel)); err == nil {
		t.Fatal("cancelled billed event without cost decision")
	}
}

func TestImportedOneOffCompletions(t *testing.T) {
	part := Target{PartTarget, "tire"}
	legacy := LegacyServices{Intervals: []LegacyServiceInterval{
		{ID: "initial", PartID: part.ID, Name: "Initial", Metric: Uses, Limit: 5, Recurring: new(false), LastServiceAt: serviceAt(2)},
	}}
	task := serviceLedgerFor(t, nil, legacy).Tasks[0]
	work := serviceOp(t, 2, "work", part, 7, ServiceChange{Event: &ServiceWork{TaskIDs: []string{task.ID}}}, "")
	project := func(t *testing.T, d TaskDefinition, transfers []identityTransfer, ops ...Operation) Projection {
		t.Helper()
		edit := serviceOp(t, 1, "task-edit", part, 6, ServiceChange{Task: &d, Legacy: task.Source()}, "")
		j, err := openJournal(append([]Operation{edit}, ops...))
		if err != nil {
			t.Fatal(err)
		}
		p := Projection{journal: j, Zone: "UTC", Legacy: &Takeover{At: serviceAt(5), Evidence: LegacyEvidence{Services: legacy}}, transfers: transfers}
		for _, op := range j.active {
			for _, a := range j.effects[op.ID].Actions {
				p.Assembly.Events = append(p.Assembly.Events, AssemblyEvent{AssemblyAction: a, ChangeID: op.ID, At: op.At, Order: op.Order})
			}
		}
		if err := p.replayCare(); err != nil {
			t.Fatal(err)
		}
		return p
	}
	d := task.Definition()
	d.Name = "Inspect"
	before := project(t, d, nil)
	t.Run("changed definition", func(t *testing.T) {
		restarted := d
		restarted.Start = serviceAt(4)
		recurring := d
		recurring.OneOff = false
		for _, changed := range []TaskDefinition{restarted, recurring} {
			p := project(t, changed, nil, work)
			if err := p.CheckCompletions(before); err != nil {
				t.Errorf("work after a new start or switch to recurring: %v", err)
			}
		}
	})
	t.Run("paired entries", func(t *testing.T) {
		// A confirmed pairing hides the original event in the combined log.
		// Its task selection must still be checked against its own history.
		other := Target{PartTarget, "primary"}
		logged := serviceOp(t, 3, "logged", other, 7, ServiceChange{Event: &ServiceWork{Notes: "Inspected"}}, "")
		transfer := identityTransfer{Source: part, Target: other, merge: true, EventChoices: []ConversionChoice{
			{Source: LegacyReference{operationRecord, work.ID}, Target: LegacyReference{operationRecord, logged.ID}, Decision: "same"},
		}}
		combined := project(t, d, []identityTransfer{transfer}, work, logged)
		if len(combined.Services.Events) != 1 || combined.Services.Events[0].ID != logged.ID {
			t.Fatal("expected a paired service event")
		}
		if err := combined.CheckCompletions(before); err == nil {
			t.Fatal("transfer hid a new completion")
		}
		if err := combined.CheckCompletions(project(t, d, nil, work, logged)); err != nil {
			t.Fatalf("transfer of an existing completion: %v", err)
		}
	})
	t.Run("repair corrections", func(t *testing.T) {
		repair := func(seq int64, id, prev string) Operation {
			action := AssemblyAction{Kind: AssemblyRepair, PartID: part.ID, ParentID: "wheel", Note: id, TaskIDs: []string{task.ID}}
			op := mergeTestOp(t, seq, id, serviceAt(7), "work", part, Effects{Actions: []AssemblyAction{action}})
			op.Supersedes = prev
			return op
		}
		original := repair(2, "original", "")
		old := project(t, d, nil, original)
		if err := old.CheckCompletions(before); err == nil {
			t.Fatal("allowed a repair to complete an imported one-off task again")
		}
		edit := repair(3, "edit", original.ID)
		if err := project(t, d, nil, original, edit, repair(4, "notes", edit.ID)).CheckCompletions(old); err != nil {
			t.Fatalf("editing an existing repair: %v", err)
		}
		cancel := serviceOp(t, 3, "cancel", part, 8, ServiceChange{}, original.ID)
		if err := project(t, d, nil, original, cancel).CheckCompletions(old); err != nil {
			t.Fatalf("cancelling an existing repair: %v", err)
		}
		if err := project(t, d, nil, original, cancel, repair(4, "replacement", "")).CheckCompletions(old); err == nil {
			t.Fatal("allowed unrelated work to take over a cancelled completion")
		}
	})
}
