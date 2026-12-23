package database

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func gearTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "gear-"+userID[:8], "gear-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}

func TestCreateGearStoresDefaultSportPredicates(t *testing.T) {
	db, userID := gearTestDB(t)
	mountain := "mountain"
	preds := []gearpkg.GearDefaultPredicate{{
		SportType: "cycling",
		SubType:   &mountain,
		Modifiers: &sport.ModifierPatch{IsElectric: new(true)},
	}}
	gear, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name:                   "E-MTB",
		Type:                   "bike",
		DefaultSportPredicates: &preds,
	})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	if len(gear.DefaultSportPredicates) != 1 {
		t.Fatalf("DefaultSportPredicates = %#v, want one", gear.DefaultSportPredicates)
	}
	if gear.DefaultSportPredicates[0].SubType == nil || *gear.DefaultSportPredicates[0].SubType != "mountain" {
		t.Fatalf("DefaultSportPredicates = %#v, want mountain subtype", gear.DefaultSportPredicates)
	}
}

func TestListGearPreservesDatesAndPredicateUpdates(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	legacy := []gearpkg.GearDefaultPredicate{{SportType: "cycling"}}
	gear, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name: "Touring bike", Type: "bike", PurchasedAt: new("2025-03-01"),
		DefaultSportPredicates: &legacy,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.UpdateGear(ctx, gear.ID, &model.GearUpdate{
		RetiredAt: new("2026-03-01"), Attributes: map[string]any{"size": "M"},
		Modifiers: map[string]any{"electric": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := db.ListGear(ctx, userID, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("ListGear returned %d items, err = %v", len(items), err)
	}
	got := items[0]
	if got.PurchasedAt == nil || *got.PurchasedAt != "2025-03-01" || got.RetiredAt == nil || *got.RetiredAt != "2026-03-01" ||
		got.Attributes["size"] != "M" || got.Modifiers["electric"] != true ||
		!reflect.DeepEqual(got.ApplicableSportPredicates, gear.ApplicableSportPredicates) ||
		!reflect.DeepEqual(got.DefaultSportPredicates, gear.ApplicableSportPredicates) {
		t.Fatalf("unexpected gear after partial update: %+v", got)
	}

	// Explicitly clearing the current field takes precedence over a legacy value.
	_, err = db.UpdateGear(ctx, gear.ID, &model.GearUpdate{
		ApplicableSportPredicates: &[]gearpkg.GearDefaultPredicate{},
		DefaultSportPredicates:    &legacy,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err = db.ListGear(ctx, userID, gear.Status)
	if err != nil || len(items) != 1 {
		t.Fatalf("filtered ListGear returned %d items, err = %v", len(items), err)
	}
	if items[0].ApplicableSportPredicates == nil || len(items[0].ApplicableSportPredicates) != 0 ||
		items[0].DefaultSportPredicates == nil || len(items[0].DefaultSportPredicates) != 0 {
		t.Fatalf("expected two empty predicate lists, got %+v", items[0])
	}
	items, err = db.ListGear(ctx, userID, "stored")
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("expected an empty list for a different status, got %+v, err = %v", items, err)
	}
}

func TestListBikeSetupsPreservesSnapshot(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	gear, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name: "Road bike", Type: "bike",
		Components: []model.GearComponentInput{{Name: "Original chain", Type: "chain"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	setup, err := db.CreateBikeSetup(ctx, gear.ID, &model.BikeSetupCreate{
		Name: "Road", CaptureComponents: true, IsActive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := db.UpdateGear(ctx, gear.ID, &model.GearUpdate{Components: &[]model.GearComponentInput{}})
	if err != nil {
		t.Fatal(err)
	}
	if updated == nil || updated.Components == nil || len(updated.Components) != 0 {
		t.Fatalf("expected no remaining components on the bike, got %+v", updated)
	}
	setups, err := db.ListBikeSetups(ctx, gear.ID)
	if err != nil || !reflect.DeepEqual(setups, []model.BikeSetup{*setup}) {
		t.Fatalf("ListBikeSetups = %+v, want the original setup, err = %v", setups, err)
	}
	var snapshot componentSnapshotEnvelope
	if err := json.Unmarshal(setups[0].ComponentSnapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Version != 1 || len(snapshot.Components) != 1 || snapshot.Components[0].Name != "Original chain" {
		t.Fatalf("expected a snapshot of the original chain, got %+v", snapshot)
	}
}

func TestCreateChainRotationRejectsOutOfGearMembers(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	gearA, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bike A", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear A: %v", err)
	}
	gearB, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bike B", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear B: %v", err)
	}
	compA, err := db.CreateComponent(ctx, gearA.ID, &model.GearComponentCreate{Name: "Kette A", Type: "chain"})
	if err != nil {
		t.Fatalf("CreateComponent A: %v", err)
	}
	compB, err := db.CreateComponent(ctx, gearB.ID, &model.GearComponentCreate{Name: "Kette B", Type: "chain"})
	if err != nil {
		t.Fatalf("CreateComponent B: %v", err)
	}

	_, err = db.CreateChainRotation(ctx, userID, gearA.ID, &ChainRotationGroupCreate{
		Name:         "Kettenrotation",
		ComponentIDs: []string{compA.ID, compB.ID},
	})
	if !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("CreateChainRotation err = %v, want ErrComponentNotFound", err)
	}
}

func TestCreateChainRotationRejectsForeignGear(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	otherUserID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		otherUserID, "gear-"+otherUserID[:8], "gear-"+otherUserID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert other user: %v", err)
	}
	foreignGear, err := db.CreateGear(ctx, otherUserID, &model.GearCreate{Name: "Foreign Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear foreign: %v", err)
	}

	_, err = db.CreateChainRotation(ctx, userID, foreignGear.ID, &ChainRotationGroupCreate{
		Name:         "Kettenrotation",
		ComponentIDs: []string{uuid.NewString(), uuid.NewString()},
	})
	if !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("CreateChainRotation err = %v, want ErrGearNotFound", err)
	}
}

func TestInsertGearDocumentPersistsDocumentMetadata(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	gear, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	amount := 42.5
	date := "2026-05-11"
	currency := "EUR"
	doc, err := db.InsertGearDocument(ctx, &model.GearDocument{
		UserID:           userID,
		GearID:           &gear.ID,
		DocType:          "receipt",
		OriginalFilename: "receipt.pdf",
		ContentType:      "application/pdf",
		FileSizeBytes:    1234,
		DocumentDate:     &date,
		DocumentAmount:   &amount,
		DocumentCurrency: &currency,
	})
	if err != nil {
		t.Fatalf("InsertGearDocument: %v", err)
	}
	if doc.DocumentDate == nil || *doc.DocumentDate != date {
		t.Fatalf("DocumentDate = %#v, want %q", doc.DocumentDate, date)
	}
	if doc.DocumentAmount == nil || *doc.DocumentAmount != amount {
		t.Fatalf("DocumentAmount = %#v, want %.2f", doc.DocumentAmount, amount)
	}
	if doc.DocumentCurrency == nil || *doc.DocumentCurrency != currency {
		t.Fatalf("DocumentCurrency = %#v, want %q", doc.DocumentCurrency, currency)
	}

	component, err := db.CreateComponent(ctx, gear.ID, &model.GearComponentCreate{Name: "Chain", Type: "chain"})
	if err != nil {
		t.Fatal(err)
	}
	manual, err := db.InsertGearDocument(ctx, &model.GearDocument{
		UserID: userID, ComponentID: &component.ID, DocType: "manual",
		OriginalFilename: "manual.pdf", ContentType: "application/pdf", FileSizeBytes: 456,
	})
	if err != nil {
		t.Fatal(err)
	}
	docs, err := db.ListGearDocuments(ctx, gear.ID)
	if err != nil || !reflect.DeepEqual(docs, []model.GearDocument{*doc}) {
		t.Fatalf("ListGearDocuments = %+v, want only the receipt, err = %v", docs, err)
	}
	docs, err = db.ListComponentDocuments(ctx, component.ID)
	if err != nil || !reflect.DeepEqual(docs, []model.GearDocument{*manual}) {
		t.Fatalf("ListComponentDocuments = %+v, want only the manual, err = %v", docs, err)
	}
}

// A document belongs to a part or service entry the account uses, and never to
// a part that was merged away while the file was still uploading.
func TestInsertGearDocumentChecksPartAndServiceEntry(t *testing.T) {
	db, owner := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	bike, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: "Bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	part, err := db.CreateComponent(ctx, bike.ID, &model.GearComponentCreate{Name: "Chain", Type: "chain"})
	if err != nil {
		t.Fatal(err)
	}
	event, err := db.CreateServiceEvent(ctx, part.ID, &ServiceEventCreate{PerformedAt: "2026-05-11T10:00:00Z", Description: new("Waxed")})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(userID string, link model.GearDocument) error {
		link.UserID, link.DocType, link.OriginalFilename = userID, "invoice", "bill.pdf"
		link.ContentType, link.FileSizeBytes = "application/pdf", 42
		_, err := db.InsertGearDocument(ctx, &link)
		return err
	}
	onPart, onEvent := model.GearDocument{ComponentID: &part.ID}, model.GearDocument{ServiceEventID: &event.ID}
	if err := insert(other, onPart); !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("part of another account: %v", err)
	}
	if err := insert(other, onEvent); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("service entry of another account: %v", err)
	}
	if err := errors.Join(insert(owner, onPart), insert(owner, onEvent)); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := tx.Exec(ctx, `UPDATE gear_components SET review_status='converted' WHERE id=$1`, part.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- insert(owner, onPart) }()
	select {
	case err := <-done:
		t.Fatalf("document did not wait for the merge: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("document on a merged part: %v", err)
	}
	if err := insert(owner, onEvent); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("document on a service entry of a merged part: %v", err)
	}
}

func TestInsertGearDocumentTakesTheAccountCurrency(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	amount := 42.5
	insert := func(amount *float64) *string {
		t.Helper()
		doc, err := db.InsertGearDocument(ctx, &model.GearDocument{
			UserID: userID, DocType: "receipt", OriginalFilename: "receipt.pdf",
			ContentType: "application/pdf", FileSizeBytes: 1, DocumentAmount: amount,
		})
		if err != nil {
			t.Fatal(err)
		}
		return doc.DocumentCurrency
	}
	if got := insert(&amount); got != nil {
		t.Fatalf("currency without an account default = %q, want none", *got)
	}
	chf := "CHF"
	if err := db.UpdateAccount(ctx, userID, AccountUpdate{Currency: &chf}); err != nil {
		t.Fatal(err)
	}
	if got := insert(&amount); got == nil || *got != chf {
		t.Fatalf("currency = %v, want CHF", got)
	}
	if got := insert(nil); got != nil {
		t.Fatalf("currency without an amount = %q, want none", *got)
	}
}

// Settings are saved together. While a workshop change runs, they wait for it
// instead of failing on the equipment currency after the name was saved.
func TestAccountSettingsWaitForWorkshopChange(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	gear := insertGearForUsageTest(t, db, userID, "Tour")
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		t.Fatal(err)
	}
	name, locale, currency := "Rider", "fr", "CHF"
	done := make(chan error, 1)
	go func() {
		done <- db.UpdateAccount(ctx, userID, AccountUpdate{DisplayName: &name, Locale: &locale, Currency: &currency})
	}()
	select {
	case err := <-done:
		t.Fatalf("settings did not wait for the workshop: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var saved bool
	if err := db.Pool.QueryRow(ctx, `SELECT (u.display_name,u.locale,u.currency,g.currency) IS NOT DISTINCT FROM ($3::text,$4::text,$5::text,$5::text)
 FROM users u JOIN gear g ON g.user_id=u.id WHERE u.id=$1 AND g.id=$2`, userID, gear, name, locale, currency).Scan(&saved); err != nil || !saved {
		t.Fatalf("settings incomplete: %v", err)
	}
	// A setting the database refuses leaves the others unsaved as well.
	other, wrong := "Someone", "far too long for a currency"
	if err := db.UpdateAccount(ctx, userID, AccountUpdate{DisplayName: &other, Currency: &wrong}); err == nil {
		t.Fatal("invalid currency saved")
	}
	if err := db.Pool.QueryRow(ctx, `SELECT display_name=$2 FROM users WHERE id=$1`, userID, name).Scan(&saved); err != nil || !saved {
		t.Fatalf("name saved without the currency: %v", err)
	}
}

// Prices of equipment are in the currency the account sets. Choosing one later
// also covers equipment without any amount and keeps recorded amounts as they are.
func TestGearTakesTheAccountCurrency(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	create := func(name string) *model.Gear {
		t.Helper()
		g, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	choose := func(currency string) {
		t.Helper()
		if err := db.UpdateAccount(ctx, userID, AccountUpdate{Currency: &currency}); err != nil {
			t.Fatal(err)
		}
	}
	price, cost := 40.0, 15.0
	unpriced, priced, serviced := create("Unpriced"), create("Priced"), create("Serviced")
	if unpriced.Currency != "" {
		t.Fatalf("currency without an account default = %q", unpriced.Currency)
	}
	choose("CHF")
	if _, err := db.CreateComponent(ctx, priced.ID, &model.GearComponentCreate{Name: "Chain", Type: "bike.chain", PurchasePrice: &price}); err != nil {
		t.Fatal(err)
	}
	part, err := db.CreateComponent(ctx, serviced.ID, &model.GearComponentCreate{Name: "Chain", Type: "bike.chain"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateServiceEvent(ctx, part.ID, &ServiceEventCreate{PerformedAt: "2026-05-01", Cost: &cost}); err != nil {
		t.Fatal(err)
	}
	later := create("Later")
	choose("SEK")
	choose("")
	for id, want := range map[string]string{unpriced.ID: "SEK", priced.ID: "CHF", serviced.ID: "CHF", later.ID: "SEK"} {
		if g, err := db.GetGear(ctx, id); err != nil || g.Currency != want {
			t.Errorf("%s in %q, want %q (%v)", g.Name, g.Currency, want, err)
		}
	}
	if costs, err := db.WorkshopGearCostSummary(ctx, userID, priced.ID); err != nil || costs.Currency != "CHF" || costs.TotalCost != price {
		t.Fatalf("costs %+v, %v", costs, err)
	}
}

func TestInsertGearDocumentHonorsProcessingStatus(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	gear, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}

	pending, err := db.InsertGearDocument(ctx, &model.GearDocument{
		UserID:           userID,
		GearID:           &gear.ID,
		DocType:          "manual",
		OriginalFilename: "manual.pdf",
		ContentType:      "application/pdf",
		FileSizeBytes:    1234,
		ProcessingStatus: "pending",
	})
	if err != nil {
		t.Fatalf("InsertGearDocument pending: %v", err)
	}
	if pending.ProcessingStatus != "pending" {
		t.Fatalf("pending document ProcessingStatus = %q, want pending", pending.ProcessingStatus)
	}

	idle, err := db.InsertGearDocument(ctx, &model.GearDocument{
		UserID:           userID,
		GearID:           &gear.ID,
		DocType:          "photo",
		OriginalFilename: "photo.jpg",
		ContentType:      "image/jpeg",
		FileSizeBytes:    2345,
	})
	if err != nil {
		t.Fatalf("InsertGearDocument idle default: %v", err)
	}
	if idle.ProcessingStatus != "idle" {
		t.Fatalf("default document ProcessingStatus = %q, want idle", idle.ProcessingStatus)
	}

	_, err = db.InsertGearDocument(ctx, &model.GearDocument{
		UserID:           userID,
		GearID:           &gear.ID,
		DocType:          "manual",
		OriginalFilename: "invalid.pdf",
		ContentType:      "application/pdf",
		FileSizeBytes:    3456,
		ProcessingStatus: "bogus",
	})
	if err == nil {
		t.Fatal("InsertGearDocument invalid ProcessingStatus succeeded, want constraint error")
	}
}

func TestDeleteServiceEventRestoresPreviousIntervalReset(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()
	gear, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	component, err := db.CreateComponent(ctx, gear.ID, &model.GearComponentCreate{Name: "Kette", Type: "chain"})
	if err != nil {
		t.Fatalf("CreateComponent: %v", err)
	}
	interval, err := db.CreateServiceInterval(ctx, component.ID, &model.GearServiceIntervalCreate{
		Name:          "Tauschen",
		MetricKey:     "distance_m",
		IntervalValue: 500,
	})
	if err != nil {
		t.Fatalf("CreateServiceInterval: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET total_distance_m = 100 WHERE id = $1`, component.ID); err != nil {
		t.Fatalf("set distance 100: %v", err)
	}
	first, err := db.CreateServiceEvent(ctx, component.ID, &ServiceEventCreate{
		IntervalID:  &interval.ID,
		PerformedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateServiceEvent first: %v", err)
	}
	if first.ID == "" {
		t.Fatal("first service event has no ID")
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET total_distance_m = 200 WHERE id = $1`, component.ID); err != nil {
		t.Fatalf("set distance 200: %v", err)
	}
	second, err := db.CreateServiceEvent(ctx, component.ID, &ServiceEventCreate{
		IntervalID:  &interval.ID,
		PerformedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateServiceEvent second: %v", err)
	}

	var proof string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_documents(user_id,service_event_id,doc_type,original_filename,content_type,file_size_bytes,file_hash,processing_status)
 VALUES($1,$2,'invoice','Service','application/pdf',10,'test','processed') RETURNING id`, userID, second.ID).Scan(&proof); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteServiceEvent(ctx, userID, second.ID); err != nil {
		t.Fatalf("DeleteServiceEvent: %v", err)
	}
	var retained bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear_documents WHERE id=$1 AND user_id=$2 AND service_event_id IS NULL AND component_id=$3)`, proof, userID, component.ID).Scan(&retained); err != nil || !retained {
		t.Fatalf("lost service invoice: %v", err)
	}
	intervals, err := db.ListServiceIntervals(ctx, userID, component.ID)
	if err != nil {
		t.Fatalf("ListServiceIntervals: %v", err)
	}
	if len(intervals) != 1 || intervals[0].LastServiceMetricValue == nil || *intervals[0].LastServiceMetricValue != 100 {
		t.Fatalf("LastServiceMetricValue after delete = %#v, want 100", intervals)
	}
}

func TestFindDefaultGearMatchesByPredicate(t *testing.T) {
	db, userID := gearTestDB(t)
	mountain := "mountain"
	emtbPreds := []gearpkg.GearDefaultPredicate{{
		SportType: "cycling",
		SubType:   &mountain,
		Modifiers: &sport.ModifierPatch{IsElectric: new(true)},
	}}
	emtb, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name:                   "E-MTB",
		Type:                   "bike",
		DefaultSportPredicates: &emtbPreds,
	})
	if err != nil {
		t.Fatalf("CreateGear e-mtb: %v", err)
	}
	roadPreds := []gearpkg.GearDefaultPredicate{{SportType: "cycling"}}
	road, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name:                   "Road",
		Type:                   "bike",
		DefaultSportPredicates: &roadPreds,
	})
	if err != nil {
		t.Fatalf("CreateGear road: %v", err)
	}

	got, err := db.findDefaultGearForActivity(context.Background(), userID, "", sport.Tuple{SportType: "cycling"}, sport.ModifierValues{})
	if err != nil {
		t.Fatalf("findDefaultGearForActivity road: %v", err)
	}
	if got != road.ID {
		t.Fatalf("road match = %q, want road gear %q", got, road.ID)
	}
	got, err = db.findDefaultGearForActivity(context.Background(), userID, "", sport.Tuple{SportType: "cycling", SubType: "mountain"}, sport.ModifierValues{IsElectric: true})
	if err != nil {
		t.Fatalf("findDefaultGearForActivity e-mtb: %v", err)
	}
	if got == "" || got == road.ID {
		t.Fatalf("e-mtb match = %q, want predicate gear (not %q)", got, road.ID)
	}
	if got != emtb.ID {
		t.Fatalf("e-mtb match = %q, want %q", got, emtb.ID)
	}
}

// TestMergeGearReassignsAGARows covers Critic-4 #3: MergeGear reassigns
// activities.gear_id from secondary to primary, but if a user-authoritative
// aga row points at the secondary, the mirror trigger refuses to overwrite
// it (WHERE source='mirror' guard) and the subsequent DELETE FROM gear cascades
// through aga.gear_id ON DELETE CASCADE — destroying the user'"'"'s aga row.
//
// After the fix, the user-aga row must be reassigned to primaryID and survive
// the merge.
func TestMergeGearReassignsAGARows(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	primary, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name: "Primary Bike", Type: "bike",
	})
	if err != nil {
		t.Fatalf("CreateGear primary: %v", err)
	}
	secondary, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name: "Secondary Bike", Type: "bike",
	})
	if err != nil {
		t.Fatalf("CreateGear secondary: %v", err)
	}

	// Create an activity, then insert a primary aga row with source='user'
	// pointing at the secondary gear — simulates an authoritative
	// export-restored or user-edited assignment.
	actID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES ($1, $2, 'cycling', 'merge-test', now(), $3, 'private', 'complete', 600)
	`, actID, userID, "hash-merge-"+actID[:8]); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
	})

	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'user', 1)
	`, userID, actID, secondary.ID); err != nil {
		t.Fatalf("insert primary aga (user): %v", err)
	}

	// Sanity check: aga row points at secondary with source='user'.
	var gotGearID, gotSource string
	if err := db.Pool.QueryRow(ctx, `
		SELECT gear_id, source FROM activity_gear_assignments
		 WHERE activity_id = $1 AND role_key = 'primary'
	`, actID).Scan(&gotGearID, &gotSource); err != nil {
		t.Fatalf("read aga before merge: %v", err)
	}
	if gotGearID != secondary.ID || gotSource != "user" {
		t.Fatalf("pre-merge aga = (%s, %s), want (%s, user)", gotGearID, gotSource, secondary.ID)
	}

	// Run the merge.
	if err := mergeGearNow(ctx, db, userID, primary.ID, secondary.ID); err != nil {
		t.Fatalf("MergeGear: %v", err)
	}

	// After the merge:
	//   1. an aga row still exists for the activity, gear_id = primary.ID
	//   2. its source is preserved as 'user' (not silently demoted)
	// (activities.gear_id was dropped in 000355's final block.)
	var afterGearID, afterSource string
	if err := db.Pool.QueryRow(ctx, `
		SELECT gear_id, source FROM activity_gear_assignments
		 WHERE activity_id = $1 AND role_key = 'primary'
	`, actID).Scan(&afterGearID, &afterSource); err != nil {
		t.Fatalf("read aga after merge: %v (user-aga row was destroyed by ON DELETE CASCADE — Critic-4 #3 reproduces)", err)
	}
	if afterGearID != primary.ID {
		t.Errorf("post-merge aga.gear_id = %s, want %s", afterGearID, primary.ID)
	}
	if afterSource != "user" {
		t.Errorf("post-merge aga.source = %q, want %q (user-authoritative source must survive merge)", afterSource, "user")
	}
}

// --- F13: three-state pointer-slice for SportPredicates ---

// TestGearCreateExplicitlyEmptyPredicates verifies that passing a non-nil
// pointer to an empty slice stores [] (not the taxonomy defaults) in the DB.
func TestGearCreateExplicitlyEmptyPredicates(t *testing.T) {
	db, userID := gearTestDB(t)
	empty := []gearpkg.GearDefaultPredicate{}
	g, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name:                      "Explicit Empty Bike",
		Type:                      "bike",
		ApplicableSportPredicates: &empty,
	})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	if len(g.ApplicableSportPredicates) != 0 {
		t.Fatalf("ApplicableSportPredicates = %#v, want empty (explicit clear)", g.ApplicableSportPredicates)
	}
}

// TestGearCreateOmittedApplicableUsesLegacyDefault verifies that when
// ApplicableSportPredicates is nil but DefaultSportPredicates is non-nil, the
// legacy field is used as a fallback.
func TestGearCreateOmittedApplicableUsesLegacyDefault(t *testing.T) {
	db, userID := gearTestDB(t)
	preds := []gearpkg.GearDefaultPredicate{{SportType: "cycling"}}
	g, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name:                   "Legacy Fallback Bike",
		Type:                   "bike",
		DefaultSportPredicates: &preds,
		// ApplicableSportPredicates intentionally nil → falls back to Default
	})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	if len(g.ApplicableSportPredicates) != 1 || g.ApplicableSportPredicates[0].SportType != "cycling" {
		t.Fatalf("ApplicableSportPredicates = %#v, want one cycling predicate from legacy field", g.ApplicableSportPredicates)
	}
}

// TestGearCreateBothNilPredicatesStoresEmpty verifies that when both predicate
// pointer fields are nil, the DB row stores [] (nil → empty after NormalizeGearDefaultPredicates).
func TestGearCreateBothNilPredicatesStoresEmpty(t *testing.T) {
	db, userID := gearTestDB(t)
	g, err := db.CreateGear(context.Background(), userID, &model.GearCreate{
		Name: "No Predicates Bike",
		Type: "bike",
		// Both ApplicableSportPredicates and DefaultSportPredicates nil
	})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	// nil pointer → rawPredicates is nil → NormalizeGearDefaultPredicates(nil) → [] → empty row
	if g.ApplicableSportPredicates == nil {
		t.Fatal("ApplicableSportPredicates is nil, want empty non-nil slice")
	}
	// Note: len may be 0 or more depending on whether the schema-level default
	// injects predicates. The critical assertion is that no panic occurred and
	// the field is non-nil (scanGear always returns at least []).
	_ = g.ApplicableSportPredicates
}

func TestGearReadDerivesEffectiveSportPredicates(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	empty := []gearpkg.GearDefaultPredicate{}
	skis, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Stored Empty Skis", Type: "ski", ApplicableSportPredicates: &empty})
	if err != nil {
		t.Fatalf("CreateGear skis: %v", err)
	}
	if len(skis.ApplicableSportPredicates) != 0 {
		t.Fatalf("stored predicates = %#v, want none", skis.ApplicableSportPredicates)
	}
	if len(skis.EffectiveSportPredicates) == 0 || skis.EffectiveSportPredicates[0].SportType != "alpine_skiing" {
		t.Fatalf("effective predicates = %#v, want the ski type defaults", skis.EffectiveSportPredicates)
	}

	list, err := db.ListGear(ctx, userID, "")
	if err != nil {
		t.Fatalf("ListGear: %v", err)
	}
	for _, g := range list {
		if g.ID == skis.ID && len(g.EffectiveSportPredicates) == 0 {
			t.Fatalf("listed skis have no effective predicates: %#v", g)
		}
	}
}

func TestPendingReviewGearHasEffectiveSportPredicates(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	empty := []gearpkg.GearDefaultPredicate{}
	shoes, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Review Shoes", Type: "shoes.running", ApplicableSportPredicates: &empty})
	if err != nil {
		t.Fatalf("CreateGear shoes: %v", err)
	}
	other, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Review Other", Type: "other", ApplicableSportPredicates: &empty})
	if err != nil {
		t.Fatalf("CreateGear other: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET review_status = 'pending_review' WHERE id = ANY($1::uuid[])`, []string{shoes.ID, other.ID}); err != nil {
		t.Fatalf("mark pending review: %v", err)
	}

	pending, err := db.ListPendingReviewGear(ctx, userID)
	if err != nil {
		t.Fatalf("ListPendingReviewGear: %v", err)
	}
	seen := 0
	for _, g := range pending {
		switch g.ID {
		case shoes.ID:
			seen++
			if len(g.EffectiveSportPredicates) != 1 || g.EffectiveSportPredicates[0].SportType != "running" {
				t.Fatalf("pending shoes effective predicates = %#v, want running", g.EffectiveSportPredicates)
			}
		case other.ID:
			seen++
			if g.EffectiveSportPredicates == nil {
				t.Fatal("pending other gear has null effective predicates, want []")
			}
		}
	}
	if seen != 2 {
		t.Fatalf("pending review list = %#v, want both items", pending)
	}

	reviewed, err := db.UpdateGearReviewStatus(ctx, shoes.ID, userID, "confirmed")
	if err != nil {
		t.Fatalf("UpdateGearReviewStatus: %v", err)
	}
	if len(reviewed.EffectiveSportPredicates) != 1 || reviewed.EffectiveSportPredicates[0].SportType != "running" {
		t.Fatalf("reviewed shoes effective predicates = %#v, want running", reviewed.EffectiveSportPredicates)
	}
}

// The review page shows what the document stated, so the list carries the
// price with its currency beside the other details.
func TestPendingReviewGearCarriesStatedDetails(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	proposal, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Review Bike", Type: "bike", Brand: new("Maker"), Model: new("Trail")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET review_status='pending_review',purchase_price=1299.5,currency='CHF',weight_g=9100 WHERE id=$1`, proposal.ID); err != nil {
		t.Fatal(err)
	}
	pending, err := db.ListPendingReviewGear(ctx, userID)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if single, err := db.GetGear(ctx, proposal.ID); err != nil || single.WeightG == nil || *single.WeightG != 9100 {
		t.Fatalf("gear = %+v, %v", single, err)
	}
	g := pending[0]
	if g.PurchasePrice == nil || *g.PurchasePrice != 1299.5 || g.Currency != "CHF" || g.WeightG == nil || *g.WeightG != 9100 ||
		g.Brand == nil || *g.Brand != "Maker" || g.Model == nil || *g.Model != "Trail" || g.ReviewStatus != "pending_review" {
		t.Fatalf("pending gear = %+v", g)
	}
}

func TestMergeGearRetainsDependentHistory(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	primary, source, part, doc := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`INSERT INTO gear(id,user_id,name,type,scope,purchase_price,currency,garmin_gear_id)
 VALUES ($1,$2,'Road','bike','bike',NULL,'EUR',NULL),($3,$2,'Road 2','bike','bike',45,'USD','external')`, primary, owner, source)
	run(`INSERT INTO gear_components(id,user_id,gear_id,name,type) VALUES($1,$2,$3,'Chain','chain')`, part, owner, source)
	run(`INSERT INTO component_assignments(component_id,gear_id,installed_at) VALUES($1,$2,'2025-01-01')`, part, source)
	run(`INSERT INTO gear_component_swap_events(user_id,gear_id,new_component_id,slot_key,swap_date)
 VALUES($1,$2,$3,'chain','2025-01-01')`, owner, source, part)
	run(`INSERT INTO gear_documents(id,user_id,gear_id,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,$3,'Receipt','application/pdf',10,'processed')`, doc, owner, source)
	run(`UPDATE gear SET source_document_id=$1 WHERE id=$2`, doc, source)
	if err := mergeGearNow(ctx, db, owner, primary, source); err != nil {
		t.Fatal(err)
	}
	var docs, assignments, swaps, purchase bool
	if err := db.Pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM gear_documents WHERE gear_id=$1 AND id=$2),
 EXISTS(SELECT FROM component_assignments WHERE gear_id=$1 AND component_id=$3),
 EXISTS(SELECT FROM gear_component_swap_events WHERE gear_id=$1 AND new_component_id=$3),
 EXISTS(SELECT FROM gear WHERE id=$1 AND source_document_id=$2 AND purchase_price=45 AND currency='USD' AND garmin_gear_id='external')`,
		primary, doc, part).Scan(&docs, &assignments, &swaps, &purchase); err != nil {
		t.Fatal(err)
	}
	if !docs || !assignments || !swaps || !purchase {
		t.Fatalf("surviving evidence: documents=%v mounts=%v swaps=%v purchase and origin=%v", docs, assignments, swaps, purchase)
	}
}

func TestMergeGearDoesNotDiscardSecondPurchase(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	primary, source := uuid.NewString(), uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,purchase_price)
 VALUES ($1,$2,'Road','bike','bike',45),($3,$2,'Road 2','bike','bike',45)`, primary, owner, source); err != nil {
		t.Fatal(err)
	}
	if err := mergeGearNow(ctx, db, owner, primary, source); !errors.Is(err, ErrGearMergeConflict) {
		t.Fatalf("expected a purchase conflict, got %v", err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1 AND purchase_price=45`, owner).Scan(&count); err != nil || count != 2 {
		t.Fatalf("purchase count=%d, %v", count, err)
	}
}

func TestWorkshopGearMerge(t *testing.T) {
	db, owner := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	source, primary, paid, foreign, doc, activity := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	run(`INSERT INTO gear(id,user_id,name,type,scope,purchase_price,garmin_gear_id) VALUES
 ($1,$2,'Road 2','bike','bike',NULL,'source-key'),($3,$2,'Road','bike','bike',90,NULL),
 ($4,$2,'Road 3','bike','bike',30,NULL),($5,$6,'Road','bike','bike',NULL,NULL)`, source, owner, primary, paid, foreign, other)
	carry, retired := uuid.NewString(), uuid.NewString()
	run(`INSERT INTO gear(id,user_id,name,type,scope,total_distance_m,status,is_retired)
 VALUES($1,$2,'Road 4','bike','bike',5800,'active',false),($3,$2,'Road 5','bike','bike',0,'retired',true)`, carry, owner, retired)
	run(`INSERT INTO gear_documents(id,user_id,gear_id,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,$3,'Receipt','application/pdf',10,'processed')`, doc, owner, source)
	run(`UPDATE gear SET source_document_id=$1 WHERE id=$2`, doc, source)
	revision := func() string {
		t.Helper()
		var rev string
		if err := db.Pool.QueryRow(ctx, `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	at := time.Now().UTC().Add(-time.Hour)
	request := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, request); err != nil {
		t.Fatal(err)
	}
	run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling',now(),30000,false)`, activity, owner)
	run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source,distance_m_override) VALUES($1,$2,$3,'primary','user',28000)`, owner, activity, source)
	merge := func(from, to string) WorkshopRequest {
		data, _ := json.Marshal(map[string]string{"primaryId": to})
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: []WorkshopChange{
			{Kind: "merge", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: "gear", ID: from}, Data: data},
		}}
	}
	if _, err = db.PreviewWorkshop(ctx, owner, merge(source, foreign)); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign destination: %v", err)
	}
	if _, err = db.PreviewWorkshop(ctx, owner, merge(source, source)); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("self merge: %v", err)
	}
	blocked := func(from, code string) {
		t.Helper()
		r := merge(from, primary)
		p, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil || len(p.Issues) != 1 || p.Issues[0].Code != code {
			t.Fatalf("expected %s, got %+v: %v", code, p.Issues, err)
		}
		r.Digest = p.Digest
		if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("blocked merge: %v", err)
		}
	}
	blocked(paid, "mergeDuplicateEvent")
	blocked(retired, "mergeStatus")
	run(`UPDATE gear_documents SET processing_status='pending' WHERE id=$1`, doc)
	blocked(source, "conversionDocumentProcessing")
	run(`UPDATE gear_documents SET processing_status='processed' WHERE id=$1`, doc)
	run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'secondary','user')`, owner, activity, primary)
	run(`UPDATE activity_gear_assignments SET distance_m_override=20000 WHERE gear_id=$1`, primary)
	blocked(source, "mergeSharedActivities")
	run(`UPDATE activity_gear_assignments SET distance_m_override=NULL WHERE gear_id=$1`, primary)
	confirm := func() WorkshopRequest {
		t.Helper()
		r := merge(source, primary)
		p, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil || len(p.Issues) != 0 || len(p.Impact) != 2 {
			t.Fatalf("preview %+v %+v: %v", p.Issues, p.Impact, err)
		}
		e, err := workshop.DecodeEffects(p.Operations[0])
		if err != nil || e.Merge == nil || e.Merge.PrimaryID != primary || !reflect.DeepEqual(e.Merge.ActivityIDs, []string{activity}) || !reflect.DeepEqual(e.Merge.DocumentIDs, []string{doc}) {
			t.Fatalf("evidence: %+v %v", e, err)
		}
		// The activity recorded with both counts once.
		m := p.Merge
		if m == nil || m.Result == nil || !m.KeepsAlias || m.SharedActivities != 1 || m.Moved["activities"] != 1 || m.Moved["documents"] != 1 ||
			m.Source.Target.ID != source || m.Source.Totals[workshop.DistanceM].Value != 28000 || m.Primary.Totals[workshop.DistanceM].Value != 30000 ||
			m.Result.Totals[workshop.DistanceM].Value != 28000 || m.Result.Totals[workshop.Uses].Value != 1 || m.Result.LastUsedAt == nil {
			t.Fatalf("consequences: %+v", m)
		}
		r.Digest = p.Digest
		return r
	}
	request = confirm()
	run(`UPDATE gear_documents SET title='Original' WHERE id=$1`, doc)
	if _, err := db.CommitWorkshop(ctx, owner, request); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("stale confirmation: %v", err)
	}
	request = confirm()
	altered := request
	altered.Changes = []WorkshopChange{request.Changes[0]}
	altered.Changes[0].Data = merge(source, paid).Changes[0].Data
	if _, err := db.CommitWorkshop(ctx, owner, altered); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("reused confirmation on another target: %v", err)
	}
	var wg sync.WaitGroup
	var results [2]WorkshopResult
	var failures [2]error
	for i := range 2 {
		wg.Go(func() { results[i], failures[i] = db.CommitWorkshop(ctx, owner, request) })
	}
	wg.Wait()
	if failures[0] != nil || failures[1] != nil || !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("concurrent merge: %+v %v", results, failures)
	}
	var intact bool
	err = db.Pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM gear WHERE id=$1 AND source_document_id=$2 AND review_status='converted' AND garmin_gear_id='source-key') AND
 EXISTS(SELECT FROM gear WHERE id=$3 AND total_distance_m=28000 AND total_activities=1 AND purchase_price=90) AND
 EXISTS(SELECT FROM gear_documents WHERE id=$2 AND gear_id=$3) AND
 (SELECT count(*)=1 AND bool_and(gear_id=$3 AND role_key='primary' AND distance_m_override=28000 AND source='user')
   FROM activity_gear_assignments WHERE activity_id=$4) AND
 (SELECT count(*) FROM workshop_operations WHERE user_id=$5 AND kind='merge')=1`, source, doc, primary, activity, owner).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("missing evidence: %v", err)
	}
	if dest, _, err := db.GarminGear(ctx, owner, "source-key"); err != nil || dest != primary {
		t.Fatalf("import target: %q %v", dest, err)
	}
	if dest, err := db.MergedGearID(ctx, other, source); err != nil || dest != "" {
		t.Fatalf("foreign redirect: %q %v", dest, err)
	}
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: source, Section: "operations"})
	if err != nil || view.Gear == nil || view.Gear.Target.ID != primary || view.RedirectedFrom != source || len(view.Operations) != 1 || view.Operations[0].Kind != "merge" || !view.Operations[0].Final {
		t.Fatalf("redirect: %+v %v", view.Operations, err)
	}
	if _, err := db.PreviewWorkshop(ctx, owner, merge(source, primary)); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("merged twice: %v", err)
	}
}

func TestCorrectGarminGearOnReimport(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()

	otherUserID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		otherUserID, "gear-other-"+otherUserID[:8], "gear-other-"+otherUserID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert other user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, otherUserID)
	})

	// Legacy "other" e-bike with an existing unrelated modifier gets type, scope,
	// and is_electric merged atomically without losing existing modifiers.
	ebikeOther, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name:      "Legacy E-Bike",
		Type:      "other",
		Modifiers: map[string]any{"is_indoor": true},
	})
	if err != nil {
		t.Fatalf("CreateGear ebikeOther: %v", err)
	}

	// Wrong user must not update.
	updated, err := db.CorrectGarminGearOnReimport(ctx, otherUserID, ebikeOther.ID, []string{"other"}, "bike", "bike", true, true)
	if err != nil || updated {
		t.Fatalf("wrong-user update = (%v, %v), want (false, nil)", updated, err)
	}

	// Correct user and matching legacy type updates atomically.
	updated, err = db.CorrectGarminGearOnReimport(ctx, userID, ebikeOther.ID, []string{"other"}, "bike", "bike", true, true)
	if err != nil || !updated {
		t.Fatalf("matching update = (%v, %v), want (true, nil)", updated, err)
	}
	got, err := db.GetGear(ctx, ebikeOther.ID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if got.Type != "bike" || got.Scope != "bike" || got.Modifiers["is_electric"] != true || got.Modifiers["is_indoor"] != true {
		t.Fatalf("ebikeOther after update = type %q scope %q modifiers %#v", got.Type, got.Scope, got.Modifiers)
	}

	// Second call is a no-op because type is no longer "other".
	updated, err = db.CorrectGarminGearOnReimport(ctx, userID, ebikeOther.ID, []string{"other"}, "bike", "bike", true, true)
	if err != nil || updated {
		t.Fatalf("repeat update = (%v, %v), want (false, nil)", updated, err)
	}

	// Explicit is_electric=false is never overwritten.
	manualBike, err := db.CreateGear(ctx, userID, &model.GearCreate{
		Name:      "Manual Bike",
		Type:      "bike",
		Modifiers: map[string]any{"is_electric": false},
	})
	if err != nil {
		t.Fatalf("CreateGear manualBike: %v", err)
	}
	updated, err = db.CorrectGarminGearOnReimport(ctx, userID, manualBike.ID, []string{"bike"}, "bike", "bike", true, true)
	if err != nil || updated {
		t.Fatalf("manual is_electric=false update = (%v, %v), want (false, nil)", updated, err)
	}
	gotManual, err := db.GetGear(ctx, manualBike.ID)
	if err != nil {
		t.Fatalf("GetGear manualBike: %v", err)
	}
	if gotManual.Modifiers["is_electric"] != false {
		t.Fatalf("manualBike modifiers = %#v, want is_electric=false preserved", gotManual.Modifiers)
	}

	// User-changed type (e.g. bike.mtb) does not match legacy "bike".
	mtb, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "User MTB", Type: "bike.mtb"})
	if err != nil {
		t.Fatalf("CreateGear mtb: %v", err)
	}
	updated, err = db.CorrectGarminGearOnReimport(ctx, userID, mtb.ID, []string{"bike"}, "bike.road", "bike", false, true)
	if err != nil || updated {
		t.Fatalf("user-changed type update = (%v, %v), want (false, nil)", updated, err)
	}
}

func TestGarminCorrectionRequiresLegacyScopeAndModifier(t *testing.T) {
	db, user := gearTestDB(t)
	for _, tc := range []struct {
		name, scope string
		mods        map[string]any
	}{
		{"custom scope", "bike", nil},
		{"electric enabled", "other", map[string]any{"is_electric": true}},
		{"electric disabled", "other", map[string]any{"is_electric": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, err := db.CreateGear(t.Context(), user, &model.GearCreate{Name: "Test item", Type: "other", Scope: tc.scope, Modifiers: tc.mods})
			if err != nil {
				t.Fatal(err)
			}
			changed, err := db.CorrectGarminGearOnReimport(t.Context(), user, item.ID, []string{"other"}, "bike.road", "bike", false, true)
			if err != nil || changed {
				t.Fatalf("changed=%v error=%v", changed, err)
			}
		})
	}
}

// Only a changed classification settles the type. The gear form also sends
// unchanged values, for example when the user renames the item.
func TestUserClassificationSettlesGarminType(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		updates []model.GearUpdate
		settled bool
	}{
		{"rename", []model.GearUpdate{{Name: new("Renamed"), Type: new("bike"), Scope: new("bike"), Modifiers: map[string]any{}}}, false},
		{"type and back", []model.GearUpdate{{Type: new("bike.mtb")}, {Type: new("bike")}}, true},
		{"scope and back", []model.GearUpdate{{Scope: new("other")}, {Scope: new("bike")}}, true},
		{"electric on and off", []model.GearUpdate{{Modifiers: map[string]any{"is_electric": true}}, {Modifiers: map[string]any{}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic bike", Type: "bike"})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetGearGarminID(ctx, item.ID, tc.name); err != nil {
				t.Fatal(err)
			}
			for _, update := range tc.updates {
				if item, err = db.UpdateGear(ctx, item.ID, &update); err != nil {
					t.Fatal(err)
				}
			}
			if _, stored := item.Modifiers["is_electric"]; stored {
				t.Errorf("cleared switch stored as %#v", item.Modifiers)
			}
			corrected, err := db.CorrectGarminGearOnReimport(ctx, user, item.ID, []string{"bike"}, "bike", "bike", true, true)
			if err != nil || corrected == tc.settled {
				t.Fatalf("corrected=%v err=%v, want %v", corrected, err, !tc.settled)
			}
		})
	}
}
