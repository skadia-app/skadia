package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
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
		ctx := dbaccount.As(t.Context(), user)
		var got any
		var err error
		if tool.ExecutePreview != nil {
			got, err = tool.ExecutePreview(ctx, &PreviewExecutionDeps{Readonly: reader, today: selectionToday}, user, json.RawMessage(args))
		} else {
			got, err = tool.ExecuteRead(ctx, deps, user, json.RawMessage(args))
		}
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

// latestReads counts the queries that look for a match in other periods.
type latestReads struct{ n atomic.Int32 }

func (r *latestReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "to_char(MAX(outing_day)") || strings.Contains(q.SQL, "to_char(local_day, 'YYYY-MM-DD') FROM (") {
		r.n.Add(1)
	}
	return ctx
}
func (*latestReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// An empty result names the newest day the other filters match, by the rules of
// the same query. A result with a match says nothing and reads nothing more.
func TestEmptyResultsNameTheLatestMatch(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	// The newest run of the account does not count in the statistics.
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities(user_id,started_at,timezone,sport_type,distance_m,exclude_from_stats)
		VALUES ($1,'2026-06-10 23:30Z','Europe/Berlin','running',5000,true)`, seed.UserID); err != nil {
		t.Fatal(err)
	}
	// The newest outing of the other account counts, but has no leg with a sport.
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities(user_id,started_at,timezone,sport_type)
		VALUES ($1,'2026-08-01 08:00Z','Europe/Berlin','transition')`, seed.OtherID); err != nil {
		t.Fatal(err)
	}
	reads := &latestReads{}
	read := readAs(t, reads)
	const empty = `"date_from":"2020-01-01","date_to":"2020-01-31"`
	everywhere := map[string]string{
		"query_activities": `{` + empty, "query_records": `{` + empty, "aggregate_time_series": `{` + empty,
		"aggregate_stats": `{` + empty,
		"compare_periods": `{"period1_start":"2020-01-01","period1_end":"2020-01-31","period2_start":"2020-02-01","period2_end":"2020-02-29"`,
	}
	for _, tc := range []struct {
		user, filter, counted, listed string
	}{
		{seed.UserID, ``, "2026-05-02", "2026-06-11"},
		{seed.UserID, `,"sport_type":"running"`, "2026-04-12", "2026-06-11"},
		{seed.UserID, `,"sport_type":"alpine_skiing"`, "2026-02-14", "2026-02-14"},
		{seed.UserID, `,"tag_name":"brick"`, "2026-01-31", "2026-02-01"}, // the outing began the day before its last leg
		{seed.UserID, `,"gear_id":"` + seed.Bike + `"`, "2026-03-10", "2026-03-10"},
		{seed.UserID, `,"is_commute":true`, "2026-03-10", "2026-03-10"}, // by the tag, the flag is not set
		{seed.UserID, `,"country_codes":["FR"]`, "", ""},                // only the other account was there
		{seed.UserID, `,"min_distance_km":500`, "", ""},
		{seed.OtherID, `,"country_codes":["IT"]`, "2026-03-11", "2026-03-11"},
		{seed.OtherID, `,"sport_type":"alpine_skiing"`, "", ""},
	} {
		for tool, args := range everywhere {
			want := tc.counted
			if tool == "query_activities" {
				want = tc.listed
			}
			got := read(tc.user, tool, args+tc.filter+"}")
			if want == "" && (got["no_match_in_any_period"] != true || got["latest_match_date"] != nil) || want != "" && (got["latest_match_date"] != want || got["no_match_in_any_period"] != nil) {
				t.Errorf("%s %s: %v, want %q", tool, tc.filter, got, want)
			}
		}
	}
	for _, args := range []string{`"metric":"avg_speed"`, `"metrics":["avg_speed","count"]`, `"metrics":["count","avg_speed"],"group_by":"sport"`, `"group_by":"month"`} {
		if got := read(seed.UserID, "aggregate_stats", `{"sport_type":"running",`+args+`,`+empty+`}`); got["latest_match_date"] != "2026-04-12" {
			t.Errorf("%s: %v", args, got)
		}
	}
	for args, want := range map[string]string{
		`"metrics":["count","avg_speed"]`: "2026-08-01", `"metrics":["avg_speed","count"]`: "2026-08-01",
		`"metrics":["avg_speed","avg_power"]`: "2026-03-11", `"metrics":["count"],"group_by":"sport"`: "2026-03-11",
	} {
		if got := read(seed.OtherID, "aggregate_stats", `{`+args+`,`+empty+`}`); got["latest_match_date"] != want {
			t.Errorf("%s: %v, want %s", args, got, want)
		}
	}

	reads.n.Store(0)
	const found = `{"date_from":"2026-01-01","date_to":"2026-12-31"}`
	for tool, args := range map[string]string{
		"query_activities": found, "query_records": found, "aggregate_time_series": found, "aggregate_stats": found,
		"compare_periods": `{"period1_start":"2020-01-01","period1_end":"2020-01-31","period2_start":"2026-01-01","period2_end":"2026-12-31"}`,
	} {
		if got := read(seed.UserID, tool, args); got["latest_match_date"] != nil || got["no_match_in_any_period"] != nil {
			t.Errorf("%s: %v", tool, got)
		}
	}
	// A search of the whole history leaves no other period to look at.
	for _, tool := range []string{"query_records", "aggregate_stats"} {
		if got := read(seed.UserID, tool, `{"all_history":true,"min_distance_km":500}`); got["no_match_in_any_period"] != true {
			t.Errorf("%s: %v", tool, got)
		}
	}
	if n := reads.n.Load(); n != 0 {
		t.Errorf("%d needless queries", n)
	}
}

// An empty result stands without the latest match if that search takes too long.
func TestSlowLatestMatchIsLeftOut(t *testing.T) {
	pool, _ := strict.Open(t)
	ctx := dbaccount.As(t.Context(), "00000000-0000-4000-8000-000000000001")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '50ms'`); err != nil {
		t.Fatal(err)
	}
	w := activityWindow{dates: calendar.Range{From: "2020-01-01", To: "2020-01-31"}}
	got, err := w.readLatestMatch(ctx, tx, func(activityWindow) (string, []any) { return `SELECT pg_sleep(5)::text`, nil })
	if err != nil || got != (latestMatch{}) {
		t.Errorf("%v, %v", got, err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		t.Errorf("the transaction ended: %v", err)
	}
}

// The catalog tells whole gear from the parts that older versions kept as
// entries of their own. Nothing is guessed about a type it does not know.
func TestGearToolsTellGearFromParts(t *testing.T) {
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
	for tool, args := range map[string]string{"gear_list": `{}`, "get_gear_stats": `{}`, "find_gear": `{"query":"e","limit":20}`} {
		got := read(seed.UserID, tool, args)
		rows := got["gear"].([]map[string]any)
		for _, row := range rows {
			if want := kinds[row["type"].(string)]; fmt.Sprint(row["kind"]) != want {
				t.Errorf("%s: %q is %v, want %s", tool, row["type"], row["kind"], want)
			}
		}
		if len(rows) != len(kinds) {
			t.Errorf("%s: %d entries", tool, len(rows))
		}
		if tool != "find_gear" && (got["gear_count"] != 4 || got["part_count"] != 4 || got["unknown_kind_count"] != 2) {
			t.Errorf("%s: counts: %v", tool, got)
		}
	}
	got := read(seed.UserID, "gear_list", `{"type":"shoes"}`)
	if _, unknown := got["unknown_kind_count"]; got["gear_count"] != 1 || got["part_count"] != 0 || got["count"] != 1 || unknown {
		t.Errorf("shoes: %v", got)
	}
	got = read(seed.UserID, "get_gear_stats", `{"gear_type":"none"}`)
	if got["gear_count"] != 0 || got["part_count"] != 0 {
		t.Errorf("no entry: %v", got)
	}
}
