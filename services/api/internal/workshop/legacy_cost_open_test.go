package workshop

import "testing"

// A cost review point of the takeover ends once the booking it names got
// what was missing: a date, a currency, or a booking that classifies the
// receipt. Until then, and for points of other causes, it stays open.
func TestLegacyCostOpenEndsWithTheMissingFact(t *testing.T) {
	part := Target{PartTarget, "cassette"}
	undated := LegacyReference{Kind: "gear_components", ID: "cassette"}
	unpriced := LegacyReference{Kind: "gear_components", ID: "pads"}
	receipt := LegacyReference{Kind: legacyDocument, ID: "doc"}
	costs := []LegacyCost{
		{Record: undated, GearID: "bike", PartID: part.ID, Hundredths: 13900, Currency: "EUR"},
		{Record: unpriced, GearID: "bike", PartID: "pads", Hundredths: 1950, Date: "2025-03-01"},
		{Record: receipt, GearID: "bike", Hundredths: 8900, Currency: "EUR"},
	}
	points := []LegacyConflict{
		{Target: part, Record: undated, Code: "cost_date"},
		{Target: Target{PartTarget, "pads"}, Record: unpriced, Code: "cost_currency"},
		{Target: Target{GearTarget, "bike"}, Record: receipt, Code: "cost_review"},
	}
	before, err := replayCosts(nil, costs, "UTC", ServiceLedger{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range points {
		if !before.LegacyCostOpen(c) {
			t.Fatalf("%s closed before any correction", c.Code)
		}
	}
	other := LegacyConflict{Target: Target{GearTarget, "bike"}, Record: LegacyReference{Kind: "gear", ID: "bike"}, Code: "positions_unresolved"}
	if !before.LegacyCostOpen(other) {
		t.Fatal("a point of another cause was closed")
	}

	dated := costOp(t, 1, "dated", part, CostChange{Posting: &CostEntry{Kind: CostPurchase, State: CostBooked, PayerGearID: "bike", Amount: "139", Currency: "EUR", Legacy: &undated}}, "")
	priced := costOp(t, 2, "priced", Target{PartTarget, "pads"}, CostChange{Posting: &CostEntry{Kind: CostPurchase, State: CostBooked, PayerGearID: "bike", Amount: "19.5", Currency: "EUR", Legacy: &unpriced}}, "")
	linked := costOp(t, 3, "linked", Target{GearTarget, "bike"}, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, PayerGearID: "bike", Amount: "89", Currency: "EUR", ReceiptIDs: []string{"doc"}}}, "")
	after, err := replayCosts([]Operation{dated, priced, linked}, costs, "UTC", ServiceLedger{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range points {
		if after.LegacyCostOpen(c) {
			t.Fatalf("%s still open after its correction", c.Code)
		}
	}
	if !after.LegacyCostOpen(other) {
		t.Fatal("a point of another cause was closed")
	}
}
