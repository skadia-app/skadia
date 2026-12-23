package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopRegisterAndMount(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	bike := WorkshopRef{Kind: "gear", LocalRef: "bike"}
	chain := WorkshopRef{Kind: "part", LocalRef: "chain"}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: bike, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
		{Kind: "create", At: at, Order: 2, Target: chain, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain","attributes":{"bike.speeds":12}}}`)},
		{Kind: "move", At: at, Order: 3, Target: chain, Data: json.RawMessage(`{"moves":[{"partId":"chain","gearId":"bike","slot":"chain"}]}`)},
	}}
	badRef := func(ref WorkshopRef) {
		t.Helper()
		r.Changes[2].Target = ref
		if _, err := db.PreviewWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) && !errors.Is(err, ErrWorkshopTarget) {
			t.Fatalf("invalid reference %+v: %v", ref, err)
		}
		r.Changes[2].Target = chain
	}
	badRef(bike)
	badRef(WorkshopRef{Kind: "part", ID: uuid.NewString()})
	badRef(WorkshopRef{Kind: "part", LocalRef: "other"})
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || preview.Digest != again.Digest {
		t.Fatalf("unstable preview: %v", err)
	}
	if v, err := db.WorkshopView(ctx, owner, WorkshopQuery{}); err != nil || len(v.Items) != 0 {
		t.Fatalf("preview persisted items: %d %v", len(v.Items), err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatalf("commit: %v issues %+v", err, preview.Issues)
	}
	if _, err = db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	gearID, partID := preview.Operations[1].Target.ID, preview.Operations[2].Target.ID
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: gearID})
	if err != nil || len(v.Items) != 1 || v.Items[0].Number != 1 || v.Items[0].Today.GearID != gearID || v.Items[0].Target.ID != partID {
		t.Fatalf("mounted item %+v: %v", v.Items, err)
	}
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "cancel", At: at, Target: WorkshopRef{Kind: workshop.PartTarget, ID: partID}, Supersedes: result.OperationIDs[2], Data: json.RawMessage(`{}`)},
	}}
	if _, err := db.PreviewWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("removed identity with dependent mount: %v", err)
	}
}

func TestWorkshopCreateWithSelectedDefaults(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	s, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	s.catalog.ComponentAttributeDefaults = map[string]map[string]any{"bike.chain": {"bike.speeds": 12}}
	for _, test := range []struct {
		options  string
		expected bool
	}{
		{"", true}, {`"skipAttributeDefaults":true,`, false}, {"", true},
	} {
		op := workshop.Operation{ID: uuid.NewString(), Kind: "create", Target: workshop.Target{Kind: "part"}, Data: json.RawMessage(`{` + test.options + `"identity":{"typeKey":"bike.chain","name":"Spare"}}`)}
		if err := s.register(ctx, nil, workshopReferences{}, WorkshopRef{Kind: "part", LocalRef: "p"}, &op); err != nil {
			t.Fatal(err)
		}
		_, found := s.byTarget[op.Target].Attributes["bike.speeds"]
		if found != test.expected {
			t.Fatalf("default applied=%v, expected %v", found, test.expected)
		}
	}
}
