package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopAssemblyConfirmAndRefill(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, target, ref, data string) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, At: at, Order: int64(len(r.Changes)), Target: WorkshopRef{Kind: target, LocalRef: ref}, Data: json.RawMessage(data)})
	}
	add("takeover", "account", "", `{"zone":"UTC"}`)
	add("create", "gear", "bike", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road"}}`)
	add("create", "part", "wheel", `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`)
	add("create", "part", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`)
	add("create", "part", "fill", `{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)
	add("move", "part", "wheel", `{"moves":[{"partId":"wheel","gearId":"bike","slot":"wheel_front"},{"partId":"tire","parentId":"wheel","slot":"tire"},{"partId":"fill","parentId":"wheel","slot":"sealant"}],"actions":[{"partId":"fill","parentId":"wheel","kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`)
	add("work", "part", "fill", `{"actions":[{"partId":"fill","parentId":"wheel","kind":"refill","volume":25,"unit":"ml"}]}`)
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	part := result.References["fill"]
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{Part: part.ID})
	if err != nil || view.Part == nil {
		t.Fatalf("missing fill %v", err)
	}
	data, _ := json.Marshal(view.Part)
	var decoded struct{ Fill *workshop.FillSummary }
	if json.Unmarshal(data, &decoded) != nil || decoded.Fill == nil || decoded.Fill.InitialML == nil || *decoded.Fill.InitialML != 80 || decoded.Fill.RefilledML != 25 {
		t.Fatalf("fill %s", data)
	}
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision}
	tire := result.References["tire"]
	moves, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: tire.ID}}})
	r.Changes = []WorkshopChange{{Kind: "move", At: at, Target: WorkshopRef{Kind: tire.Kind, ID: tire.ID}, Data: moves}}
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Issues) == 0 {
		t.Fatal("tire removal lost closure requirement")
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err == nil {
		t.Fatal("committed open assembly")
	}
}

// A tubeless wheel recorded before the takeover converts without blocking
// review points: the sealant lies in its wheel since its installation and
// takes refills afterwards, with an unknown initial volume.
func TestWorkshopAssemblyLegacyTubelessTakeover(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	var bike, wheel, sealant string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Road','bike','bike') RETURNING id`, owner).Scan(&bike); err != nil {
		t.Fatal(err)
	}
	insert := func(parent any, name, typ, slot string, age time.Duration) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,slot_key,status,installed_at)
 VALUES($1,$2,$3,$4,$5,$5,$6,'active',now()-$7::interval) RETURNING id`, owner, bike, parent, name, typ, slot, age.String()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	wheel = insert(nil, "Front wheel", "bike.wheel", "wheel_front", 200*24*time.Hour)
	insert(wheel, "Tire", "bike.tire", "tire", 200*24*time.Hour)
	installed := time.Now().UTC().Add(-100 * 24 * time.Hour)
	sealant = insert(wheel, "Sealant", "bike.tubeless_sealant", "sealant", 100*24*time.Hour)
	other := insert(nil, "Other wheel", "bike.wheel", "wheel_rear", time.Hour)
	revision := func() string {
		t.Helper()
		var rev string
		if err := db.Pool.QueryRow(ctx, `SELECT coalesce((SELECT revision::text FROM workshop_accounts WHERE user_id=$1),'0')`, owner).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	commit := func(changes ...WorkshopChange) WorkshopResult {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range preview.Issues {
			if issue.Severity == "blocking" {
				t.Fatalf("blocking issue %+v", preview.Issues)
			}
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	refill, _ := json.Marshal(workshop.Effects{Actions: []workshop.AssemblyAction{{Kind: workshop.Refill, PartID: sealant, ParentID: wheel, Volume: 30, Unit: "ml"}}})
	commit(WorkshopChange{Kind: "work", At: at.Add(time.Second), Target: WorkshopRef{Kind: "part", ID: sealant}, Data: refill})

	// Work recorded on the sealant prevents merging its wheel and is named.
	merge, _ := json.Marshal(map[string]string{"primaryId": other})
	preview, err := db.PreviewWorkshop(ctx, owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: []WorkshopChange{
		{Kind: "merge", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: "part", ID: wheel}, Data: merge}}})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(preview.Issues, func(i WorkshopIssue) bool { return i.Code == "mergeAssembly" }); i < 0 ||
		preview.Issues[i].Parameters["kind"] != "work" || preview.Issues[i].Parameters["at"] != at.Add(time.Second).Format(time.RFC3339Nano) {
		t.Errorf("work on the wheel: %+v", preview.Issues)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ops, err := loadWorkshopOperations(ctx, tx, owner)
	if err != nil {
		t.Fatal(err)
	}
	p, err := workshop.Replay(ops)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Lifecycle.At(workshop.Target{Kind: workshop.PartTarget, ID: sealant}, installed.Add(time.Hour)); got.ParentID != wheel || got.GearID != bike {
		t.Fatalf("sealant before the takeover %+v", got)
	}
	if fill, ok := p.Assembly.Fills[sealant]; !ok || fill.InitialML != nil || fill.RefilledML != 30 {
		t.Fatalf("fill %+v", p.Assembly.Fills)
	}
}

// A preview tells the issues its change raises from those the account
// already had, which stay with the review; each is listed once, and a
// note that only matters to automatic suggestions is not listed.
func TestWorkshopPreviewScopesIssues(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, target, ref, data string) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, At: at, Order: int64(len(r.Changes)), Target: WorkshopRef{Kind: target, LocalRef: ref}, Data: json.RawMessage(data)})
	}
	// The bike states no number of speeds, so its chain keeps a warning.
	add("takeover", "account", "", `{"zone":"UTC"}`)
	add("create", "gear", "bike", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road"}}`)
	add("create", "part", "chain", `{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)
	add("create", "part", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`)
	add("move", "part", "chain", `{"moves":[{"partId":"chain","gearId":"bike","slot":"chain"}]}`)
	// Mounted again, the chain raises the same warning a second time.
	add("move", "part", "chain", `{"moves":[{"partId":"chain"}]}`)
	add("move", "part", "chain", `{"moves":[{"partId":"chain","gearId":"bike","slot":"chain"}]}`)
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	chain, tire, bike := result.References["chain"], result.References["tire"], result.References["bike"]
	scopes := func(moves string, target workshop.Target) map[string]string {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
			{Kind: "move", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: target.Kind, ID: target.ID}, Data: json.RawMessage(moves)}}}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, issue := range preview.Issues {
			key := issue.Code + "@" + issue.Target.ID
			if _, dup := out[key]; dup {
				t.Fatalf("issue listed twice %+v", preview.Issues)
			}
			out[key] = issue.Scope
		}
		return out
	}
	speed := "unknownSpeed@" + chain.ID
	got := scopes(`{"moves":[{"partId":"`+tire.ID+`","gearId":"`+bike.ID+`","slot":"tire_front"}]}`, tire)
	if got[speed] != WorkshopIssueExisting {
		t.Fatalf("untouched chain %v", got)
	}
	// A position the configuration leaves optional still takes the part
	// placed there; only automatic suggestions avoid it.
	if _, ok := got["optionalSlot@"+chain.ID]; ok {
		t.Fatalf("optional position listed %v", got)
	}
	got = scopes(`{"moves":[{"partId":"`+tire.ID+`","gearId":"`+bike.ID+`"}]}`, tire)
	if got["chooseSlot@"+tire.ID] != WorkshopIssueChange || got[speed] != WorkshopIssueExisting {
		t.Fatalf("new issue %v", got)
	}
	// Touching the chain does not make its earlier warning part of the change.
	got = scopes(`{"moves":[{"partId":"`+chain.ID+`"}]}`, chain)
	if got[speed] != WorkshopIssueExisting {
		t.Fatalf("removed chain %v", got)
	}
}
