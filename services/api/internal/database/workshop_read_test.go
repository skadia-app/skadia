package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopReadClarificationKeepsBothPositions(t *testing.T) {
	first, change := workshopViewDay(1, 1), workshopViewDay(2, 1)
	s := workshopViewFixture(t, []workshop.Change{
		{At: first, Moves: []workshop.Move{{PartID: "p", GearID: "a"}}},
		{At: change, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "chain"}}},
	}, []workshop.Assignment{workshopViewUse("a", "before", change.Add(-time.Nanosecond), 4000, 0), workshopViewUse("a", "after", change, 6000, 0)})
	u, err := s.usage(s.projection)
	if err != nil {
		t.Fatal(err)
	}
	x := s.selection(u, &WorkshopView{Now: workshopViewDay(3, 1)})
	for i, position := range []string{"chain", ""} {
		p := &WorkshopPage{}
		if err := x.readMounts(WorkshopRead{Offset: i, Limit: 1}, workshopGear("a"), p); err != nil {
			t.Fatal(err)
		}
		if p.Total != 2 || len(p.Mounts) != 1 || p.Mounts[0].Position != position || p.Mounts[0].Totals[workshop.DistanceM].Value != []float64{6000, 4000}[i] {
			t.Fatalf("page %d: %+v", i, p)
		}
	}
}

func TestWorkshopReadCostIssuesByCurrency(t *testing.T) {
	at := workshopViewDay(2, 1)
	ledger, err := workshop.BuildLedger(workshop.LedgerInput{Postings: []workshop.CostPosting{
		{ID: "first", Kind: workshop.CostPurchase, State: workshop.CostBooked, At: at, Storage: true, Amount: "40", Currency: "EUR"},
		{ID: "second", Kind: workshop.CostPurchase, State: workshop.CostBooked, At: at, Storage: true, Amount: "20", Currency: "USD"},
		{ID: "third", Kind: workshop.CostPurchase, State: workshop.CostUnknownPrice, At: at, Storage: true, Currency: "EUR"},
		{ID: "unknown-only", Kind: workshop.CostPurchase, State: workshop.CostUnknownPrice, At: at, Storage: true, Currency: "GBP"},
		{ID: "unknown", Kind: workshop.CostPurchase, State: workshop.CostBooked, Storage: true, Amount: "5", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bounded := range []bool{false, true} {
		q := workshop.CostQuery{}
		if bounded {
			q.Start, q.End = at, at.Add(time.Hour)
		}
		report, err := ledger.Costs(q, workshop.UsageIndex{})
		if err != nil {
			t.Fatal(err)
		}
		want := "45"
		if bounded {
			want = "40"
		}
		if len(report.Totals) != 2 || report.Totals[0].Amount != want || report.Totals[0].Complete || !report.Totals[1].Complete ||
			report.IncompleteCurrencies()["GBP"][workshop.CostIssueUnknownPrice] != 1 || report.IncompleteReasons("EUR")[workshop.CostIssueUnknownPrice] != 1 || len(report.IncompleteReasons("USD")) != 0 ||
			report.Totals[1].PerKm != nil || report.Totals[1].PerMovingHour != nil || (len(report.Undated) == 1) != bounded {
			t.Fatal(report)
		}
	}
}
