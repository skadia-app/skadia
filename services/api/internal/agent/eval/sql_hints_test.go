package eval

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

const sqlAreaText = "Read-only SQL queries"

// TestSQLDefinitionArrivesWithItsColumns loads the query tool into a small
// model's empty conversation. The definition has to arrive whole.
func TestSQLDefinitionArrivesWithItsColumns(t *testing.T) {
	reg := newFixtureRegistry()
	tool, _ := reg.Get("run_sql")
	for _, mode := range []string{agent.ExposureIndex, agent.ExposureDomains} {
		for _, load := range []string{`{"names":["run_sql"]}`, `{"areas":["other"]}`} {
			t.Run(mode+load, func(t *testing.T) {
				m := sqlHintsTurn(t, "small", mode, true, [][]scriptedCall{{{Tool: agent.MetaToolLoadTools, Args: json.RawMessage(load)}}})
				first, loaded := wireRequest(t, m.requests[0]), wireRequest(t, m.requests[1])
				if !strings.Contains(first.Messages[0].Content, sqlAreaText) {
					t.Error("the first request does not say that queries are possible")
				}
				if result := m.requests[1].Results[0]; strings.Contains(result, "not_loaded_for_budget") {
					t.Errorf("load result: %s", result)
				}
				i := slices.IndexFunc(loaded.Tools, func(def llmwire.ToolDefinition) bool { return def.Name == "run_sql" })
				if i < 0 || loaded.Tools[i].Description != tool.Description {
					t.Errorf("incomplete definition among %v", m.requests[1].Tools)
				}
			})
		}
	}
}

func TestSQLIsNotAdvertisedWhenItIsOff(t *testing.T) {
	for _, mode := range []string{agent.ExposureFull, agent.ExposureIndex, agent.ExposureDomains} {
		m := sqlHintsTurn(t, "small", mode, false, nil)
		for _, text := range []string{"run_sql", sqlAreaText} {
			if strings.Contains(m.requests[0].body, text) {
				t.Errorf("%s: the first request contains %q", mode, text)
			}
		}
	}
}

func sqlHintsTurn(t *testing.T, profile, mode string, sql bool, script [][]scriptedCall) *scriptedModel {
	t.Helper()
	setting, _ := json.Marshal(map[string]any{"base_profile": profile, "overrides": map[string]any{"tool_exposure": mode, "enable_sql_agent": sql}})
	conn := titleConnection
	conn.ContextWindow = presetContextWindow(t, profile)
	m := newScriptedModel(script, "done")
	a := agent.New(agent.Config{
		LLMResolver: harnessResolver(conn), ProfileStore: fixtureProfileStore{setting: setting},
		Skills: loadHarnessSkills(t), Tools: productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings()),
		StreamChat: m.stream, Now: scenarioDay,
	})
	if err := a.Stream(t.Context(), agent.ChatRequest{UserID: harnessUserID, SessionID: harnessSessionID, MessageID: "m", Message: "Hello", Locale: "en"}, &captureSink{}); err != nil {
		t.Fatal(err)
	}
	if !m.completed() || len(m.requests) <= len(script) {
		t.Fatalf("requests=%d missing=%v", len(m.requests), m.missing)
	}
	return m
}

func wireRequest(t *testing.T, request modelRequest) llmwire.ChatRequest {
	t.Helper()
	var out llmwire.ChatRequest
	if err := json.Unmarshal([]byte(request.body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
