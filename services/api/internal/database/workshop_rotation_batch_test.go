package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkshopRotationTransferBatch(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, target, ref, data string) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, Target: WorkshopRef{Kind: target, LocalRef: ref}, At: at, Order: int64(len(r.Changes)), Data: json.RawMessage(data)})
	}
	add("takeover", "account", "", `{"zone":"UTC"}`)
	for _, id := range []string{"road", "tour"} {
		add("create", "gear", id, `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"`+id+`","attributes":{"bike.drivetrain_type":"chain_derailleur","bike.speeds":12}}}`)
	}
	add("create", "part", "chain", `{"identity":{"typeKey":"bike.chain","name":"Chain","attributes":{"bike.speeds":12}}}`)
	add("rotation", "gear", "road", `{"rotation":{"kind":"create","group":{"position":"chain","memberIds":["chain"],"interval":{"metric":"distance_m","limit":500000}}}}`)
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	member := result.References["chain"].ID
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "rotation", At: at.Add(time.Minute), Target: WorkshopRef{Kind: "gear", ID: result.References["tour"].ID}, Data: json.RawMessage(`{"rotation":{"kind":"create","group":{"position":"chain","memberIds":["` + member + `"]}}}`)},
	}}
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(preview.Issues) != 1 || preview.Issues[0].Code != "rotation_transfer" {
		t.Fatalf("unconfirmed transfer: %v %+v", err, preview.Issues)
	}
	r.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("transfer without approval: %v", err)
	}
	r.Decisions = map[string]string{preview.Issues[0].Key: "transfer"}
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := db.WorkshopChainRotation(ctx, owner, result.References["tour"].ID)
	if err != nil || legacy == nil || len(legacy.Members) != 1 || legacy.Members[0].ComponentID != member {
		t.Fatalf("old reader: %+v %v", legacy, err)
	}
	groups := s.projection.Rotations
	if len(groups) != 2 || len(groups[0].MemberIDs) != 0 || len(groups[1].MemberIDs) != 1 || groups[1].MemberIDs[0] != member {
		t.Fatalf("groups: %+v", groups)
	}
}

// Gear from before the takeover keeps its free layout. It still offers the
// drive of its type, so its first rotation can be created.
func TestWorkshopRotationForLegacyGearWithoutLayout(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	scalar := func(sql string, args ...any) (id string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	bike := scalar(`INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Road','bike','bike') RETURNING id`, owner)
	chain := scalar(`INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Chain','bike.chain') RETURNING id`, bike)
	pedals := scalar(`INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Pedals','bike.pedals') RETURNING id`, bike)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	commit := func(r WorkshopRequest) WorkshopResult {
		t.Helper()
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "inventory"})
	if err != nil {
		t.Fatal(err)
	}
	revision := commit(WorkshopRequest{RequestID: uuid.NewString(), Revision: before.Revision, Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}).Revision
	rotation := func(group string) WorkshopRequest {
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []WorkshopChange{
			{Kind: "rotation", At: at.Add(time.Minute), Target: WorkshopRef{Kind: "gear", ID: bike}, Data: json.RawMessage(`{"rotation":{"kind":"create","group":` + group + `}}`)},
		}}
	}
	limit := `"interval":{"metric":"distance_m","limit":500000}`
	for name, group := range map[string]string{
		"empty":            `{"position":"chain","memberIds":[]}`,
		"empty with limit": `{"position":"chain","memberIds":[],` + limit + `}`,
		"without limit":    `{"position":"chain","memberIds":["` + chain + `"]}`,
	} {
		if _, err := db.PreviewWorkshop(ctx, owner, rotation(group)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	foreign, err := db.PreviewWorkshop(ctx, owner, rotation(`{"position":"chain","memberIds":["`+pedals+`"]}`))
	if err != nil || len(foreign.Issues) != 1 || foreign.Issues[0].Code != "incompatibleType" || foreign.Issues[0].Severity != "blocking" || foreign.Issues[0].Target.ID != pedals {
		t.Errorf("foreign type: %+v, %v", foreign.Issues, err)
	}
	if _, err := db.PreviewWorkshop(ctx, owner, rotation(`{"position":"pedals","memberIds":[]}`)); !errors.Is(err, ErrWorkshopInvalid) {
		t.Errorf("unknown position: %v", err)
	}
	commit(rotation(`{"position":"chain","memberIds":["` + chain + `"],` + limit + `}`))
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "equipment", Gear: bike})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Rotations) != 1 || view.Rotations[0].PartType != "bike.chain" || len(view.Rotations[0].Rows) != 1 {
		t.Fatalf("rotations: %+v", view.Rotations)
	}
}

// Gear without a layout of its own refuses a new part that does not fit the
// drive of its type, with the reason the preview can name.
func TestWorkshopMountAtGearWithoutLayoutChecksSpeed(t *testing.T) {
	db, _ := gearTestDB(t)
	f := newTakeoverFixture(t, db)
	f.exec(t, `UPDATE gear SET attributes='{"bike.speeds":12,"bike.drivetrain_type":"chain_derailleur"}' WHERE id=$1`, f.gear)
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	view, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for speeds, blocked := range map[string]bool{"11": true, "12": false} {
		at := time.Now().UTC()
		chain := WorkshopRef{Kind: "part", LocalRef: "chain"}
		preview, err := db.PreviewWorkshop(t.Context(), f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
			{Kind: "create", At: at, Order: 1, Target: chain, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain","attributes":{"bike.speeds":` + speeds + `}}}`)},
			{Kind: "move", At: at, Order: 2, Target: chain, Data: json.RawMessage(`{"moves":[{"partId":"chain","gearId":"` + f.gear + `","slot":"chain"}]}`)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(preview.Issues) == 1 && preview.Issues[0].Code == "incompatibleSpeed" && preview.Issues[0].Severity == "blocking"; got != blocked || !blocked && len(preview.Issues) != 0 {
			t.Errorf("%s speeds: %+v", speeds, preview.Issues)
		}
	}
}

// A chain that joins a rotation can bring its number of speeds in the same
// change. The group then answers for gear without one, so swaps do not ask.
func TestWorkshopRotationRecordsMissingSpeedOnce(t *testing.T) {
	db, owner := gearTestDB(t)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, target, ref, data string) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, Target: WorkshopRef{Kind: target, LocalRef: ref}, At: at, Order: int64(len(r.Changes)), Data: json.RawMessage(data)})
	}
	add("takeover", "account", "", `{"zone":"UTC"}`)
	add("create", "gear", "road", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road","attributes":{"bike.drivetrain_type":"chain_derailleur"}}}`)
	add("create", "part", "first", `{"identity":{"typeKey":"bike.chain","name":"First","attributes":{"bike.speeds":12}}}`)
	add("create", "part", "second", `{"identity":{"typeKey":"bike.chain","name":"Second"}}`)
	result := commitWorkshopTest(t, db, owner, r)
	road, first, second := result.References["road"].ID, result.References["first"].ID, result.References["second"].ID
	preview := func(changes ...WorkshopChange) []WorkshopIssue {
		t.Helper()
		request := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: changes}
		p, err := db.PreviewWorkshop(t.Context(), owner, request)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Issues) == 0 {
			result = commitWorkshopTest(t, db, owner, request)
		}
		return p.Issues
	}
	edit := WorkshopChange{Kind: "edit", At: at.Add(time.Minute), Order: 1, Target: workshopPartRef(second), Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Second","attributes":{"bike.speeds":12}}}`)}
	join := WorkshopChange{Kind: "rotation", At: at.Add(time.Minute), Order: 2, Target: WorkshopRef{Kind: "gear", ID: road}, Data: json.RawMessage(`{"rotation":{"kind":"create","group":{"position":"chain","memberIds":["` + first + `","` + second + `"]}}}`)}
	if issues := preview(join); len(issues) != 1 || issues[0].Code != "unknownSpeed" || issues[0].Target.ID != second || issues[0].Severity != "warning" {
		t.Fatalf("missing speed: %+v", issues)
	}
	if issues := preview(edit, join); len(issues) != 0 {
		t.Fatalf("speed recorded with the join: %+v", issues)
	}
	for i, id := range []string{first, second} {
		out := ""
		if id == second {
			out = `{"partId":"` + first + `"},`
		}
		swap := WorkshopChange{Kind: "move", At: at.Add(time.Duration(i+2) * time.Minute), Order: 1, Target: workshopPartRef(id), Data: json.RawMessage(`{"moves":[` + out + `{"partId":"` + id + `","gearId":"` + road + `","slot":"chain"}]}`)}
		if issues := preview(swap); len(issues) != 0 {
			t.Fatalf("swap %d asks again: %+v", i, issues)
		}
	}
}

func workshopPartRef(id string) WorkshopRef { return WorkshopRef{Kind: "part", ID: id} }
