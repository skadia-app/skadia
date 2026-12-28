package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func costOp(t *testing.T, seq int64, id string, target Target, c CostChange, prior string) Operation {
	t.Helper()
	data, err := json.Marshal(map[string]CostChange{"cost": c})
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: id, RequestID: "request", Sequence: seq, Kind: "cost", Source: "manual", Target: target, Data: data, Version: 1, Supersedes: prior,
		At: time.Date(2026, 1, 1, int(seq), 0, 0, 0, time.UTC)}
	if c == (CostChange{}) && prior != "" {
		op.Kind = "cancel"
		op.Data = json.RawMessage("{}")
	}
	return op
}

func replayCosts(history []Operation, legacy []LegacyCost, zone string, services ServiceLedger, imported ...LegacyServiceEvent) (CostLedger, error) {
	j, err := openJournal(history)
	if err != nil {
		return CostLedger{}, err
	}
	return (&careReplay{}).buildCosts(j, legacy, zone, services, imported...)
}

func TestCostReplayServiceCancellation(t *testing.T) {
	part := Target{PartTarget, "tire"}
	event := serviceOp(t, 1, "service", part, 1, ServiceChange{Event: &ServiceWork{Description: "Fit"}}, "")
	cost := CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "a", Amount: "40", Currency: "EUR", ServiceID: event.ID, ReceiptIDs: []string{"invoice"}}
	first := costOp(t, 2, "first", part, CostChange{Posting: &cost}, "")
	cost.PayerGearID = "b"
	cost.ReceiptIDs = []string{"proof"}
	corrected := costOp(t, 3, "corrected", part, CostChange{Posting: &cost}, first.ID)
	ops := []Operation{event, first, corrected}
	replay := func(ops []Operation) (CostLedger, error) {
		services, err := replayServices(ops, LegacyServices{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return replayCosts(ops, nil, "UTC", services)
	}
	before, err := replay(ops)
	p := before.active["first"]
	if err != nil || p.PayerGearID != "a" || !p.At.Equal(corrected.At) || !slices.Equal(p.ReceiptIDs, []string{"invoice", "proof"}) || before.Operations["first"] != "corrected" {
		t.Fatalf("correction %+v %v", p, err)
	}
	if _, err := replay(append(ops, costOp(t, 4, "duplicate", part, CostChange{Posting: &cost}, ""))); err == nil {
		t.Fatal("billed twice")
	}
	ops = append(ops, serviceOp(t, 4, "remove", part, 4, ServiceChange{}, event.ID))
	if _, err := replay(ops); err == nil {
		t.Fatal("deleted billed service without a decision")
	}
	for _, action := range []CostCancellation{KeepCost, ReverseCost} {
		d := costOp(t, 5, "choice", part, CostChange{Decision: &CostDecision{PostingID: "first", Action: action}}, "")
		after, err := replay(append(ops, d))
		impacts := CostChanges(before, after)
		if err != nil || len(impacts) != 1 || len(after.Receipts()) != 2 || (impacts[0].After == nil) != (action == ReverseCost) || after.active["first"].ServiceID != "" {
			t.Fatalf("%s %+v %v", action, impacts, err)
		}
	}
}

func TestCostReplayLegacyAndRestore(t *testing.T) {
	ref := LegacyReference{Kind: legacyEvent, ID: "event"}
	part := Target{PartTarget, "chain"}
	imported := LegacyServiceEvent{ID: "event", PartID: part.ID, At: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ReceiptIDs: []string{"doc", "unpriced"}}
	events := ServiceLedger{Events: []ServiceEvent{{ID: "event", Target: part}}}
	costs := []LegacyCost{
		{Record: ref, PartID: part.ID, ServiceID: "event", Hundredths: 4000, Date: "2025-01-01"},
		{Record: LegacyReference{Kind: legacyDocument, ID: "doc"}, PartID: part.ID, ServiceID: "event", Hundredths: 4000, Currency: "EUR"},
		{Record: LegacyReference{Kind: "gear", ID: "a"}, GearID: "a", Hundredths: 100, Currency: "USD"},
	}
	if _, err := replayCosts(nil, nil, "UTC", ServiceLedger{}, imported); err == nil {
		t.Fatal("unpriced invoice lost on cancellation")
	}
	before, err := replayCosts(nil, costs, "Europe/Berlin", events, imported)
	report, reportErr := before.Costs(CostQuery{}, UsageIndex{})
	original := before.active[ref.JournalID()]
	if err != nil || reportErr != nil || len(report.Totals) != 1 || report.Totals[0].Amount != "1" || len(report.Issues) != 4 || original.At.Format(time.RFC3339) != "2024-12-31T23:00:00Z" {
		t.Fatalf("legacy %+v %+v %v %v", original, report, err, reportErr)
	}
	c := CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "a", Amount: "40", Currency: "EUR", LegacyServiceID: "event", Legacy: &ref, ReceiptIDs: []string{"receipt"}}}
	op := costOp(t, 1, "corrected", part, c, "")
	after, err := replayCosts([]Operation{op}, costs, "Europe/Berlin", events, imported)
	p := after.active[ref.JournalID()]
	if err != nil || len(p.ReceiptIDs) != 3 || p.Amount != "40" || len(CostChanges(before, after)) != 1 {
		t.Fatalf("reconciled %+v %v", p, err)
	}
	resolve := func(kind, id string) (string, error) { return kind + "-" + id, nil }
	if err := c.Remap(resolve); err != nil || c.Posting.LegacyServiceID != "gear_service_events-event" || c.Posting.Legacy.ID != c.Posting.LegacyServiceID || c.Posting.ReceiptIDs[0] != "gear_documents-receipt" || c.Posting.PayerGearID != "gear-a" {
		t.Fatalf("restore %+v %v", c, err)
	}
	d := CostChange{Duplicate: &CostDuplicate{CanonicalID: "stable", DuplicateID: "legacy:gear_components:p"}}
	if err := d.Remap(resolve); err != nil || d.Duplicate.CanonicalID != "stable" || d.Duplicate.DuplicateID != "legacy:gear_components:gear_components-p" {
		t.Fatalf("restore %+v %v", d, err)
	}
}

func TestCostReplaySplitReversalAndFunding(t *testing.T) {
	part := Target{PartTarget, "fill"}
	receipt := costOp(t, 1, "receipt", part, CostChange{Receipt: &CostReceipt{ID: "doc", Split: true, Amount: "60", Currency: "EUR"}}, "")
	entry := CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "a", Currency: "EUR", Amount: "20.01", ReceiptIDs: []string{"doc"}}
	first := costOp(t, 2, "first", part, CostChange{Posting: &entry}, "")
	entry.Amount = "39.99"
	second := costOp(t, 3, "second", part, CostChange{Posting: &entry}, "")
	ops := []Operation{receipt, first, second}
	before, err := replayCosts(ops, nil, "UTC", ServiceLedger{})
	report, _ := before.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(report.Totals) != 1 || report.Totals[0].Amount != "60" {
		t.Fatalf("split %+v %v", report, err)
	}
	entry.Amount = "39.98"
	if _, err := replayCosts(append(ops, costOp(t, 4, "bad", part, CostChange{Posting: &entry}, "second")), nil, "UTC", ServiceLedger{}); err == nil {
		t.Fatal("invalid split accepted")
	}
	ops = append(ops, costOp(t, 4, "remove", part, CostChange{}, "second"))
	stock := costOp(t, 5, "stock", Target{GearTarget, "bottle"}, CostChange{Posting: &CostEntry{Kind: CostPurchase, State: CostBooked, Amount: "15", Currency: "EUR", Storage: true}}, "")
	after, err := replayCosts(append(ops, stock), nil, "UTC", ServiceLedger{})
	report, _ = after.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(report.Totals) != 1 || report.Totals[0].Amount != "35.01" || len(after.Receipts()) != 1 {
		t.Fatalf("reversed %+v %v", report, err)
	}
	if err := after.ValidateWork(part.ID, "bottle", "stock", []string{"first"}, stock.At); err != nil {
		t.Fatal(err)
	}
	if after.ValidateWork(part.ID, "bottle", "stock", nil, first.At) == nil || after.ValidateWork(part.ID, "other", "stock", nil, stock.At) == nil || after.ValidateWork(part.ID, "bottle", "stock", []string{"second"}, stock.At) == nil {
		t.Fatal("unrelated reference accepted")
	}
}
