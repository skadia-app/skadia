package eval

import (
	"encoding/json"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestActivityReplyBudgets(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	_, err := pool.Exec(t.Context(), `INSERT INTO activities(user_id,started_at,sport_type,is_indoor,visited_country_codes,title,distance_m)
 SELECT $1,'2020-01-01'::timestamptz+i*interval '1 month','cycling',false,'{DE}','Ride',i*1000 FROM generate_series(1,20) i`, seed.UserID)
	if err != nil {
		t.Fatal(err)
	}
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	const criteria = `"sport_type":"cycling","country_codes":["DE"],"is_indoor":false,"date_from":"2020-01-01","date_to":"2021-12-31"`
	var want map[string]any
	if err := json.Unmarshal([]byte("{"+criteria+"}"), &want); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, key, extra string }{
		{"query_records", "records", `,"limit":20`},
		{"query_activities", "activities", `,"limit":20`},
		{"aggregate_stats", "data", `,"group_by":"month"`},
		{"aggregate_time_series", "data", `,"bucket":"month"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := "{" + criteria + tc.extra + "}"
			check := func(raw string, limited bool, coverage string, budget int) {
				t.Helper()
				if !limited {
					t.Errorf("%d: missing details_limited", budget)
				}
				if raw == "" || raw == "null" {
					if budget == 1000 || coverage != "unknown" {
						t.Errorf("%d: missing data with coverage %s", budget, coverage)
					}
					return
				}
				var data map[string]any
				if err := json.Unmarshal([]byte(raw), &data); err != nil {
					t.Fatal(err)
				}
				rows, _ := data[tc.key].([]any)
				if !reflect.DeepEqual(data["criteria"], want) || len(rows) == 0 || len(rows) >= 20 {
					t.Errorf("%d: partial data %s", budget, raw)
				}
				if tc.name == "query_records" && data["count"] != float64(len(rows)) {
					t.Errorf("%d: count differs from visible records: %s", budget, raw)
				}
			}
			for _, limit := range []int{5, 2, 1} {
				reply, event := activityReply(t, runtime, seed.UserID, tc.name, args, limit)
				var p struct {
					agent.ResultStatus
					Data json.RawMessage `json:"data"`
				}
				if err := json.Unmarshal([]byte(reply), &p); err != nil {
					t.Fatal(err)
				}
				if p.Outcome != "succeeded" || utf8.RuneCountInString(reply) > 200*limit {
					t.Fatal(reply)
				}
				check(string(p.Data), p.DetailsLimited, p.Coverage, 200*limit)
				if limit == 5 {
					check(event.Summary, event.DetailsLimited, event.Coverage, 500)
				}
			}
		})
	}
	for _, limit := range []int{5, 2, 1} {
		reply, _ := activityReply(t, runtime, seed.UserID, "compare_periods", `{"period1_start":"2020-01-01","period1_end":"2020-12-31","period2_start":"2021-01-01","period2_end":"2021-12-31"}`, limit)
		var p struct {
			agent.ResultStatus
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(reply), &p); err != nil {
			t.Fatal(err)
		}
		if p.Data == nil {
			if !p.DetailsLimited || p.Coverage != "unknown" || limit == 5 {
				t.Error(reply)
			}
			continue
		}
		if p.Data["criteria"] == nil || p.Data["period1"] == nil || p.Data["period2"] == nil {
			t.Errorf("partial comparison: %s", reply)
		}
	}
}
