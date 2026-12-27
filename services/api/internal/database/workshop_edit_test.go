package database

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopDatedEditAndUndo(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-7 * 24 * time.Hour)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	var part string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status,serial_number) VALUES($1,'Wheel','unlisted wheel','stored','W1') RETURNING id`, owner).Scan(&part); err != nil {
		t.Fatal(err)
	}
	target := WorkshopRef{Kind: "part", ID: part}
	read := func(asof string) WorkshopView {
		t.Helper()
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Part: part, AsOf: asof})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	submit := func(changes ...WorkshopChange) WorkshopResult {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: read("").Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	submit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	edit := WorkshopChange{Kind: "edit", At: at.Add(48 * time.Hour), Target: target, Data: json.RawMessage(`{"identity":{"name":"Wheel 29","typeKey":"bike.wheel","templateKey":"bike.wheel","serialNumber":"W1"}}`)}
	result := submit(edit)
	before, after := read(at.Format(time.DateOnly)), read("")
	if before.Part.TypeKey != "unlisted wheel" || after.Part.TypeKey != "bike.wheel" || after.Part.Name != "Wheel 29" || after.Part.Definition.Template == nil {
		t.Fatalf("before=%+v after=%+v", before.Part, after.Part)
	}
	submit(WorkshopChange{Kind: "cancel", At: at.Add(72 * time.Hour), Target: target, Supersedes: result.OperationIDs[0], Data: json.RawMessage(`{}`)})
	current := read("").Part
	if current.Name != "Wheel" || current.TypeKey != "unlisted wheel" || current.Identity.SerialNumber != "W1" {
		t.Fatalf("undo %+v", current)
	}
	data, _ := json.Marshal(map[string]any{"moves": []map[string]string{{"partId": part, "gearId": gear, "slot": "wheel_front"}}})
	submit(edit, WorkshopChange{Kind: "move", At: edit.At, Order: 1, Target: target, Data: data})
	if read("").Part.Today.GearID != gear {
		t.Fatal("mount after classification missing")
	}
}

// The date and serial number recorded with the equipment stay through the
// takeover and a later edit; the purchase booking keeps the day of its price.
func TestWorkshopKeepsPurchaseDateAndSerialNumber(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	var tank, rejected string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope,purchased_at,purchase_date,purchase_price,currency,attributes)
 VALUES($1,'Tank','dive_tank','diving','2024-03-01','2024-02-20',150,'EUR','{"serial_number":"T-7"}') RETURNING id`, owner).Scan(&tank); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope,review_status) VALUES($1,'Other','dive_tank','diving','rejected') RETURNING id`, owner).Scan(&rejected); err != nil {
		t.Fatal(err)
	}
	if result, err := db.RunWorkshopTakeover(ctx, owner, WorkshopTakeoverOptions{}); err != nil || result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover %+v: %v", result, err)
	}
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: tank, Detail: "true"})
	if err != nil {
		t.Fatal(err)
	}
	identity := view.Gear.Identity
	if identity == nil || identity.PurchasedAt != "2024-03-01" || identity.SerialNumber != "T-7" {
		t.Fatalf("identity %+v", identity)
	}
	var booked string
	if err := db.Pool.QueryRow(ctx, `SELECT payload#>>'{legacy,evidence,costs,0,date}' FROM workshop_operations WHERE user_id=$1 AND kind='takeover'`, owner).Scan(&booked); err != nil || booked != "2024-02-20" {
		t.Fatalf("booking date %q: %v", booked, err)
	}
	submit := func(id string) error {
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{{Kind: "edit", At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: id},
			Data: json.RawMessage(`{"identity":{"name":"Tank 12 l","typeKey":"dive_tank","purchasedAt":"2024-03-01","serialNumber":"T-7"}}`)}}}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			return err
		}
		r.Digest = preview.Digest
		_, err = db.CommitWorkshop(ctx, owner, r)
		return err
	}
	if err := submit(rejected); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("changed a rejected proposal: %v", err)
	}
	if err := submit(tank); err != nil {
		t.Fatal(err)
	}
	var name, purchased, serial string
	if err := db.Pool.QueryRow(ctx, `SELECT name,purchased_at::text,attributes->>'serial_number' FROM gear WHERE id=$1`, tank).Scan(&name, &purchased, &serial); err != nil ||
		name != "Tank 12 l" || purchased != "2024-03-01" || serial != "T-7" {
		t.Fatalf("stored %q %q %q: %v", name, purchased, serial, err)
	}
}

func TestWorkshopTextEditPreservesOutdatedAttributes(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	var tank string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO gear(user_id, name, type, scope, attributes)
		VALUES($1, 'Legacy Tank', 'dive_tank', 'diving', '{"serial_number":"SN-OUTDATED-1","volume":{"value":10,"unit":"obsolete_unit"}}'::jsonb)
		RETURNING id::text`, owner).Scan(&tank); err != nil {
		t.Fatal(err)
	}
	if res, err := db.RunWorkshopTakeover(ctx, owner, WorkshopTakeoverOptions{}); err != nil || res.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}

	target := workshopGear(tank)
	snapBefore, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	recordedBefore := snapBefore.projection.Identities[target]
	if recordedBefore == nil {
		t.Fatal("missing recorded identity after takeover")
	}

	// Text-only edit via the app compatibility path succeeds and preserves attributes and definitions.
	updated, err := db.UpdateGear(ctx, tank, &model.GearUpdate{
		Name:  new("  Legacy Tank Updated  "),
		Brand: new("OceanCo"),
		Model: new("Steel 10"),
		Notes: new("Hydro check scheduled"),
	})
	if err != nil {
		t.Fatalf("text-only UpdateGear failed: %v", err)
	}
	if updated.Name != "Legacy Tank Updated" || updated.Notes == nil || *updated.Notes != "Hydro check scheduled" {
		t.Fatalf("updated gear = %+v", updated)
	}

	snapAfter, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	recordedAfter := snapAfter.projection.Identities[target]
	if recordedAfter == nil {
		t.Fatal("missing recorded identity after text edit")
	}
	if recordedAfter.Name != "Legacy Tank Updated" || recordedAfter.Brand != "OceanCo" || recordedAfter.Model != "Steel 10" || recordedAfter.Notes != "Hydro check scheduled" {
		t.Fatalf("identity text fields = %+v", recordedAfter.IdentityInput)
	}
	if !reflect.DeepEqual(recordedAfter.Attributes, recordedBefore.Attributes) || recordedAfter.SerialNumber != recordedBefore.SerialNumber {
		t.Fatalf("attributes changed: before=%+v after=%+v", recordedBefore.Attributes, recordedAfter.Attributes)
	}
	if !reflect.DeepEqual(recordedAfter.Definition, recordedBefore.Definition) ||
		!reflect.DeepEqual(recordedAfter.Fields, recordedBefore.Fields) ||
		!reflect.DeepEqual(recordedAfter.OptionSets, recordedBefore.OptionSets) ||
		!reflect.DeepEqual(recordedAfter.UnitGroups, recordedBefore.UnitGroups) {
		t.Fatalf("definitions changed on text edit")
	}

	// Direct workshop preview + commit with notes-only change also succeeds identically.
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: tank, Detail: "true"})
	if err != nil {
		t.Fatal(err)
	}
	notesIdentity := recordedAfter.IdentityInput
	notesIdentity.ApproveProposal = false
	notesIdentity.Notes = "Direct workshop note"
	notesData, err := json.Marshal(map[string]any{"identity": notesIdentity})
	if err != nil {
		t.Fatal(err)
	}
	req := WorkshopRequest{
		RequestID: uuid.NewString(),
		Revision:  view.Revision,
		Changes: []WorkshopChange{{
			Kind:   "edit",
			At:     time.Now().UTC(),
			Target: WorkshopRef{Kind: workshop.GearTarget, ID: tank},
			Data:   notesData,
		}},
	}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatalf("PreviewWorkshop text-only edit failed: %v", err)
	}
	req.Digest = preview.Digest
	commitRes, err := db.CommitWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatalf("CommitWorkshop text-only edit failed: %v", err)
	}

	// Blank name must still fail.
	blankIdentity := notesIdentity
	blankIdentity.Name = "   "
	blankData, _ := json.Marshal(map[string]any{"identity": blankIdentity})
	if _, err := db.PreviewWorkshop(ctx, owner, WorkshopRequest{
		RequestID: uuid.NewString(),
		Revision:  commitRes.Revision,
		Changes:   []WorkshopChange{{Kind: "edit", At: time.Now().UTC(), Target: WorkshopRef{Kind: workshop.GearTarget, ID: tank}, Data: blankData}},
	}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("blank name err = %v, want ErrWorkshopInvalid", err)
	}

	// Attribute change on the same gear must still fail.
	if _, err := db.UpdateGear(ctx, tank, &model.GearUpdate{
		Attributes: map[string]any{
			"serial_number": "SN-OUTDATED-1",
			"material":      "steel",
			"volume":        map[string]any{"value": 10.0, "unit": "obsolete_unit"},
		},
	}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("attribute change err = %v, want ErrWorkshopInvalid", err)
	}

	// Changing another non-text field (type or weight) on the same gear must still fail.
	if _, err := db.UpdateGear(ctx, tank, &model.GearUpdate{WeightG: new(12500)}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("weight change err = %v, want ErrWorkshopInvalid", err)
	}
	typeIdentity := notesIdentity
	typeIdentity.TypeKey = "other"
	typeData, _ := json.Marshal(map[string]any{"identity": typeIdentity})
	if _, err := db.PreviewWorkshop(ctx, owner, WorkshopRequest{
		RequestID: uuid.NewString(),
		Revision:  commitRes.Revision,
		Changes:   []WorkshopChange{{Kind: "edit", At: time.Now().UTC(), Target: WorkshopRef{Kind: workshop.GearTarget, ID: tank}, Data: typeData}},
	}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("type change err = %v, want ErrWorkshopInvalid", err)
	}
}

// A part confirmed from a proposal can name a presumed gear. Only an approval
// may carry it, so a text edit must not repeat it.
func TestTextEditOfOutdatedPartDropsPresumedGear(t *testing.T) {
	recorded := &workshop.Identity{
		Name: "Chain", TypeKey: "bike.chain", ApproveProposal: true,
		PresumedGearID: "bike",
	}
	edited := recorded.IdentityInput
	edited.ApproveProposal = false
	edited.Notes = "Waxed"
	got, ok := preserveRecordedIdentityForTextEdit(recorded, edited)
	if !ok || got.Notes != "Waxed" || got.PresumedGearID != "" || got.ApproveProposal {
		t.Fatalf("edited identity = %+v, ok = %v", got, ok)
	}
	if recorded.PresumedGearID != "bike" {
		t.Fatal("recorded identity was modified")
	}
}
