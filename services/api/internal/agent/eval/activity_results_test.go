package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Capture the first tool result in the next model request, through the real gateway.
func activityReply(t *testing.T, runtime *tools.AgentToolRuntime, user, name, args string, limit int) (string, agent.SSEEvent) {
	t.Helper()
	return activityReplyWithTrust(t, runtime, user, name, args, limit, nil)
}

var titleConnection = harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000}

func activityReplyWithTrust(t *testing.T, runtime *tools.AgentToolRuntime, user, name, args string, limit int, store agent.TrustStore) (string, agent.SSEEvent) {
	t.Helper()
	model := newScriptedModel([][]scriptedCall{{{Tool: name, Args: json.RawMessage(args)}}}, "done")
	setting := fmt.Appendf(nil, `{"base_profile":"custom","overrides":{"tool_exposure":"full","tool_result_limit":%d}}`, limit)
	var reply string
	a := agent.New(agent.Config{
		LLMResolver: harnessResolver(titleConnection), TrustStore: store,
		Now:          func() time.Time { return time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC) },
		ProfileStore: fixtureProfileStore{setting: setting}, Tools: runtime,
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			for _, m := range params.Messages {
				if m.Role == "tool" && m.ToolCallID == "call_1" {
					reply = m.Content
				}
			}
			return model.stream(ctx, cfg, params)
		},
	})
	sink := &captureSink{}
	sessionID := harnessSessionID
	if store == nil {
		sessionID = uuid.NewString()
	}
	if err := a.Stream(t.Context(), agent.ChatRequest{UserID: user, SessionID: sessionID, MessageID: "m", Message: "Show my activity statistics.", Locale: "en", AccountZone: new("Europe/Berlin")}, sink); err != nil {
		t.Fatal(err)
	}
	for _, e := range sink.events {
		if e.Type == agent.EventToolResult && e.Tool == name && reply != "" {
			return reply, e
		}
	}
	t.Fatalf("no %s reply: %s", name, reply)
	return "", agent.SSEEvent{}
}

func TestActivityInputErrorsReachModel(t *testing.T) {
	// Without a reader an early query would return unavailable instead.
	reg := newFixtureRegistry()
	runtime := productionRuntime(reg, agent.DefaultAccessSettings())
	const periods = `{"period1_start":"2025-01-02","period1_end":"2025-01-03","period2_start":"2025-02-02","period2_end":"2025-02-03"}`
	const recording = `{"activity_id":"10000000-0000-4000-8000-000000000001",`
	for _, tc := range []struct{ name, args, hint string }{
		{"compare_periods", strings.TrimSuffix(periods, `,"period2_end":"2025-02-03"}`) + "}", "period2_end is required"},
		{"search_routes", `{"location_role":"any"}`, "location_role requires location_name"},
		{"search_routes", `{"location_role":"end","location_name":"  "}`, "location_role requires location_name"},
		{"search_routes", `{"location_role":"private","location_name":"Bay"}`, "location_role must be a listed value"},
		{"search_routes", `{"location_role":"End","location_name":"Bay"}`, "location_role must be a listed value"},
		{"search_routes", `{"location_role":"","location_name":"Bay"}`, "location_role must be a listed value"},
		{"search_routes", `{"location_role":null,"location_name":"Bay"}`, "location_role must be string"},
		{"search_routes", `{"location_role":5,"location_name":"Bay"}`, "location_role must be string"},
		{"aggregate_stats", `{"days":9999999999999999999999999}`, "days outside representable calendar range"},
		{"aggregate_time_series", `{"date_from":"0000-01-01"}`, "date_from must be YYYY-MM-DD"},
		{"compare_periods", strings.Replace(periods, "2025-01-02", "0000-01-01", 1), "period1_start must be YYYY-MM-DD"},
		{"aggregate_stats", `{"days":0}`, "days must be positive"},
		{"aggregate_time_series", `{"days":-5}`, "days must be positive"},
		{"query_activities", `{"min_distance_km":-1}`, "min_distance_km must be non-negative"},
		{"query_records", `{"max_distance_km":-1}`, "max_distance_km must be non-negative"},
		{"aggregate_stats", `{"country_codes":["private"]}`, "country_codes must contain two-letter codes"},
		{"aggregate_stats", `{"country_codes":"DE"}`, "country_codes must be an array of two-letter codes"},
		{"aggregate_stats", `{"metric":"private"}`, "metric must be a listed value"},
		{"query_records", `{"limit":21}`, "limit must be at most 20"},
		{"query_activities", `{"is_indoor":"private"}`, "is_indoor must be boolean"},
		{"aggregate_stats", `{"private":1}`, "arguments contain an unknown field"},
		{"compare_periods", strings.Replace(periods, "01-03", "01-01", 1), "period1_end precedes period1_start"},
		{"compare_periods", strings.Replace(periods, "02-03", "02-01", 1), "period2_end precedes period2_start"},
		{"compare_periods", strings.Replace(periods, "2025-02-02", "  ", 1), "period2_start is required"},
		{"compare_periods", strings.Replace(periods, "2025-02-03", "private", 1), "period2_end must be YYYY-MM-DD"},
		{"query_records", `{"date_from":"2025-01-02","date_to":"2025-01-01"}`, "date_to precedes date_from"},
		{"aggregate_stats", `{"sport_query":"cycling","sport_type":"running"}`, "sport_query conflicts with sport_type"},
		{"query_activities", `{"sport_query":"Gravel","sub_type":"road"}`, "sport_query conflicts with sub_type"},
		{"aggregate_time_series", `{"sport_query":"private"}`, "unknown sport_query"},
		{"aggregate_stats", `{"min_distance_km":3,"max_distance_km":2}`, "min_distance_km exceeds max_distance_km"},
		{"query_activities", `{"sport_query":"E-Bike","is_electric":false}`, "sport_query conflicts with is_electric"},
		{"aggregate_stats", `{"sport_query":"E-Bike","is_electric":false}`, "sport_query conflicts with is_electric"},
		{"aggregate_time_series", `{"sport_query":"virtual_ride","is_virtual":false}`, "sport_query conflicts with is_virtual"},
		{"query_records", `{"sport_query":"treadmill_running","is_indoor":false}`, "sport_query conflicts with is_indoor"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"sport_query":"E-Bike","is_electric":false}`, "sport_query conflicts with is_electric"},
		{"aggregate_stats", `{"min_distance_km":1e306}`, "min_distance_km is out of range"},
		{"aggregate_time_series", `{"max_distance_km":1e306}`, "max_distance_km is out of range"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"min_distance_km":1e306}`, "min_distance_km is out of range"},
		{"aggregate_stats", `{"min_distance_km":1e309}`, "min_distance_km is out of range"},
		{"aggregate_time_series", `{"max_distance_km":1e309}`, "max_distance_km is out of range"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"min_distance_km":1e309}`, "min_distance_km is out of range"},
		{"aggregate_stats", `{"max_distance_km":1e1001}`, "max_distance_km is out of range"},
		{"aggregate_time_series", `{"min_distance_km":1e1001}`, "min_distance_km is out of range"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"max_distance_km":1e1001}`, "max_distance_km is out of range"},
		{"query_records", `{"max_distance_km":1e1001}`, "number exponent is out of range"},
		{"aggregate_time_series", `{"private":1e1001}`, "number exponent is out of range"},
		{"aggregate_time_series", `{"title_search":null}`, "title_search must be string"},
		{"aggregate_time_series", `{"max_distance_km":-1}`, "max_distance_km must be non-negative"},
		{"aggregate_time_series", `{"all_history":true}`, "arguments contain an unknown field"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"period2_tag_name":"private"}`, "arguments contain an unknown field"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"gear_id":"private"}`, "gear_id must be a UUID"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"tag_name":42}`, "tag_name must be string"},
		{"compare_periods", strings.TrimSuffix(periods, "}") + `,"min_distance_km":3,"max_distance_km":2}`, "min_distance_km exceeds max_distance_km"},
		{"query_records", `{"gear_id":"private"}`, "gear_id must be a UUID"},
		{"get_activity_detail", `{"activity_id":"private"}`, "activity_id must be a UUID"},
		{"get_activity_detail", `{"activity_id":"private","section":"private"}`, "section must be a listed value"},
		{"get_activity_detail", recording + `"user_confirmed":true}`, "arguments contain an unknown field"},
		{"get_activity_detail", recording + `"external_consent_token":"private"}`, "arguments contain an unknown field"},
		{"get_activity_tags", recording + `"confirmed":true}`, "arguments contain an unknown field"},
		{"get_activity_tags", recording + `"consent_token":"private"}`, "arguments contain an unknown field"},
		{"get_activity_tags", recording + `"offset":1.00000000000000001}`, "offset must be integer"},
		{"get_activity_tags", `{"activity_id":"private","private":null}`, "arguments contain an unknown field"},
		{"get_activity_tags", `{"activity_id":"private","offset":2147483648}`, "offset must be at most 2147483647"},
	} {
		t.Run(tc.hint, func(t *testing.T) {
			reply, event := activityReply(t, runtime, harnessUserID, tc.name, tc.args, 1)
			if event.ReasonCode != "invalid_input" || event.Outcome != "failed" || !strings.Contains(reply, tc.hint) || !strings.Contains(reply, `"reason_code":"invalid_input"`) || strings.Contains(reply, "private") || utf8.RuneCountInString(reply) > 200 {
				t.Errorf("model saw %s", reply)
			}
		})
	}
	tool, _ := reg.Get("aggregate_stats")
	tool.ExecuteRead = func(context.Context, *tools.Deps, string, json.RawMessage) (any, error) {
		return nil, errors.New("private: date_to precedes date_from")
	}
	reply, event := activityReply(t, runtime, harnessUserID, tool.Name, "{}", 1)
	if event.ReasonCode != "execution_failed" || strings.Contains(reply, "private") || strings.Contains(reply, "date_to") {
		t.Errorf("internal failure: %s", reply)
	}
}

func TestBulkSelectionInputErrorsFitModelBudget(t *testing.T) {
	pool := testdb.Open(t)
	readonly := testdb.OpenReadonly(t)
	ctx := t.Context()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, $2, $3, true, 'test')`,
		userID, "eval-bulk-"+userID[:8], "eval-bulk-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })

	gearID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO gear (id, user_id, name, type, scope, status, attributes)
		 VALUES ($1, $2, 'Tank', 'dive_tank', 'diving', 'active', '{"serial_number":"private-serial","volume":{"value":10,"unit":"private-unit"}}')`,
		gearID, userID,
	); err != nil {
		t.Fatal(err)
	}
	oldActID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, title, sport_type, started_at, distance_m, elapsed_time_s, moving_time_s)
		 VALUES ($1, $2, 'private old ride', 'cycling', now() - interval '90 days', 10000, 1800, 1700)`,
		oldActID, userID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO tags (user_id, name, color, text_color) VALUES ($1, 'Commute', '#112233', '#ffffff')`,
		userID,
	); err != nil {
		t.Fatal(err)
	}

	db := &database.DB{Pool: pool, ReadonlyPool: readonly}
	reg := newFixtureRegistry()
	settings := agent.DefaultAccessSettings()
	settings.WriteEnabled = true
	settings.AllowedWriteTools = []string{"batch_set_activity_gear", "bulk_tag_activities", "update_gear_metadata"}
	runtime := tools.NewAgentToolRuntime(tools.NewGateway(reg, &tools.Deps{
		DB:       db,
		Readonly: readonly,
		Audit:    agent.NewAuditWriter(db),
		Confirm:  agent.NewConfirmationManager(time.Minute),
		Access:   fixedAccess(settings),
	}))

	unknownID := uuid.NewString()
	for _, tc := range []struct{ name, args, hint string }{
		{"preview_activity_selection", fmt.Sprintf(`{"activity_ids":["%s"],"days":7}`, oldActID), "excluded by the selection filters"},
		{"preview_activity_selection", fmt.Sprintf(`{"activity_ids":["%s","%s"],"days":7}`, oldActID, unknownID), "unknown or unavailable"},
		{"preview_activity_selection", `{"country_codes":["DE","private"]}`, "country_codes"},
		{"batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"activity_ids":["%s"],"days":7}}`, gearID, oldActID), "excluded by the selection filters"},
		{"batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"activity_ids":["%s","%s"],"days":7}}`, gearID, oldActID, unknownID), "unknown or unavailable"},
		{"bulk_tag_activities", fmt.Sprintf(`{"tag_name":"Commute","mode":"add","selection":{"activity_ids":["%s"],"days":7}}`, oldActID), "excluded by the selection filters"},
		{"bulk_tag_activities", `{"tag_name":"Commute","mode":"add","selection":{"title_search":"   "}}`, "selection requires"},
		{"update_gear_metadata", fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"serial_number":"   "}}}`, gearID), "gear page"},
		{"update_gear_metadata", fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"steel"}}}`, gearID), "volume"},
		{"update_gear_metadata", fmt.Sprintf(`{"gear_id":"%s","fields":{"attributes":{"material":"steel"}}}`, gearID), "unknown field"},
	} {
		t.Run(tc.name+"/"+tc.hint, func(t *testing.T) {
			reply, event := activityReply(t, runtime, userID, tc.name, tc.args, 1)
			if event.ReasonCode != "invalid_input" || event.Outcome != "failed" ||
				!strings.Contains(reply, tc.hint) || !strings.Contains(reply, `"reason_code":"invalid_input"`) ||
				strings.Contains(reply, "private") || utf8.RuneCountInString(reply) > 200 {
				t.Errorf("event=%+v reply(%d)=%s", event, utf8.RuneCountInString(reply), reply)
			}
		})
	}
}

func titleRuntime(t *testing.T, pool *pgxpool.Pool, seed testdb.Outings) *tools.AgentToolRuntime {
	t.Helper()
	ctx := t.Context()
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	v := make([]float64, 1152)
	v[0] = 1
	vector, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_photos (id, user_id, activity_id, original_filename, content_type, file_size_bytes, clip_embedding)
 VALUES ($1,$2,$3,'photo.jpg','image/jpeg',123,$4::vector)`, uuid.NewString(), seed.UserID, seed.Activities["ride"], string(vector)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": v, "dim": len(v)})
	}))
	t.Cleanup(server.Close)
	runtime.Deps.ML = ml.NewClient(server.URL)
	return runtime
}

func TestActivityTitleTrust(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET title=NULL, title_auto='Peak Trail' WHERE id=$1`, seed.Activities["ride"]); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cfg, err := harnessResolver(titleConnection).Resolve(ctx, seed.UserID, model.LLMRoleToolAgent)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := agent.ModelIdentityFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := titleRuntime(t, pool, seed)
	for _, external := range []string{"query_activity_terrain_summary", "search_photos_by_content"} {
		store := agent.NewMemoryTrustStore()
		store.AddSession(seed.UserID, harnessSessionID)
		if err := store.SetModelLevel(ctx, seed.UserID, identity, agent.TrustAutoSingle); err != nil {
			t.Fatal(err)
		}
		decide := func() agent.AutoConfirmDecision {
			return agent.NewWriteTrustTurn(store, seed.UserID, harnessSessionID, cfg).Decide(ctx, false, agent.WriteImpact{Objects: 1, ObjectsKnown: true})
		}
		reply, _ := activityReplyWithTrust(t, runtime, seed.UserID, "query_activities", `{"date_from":"2026-01-01","title_search":"Peak"}`, 5, store)
		if !strings.Contains(reply, "Peak Trail") || !decide().Auto {
			t.Fatalf("after list: %v %s", decide(), reply)
		}
		args := `{"date_from":"2026-01-01","title_query":"Peak"}`
		if external == "search_photos_by_content" {
			args = `{"query":"Peak"}`
		}
		reply, event := activityReplyWithTrust(t, runtime, seed.UserID, external, args, 5, store)
		if event.Outcome != "succeeded" || !strings.Contains(reply, "Peak Trail") || decide().Reason != agent.AutoConfirmForeignContent {
			t.Errorf("after %s: %v %s", external, decide(), reply)
		}
	}
}

func TestRecordingSmallWindows(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	id := seed.Activities["ride"]
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET title='Test ride',description=repeat('a',1500) WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	skills := loadHarnessSkills(t)
	for _, tc := range []struct{ name, extra, key string }{
		{"get_activity_detail", `,"section":"effort"`, "effort"},
		{"get_activity_tags", "", "tags"},
	} {
		args := json.RawMessage(`{"activity_id":"` + id + `"` + tc.extra + `}`)
		full := activityViews(t, runtime, seed.UserID, tc.name, string(args))[10000].Data
		for _, profile := range []struct{ preset, mode, want string }{
			{"tiny", agent.ExposureAuto, agent.ExposureDomains},
			{"small", agent.ExposureAuto, agent.ExposureIndex},
			{"small", agent.ExposureDomains, agent.ExposureDomains},
		} {
			preset, mode := profile.preset, profile.mode
			for _, lang := range model.SupportedUserLocales {
				for _, resolve := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/%s/%s/resolve=%v", tc.name, preset, mode, lang, resolve), func(t *testing.T) {
						load := func(name string) []scriptedCall {
							return []scriptedCall{{Tool: agent.MetaToolLoadTools, Args: json.RawMessage(`{"names":["` + name + `"]}`)}}
						}
						script := [][]scriptedCall{load(tc.name), {{Tool: tc.name, Args: args}}}
						if resolve {
							script = append([][]scriptedCall{load("resolve_entity"), {{Tool: "resolve_entity", Args: json.RawMessage(`{"entity_type":"activity","query":"Test ride"}`)}}}, script...)
						}
						m := newScriptedModel(script, "done")
						conn := titleConnection
						conn.ContextWindow = presetContextWindow(t, preset)
						a := agent.New(agent.Config{LLMResolver: harnessResolver(conn), ProfileStore: fixtureProfileStore{setting: fmt.Appendf(nil, `{"base_profile":%q,"overrides":{"tool_exposure":%q}}`, preset, mode)}, Tools: runtime, Skills: skills, StreamChat: m.stream, Now: scenarioDay})
						req := agent.ChatRequest{UserID: seed.UserID, SessionID: uuid.NewString(), MessageID: "m", Message: "Test ride?", Locale: lang, AccountZone: new("UTC"), PreviousTurnTools: []string{"query_activities", "gear_list"}}
						sink := &captureSink{}
						if err := a.Stream(t.Context(), req, sink); err != nil {
							t.Fatal(err)
						}
						checkRecordingOffer(t, sink.events, profile.want)
						if m.loadCalls != 0 {
							t.Fatalf("needed %d extra loads after explicit load_tools", m.loadCalls)
						}
						if resolve {
							checkResolvedRecording(t, m.requests, id)
						}
						last := m.requests[len(m.requests)-1]
						if !m.completed() || len(last.Results) == 0 {
							t.Fatalf("missing %v, tools %v", m.missing, last.Tools)
						}
						var reply activityView
						if err := json.Unmarshal([]byte(last.Results[len(last.Results)-1]), &reply); err != nil {
							t.Fatal(err)
						}
						values := func(row map[string]any) any {
							if tc.key == "effort" {
								row, _ = row["activity"].(map[string]any)
							}
							return row[tc.key]
						}
						if reply.Outcome != "succeeded" || values(reply.Data) == nil || !reflect.DeepEqual(values(reply.Data), values(full)) {
							t.Fatalf("incomplete result %v", reply)
						}
					})
				}
			}
		}
	}
}

func checkRecordingOffer(t *testing.T, events []agent.SSEEvent, want string) {
	t.Helper()
	for _, event := range events {
		if event.Type == agent.EventToolsLoaded {
			if event.Mode != want {
				t.Fatalf("requested %s, got %s (%s)", want, event.Mode, event.Reason)
			}
			return
		}
	}
	t.Fatal("missing tool offer")
}

func checkResolvedRecording(t *testing.T, requests []modelRequest, id string) {
	t.Helper()
	for _, request := range requests {
		for _, result := range request.Results {
			var reply struct {
				agent.ResultStatus
				Data struct{ Matches []struct{ ID string } }
			}
			if json.Unmarshal([]byte(result), &reply) == nil && reply.Outcome == "succeeded" && len(reply.Data.Matches) == 1 && reply.Data.Matches[0].ID == id {
				return
			}
		}
	}
	t.Fatal("resolved recording ID never reached the model")
}

func TestRecordingTagsReplayRights(t *testing.T) {
	id := uuid.NewString()
	call := agent.HistoryToolCall{Tool: "get_activity_tags", Args: fmt.Appendf(nil, `{"activity_id":%q}`, id), Structured: true, Result: fmt.Sprintf(`{"outcome":"succeeded","data":{"activity_id":%q,"tags":[{"name":"Sample tag"}],"count":1,"total":1,"offset":0}}`, id)}
	for _, revoked := range []agent.ReadScope{"", agent.ScopeActivities, agent.ScopeTags} {
		settings := agent.DefaultAccessSettings()
		settings.ReadScopes = slices.DeleteFunc(slices.Clone(settings.ReadScopes), func(scope agent.ReadScope) bool { return scope == revoked })
		m := newScriptedModel(nil, "done")
		a := agent.New(agent.Config{LLMResolver: harnessResolver(titleConnection), ProfileStore: fixtureProfileStore{setting: []byte(`{"base_profile":"small"}`)}, Tools: productionRuntime(newFixtureRegistry(), settings), StreamChat: m.stream, Now: scenarioDay})
		req := agent.ChatRequest{UserID: uuid.NewString(), SessionID: uuid.NewString(), MessageID: "m", Message: "Which tags?", Locale: "en", History: []agent.ChatHistoryMessage{{Role: "user", Content: "Show tags"}, {Role: "assistant", Content: "Here.", ToolSteps: [][]agent.HistoryToolCall{{call}}}}}
		if err := a.Stream(t.Context(), req, &captureSink{}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(m.requests[0].body, "Sample tag"); got != (revoked == "") {
			t.Errorf("revoked %q, replayed=%t", revoked, got)
		}
	}
}
