package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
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
