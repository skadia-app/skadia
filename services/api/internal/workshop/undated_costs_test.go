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
