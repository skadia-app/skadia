package workshop

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func conversionOp(t *testing.T, seq int64, hour int, v Conversion) Operation {
	t.Helper()
	op := mergeTestOp(t, seq, "conversion", serviceAt(hour), "conversion", Target{GearTarget, v.SourceGearID}, Effects{Conversion: &v})
	op.RequestID = "convert"
	return op
}

func TestServiceConversionLegacyProofAndRunningCounters(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "chain"}
	imported := LegacyServices{Zone: "UTC", Intervals: []LegacyServiceInterval{{ID: "interval", PartID: target.ID, Name: "Inspect", Metric: Uses, Limit: 3, Recurring: new(true)}},
		Events: []LegacyServiceEvent{{ID: "event", PartID: target.ID, IntervalID: "interval", At: serviceAt(3), ReceiptIDs: []string{"doc"}}}}
	ref := LegacyReference{Kind: legacyEvent, ID: "event"}
	legacyCosts := []LegacyCost{{Record: ref, PartID: target.ID, ServiceID: "event", Hundredths: 4000, Date: "2026-01-01"},
		{Record: LegacyReference{Kind: "gear_documents", ID: "doc"}, PartID: target.ID, ServiceID: "event", Hundredths: 4000, Currency: "EUR"}}
	task := TaskDefinition{Name: "Inspect", Key: "inspect", Start: serviceAt(0), Zone: "UTC", Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 1}}}
	history := []Operation{
		serviceOp(t, 1, "task", source, 1, ServiceChange{Task: &task}, ""),
		serviceOp(t, 2, "old-event", source, 3, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}, Notes: "old"}}, ""),
		serviceOp(t, 3, "updated", target, 3, ServiceChange{Legacy: &ref, Event: &ServiceWork{TaskIDs: []string{"legacy:interval"}, Notes: "updated"}}, ""),
		costOp(t, 4, "old-cost", source, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "bike", ServiceID: "old-event", Amount: "40", Currency: "EUR", ReceiptIDs: []string{"other"}}}, ""),
		costOp(t, 5, "payment", target, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "bike", LegacyServiceID: "event", Legacy: &ref, Amount: "40", Currency: "EUR"}}, ""),
	}
	l := serviceLedgerFor(t, history, imported)
	costs, err := replayCosts(history, legacyCosts, "UTC", l, imported.Events...)
	if err != nil {
		t.Fatal(err)
	}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "link", PartID: "chain", ConfirmIdentity: true}
	facts := l.ConversionEvents(costs)
	_, issues := v.MergeEvents(facts)
	if len(issues) != 1 || issues[0].Target.Record != ref || issues[0].Source.Record.ID != "old-event" || issues[0].Target.Amount != "40" {
		t.Fatalf("evidence %+v %+v", facts, issues)
	}
	if _, _, err := l.applyTransfer(v.transfer(), costs); err == nil {
		t.Fatal("missing confirmation")
	}
	v.EventChoices = []ConversionChoice{{Source: issues[0].Source.Record, Target: ref, Decision: "same"}}
	after, ledger, err := l.applyTransfer(v.transfer(), costs)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Events) != 1 || after.Aliases["old-event"] != "event" || after.Events[0].OperationID != "updated" ||
		!slices.Equal(after.Events[0].TaskIDs, []string{"legacy:interval", "task"}) || after.Events[0].Notes != "updated\nold" {
		t.Fatalf("service %+v", after)
	}
	report, err := ledger.Costs(CostQuery{Target: target}, UsageIndex{})
	if err != nil || len(report.Totals) != 1 || report.Totals[0].Amount != "40" || !slices.Equal(report.Postings[0].ReceiptIDs, []string{"doc", "other"}) || report.Postings[0].ServiceID != "event" {
		t.Fatalf("cost %+v %v", report, err)
	}
	uses, err := ResolveUsage([]Assignment{{GearID: "bike", ActivityID: "ride", StartedAt: serviceAt(4)}}, []Span{{GearID: "bike", PartID: "chain", Start: serviceAt(1)}})
	if err != nil {
		t.Fatal(err)
	}
	evaluated := serviceViewFor(t, after, Projection{Zone: "UTC"}, NewUsageIndex(uses, time.UTC)).ForTarget(target)
	if len(evaluated.Tasks) != 2 {
		t.Fatalf("task loss %+v", evaluated)
	}
	for _, a := range evaluated.Tasks {
		if a.LastServiceID != "event" || a.Conditions[0].Value != 1 || (a.State == Due) != (a.ID == "task") {
			t.Fatalf("counter %+v", a)
		}
	}
	if len(l.Events) != 2 || l.Events[0].Target != source || len(l.Events[1].TaskIDs) != 1 || len(costs.active) != 2 {
		t.Fatal("mutated previous ledger")
	}
	v.EventChoices[0].Decision = "separate"
	separate, charges, err := l.applyTransfer(v.transfer(), costs)
	if err != nil || len(separate.Events) != 2 || len(charges.active) != 2 {
		t.Fatalf("separate: %+v %v", separate, err)
	}
}

func TestServiceConversionMeasurementOrderingAndConflicts(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "chain"}
	d := SeriesDefinition{Key: "wear", Name: "Wear", Unit: "%", Direction: Increasing, Limit: new(.5)}
	task := TaskDefinition{Name: "Inspect", Key: "inspect", Start: serviceAt(0), Zone: "UTC", Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 1}}}
	ops := []Operation{
		serviceOp(t, 1, "a", source, 1, ServiceChange{Series: &d}, ""),
		serviceOp(t, 2, "b", target, 1, ServiceChange{Series: &d}, ""),
		serviceOp(t, 3, "p1", source, 3, ServiceChange{Point: &ReadingValue{SeriesID: "a", Value: new(.6)}}, ""),
		serviceOp(t, 4, "p2", target, 3, ServiceChange{Point: &ReadingValue{SeriesID: "b", Value: new(.6)}}, ""),
		serviceOp(t, 5, "a-task", source, 1, ServiceChange{Task: &task}, ""),
		serviceOp(t, 6, "b-task", target, 1, ServiceChange{Task: &task}, ""),
		serviceOp(t, 7, "work", source, 4, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"a-task"}}}, ""),
	}
	l := serviceLedgerFor(t, ops, LegacyServices{})
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "link", PartID: "chain", ConfirmIdentity: true,
		EventChoices: []ConversionChoice{{Source: LegacyReference{Kind: "operation", ID: "p1"}, Target: LegacyReference{Kind: "operation", ID: "p2"}, Decision: "same"}}}
	result, _, err := l.applyTransfer(v.transfer(), CostLedger{})
	if err != nil || len(result.Tasks) != 1 || len(result.Points) != 1 || len(result.Series) != 1 || result.Events[0].TaskIDs[0] != "b-task" || result.Aliases["p1"] != "p2" || result.Aliases["a"] != "b" {
		t.Fatalf("projection %+v %v", result, err)
	}
	view := serviceViewFor(t, result, Projection{Zone: "UTC"}, UsageIndex{}).ForTarget(target)
	if len(view.Measurements) != 1 || !view.Measurements[0].Warning || view.Measurements[0].Latest.ID != "p2" || view.Tasks[0].LastServiceID != "work" {
		t.Fatalf("evaluation %+v", view)
	}
	if l.Events[0].TaskIDs[0] != "a-task" || l.Points[0].SeriesID != "a" {
		t.Fatal("mutated source")
	}
	reordered := serviceLedgerFor(t, ops, LegacyServices{})
	for i := range reordered.Tasks {
		reordered.Tasks[i].Conditions = append(reordered.Tasks[i].Conditions, MaintenanceCondition{Metric: DistanceM, Limit: 500})
	}
	slices.Reverse(reordered.Tasks[1].Conditions)
	if merged, _, err := reordered.applyTransfer(v.transfer(), CostLedger{}); err != nil || len(merged.Tasks) != 1 {
		t.Fatalf("reordered limits: %+v %v", merged.Tasks, err)
	}
	for _, edit := range []func(*ServiceLedger){
		func(x *ServiceLedger) { x.Points[1].Value = .4 },
		func(x *ServiceLedger) { x.Series[1].Unit = "mm" },
		func(x *ServiceLedger) { x.Series[1].Limit = new(.7) },
		func(x *ServiceLedger) { x.Tasks[1].WarningPercent = new(80.) },
	} {
		invalid := serviceLedgerFor(t, ops, LegacyServices{})
		edit(&invalid)
		if same, _, err := invalid.applyTransfer(v.transfer(), CostLedger{}); err == nil || !reflect.DeepEqual(same, invalid) {
			t.Fatalf("conflict accepted or changed source %+v", same)
		}
	}
	v.EventChoices[0].Decision = "separate"
	l.Points[1].Value = .4
	result, _, err = l.applyTransfer(v.transfer(), CostLedger{})
	if err != nil || len(result.Points) != 2 {
		t.Fatalf("separate %+v %v", result, err)
	}
	view = serviceViewFor(t, result, Projection{Zone: "UTC"}, UsageIndex{}).ForTarget(target)
	if view.Measurements[0].Warning || view.Measurements[0].Latest.ID != "p2" {
		t.Fatalf("order %+v", view)
	}
}

func TestServiceConversionFollowupReferences(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "chain"}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "convert", PartID: "chain"}
	ops := []Operation{
		serviceOp(t, 1, "a", source, 1, ServiceChange{Series: &SeriesDefinition{Key: "wear", Name: "Wear", Unit: "%", Direction: Increasing, Limit: new(.5)}}, ""),
		serviceOp(t, 2, "task", source, 1, ServiceChange{Task: &TaskDefinition{Name: "Inspect", Key: "inspect", Start: serviceAt(0), Zone: "UTC", Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 1}}}}, ""),
		serviceOp(t, 3, "old-event", source, 2, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}}}, ""),
		serviceOp(t, 4, "new-event", target, 30, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}}}, ""),
		serviceOp(t, 5, "p", target, 31, ServiceChange{Point: &ReadingValue{SeriesID: "a", Value: new(.6)}}, ""),
		costOp(t, 6, "late", target, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "bike", ServiceID: "old-event", Amount: "5", Currency: "EUR"}}, ""),
	}
	if _, err := replayServices(ops, LegacyServices{}, time.Time{}); err == nil {
		t.Fatal("unconfirmed assignment")
	}
	l, err := replayServices(ops, LegacyServices{}, time.Time{}, v.transfer())
	if err != nil {
		t.Fatal(err)
	}
	costs, err := replayCosts(ops, nil, "UTC", l)
	if err != nil {
		t.Fatal(err)
	}
	after, ledger, err := l.applyTransfer(v.transfer(), costs)
	if err != nil {
		t.Fatal(err)
	}
	view, err := after.Evaluate(Projection{Zone: "UTC"}, UsageIndex{}, serviceAt(32))
	if err != nil || len(view.Tasks) != 1 || view.Tasks[0].LastServiceID != "new-event" || !view.Measurements[0].Warning || ledger.active["late"].Target != target {
		t.Fatalf("followup %+v %v", view, err)
	}
	v.PartID = "unrelated"
	if _, err := replayServices(ops, LegacyServices{}, time.Time{}, v.transfer()); err == nil {
		t.Fatal("unrelated conversion")
	}
}

func TestServiceConversionOnlyPairsEventsAtConfirmation(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "chain"}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "convert", PartID: "chain"}
	work := ServiceChange{Event: &ServiceWork{Notes: "check"}}
	ops := []Operation{
		serviceOp(t, 1, "before", source, 2, work, ""),
		conversionOp(t, 2, 3, v),
		serviceOp(t, 3, "after", target, 4, work, ""),
		serviceOp(t, 4, "correction", target, 5, work, "after"),
	}
	ops[2].RequestID = "later"
	ops[3].RequestID = "fix"
	project := func() (ServiceLedger, error) {
		l, err := replayServices(ops, LegacyServices{}, time.Time{}, v.transfer())
		if err != nil {
			t.Fatal(err)
		}
		result, _, err := l.applyTransfer(v.transfer(), CostLedger{})
		return result, err
	}
	if result, err := project(); err != nil || len(result.Events) != 2 || result.Events[1].ID != "after" {
		t.Fatalf("new same-day service %+v %v", result, err)
	}
	// Confirmed without a decision on a pair it contains, the conversion is
	// rejected when it is written; a later correction is not.
	ops[2].RequestID = "convert"
	all := ops
	ops = all[:3]
	if _, err := project(); err == nil {
		t.Fatal("confirmed an undecided pair")
	}
	ops = all
	v.EventChoices = []ConversionChoice{{Source: LegacyReference{Kind: "operation", ID: "before"}, Target: LegacyReference{Kind: "operation", ID: "after"}, Decision: "separate"}}
	if result, err := project(); err != nil || len(result.Events) != 2 {
		t.Fatalf("separate pair %+v %v", result, err)
	}
}
