package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopMergedOpeningReplacement(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-4 * time.Hour)
	source, primary, ride := uuid.NewString(), uuid.NewString(), uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope,total_distance_m)
 VALUES($1,$3,'First','bike','bike',270000),($2,$3,'Second','bike','bike',280000)`, source, primary, owner)
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	a, b := WorkshopRef{Kind: "gear", ID: source}, WorkshopRef{Kind: "gear", ID: primary}
	open := WorkshopChange{Kind: "opening", At: at, Target: a, Data: json.RawMessage(`{"balances":{"distance_m":320000}}`)}
	original := x.commit(open,
		WorkshopChange{Kind: "opening", At: at, Target: b, Order: 1, Data: json.RawMessage(`{"balances":{"distance_m":300000}}`)})
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,false)`, ride, owner, at.Add(time.Hour))
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, ride, primary)
	x.confirm(x.merge(a, primary, map[string]string{"merge:" + source + ":opening:distance_m": "source"}))
	open.Supersedes = original.OperationIDs[0]
	x.rejected(open)
	open.Target, open.Data = b, json.RawMessage(`{"balances":{"distance_m":310000}}`)
	corrected := x.commit(open)
	view, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: primary})
	if err != nil || view.Gear == nil || view.Gear.Lifetime[workshop.DistanceM].Value != 340000 {
		t.Fatalf("corrected lifetime: %v %v", view.Gear, err)
	}

	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
		{Kind: "cancel", At: at, Target: b, Supersedes: corrected.OperationIDs[0], Data: json.RawMessage(`{}`)},
	}}
	t.Run("resolve mounting before showing opening totals", func(t *testing.T) {
		bike := workshopSwapTest{workshopMergeTest: workshopMergeTest{t, db, owner}, start: at}
		move := workshopMoves(at.Add(2*time.Hour), "lever", workshop.Move{PartID: "lever", GearID: primary, Slot: workshop.BikeRight})
		move.Target = WorkshopRef{Kind: "part", LocalRef: "lever"}
		req := bike.request(r.Changes[0], bike.create("part", "lever", `{"name":"Lever","typeKey":"bike.shift_lever","attributes":{"position.left_right":"left"}}`), move)
		issues := bike.preview(req).blocking()
		if len(issues) != 1 || issues[0].Code != "bikeSideMismatch" {
			t.Fatalf("expected only the mounting question: %+v", issues)
		}
		req.Decisions = map[string]string{issues[0].Key: "correct"}
		issues = bike.preview(req).blocking()
		if len(issues) != 1 || issues[0].Code != openingReplacement {
			t.Fatalf("expected opening alternatives: %+v", issues)
		}
		for _, option := range issues[0].Parameters["alternatives"].([]openingAlternative) {
			want := 30000.0
			if option.Value != nil {
				want += *option.Value
			}
			if option.Total != want {
				t.Fatalf("expected %v after mounting decision: %+v", want, option)
			}
		}
	})
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(preview.blocking()) != 1 || preview.blocking()[0].Code != openingReplacement {
		t.Fatalf("replacement preview: %v %v", preview.Issues, err)
	}
	issue := preview.blocking()[0]
	if issue.Target.ID != primary || issue.Parameters["metric"] != workshop.DistanceM || len(issue.Choices) != 4 {
		t.Fatalf("choice per metric: %+v", issue)
	}
	var answer string
	for _, option := range issue.Parameters["alternatives"].([]openingAlternative) {
		if !slices.Contains(issue.Choices, option.Choice) {
			t.Fatalf("unselectable option: %+v", option)
		}
		if option.Choice == "none" {
			if option.Total != 30000 || option.Value != nil || option.Origin != nil {
				t.Fatalf("no opening: %+v", option)
			}
			continue
		}
		if option.Value == nil || option.Origin == nil || !option.At.Equal(at) || option.Total != *option.Value+30000 {
			t.Fatalf("incorrect alternative: %+v", option)
		}
		if *option.Value == 300000 && option.Origin.ID == primary {
			answer = option.Choice
		}
	}
	if answer == "" {
		t.Fatal("manual alternative missing")
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("committed without a decision: %v", err)
	}
	r.Decisions = map[string]string{issue.Key: "unknown"}
	if _, err := db.PreviewWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("accepted unknown choice: %v", err)
	}
	r.Decisions[issue.Key] = answer
	if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("decision changed without a fresh preview: %v", err)
	}
	p, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(p.blocking()) != 0 || len(p.Impact) != 1 || p.Impact[0].After[workshop.DistanceM].Value != 330000 {
		t.Fatalf("chosen impact: %+v %v", p, err)
	}
	r.Digest = p.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil || !slices.Equal(result.OperationIDs, repeat.OperationIDs) {
		t.Fatalf("repeated confirmation: %v %v", repeat, err)
	}
	r.RequestID, r.Revision, r.Digest = uuid.NewString(), x.revision(), ""
	r.Changes[0].Supersedes, r.Decisions = original.OperationIDs[1], nil
	p, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(p.blocking()) != 1 || len(p.blocking()[0].Choices) != 3 {
		t.Fatalf("remaining takeover alternatives: %v %v", p.Issues, err)
	}
	r.Decisions = map[string]string{p.blocking()[0].Key: "none"}
	x.confirm(r)
	view, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: primary})
	if err != nil || view.Gear == nil {
		t.Fatalf("reload: %v", err)
	}
	if distance := view.Gear.Lifetime[workshop.DistanceM]; distance.Value != 30000 || !distance.HistoryGap || distance.Opening != nil {
		t.Fatalf("known usage after removing all openings: %+v", distance)
	}
}
