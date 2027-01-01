package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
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

// Several metrics in one call are the answers of the single calls, also where
// they count different rows or have a value with lifts.
func TestSeveralMetricsMatchSingleCalls(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	read := readAs(t, nil)
	metrics := []string{"total_distance", "avg_speed", "count", "avg_heart_rate", "total_elevation", "avg_distance", "total_duration", "avg_power"}
	all, _ := json.Marshal(metrics)
	withLifts := 0
	for _, group := range []string{"none", "week", "month", "sport", "sport_tuple"} {
		for _, filter := range []string{`"all_history":true`, `"all_history":true,"sport_type":"running"`, `"all_history":true,"sport_type":"multisport"`,
			`"all_history":true,"sport_type":"transition"`, `"date_from":"2026-02-01","date_to":"2026-03-31"`, `"all_history":true,"tag_name":"brick"`, `"date_from":"2020-01-01","date_to":"2020-01-31"`} {
			rest := fmt.Sprintf(`"group_by":%q,%s}`, group, filter)
			got := read(seed.UserID, "aggregate_stats", `{"metrics":`+string(all)+","+rest)
			results := got["results"].([]map[string]any)
			if len(results) != len(metrics) || got["group_by"] != group {
				t.Fatalf("%s: %v", rest, got)
			}
			for i, metric := range metrics {
				single := read(seed.UserID, "aggregate_stats", fmt.Sprintf(`{"metric":%q,`, metric)+rest)
				for _, key := range []string{"metric", "unit", "data"} {
					if !reflect.DeepEqual(results[i][key], single[key]) {
						t.Errorf("%s %s: %s = %v, want %v", metric, rest, key, results[i][key], single[key])
					}
				}
				if !reflect.DeepEqual(got["criteria"], single["criteria"]) || !reflect.DeepEqual(got["effective_range"], single["effective_range"]) {
					t.Errorf("%s %s: %v, want %v", metric, rest, got, single)
				}
				for _, row := range single["data"].([]map[string]any) {
					if row["value_with_lifts"] != nil {
						withLifts++
					}
				}
			}
		}
	}
	if withLifts == 0 {
		t.Error("no metric had a value with lifts")
	}

	for args, want := range map[string][]string{
		`{"metrics":["count"]}`:                                      {"count"},
		`{"metric":"count","metrics":["avg_power","count"]}`:         {"count", "avg_power"},
		`{"metrics":["avg_power","avg_power","count"],"days":36500}`: {"avg_power", "count"},
	} {
		names := []string{}
		for _, result := range read(seed.UserID, "aggregate_stats", args)["results"].([]map[string]any) {
			names = append(names, result["metric"].(string))
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: %v, want %v", args, names, want)
		}
	}
	if got := read(seed.UserID, "aggregate_stats", `{"metrics":[]}`); got["metric"] != "count" || got["results"] != nil {
		t.Errorf("an empty list: %v", got)
	}
	_, err := executeAggregateStats(t.Context(), nil, seed.UserID, json.RawMessage(`{"metrics":["count","total_ascent"]}`))
	if answer, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(string(answer), "total_elevation") {
		t.Errorf("an unknown name: %v", err)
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
