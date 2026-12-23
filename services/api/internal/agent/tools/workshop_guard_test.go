package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func switchedGearToolFixture(t *testing.T) gearToolFixture {
	t.Helper()
	fx := newGearToolFixture(t)
	if res, err := fx.db.RunWorkshopTakeover(t.Context(), fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	return fx
}

func TestWorkshopAssistantReadsServiceHistory(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	part, err := fx.db.CreateComponent(ctx, fx.gearID, &model.GearComponentCreate{Name: "Chain", Type: "bike.chain"})
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2024-01-02", "2024-03-04"} {
		if _, err := fx.db.CreateServiceEvent(ctx, part.ID, &database.ServiceEventCreate{PerformedAt: day, Description: &day}); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{`{"component_id":"` + part.ID + `"}`, `{"gear_id":"` + fx.gearID + `","order":"asc","limit":1}`} {
		got, err := executeGearServiceEvents(ctx, &Deps{DB: fx.db}, fx.userID, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		events := got.(map[string]any)["events"].([]map[string]any)
		want, first := 2, "2024-03-04"
		if strings.Contains(args, "asc") {
			want, first = 1, "2024-01-02"
		}
		if len(events) != want || events[0]["description"] != first || events[0]["component_name"] != "Chain" {
			t.Fatalf("%s: %+v", args, events)
		}
	}
	got, err := executeGearServiceEvents(ctx, &Deps{DB: fx.db}, fx.insertUser(t), json.RawMessage(`{"component_id":"`+part.ID+`"}`))
	if err != nil || got.(map[string]any)["count"] != 0 {
		t.Fatalf("another account sees the part's work: %+v %v", got, err)
	}
}
