package eval

import (
	"encoding/json"
	"maps"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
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
	for _, tc := range []struct {
		name, key, extra string
		sizes            map[int]int
	}{
		{"query_records", "records", `,"limit":20`, map[int]int{1000: 3, 500: 1, 400: 0, 200: 0}},
		{"query_activities", "activities", `,"limit":20`, map[int]int{1000: 4, 500: 1, 400: 1, 200: 0}},
		{"aggregate_stats", "data", `,"group_by":"month"`, map[int]int{1000: 13, 500: 4, 400: 2, 200: 0}},
		{"aggregate_time_series", "data", `,"bucket":"month"`, map[int]int{1000: 13, 500: 4, 400: 2, 200: 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := "{" + criteria + tc.extra + "}"
			views := activityViews(t, runtime, seed.UserID, tc.name, args)
			checkActivityPrefixes(t, views, tc.key, 20, tc.sizes, want)
		})
	}
	const periods = `{"period1_start":"2020-01-01","period1_end":"2020-12-31","period2_start":"2021-01-01","period2_end":"2021-12-31"}`
	views := activityViews(t, runtime, seed.UserID, "compare_periods", periods)
	complete := views[10000].Data
	if complete["criteria"] == nil || complete["period1"] == nil || complete["period2"] == nil {
		t.Fatal(complete)
	}
	for _, budget := range []int{1000, 500, 400} {
		if p := views[budget]; p.DetailsLimited || !reflect.DeepEqual(p.Data, complete) {
			t.Errorf("%d: partial comparison: %v", budget, p)
		}
	}
	if p := views[200]; !p.DetailsLimited || p.Data != nil || p.Coverage != "unknown" {
		t.Error(p)
	}
}

type activityView struct {
	agent.ResultStatus
	Data map[string]any
}

func activityViews(t *testing.T, runtime *tools.AgentToolRuntime, user, name, args string) map[int]activityView {
	t.Helper()
	views := make(map[int]activityView)
	for _, limit := range []int{50, 5, 2, 1} {
		reply, event := activityReply(t, runtime, user, name, args, limit)
		var p activityView
		if err := json.Unmarshal([]byte(reply), &p); err != nil {
			t.Fatal(err)
		}
		if p.Outcome != "succeeded" || utf8.RuneCountInString(reply) > 200*limit {
			t.Fatal(reply)
		}
		views[200*limit] = p
		if limit == 5 {
			card := activityView{ResultStatus: event.ResultStatus}
			if event.Summary != "" {
				if err := json.Unmarshal([]byte(event.Summary), &card.Data); err != nil {
					t.Fatal(err)
				}
			}
			views[500] = card
		}
	}
	return views
}

func checkActivityPrefixes(t *testing.T, views map[int]activityView, key string, total int, sizes map[int]int, criteria map[string]any) {
	t.Helper()
	complete := views[10000]
	all, _ := complete.Data[key].([]any)
	if complete.DetailsLimited || len(all) != total || !reflect.DeepEqual(complete.Data["criteria"], criteria) {
		t.Fatalf("full response: %v", complete)
	}
	for budget, n := range sizes {
		p := views[budget]
		if p.DetailsLimited != (n < total) {
			t.Errorf("%d: details_limited=%t for %d/%d rows", budget, p.DetailsLimited, n, total)
		}
		if n == 0 {
			if p.Coverage != "unknown" || p.Data != nil {
				t.Errorf("%d: expected no data: %v", budget, p)
			}
			continue
		}
		want := maps.Clone(complete.Data)
		want[key] = all[:n]
		if key == "records" {
			want["count"] = float64(n)
		}
		if !reflect.DeepEqual(p.Data, want) {
			t.Errorf("%d: expected first %d rows: %v", budget, n, p.Data)
		}
	}
}
