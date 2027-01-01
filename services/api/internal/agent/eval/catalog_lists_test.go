package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestAssistantCatalogInputErrors(t *testing.T) {
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	for _, tc := range []struct{ name, args string }{
		{"list_tags", `{"limit":0}`}, {"list_tags", `{"private-marker":1}`},
		{"list_automation_rules", `{"query":"  "}`}, {"list_automation_rules", `{"rule_id":"private-marker"}`},
	} {
		reply, event := activityReply(t, runtime, harnessUserID, tc.name, tc.args, 1)
		if event.ReasonCode != "invalid_input" || strings.Contains(reply, "private-marker") || !strings.Contains(reply, "invalid_input") {
			t.Errorf("%s: %s", tc.name, reply)
		}
	}
}

// Use the real reader and model requests. Only load a write definition after
// re-reading the selected ID. Loading a definition must never run the tool.
func TestAssistantCatalogDialog(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	ids := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		if _, err := pool.Exec(t.Context(), `INSERT INTO automation_rules(id,user_id,name,priority,conditions,actions,last_warning_code)
			VALUES ($1,$2,'Aster',$3,'[{"field":"distance_m","op":"gt","value":100}]',
			'[{"action":"notify","params":{"template":"example"}}]','task_disabled')`, id, seed.UserID, i); err != nil {
			t.Fatal(err)
		}
	}
	reg := newFixtureRegistry()
	reader := testdb.OpenReadonly(t)
	skills := loadHarnessSkills(t)
	messages := map[string]string{
		"de": "Welche Warnung hat die zweite Regel Aster? Welche Tags habe ich?",
		"en": "Which warning does the second Aster rule have? Which tags do I have?",
		"it": "Quale avviso ha la seconda regola Aster? Quali tag ho?",
		"fr": "Quel avertissement a la deuxième règle Aster ? Quelles étiquettes ai-je ?",
		"es": "¿Qué aviso tiene la segunda regla Aster? ¿Qué etiquetas tengo?",
	}
	for _, profile := range []string{"tiny", "small"} {
		for _, locale := range model.SupportedUserLocales {
			targets := []string{"disable_automation_rule", "update_automation_rule", "dry_run_rule", "disabled", "list_tags"}
			if profile == "tiny" {
				targets = append(targets, "area", "area pages")
			}
			for _, target := range targets {
				t.Run(profile+"/"+locale+"/"+target, func(t *testing.T) {
					settings := writeSettings(reg)["writes_on_all"]
					area, pages := target == "area", target == "area pages"
					switch {
					case area:
						target = "update_automation_rule"
					case pages:
						target = "disable_automation_rule"
					}
					disabled := target == "disabled"
					if disabled {
						settings = agent.DefaultAccessSettings()
						target = "enable_automation_rule"
					}
					runtime := productionRuntime(reg, settings)
					runtime.Deps.Readonly = reader
					conn := titleConnection
					conn.ContextWindow = presetContextWindow(t, profile)
					load := func(name string) []scriptedCall {
						return []scriptedCall{{agent.MetaToolLoadTools, fmt.Appendf(nil, `{"names":[%q]}`, name)}}
					}
					script := [][]scriptedCall{
						load("list_automation_rules"),
						{{"list_automation_rules", json.RawMessage(`{"query":"Aster","limit":1}`)}},
						{{"list_automation_rules", json.RawMessage(`{"query":"Aster","limit":1,"offset":1}`)}},
						{{"list_automation_rules", nil}}, // The previous page supplies the ID.
						load(target),
					}
					if target == "list_tags" {
						script = append(script, []scriptedCall{{target, json.RawMessage(`{}`)}})
					}
					if area {
						// An area can list a tool without fitting its definition.
						// Request the named reader next, within the three-load limit.
						discover := []scriptedCall{{agent.MetaToolLoadTools, json.RawMessage(`{"areas":["automation_tags"]}`)}}
						// Keep both candidates on the default page so the fresh
						// result still fits after loading the area directory.
						script[0], script[1] = discover, load("list_automation_rules")
						script[2] = []scriptedCall{{"list_automation_rules", json.RawMessage(`{"query":"Aster"}`)}}
					}
					if pages {
						// The area directory and two pages leave no room for one more definition.
						discover := []scriptedCall{{agent.MetaToolLoadTools, json.RawMessage(`{"areas":["automation_tags"]}`)}}
						script = append([][]scriptedCall{discover}, script...)
					}
					m := newScriptedModel(script, "…")
					stream := func(ctx context.Context, cfg agent.LLMConfig, p llmwire.ChatRequest) agent.ChatStream {
						if m.next < len(script) && script[m.next][0].Tool == "list_automation_rules" && script[m.next][0].Args == nil {
							want := ids[1:]
							if area {
								want = ids
							}
							id := selectedRuleID(t, describeRequest(p, false), want)
							script[m.next][0].Args = fmt.Appendf(nil, `{"rule_id":%q}`, id)
							// The selected rule moves to first place before the fresh read.
							if _, err := pool.Exec(ctx, `UPDATE automation_rules SET priority=-1 WHERE id=$1`, id); err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() {
								if _, err := pool.Exec(context.Background(), `UPDATE automation_rules SET priority=1 WHERE id=$1`, id); err != nil {
									t.Error(err)
								}
							})
						}
						return m.stream(ctx, cfg, p)
					}
					a := agent.New(agent.Config{LLMResolver: harnessResolver(conn), ProfileStore: fixtureProfileStore{setting: profileSetting(profile)}, Skills: skills, Tools: runtime, StreamChat: stream, Now: scenarioDay})
					sink := &captureSink{}
					err := a.Stream(t.Context(), agent.ChatRequest{UserID: seed.UserID, SessionID: uuid.NewString(), MessageID: "m", Message: messages[locale], Locale: locale}, sink)
					if err != nil || !m.completed() || m.loadCalls != 0 || len(m.requests) != len(script)+1 {
						t.Fatalf("requests=%d extra loads=%d missing=%v error=%v", len(m.requests), m.loadCalls, m.missing, err)
					}
					checkLoadAnswers(t, m.requests)
					if pages {
						afterLoad := m.requests[len(m.requests)-1]
						if answer := lastCatalogResult(t, afterLoad); slices.Contains(afterLoad.Tools, target) || !strings.Contains(answer, `"not_loaded_for_budget":["`+target+`"]`) {
							t.Fatalf("offer %v after %s", afterLoad.Tools, answer)
						}
						return
					}
					checkCatalogDialog(t, m.requests, ids, profile, target, area)
					for _, e := range sink.events {
						if e.Type == agent.EventToolResult && (e.Outcome != agent.OutcomeSucceeded || utf8.RuneCountInString(e.Summary) > 500) {
							t.Fatalf("unexpected result %+v", e)
						}
					}
				})
			}
		}
	}
}

// checkLoadAnswers compares each answer of load_tools with the tools of the
// request that shows it first.
func checkLoadAnswers(t *testing.T, requests []modelRequest) {
	t.Helper()
	for i, request := range requests {
		if len(request.Results) == 0 {
			continue
		}
		var answer struct {
			Loaded             []string `json:"loaded"`
			NotLoadedForBudget []string `json:"not_loaded_for_budget"`
		}
		if json.Unmarshal([]byte(lastCatalogResult(t, request)), &answer) != nil {
			continue
		}
		for _, name := range answer.Loaded {
			if !slices.Contains(request.Tools, name) {
				t.Errorf("request %d: %s reported as loaded, offer %v", i, name, request.Tools)
			}
		}
		for _, name := range answer.NotLoadedForBudget {
			if slices.Contains(request.Tools, name) {
				t.Errorf("request %d: %s refused, offer %v", i, name, request.Tools)
			}
		}
	}
}

func selectedRuleID(t *testing.T, req modelRequest, want []string) string {
	t.Helper()
	var page struct {
		Data struct{ Entries []struct{ ID string } }
	}
	text := lastCatalogResult(t, req)
	if json.Unmarshal([]byte(text), &page) != nil || len(page.Data.Entries) != len(want) {
		t.Fatalf("missing selection: %s", text)
	}
	for i, entry := range page.Data.Entries {
		if entry.ID != want[i] {
			t.Fatalf("unexpected selection order: %s", text)
		}
	}
	return page.Data.Entries[len(page.Data.Entries)-1].ID
}

func checkCatalogDialog(t *testing.T, requests []modelRequest, ids []string, profile, target string, area bool) {
	t.Helper()
	if area {
		directory := lastCatalogResult(t, requests[1])
		if !strings.Contains(requests[0].body, "automation_tags") || !strings.Contains(directory, "list_automation_rules") || !strings.Contains(directory, "list_tags") {
			t.Fatalf("area directory: %s", directory)
		}
	}
	limit := agent.ChatProfileDefaults("auto").Presets[profile].ToolResultLimit * 200
	for i, want := range []string{ids[0], ids[1], ids[1]} {
		if area && i == 0 {
			continue // The directory and named load precede a single page.
		}
		text := lastCatalogResult(t, requests[i+2])
		if utf8.RuneCountInString(text) > limit || !strings.Contains(text, want) || !strings.Contains(text, "task_disabled") || !strings.Contains(text, `"check":"checked"`) {
			t.Fatalf("page %d: %s", i, text)
		}
	}
	afterLoad := requests[5]
	if !strings.Contains(lastCatalogResult(t, requests[4]), `"priority":-1`) {
		t.Fatal("the selected ID was not re-read after the order changed")
	}
	if len(afterLoad.Results) < 2 {
		t.Fatal("lost the rule result or load response")
	}
	evidence := afterLoad.Results[len(afterLoad.Results)-2]
	if !strings.Contains(evidence, `"priority":-1`) || !strings.Contains(evidence, ids[1]) || !strings.Contains(evidence, "task_disabled") {
		t.Fatalf("lost selected rule after loading %s: %s", target, evidence)
	}
	switch target {
	case "enable_automation_rule":
		if slices.Contains(afterLoad.Tools, target) || !strings.Contains(lastCatalogResult(t, afterLoad), "unavailable") {
			t.Fatal("disabled write offered or refusal missing")
		}
	case "update_automation_rule":
		if profile == "tiny" {
			if slices.Contains(afterLoad.Tools, target) || !strings.Contains(lastCatalogResult(t, afterLoad), "not_loaded_for_budget") {
				t.Fatal("missing budget refusal")
			}
			return
		}
		fallthrough
	default:
		if !slices.Contains(afterLoad.Tools, target) {
			t.Fatalf("%s not loaded: %v", target, afterLoad.Tools)
		}
	}
	if target == "list_tags" {
		text := lastCatalogResult(t, requests[6])
		if !strings.Contains(text, `"activity_count":2`) || !strings.Contains(text, `"total":5`) || utf8.RuneCountInString(text) > limit {
			t.Fatalf("tag page: %s", text)
		}
	}
}

func lastCatalogResult(t *testing.T, request modelRequest) string {
	t.Helper()
	if len(request.Results) == 0 {
		t.Fatal("missing tool result")
	}
	return request.Results[len(request.Results)-1]
}
