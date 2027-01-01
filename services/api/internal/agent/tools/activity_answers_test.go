package tools

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// readAs calls a read tool for an account the way the program does.
func readAs(t *testing.T, tracer pgx.QueryTracer) func(user, tool, args string) map[string]any {
	t.Helper()
	pool, accounts := strict.Open(t)
	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tracer
	if err := accounts.InstallReadonly(cfg); err != nil {
		t.Fatal(err)
	}
	reader, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	deps := &Deps{DB: &database.DB{Pool: pool, Accounts: accounts, ReadonlyPool: reader}}
	reg := NewRegistry()
	RegisterAll(reg)
	return func(user, name, args string) map[string]any {
		t.Helper()
		tool, ok := reg.Get(name)
		if !ok {
			t.Fatalf("missing %s", name)
		}
		if err := ValidateToolArgs(tool, json.RawMessage(args)); err != nil {
			t.Fatalf("%s %s: %v", name, args, err)
		}
		got, err := tool.ExecuteRead(dbaccount.As(t.Context(), user), deps, user, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s %s: %v", name, args, err)
		}
		return got.(map[string]any)
	}
}

// The catalog tells whole gear from the parts that older versions kept as
// entries of their own. Nothing is guessed about a type it does not know.
func TestGearListTellsGearFromParts(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	kinds := map[string]string{
		"bike": "gear", "shoes": "gear", "bike.road": "gear", "e_bike": "gear",
		"bike.chain": "part", "chain": "part", "bike.cassette": "part",
		"bike.consumable.brake_pads": "part", "rocket": "unknown", "": "unknown",
	}
	for _, kind := range []string{"bike.road", "e_bike", "bike.chain", "chain", "bike.cassette", "bike.consumable.brake_pads", "rocket", ""} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO gear(user_id,name,type,scope) VALUES ($1,'Entry',$2,'bike')`, seed.UserID, kind); err != nil {
			t.Fatal(err)
		}
	}
	read := readAs(t, nil)
	got := read(seed.UserID, "gear_list", `{}`)
	rows := got["gear"].([]map[string]any)
	for _, row := range rows {
		if want := kinds[row["type"].(string)]; fmt.Sprint(row["kind"]) != want {
			t.Errorf("%q is %v, want %s", row["type"], row["kind"], want)
		}
	}
	if len(rows) != len(kinds) || got["count"] != 10 || got["gear_count"] != 4 || got["part_count"] != 4 || got["unknown_kind_count"] != 2 {
		t.Errorf("counts: %v", got)
	}
	got = read(seed.UserID, "gear_list", `{"type":"shoes"}`)
	if _, unknown := got["unknown_kind_count"]; got["gear_count"] != 1 || got["part_count"] != 0 || unknown {
		t.Errorf("shoes: %v", got)
	}
}
