package database

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func switchedCompatFixture(t *testing.T, db *DB) takeoverFixture {
	t.Helper()
	f := newTakeoverFixture(t, db)
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	return f
}

func (f takeoverFixture) sources(t *testing.T) map[string]int {
	t.Helper()
	rows, err := f.db.Pool.Query(t.Context(), `SELECT kind||'/'||source FROM workshop_operations WHERE user_id=$1`, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out[k]++
	}
	return out
}

func TestWorkshopCompatCreatesGearWithParts(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := WithWorkshopSource(t.Context(), WorkshopSourceImport)
	slot := "drivetrain.chain"
	g, err := db.CreateGear(ctx, f.owner, &model.GearCreate{Name: "Gravel", Type: "bike",
		Components: []model.GearComponentInput{{Name: "Chain", Type: "bike.chain", SlotKey: &slot}}})
	if err != nil {
		t.Fatalf("create on a switched account: %v", err)
	}
	if g.Name != "Gravel" || len(g.Components) != 1 || g.Components[0].GearID != g.ID {
		t.Fatalf("created gear: %+v", g)
	}
	got := f.sources(t)
	if got["create/import"] != 2 || got["move/import"] != 1 {
		t.Fatalf("journal: %v", got)
	}
	// The workshop view lists the new gear like any other.
	view, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range view.Items {
		found = found || row.Target.ID == g.ID
	}
	if !found {
		t.Fatalf("new gear missing from the workshop")
	}
}

func TestWorkshopCompatCreatesMountedComponent(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	c, err := db.CreateComponent(t.Context(), f.gear, &model.GearComponentCreate{Name: "Tyre", Type: "bike.tire"})
	if err != nil {
		t.Fatalf("component on a switched account: %v", err)
	}
	if c.GearID != f.gear || c.Status != "active" {
		t.Fatalf("component not mounted: %+v", c)
	}
	if got := f.sources(t); got["create/manual"] != 1 || got["move/manual"] != 1 {
		t.Fatalf("journal: %v", got)
	}
	price := 30.0
	_, err = db.CreateComponent(t.Context(), f.gear, &model.GearComponentCreate{Name: "Saddle", Type: "bike.saddle", PurchasePrice: &price})
	if reason, _ := WorkshopConflictReason(err); !IsWorkshopPreviewRequired(err) || reason != WorkshopConflictCost {
		t.Fatalf("a price without currency needs the workshop: %v", err)
	}
}

// Parts recorded under an older short key or a localized name enter the
// workshop with their catalog type. A type without a match keeps its text.
func TestWorkshopTakeoverResolvesPartTypes(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	want := map[string]string{"chain": "bike.chain", "Kettenführung": "bike.chain_guide", "Kettenöl": "Kettenöl", "other": "other"}
	ids := map[string]string{}
	for recorded := range want {
		var id string
		if err := db.Pool.QueryRow(t.Context(), `INSERT INTO gear_components(gear_id,name,type) VALUES($1,$2,$2) RETURNING id::text`, f.gear, recorded).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = recorded
	}
	check := func(step string) {
		t.Helper()
		s, err := loadWorkshopSnapshot(t.Context(), db.Pool, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		for id, recorded := range ids {
			target := workshop.Target{Kind: workshop.PartTarget, ID: id}
			if got := s.byTarget[target].TypeKey; got != want[recorded] {
				t.Errorf("%s: %q has type %q, want %q", step, recorded, got, want[recorded])
			}
			if s.takeover == nil {
				continue
			}
			if identity := s.projection.Identities[target]; identity == nil || identity.TypeKey != want[recorded] || identity.Definition.TypeKey != want[recorded] {
				t.Errorf("%s: %q journaled as %+v", step, recorded, identity)
			}
		}
	}
	check("before")
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	check("after")
}

func TestWorkshopCompatGearStatus(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	if err := db.UpdateGearStatus(t.Context(), f.gear, f.owner, "retired"); err != nil {
		t.Fatalf("retire on a switched account: %v", err)
	}
	var status string
	if err := db.Pool.QueryRow(t.Context(), `SELECT status FROM gear WHERE id=$1`, f.gear).Scan(&status); err != nil || status != "retired" {
		t.Fatalf("status %q %v", status, err)
	}
	if got := f.sources(t); got["status/manual"] != 1 {
		t.Fatalf("journal: %v", got)
	}
	if err := db.UpdateGearStatus(t.Context(), uuid.NewString(), f.owner, "retired"); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("unknown gear: %v", err)
	}
}

func TestWorkshopCompatConfirmsDocumentProposal(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	proposal, doc := uuid.NewString(), uuid.NewString()
	f.exec(t, `INSERT INTO gear(id,user_id,name,type,scope,review_status) VALUES($1,$2,'Found','bike','bike','pending_review')`, proposal, f.owner)
	f.exec(t, `INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,file_hash)
 VALUES($1,$2,$3,'invoice','Invoice','application/pdf',10,'test')`, doc, f.owner, proposal)
	f.exec(t, `UPDATE gear SET source_document_id=$1 WHERE id=$2`, doc, proposal)
	// Confirming again changes nothing.
	for range 2 {
		if _, err := db.UpdateGearReviewStatus(t.Context(), proposal, f.owner, "confirmed"); err != nil {
			t.Fatalf("confirm on a switched account: %v", err)
		}
	}
	var review string
	if err := db.Pool.QueryRow(t.Context(), `SELECT review_status FROM gear WHERE id=$1`, proposal).Scan(&review); err != nil || review != "confirmed" {
		t.Fatalf("review status %q %v", review, err)
	}
	if got := f.sources(t); got["approve/manual"] != 1 {
		t.Fatalf("journal: %v", got)
	}
}

// An account that has not switched keeps the older records untouched.
func TestWorkshopCompatLeavesLegacyAccounts(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	if _, err := db.CreateGear(t.Context(), f.owner, &model.GearCreate{Name: "Gravel", Type: "bike"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateComponent(t.Context(), f.gear, &model.GearComponentCreate{Name: "Tyre", Type: "bike.tire"}); err != nil {
		t.Fatal(err)
	}
	if n := f.operations(t); n != 0 {
		t.Fatalf("legacy account got %d journal entries", n)
	}
}
