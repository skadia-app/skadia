package database

import (
	"encoding/json"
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
