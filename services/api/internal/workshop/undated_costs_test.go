package workshop

import (
	"testing"
	"time"
)

// A bounded report places no undated charge in its period: it is listed
// apart for review and an unknown price there leaves the total complete.
func TestCostPeriodListsUndatedChargesApart(t *testing.T) {
	gear := Target{GearTarget, "g"}
	march := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	l, err := BuildLedger(LedgerInput{Postings: []CostPosting{
		{ID: "dated", Kind: CostService, State: CostBooked, Target: gear, PayerGearID: "g", At: march, Amount: "40", Currency: "EUR"},
		{ID: "unpriced", Kind: CostService, State: CostUnknownPrice, Target: gear, PayerGearID: "g", Currency: "EUR"},
		{ID: "ambiguous", Kind: CostService, State: CostAmbiguous, Target: gear, PayerGearID: "g", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := l.Costs(CostQuery{Target: gear, Start: march, End: march.AddDate(0, 1, 0)}, NewUsageIndex(nil, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Totals) != 1 || rep.Totals[0].Amount != "40" || !rep.Totals[0].Complete {
		t.Fatalf("totals %+v", rep.Totals)
	}
	if len(rep.Postings) != 1 || rep.Postings[0].ID != "dated" || len(rep.Undated) != 2 {
		t.Fatalf("postings %+v undated %+v", rep.Postings, rep.Undated)
	}
	for _, issue := range rep.Issues {
		if issue.Code != CostIssueUnknownDate {
			t.Fatalf("issues %+v", rep.Issues)
		}
	}
	// Without bounds the same charges count as before.
	all, err := l.Costs(CostQuery{Target: gear}, NewUsageIndex(nil, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Postings) != 3 || len(all.Undated) != 0 || len(all.Totals) != 1 || all.Totals[0].Complete {
		t.Fatalf("unbounded %+v", all)
	}
}

// The costs of a lifetime run to the comparison date and include the
// undated purchase of the part, which an average then counts.
func TestLifetimeCostsIncludeUndatedPurchase(t *testing.T) {
	part := Target{PartTarget, "chain"}
	asOf := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	l, err := BuildLedger(LedgerInput{Postings: []CostPosting{
		{ID: "buy", Kind: CostPurchase, State: CostBooked, Target: part, Storage: true, Amount: "50", Currency: "EUR"},
		{ID: "later", Kind: CostService, State: CostBooked, Target: part, Storage: true, At: asOf.Add(time.Hour), Amount: "9", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	mounted := Timeline{Effective: []Span{{PartID: "chain", GearID: "bike", Start: asOf.AddDate(0, -2, 0), End: asOf.Add(-time.Hour)}}}
	cmp, err := l.CompareLifetimes([]LifetimePart{{PartID: "chain", TypeID: "bike.chain", Status: LifetimeRetired, End: asOf.Add(-time.Hour), HistoryComplete: true}}, asOf, mounted, NewUsageIndex(nil, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	costs := cmp.Rows[0].Costs
	if len(costs.Totals) != 1 || costs.Totals[0].Amount != "50" || !costs.Totals[0].Complete || len(costs.Postings) != 1 {
		t.Fatalf("lifetime costs %+v", costs)
	}
	if len(cmp.Averages) != 1 || len(cmp.Averages[0].Costs) != 1 || cmp.Averages[0].Costs[0].Amount != "50" {
		t.Fatalf("averages %+v", cmp.Averages)
	}
}
