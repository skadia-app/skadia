package database

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopCostDocuments(t *testing.T) {
	ctx := t.Context()
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Bike")
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	req, id := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO workshop_requests(user_id,id,operation_count) VALUES($1,$2,3)`, owner, req)
	docs := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for _, doc := range docs {
		exec(`INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes)
  VALUES($1,$2,$3,'invoice','example.pdf','application/pdf',123)`, doc, owner, gear)
	}
	data, err := json.Marshal(map[string]workshop.CostChange{"cost": {Posting: &workshop.CostEntry{Kind: workshop.CostPurchase, State: workshop.CostBooked,
		PayerGearID: gear, Amount: "40", Currency: "EUR", ReceiptIDs: docs[:1]}}})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(map[string]any{"legacy": map[string]any{"evidence": map[string]any{
		"costs":    []workshop.LegacyCost{{Record: workshop.LegacyReference{Kind: "gear_documents", ID: docs[1]}}},
		"services": workshop.LegacyServices{Events: []workshop.LegacyServiceEvent{{ReceiptIDs: docs[2:3]}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ops := []workshop.Operation{
		{ID: uuid.NewString(), RequestID: req, At: time.Now(), Sequence: 1, Kind: "takeover", Version: 1, Source: "legacy", Target: workshop.Target{Kind: "account", ID: owner}, Data: legacy},
		{ID: id, RequestID: req, At: time.Now(), Sequence: 2, Kind: "cost", Version: 1, Source: "manual", Target: workshopGear(gear), Data: data},
		{ID: uuid.NewString(), RequestID: req, At: time.Now(), Sequence: 3, Kind: "cancel", Version: 1, Source: "manual", Target: workshopGear(gear), Supersedes: id, Data: json.RawMessage("{}")},
	}
	if err := validateWorkshopCostDocuments(ctx, tx, owner, nil, ops); err != nil {
		t.Fatal(err)
	}
	if err := validateWorkshopCostDocuments(ctx, tx, other, nil, ops); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign receipt %v", err)
	}
	// Once the journal refers to a receipt, later changes may keep referring
	// to it after it was deleted; a receipt new to the journal must exist.
	exec(`DELETE FROM gear_documents WHERE id=$1`, docs[0])
	if err := validateWorkshopCostDocuments(ctx, tx, owner, ops[1:2], ops[1:2]); err != nil {
		t.Fatalf("deleted known receipt: %v", err)
	}
	if err := validateWorkshopCostDocuments(ctx, tx, owner, nil, ops[1:2]); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("deleted new receipt: %v", err)
	}
}

func TestWorkshopCostView(t *testing.T) {
	gear, part := workshopGear("bike"), workshopPart("chain")
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	statuses := []workshop.StatusChange{
		{Target: part, State: workshop.StatusNew, At: at.Add(-time.Hour)},
		{Target: part, State: workshop.StatusRetired, At: at.Add(2 * time.Hour)},
		{Target: part, State: workshop.StatusStored, At: at.Add(3 * time.Hour)},
	}
	timeline := workshop.Timeline{Effective: []workshop.Span{{PartID: part.ID, GearID: gear.ID, Start: at, End: at.Add(time.Hour)}}}
	life, err := workshop.BuildLifecycle(timeline, statuses)
	if err != nil {
		t.Fatal(err)
	}
	item := WorkshopItem{Target: part, Name: "Spare chain", TypeKey: "chain", Review: "none"}
	s := workshopSnapshot{items: []WorkshopItem{item}, byTarget: map[workshop.Target]WorkshopItem{part: item, gear: {Target: gear, Name: "Road bike"}}, projection: workshop.Projection{Statuses: statuses, Lifecycle: life, Timeline: timeline}}
	ledger, err := workshop.BuildLedger(workshop.LedgerInput{Postings: []workshop.CostPosting{
		{ID: "stock", Kind: workshop.CostPurchase, State: workshop.CostBooked, Target: part, Storage: true, At: at, Amount: "15", Currency: "EUR"},
		{ID: "labor", Kind: workshop.CostService, State: workshop.CostBooked, Target: part, PayerGearID: gear.ID, At: at, Amount: "4", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	q := WorkshopQuery{Gear: gear.ID, View: "compare", From: "2026-01-01", Through: "2026-01-01", SecondFrom: "2026-01-02", SecondThrough: "2026-01-02"}
	v := WorkshopView{Zone: "UTC", Now: at.Add(4 * time.Hour)}
	if err := v.dates(q); err != nil {
		t.Fatal(err)
	}
	v.AsOf = at.Add(2 * time.Hour)
	view, err := s.costView(q, v, workshopUsage{}, workshop.CostLedger{Ledger: ledger})
	if err != nil || len(view.Periods) != 2 || len(view.Periods[1].Costs.Totals) != 0 || len(view.RelatedPurchases) != 1 || view.Totals[0].Amount != "4" || len(view.Lifetimes.Averages) != 1 {
		t.Fatalf("view %+v: %v", view, err)
	}
	// The stored part is no item of the gear's view, yet its purchase names it.
	if want := map[string]string{part.ID: "Spare chain", gear.ID: "Road bike"}; !maps.Equal(view.Names, want) {
		t.Fatalf("names %v, want %v", view.Names, want)
	}
	// A compared part is named without any booking, too.
	bare, err := s.costView(q, v, workshopUsage{}, workshop.CostLedger{})
	if err != nil || !maps.Equal(bare.Names, view.Names) {
		t.Fatalf("names without bookings %v: %v", bare.Names, err)
	}
	v.AsOf = v.Now
	view, err = s.costView(q, v, workshopUsage{}, workshop.CostLedger{Ledger: ledger})
	if err != nil || len(view.Lifetimes.Averages) != 0 {
		t.Fatalf("reactivated %+v: %v", view, err)
	}
	var summary model.GearCostSummary
	report := workshop.CostReport{Totals: []workshop.CurrencyCost{{Amount: "4", Currency: "EUR", PerMovingHour: new("2")}}}
	if err := applyWorkshopCostSummary(&summary, report); err != nil || summary.CostPerHour == nil || *summary.CostPerHour != 2 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
	report.Totals = append(report.Totals, workshop.CurrencyCost{Amount: "10", Currency: "USD"})
	if !errors.Is(applyWorkshopCostSummary(&summary, report), ErrWorkshopMixedCurrencies) {
		t.Fatal("merged currencies")
	}
}

func TestGearCostSummaryKeepsCurrenciesApartBeforeTakeover(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	f.exec(t, `UPDATE gear SET purchase_price=NULL,currency='EUR' WHERE id=$1`, f.gear)
	f.exec(t, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,document_amount,document_currency)
 VALUES($1,$2,'receipt','bill.pdf','application/pdf',1,20,'CHF')`, f.owner, f.gear)
	costs, err := db.WorkshopGearCostSummary(ctx, f.owner, f.gear)
	if err != nil || costs.TotalCost != 20 || costs.Currency != "CHF" {
		t.Fatalf("one currency: %+v, %v", costs, err)
	}
	f.exec(t, `UPDATE gear SET purchase_price=100 WHERE id=$1`, f.gear)
	if _, err := db.WorkshopGearCostSummary(ctx, f.owner, f.gear); !errors.Is(err, ErrWorkshopMixedCurrencies) {
		t.Fatalf("two currencies: %v", err)
	}
}
