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
	return buildCosts(j, legacy, zone, services, imported...)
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
