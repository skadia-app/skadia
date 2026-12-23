package workshop

import (
	"slices"
	"testing"
	"time"
)

func TestCostConversionPreservesPayerProofAndPrecision(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "part"}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	events := []ConversionEvent{
		{Record: LegacyReference{Kind: "operation", ID: "first"}, Target: source, Kind: "service", At: at},
		{Record: LegacyReference{Kind: "operation", ID: "second"}, Target: target, Kind: "service", At: at},
	}
	services := ServiceLedger{Events: []ServiceEvent{{ID: "first", Target: source, At: at}, {ID: "second", Target: target, At: at}}}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "link", PartID: "part", ConfirmIdentity: true,
		EventChoices: []ConversionChoice{{Source: events[0].Record, Target: events[1].Record, Decision: "same"}}}
	makeLedger := func(payer, amount string) CostLedger {
		t.Helper()
		a := CostEntry{Kind: CostService, State: CostBooked, PayerGearID: source.ID, ServiceID: "first", Amount: "40.000000000000000001", Currency: "EUR", ReceiptIDs: []string{"one"}}
		b := a
		b.PayerGearID, b.Amount, b.ReceiptIDs, b.ServiceID = payer, amount, []string{"two"}, "second"
		history := []Operation{costOp(t, 1, "a", source, CostChange{Posting: &a}, ""), costOp(t, 2, "b", target, CostChange{Posting: &b}, "")}
		l, err := replayCosts(history, nil, "UTC", services)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, bad := range []CostLedger{makeLedger("other", "40.000000000000000001"), makeLedger("old", "40")} {
		if _, issues := v.MergeEvents(bad.ConversionEvents(events)); len(issues) != 1 || issues[0].Code != "conversionCostConflict" {
			t.Fatalf("expected explicit conflict %+v", issues)
		}
	}
	l := makeLedger("old", "40.000000000000000001")
	resolved, issues := v.MergeEvents(l.ConversionEvents(events))
	if len(issues) != 0 || len(resolved) != 1 {
		t.Fatalf("resolution %+v %+v", issues, resolved)
	}
	after, err := l.applyTransfer(v.transfer(), resolved)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []Target{{}, source, target} {
		report, err := after.Costs(CostQuery{Target: subject}, UsageIndex{})
		if err != nil || len(report.Totals) != 1 || report.Totals[0].Amount != "40.000000000000000001" || len(report.Postings) != 1 ||
			!slices.Equal(report.Postings[0].ReceiptIDs, []string{"one", "two"}) || !slices.Equal(report.Postings[0].SourceIDs, []string{"a", "b"}) ||
			report.Postings[0].ServiceID != "second" || report.Postings[0].PayerGearID != "old" {
			t.Fatalf("merged report %+v %v", report, err)
		}
	}
	if len(l.active) != 2 || l.active["a"].Target != source || events[0].Amount != "" {
		t.Fatal("modified original evidence")
	}
}

func TestCostConversionPurchaseAndUnbilledService(t *testing.T) {
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "part"}
	events := []ConversionEvent{
		{Record: LegacyReference{Kind: "operation", ID: "first"}, Target: source, Kind: "service"},
		{Record: LegacyReference{Kind: "operation", ID: "second"}, Target: target, Kind: "service"}}
	services := ServiceLedger{Events: []ServiceEvent{{ID: "first", Target: source}, {ID: "second", Target: target}}}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "chain", Action: "link", PartID: "part", ConfirmIdentity: true,
		EventChoices: []ConversionChoice{{Source: events[0].Record, Target: events[1].Record, Decision: "same"}}}
	legacy := []LegacyCost{{Record: LegacyReference{Kind: "gear", ID: "old"}, GearID: "old", Hundredths: 5000, Currency: "EUR"}}
	cost := CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "bike", ServiceID: "first", Amount: "4", Currency: "EUR", ReceiptIDs: []string{"invoice"}}
	l, err := replayCosts([]Operation{costOp(t, 1, "charge", source, CostChange{Posting: &cost}, "")}, legacy, "UTC", services)
	if err != nil {
		t.Fatal(err)
	}
	resolved, issues := v.MergeEvents(l.ConversionEvents(events))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	after, err := l.applyTransfer(v.transfer(), resolved)
	if err != nil || after.active["charge"].ServiceID != "second" || after.active["charge"].PayerGearID != "bike" || after.active["legacy:gear:old"].PayerGearID != "old" || after.active["legacy:gear:old"].Target != target {
		t.Fatalf("lost payment %+v %v", after.active, err)
	}
	if _, err := l.applyTransfer(v.transfer(), nil); err == nil {
		t.Fatal("lost all postings")
	}
}
