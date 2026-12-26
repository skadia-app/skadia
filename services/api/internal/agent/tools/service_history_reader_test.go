package tools

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The service history of an account with the workshop is read under the
// read-only role, as in an installation with READONLY_DATABASE_URL: each
// account gets its own entries and none of the other account.
func TestServiceHistoryUnderTheReadOnlyRole(t *testing.T) {
	ctx := t.Context()
	// One pool with one connection serves the whole sequence, so nothing an
	// account left on the connection may reach the next one.
	config, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	readonly, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readonly.Close)
	deps := func(fx gearToolFixture) *Deps {
		return &Deps{DB: fx.db, Readonly: readonly}
	}
	type account struct {
		fx   gearToolFixture
		part string
		day  string
	}
	accounts := []account{{day: "2024-01-02"}, {day: "2024-03-04"}}
	for i := range accounts {
		a := &accounts[i]
		a.fx = switchedGearToolFixture(t)
		part, err := a.fx.db.CreateComponent(ctx, a.fx.gearID, &model.GearComponentCreate{Name: "Chain", Type: "bike.chain"})
		if err != nil {
			t.Fatal(err)
		}
		a.part = part.ID
		if _, err := a.fx.db.CreateServiceEvent(ctx, a.part, &database.ServiceEventCreate{PerformedAt: a.day, Description: &a.day}); err != nil {
			t.Fatal(err)
		}
	}
	events := func(reader account, args string) []map[string]any {
		t.Helper()
		got, err := executeGearServiceEvents(ctx, deps(reader.fx), reader.fx.userID, json.RawMessage(args))
		if err != nil {
			t.Fatalf("gear_service_events(%s): %v", args, err)
		}
		return got.(map[string]any)["events"].([]map[string]any)
	}
	// A, B, A: the first account reads the same after the second one did.
	for _, i := range []int{0, 1, 0} {
		own, other := accounts[i], accounts[1-i]
		for _, args := range []string{`{"component_id":"` + own.part + `"}`, `{"gear_id":"` + own.fx.gearID + `"}`} {
			if got := events(own, args); len(got) != 1 || got[0]["description"] != own.day || got[0]["component_name"] != "Chain" {
				t.Fatalf("account %d, %s: %+v", i, args, got)
			}
		}
		for _, args := range []string{`{"component_id":"` + other.part + `"}`, `{"gear_id":"` + other.fx.gearID + `"}`} {
			if got := events(own, args); len(got) != 0 {
				t.Fatalf("account %d reads the work of the other account, %s: %+v", i, args, got)
			}
		}
	}
}
