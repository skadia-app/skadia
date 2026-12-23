package database

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func identityTestTx(t *testing.T) (pgx.Tx, string) {
	t.Helper()
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	owner := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('skadia.workshop_projection_owner',$1,true)`, owner); err != nil {
		t.Fatal(err)
	}
	return tx, owner
}

func TestWorkshopIdentityCreatesOwnedInventory(t *testing.T) {
	ctx := t.Context()
	tx, owner := identityTestTx(t)
	equipment, part := uuid.NewString(), uuid.NewString()
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	bike, err := resolveWorkshopIdentity(ctx, tx, owner, c, workshop.Target{Kind: workshop.GearTarget, ID: equipment}, workshop.IdentityInput{
		Name: "Bike", TypeKey: "bike.road", Brand: "Test", SubType: "prototype", WeightG: new(7100), PurchasedAt: "2026-03-01",
		Modifiers: map[string]any{"is_electric": true}, Attributes: map[string]any{"bike.frame_design": "rigid"},
	})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := resolveWorkshopIdentity(ctx, tx, owner, c, workshop.Target{Kind: workshop.PartTarget, ID: part}, workshop.IdentityInput{
		Name: "Chain", TypeKey: "bike.chain", Model: "C", Notes: "spare", SerialNumber: "test123", WeightG: new(300), PurchasedAt: "2026-01-30",
		PresetGearTypeKey: "bike.road", Attributes: map[string]any{"bike.speeds": 12},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{bike, chain}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM gear WHERE id=$1 AND user_id=$2 AND type='bike.road' AND scope='bike'
 AND name='Bike' AND brand='Test' AND sub_type='prototype' AND weight_g=7100 AND purchased_at='2026-03-01'
 AND jsonb_array_length(applicable_sport_predicates)>0 AND modifiers->>'is_electric'='true'
 AND attributes->>'bike.frame_design'='rigid') AND EXISTS (
 SELECT FROM gear_components WHERE id=$3 AND user_id=$2 AND part_number>0 AND gear_id IS NULL
 AND parent_component_id IS NULL AND slot_key IS NULL AND installed_at IS NULL AND status='stored'
 AND type_key='bike.chain' AND name='Chain' AND model='C' AND serial_number='test123'
 AND weight_g=300 AND purchase_date='2026-01-30' AND notes='spare' AND preset_gear_type_key='bike.road'
 AND attributes->>'bike.speeds'='12')`, equipment, owner, part).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("invalid gear or stored component: %v", err)
	}
}

func TestWorkshopIdentityApprovesOnlyOwnedDocumentProposals(t *testing.T) {
	ctx := t.Context()
	tx, owner := identityTestTx(t)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	other, doc := uuid.NewString(), uuid.NewString()
	bike := workshop.Target{Kind: workshop.GearTarget, ID: uuid.NewString()}
	chain := workshop.Target{Kind: workshop.PartTarget, ID: uuid.NewString()}
	run(`INSERT INTO gear(id,user_id,name,type,scope,brand,review_status,purchase_price,currency,purchased_at)
 VALUES($1,$2,'Road','bike.road','bike','Maker','pending_review',8.00,'USD','2026-05-01')`, bike.ID, owner)
	run(`INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,file_hash)
 VALUES($1,$2,$3,'invoice','Invoice','application/pdf',10,'test')`, doc, owner, bike.ID)
	run(`INSERT INTO gear_components(id,user_id,name,type,type_key,review_status,source_document_id,serial_number,attributes)
 VALUES($1,$2,'Chain','legacy label','bike.chain','pending_review',$3,'abc','{"bike.speeds":11}')`, chain.ID, owner, doc)
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	approve := func(user string, target workshop.Target, key string) (workshop.Identity, error) {
		return resolveWorkshopIdentity(ctx, tx, user, c, target, workshop.IdentityInput{TypeKey: key, ApproveProposal: true})
	}
	if _, err := approve(owner, bike, "bike.road"); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("missing source document: %v", err)
	}
	run(`UPDATE gear SET source_document_id=$1 WHERE id=$2`, doc, bike.ID)
	for _, tc := range []struct {
		user   string
		target workshop.Target
		key    string
	}{
		{other, bike, "bike.road"}, {other, chain, "bike.chain"}, {owner, bike, "bike"}, {owner, chain, "bike.belt"},
	} {
		if _, err := approve(tc.user, tc.target, tc.key); !errors.Is(err, ErrWorkshopTarget) {
			t.Fatalf("accepted nonmatching approval: %+v %v", tc, err)
		}
	}
	if _, err := resolveWorkshopIdentity(ctx, tx, owner, c, bike, workshop.IdentityInput{TypeKey: "bike.road", Name: "Another", ApproveProposal: true}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("approval rewrote metadata: %v", err)
	}
	b, err := approve(owner, bike, "bike.road")
	if err != nil || b.Name != "Road" || b.Brand != "Maker" || b.PurchasedAt != "2026-05-01" {
		t.Fatalf("gear metadata lost: %+v %v", b, err)
	}
	p, err := approve(owner, chain, "bike.chain")
	if err != nil || p.SerialNumber != "abc" || p.Definition.Numbers["bike.speeds"] != 11 {
		t.Fatalf("component metadata lost: %+v %v", p, err)
	}
	if err := insertWorkshopIdentities(ctx, tx, other, []workshop.Identity{b}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign write: %v", err)
	}
	run(`UPDATE gear_components SET type_key='bike.belt' WHERE id=$1`, chain.ID)
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{p}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("approved a different type: %v", err)
	}
	run(`UPDATE gear_components SET type_key='bike.chain',review_status='rejected' WHERE id=$1`, chain.ID)
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{p}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("rejected proposal changed: %v", err)
	}
	run(`UPDATE gear_components SET review_status='pending_review' WHERE id=$1`, chain.ID)
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{b, p}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM gear WHERE id=$1 AND review_status='confirmed'
 AND purchase_price=8.00 AND currency='USD' AND source_document_id=$2 AND brand='Maker')
 AND EXISTS (SELECT FROM gear_components WHERE id=$3 AND review_status='confirmed'
 AND type='legacy label' AND serial_number='abc' AND source_document_id=$2)`, bike.ID, doc, chain.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("source metadata lost on approval: %v", err)
	}
	if _, err := approve(owner, chain, "bike.chain"); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("confirmed twice: %v", err)
	}
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{b}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("approved twice: %v", err)
	}
}

// A document proposal can name its type with a short key or a localized name.
// The approval records the catalog type and keeps the original text.
func TestWorkshopIdentityApprovesResolvedPartType(t *testing.T) {
	ctx := t.Context()
	tx, owner := identityTestTx(t)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc, part := uuid.NewString(), workshop.Target{Kind: workshop.PartTarget, ID: uuid.NewString()}
	run(`INSERT INTO gear_documents(id,user_id,doc_type,original_filename,content_type,file_size_bytes,file_hash)
 VALUES($1,$2,'invoice','Invoice','application/pdf',10,'test')`, doc, owner)
	run(`INSERT INTO gear_components(id,user_id,name,type,review_status,source_document_id)
 VALUES($1,$2,'Guide','Kettenführung','pending_review',$3)`, part.ID, owner, doc)
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	approve := func(key string) (workshop.Identity, error) {
		return resolveWorkshopIdentity(ctx, tx, owner, c, part, workshop.IdentityInput{TypeKey: key, ApproveProposal: true})
	}
	if _, err := approve("bike.chain"); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("approved a chain guide as a chain: %v", err)
	}
	p, err := approve("bike.chain_guide")
	if err != nil || p.TypeKey != "bike.chain_guide" || p.Definition.TypeKey != "bike.chain_guide" {
		t.Fatalf("resolved approval: %+v %v", p, err)
	}
	if err := insertWorkshopIdentities(ctx, tx, owner, []workshop.Identity{p}); err != nil {
		t.Fatal(err)
	}
	var typ, key, status string
	if err := tx.QueryRow(ctx, `SELECT type,type_key,review_status FROM gear_components WHERE id=$1`, part.ID).Scan(&typ, &key, &status); err != nil {
		t.Fatal(err)
	}
	if typ != "Kettenführung" || key != "bike.chain_guide" || status != "confirmed" {
		t.Fatalf("stored type %q key %q status %q", typ, key, status)
	}
}
