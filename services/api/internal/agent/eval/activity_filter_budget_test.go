package eval

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFilteredActivityBudgets(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	_, err := pool.Exec(t.Context(), `WITH rides AS (
        INSERT INTO activities(user_id,started_at,sport_type,is_indoor,visited_country_codes,title,distance_m,
            lift_distance_m,elevation_gain_m,lift_ascent_m,elapsed_time_s,avg_heart_rate)
        SELECT $1,d,'cycling',false,'{DE}','Lake Loop',20000,4000,100,50,3600,130
        FROM (VALUES ('2024-06-15 12:00Z'::timestamptz), ('2025-06-15 12:00Z')) dates(d)
        RETURNING id
    ), tags AS (
        INSERT INTO activity_tags(activity_id,tag_id,assigned_by) SELECT id,$2,'manual' FROM rides
    )
    INSERT INTO activity_gear_assignments(activity_id,gear_id,role_key,user_id,source)
        SELECT id,$3,'primary',$1,'manual' FROM rides`, seed.UserID, seed.Brick, seed.Bike)
	if err != nil {
		t.Fatal(err)
	}

	// Knowing a tag and a gear ID does not require listing either inventory.
	runtime := productionRuntime(newFixtureRegistry(), agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeActivities}})
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	defaults := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	defaults.Deps.Readonly = runtime.Deps.Readonly
	filters := `"title_search":"Lake Loop","sport_type":"cycling","tag_name":"brick","gear_id":"` + seed.Bike + `","min_distance_km":0,"max_distance_km":20,"country_codes":["DE"],"is_indoor":false`
	const dates = `"date_from":"2024-01-01","date_to":"2025-12-31"`
	const periods = `"period1_start":"2024-01-01","period1_end":"2024-12-31","period2_start":"2025-01-01","period2_end":"2025-12-31"`
	for _, tc := range []struct{ name, criteria, extra string }{
		{"aggregate_time_series", filters + "," + dates, `"metric":"total_distance","bucket":"year"`},
		{"compare_periods", filters, periods},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := "{" + tc.criteria + "," + tc.extra + "}"
			var criteria map[string]any
			if err := json.Unmarshal([]byte("{"+tc.criteria+"}"), &criteria); err != nil {
				t.Fatal(err)
			}
			views := activityViews(t, runtime, seed.UserID, tc.name, args)
			full := views[10000].Data
			if tc.name == "aggregate_time_series" {
				checkActivityPrefixes(t, views, "data", 2, map[int]int{1000: 2, 500: 1, 400: 0, 200: 0}, criteria)
			} else {
				if !reflect.DeepEqual(full["criteria"], criteria) || !reflect.DeepEqual(views[1000].Data, full) {
					t.Fatal(views)
				}
				for _, period := range []string{"period1", "period2"} {
					row, _ := full[period].(map[string]any)
					if row["total_distance_km_with_lifts"] != float64(20) || row["total_elevation_m_with_lifts"] != float64(100) {
						t.Fatal(row)
					}
				}
				for _, limit := range []int{500, 400, 200} {
					if v := views[limit]; !v.DetailsLimited || v.Coverage != "unknown" || v.Data != nil {
						t.Errorf("%d: partial comparison: %v", limit, v)
					}
				}
			}
			long := strings.Replace(args, "Lake Loop", strings.Repeat("Long ", 300), 1)
			if v := activityViews(t, runtime, seed.UserID, tc.name, long)[1000]; !v.DetailsLimited || v.Coverage != "unknown" || v.Data != nil {
				t.Errorf("oversized criteria: %v", v)
			}
			checkFilteredOffer(t, seed.UserID, tc.name, args, full, defaults)
		})
	}
}

// Exercise automatic loading with the real schema and the default rights.
// The next model request must still contain the entire filtered result.
func checkFilteredOffer(t *testing.T, user, name, args string, want map[string]any, runtime *tools.AgentToolRuntime) {
	skills := loadHarnessSkills(t)
	for _, profile := range []string{"tiny", "small"} {
		for _, lang := range model.SupportedUserLocales {
			t.Run(profile+"/"+lang, func(t *testing.T) {
				script := newScriptedModel([][]scriptedCall{{{Tool: name, Args: json.RawMessage(args)}}}, "done")
				conn := titleConnection
				conn.ContextWindow = presetContextWindow(t, profile)
				a := agent.New(agent.Config{
					Now: scenarioDay, LLMResolver: harnessResolver(conn),
					ProfileStore: fixtureProfileStore{setting: profileSetting(profile)},
					Skills:       skills, Tools: runtime, StreamChat: script.stream,
				})
				if err := a.Stream(t.Context(), agent.ChatRequest{UserID: user, SessionID: harnessSessionID, MessageID: "m", Message: "Lake Loop 2024 vs 2025", Locale: lang, AccountZone: new("UTC")}, &captureSink{}); err != nil {
					t.Fatal(err)
				}
				for i, req := range script.requests {
					if slices.Contains(req.Called, name) && i+1 < len(script.requests) {
						checkFilterSchema(t, name, req.body)
						for _, result := range script.requests[i+1].Results {
							var v activityView
							if json.Unmarshal([]byte(result), &v) == nil && v.Outcome == "succeeded" && !v.DetailsLimited && reflect.DeepEqual(v.Data, want) {
								return
							}
						}
					}
					t.Log(req.Tools, req.Results)
				}
				t.Fatal("missing tool or incomplete result")
			})
		}
	}
}

func checkFilterSchema(t *testing.T, name, body string) {
	t.Helper()
	var request llmwire.ChatRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	for _, tool := range request.Tools {
		if tool.Name != name {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"title_search", "tag_name", "gear_id", "min_distance_km", "max_distance_km"} {
			if schema.Properties[key] == nil {
				t.Errorf("%s missing %s", name, key)
			}
		}
		return
	}
	t.Fatalf("no schema for %s", name)
}
