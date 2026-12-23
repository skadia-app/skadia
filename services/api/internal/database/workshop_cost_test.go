package database

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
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

// A receipt the bookings refer to can be deleted. The bookings keep their
// amounts, the cost view marks the receipt as deleted and later corrections
// may still name it.
func TestWorkshopReceiptDeletionKeepsBooking(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	doc, err := db.InsertGearDocument(ctx, &model.GearDocument{UserID: f.owner, GearID: &f.gear, DocType: "receipt", OriginalFilename: "bill.pdf", ContentType: "application/pdf", FileSizeBytes: 42})
	if err != nil {
		t.Fatal(err)
	}
	var previewTitles map[string]string
	commit := func(supersedes, amount, receipt string) (WorkshopResult, error) {
		t.Helper()
		view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{})
		if err != nil {
			t.Fatal(err)
		}
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{{
			Kind: "cost", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: "gear", ID: f.gear}, Supersedes: supersedes,
			Data: json.RawMessage(`{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"` + amount + `","currency":"EUR","payerGearId":"` + f.gear + `","receiptIds":["` + receipt + `"]}}}`),
		}}}
		preview, err := db.PreviewWorkshop(ctx, f.owner, r)
		if err != nil {
			return WorkshopResult{}, err
		}
		previewTitles = preview.ReceiptTitles
		r.Digest = preview.Digest
		return db.CommitWorkshop(ctx, f.owner, r)
	}
	booked, err := commit("", "45", doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	history := func() []WorkshopCostReceipt {
		t.Helper()
		v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Gear: f.gear, Section: "operations"})
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		return v.Receipts
	}
	// Receipts are named by their file while the document exists.
	if len(previewTitles) != 1 || previewTitles[doc.ID] != "bill.pdf" {
		t.Fatalf("preview receipt titles: %+v", previewTitles)
	}
	if r := history(); !slices.Equal(r, []WorkshopCostReceipt{{ID: doc.ID, Title: "bill.pdf"}}) {
		t.Fatalf("history receipts before deletion: %+v", r)
	}
	if _, err := db.DeleteGearDocument(ctx, doc.ID, f.owner); err != nil {
		t.Fatalf("delete linked receipt: %v", err)
	}
	if r := history(); !slices.Equal(r, []WorkshopCostReceipt{{ID: doc.ID, Deleted: true}}) {
		t.Fatalf("history receipts after deletion: %+v", r)
	}
	costs := func() *WorkshopCostView {
		t.Helper()
		v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "costs", Gear: f.gear})
		if err != nil || v.Costs == nil {
			t.Fatalf("costs: %v", err)
		}
		return v.Costs
	}
	v := costs()
	if len(v.Totals) != 1 || v.Totals[0].Amount != "45" ||
		!slices.ContainsFunc(v.Receipts, func(r WorkshopCostReceipt) bool { return r.ID == doc.ID && r.Deleted }) {
		t.Fatalf("after deletion: %+v %+v", v.Totals, v.Receipts)
	}
	if _, err := commit(booked.OperationIDs[0], "50", doc.ID); err != nil {
		t.Fatalf("correct a booking of a deleted receipt: %v", err)
	}
	if v = costs(); len(v.Totals) != 1 || v.Totals[0].Amount != "50" {
		t.Fatalf("after correction: %+v", v.Totals)
	}
	// A receipt the journal has never named must exist.
	if _, err := commit("", "5", uuid.NewString()); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("unknown receipt: %v", err)
	}
}

// A preview names a part it creates in the costs booked with it.
func TestWorkshopPreviewNamesCostTargets(t *testing.T) {
	f := newTakeoverFixture(t, mapLayerTestDB(t))
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	view, err := f.db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	at, part := time.Now().UTC().Add(-time.Minute), WorkshopRef{Kind: "part", LocalRef: "p"}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
		{Kind: "create", At: at, Target: part, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Spare chain"}}`)},
		{Kind: "cost", At: at, Order: 1, Target: part, Data: json.RawMessage(`{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"30","currency":"EUR","payerGearId":"` + f.gear + `"}}}`)},
	}}
	preview, err := f.db.PreviewWorkshop(t.Context(), f.owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Names[preview.References["p"].ID].Name != "Spare chain" || preview.Names[f.gear].Name == "" {
		t.Fatalf("names %v", preview.Names)
	}
	// Names are read after the digest, so the commit accepts the preview.
	r.Digest = preview.Digest
	if _, err := f.db.CommitWorkshop(t.Context(), f.owner, r); err != nil {
		t.Fatal(err)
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

// The gear's cost view names every part its postings refer to, including
// a part bought for the gear that is still in stock.
func TestWorkshopCostViewListsPostedParts(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	var spare string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,type_key,status)
 VALUES($1,$2,'Spare tyre','bike.tire','bike.tire','stored') RETURNING id`, f.owner, f.gear).Scan(&spare); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{{
		Kind: "cost", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: "part", ID: spare},
		Data: json.RawMessage(`{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"45","currency":"EUR","payerGearId":"` + f.gear + `"}}}`),
	}}}
	preview, err := db.PreviewWorkshop(ctx, f.owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, r); err != nil {
		t.Fatalf("cost: %v %+v", err, preview.Issues)
	}
	costs, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "costs", Gear: f.gear, Section: "items", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if costs.Costs == nil || !slices.ContainsFunc(costs.Costs.Postings, func(p workshop.CostPosting) bool { return p.Target == workshopPart(spare) }) {
		t.Fatalf("postings %+v", costs.Costs)
	}
	if !slices.ContainsFunc(costs.Items, func(row WorkshopRow) bool { return row.Target == workshopPart(spare) }) {
		t.Fatalf("posted part missing from items %+v", costs.Items)
	}
	// Other views keep listing only the parts mounted on the gear.
	equipment, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "equipment", Gear: f.gear, Section: "items", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(equipment.Items, func(row WorkshopRow) bool { return row.Target == workshopPart(spare) }) {
		t.Fatalf("stock part listed on the gear %+v", equipment.Items)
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
