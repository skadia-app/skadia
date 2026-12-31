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
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRuleSampleDialog(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	db := &database.DB{Pool: pool}
	reg := newFixtureRegistry()
	runtime := productionRuntime(reg, allWrites(reg))
	runtime.Deps.DB = db
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	runtime.Deps.Audit = agent.NewAuditWriter(db)
	const conditions = `[{"field":"sport_type","op":"eq","value":"running"}]`
	const actions = `[{"action":"set_name","params":{"template":"sample-private"}}]`
	rule, err := db.CreateRule(t.Context(), seed.UserID, &model.AutomationRuleCreate{Name: "Sample", TriggerEvent: "on_import", Conditions: json.RawMessage(conditions), Actions: json.RawMessage(actions)})
	if err != nil {
		t.Fatal(err)
	}
	questions := map[string]string{
		"de": "Wie oft passt die Regel?",
		"en": "How often does this rule match?",
		"es": "¿Cuántas veces se cumple la regla?",
		"fr": "Combien de fois la règle s’applique-t-elle ?",
		"it": "Quante volte si applica la regola?",
	}
	saved := `{"rule_id":"` + rule.ID + `","sample_size":500}`
	draft := `{"rule_body":{"name":"Draft","conditions":` + conditions + `,"actions":` + actions + `},"sample_size":500}`
	variants := map[string]string{
		"saved": saved, "draft": draft,
		"effects": `{"rule_id":"` + rule.ID + `","view":"effects","limit":10}`,
		"invalid": `{"rule_body":{"sample-private":1},"confirmed":true}`,
	}
	for _, window := range []int{4096, 12000} {
		for lang, question := range questions {
			for variant, args := range variants {
				t.Run(fmt.Sprintf("%d-%s-%s", window, lang, variant), func(t *testing.T) {
					checkSampleDialog(t, runtime, seed.UserID, window, lang, question, variant, args)
				})
			}
		}
	}
	t.Run("over-limit", func(t *testing.T) {
		checkSampleDialog(t, runtime, seed.UserID, 4096, "en", questions["en"], "skipped", saved, draft)
	})
}

func checkSampleDialog(t *testing.T, runtime *tools.AgentToolRuntime, userID string, window int, lang, question, variant string, args ...string) {
	const name = "dry_run_rule"
	const follow = "apply_automation_rule_retroactively"
	var calls []scriptedCall
	for _, raw := range args {
		calls = append(calls, scriptedCall{Tool: name, Args: json.RawMessage(raw)})
	}
	script := newScriptedModel([][]scriptedCall{
		{{Tool: agent.MetaToolLoadTools, Args: json.RawMessage(`{"names":["dry_run_rule","apply_automation_rule_retroactively"]}`)}},
		calls,
	}, "done")
	sink := &captureSink{}
	var pair, reply string
	var loaded bool
	profile := "auto"
	if variant == "skipped" {
		// The per-step limit follows capability independently of the context budget.
		profile = "tiny"
	}
	a := agent.New(agent.Config{
		DefaultProfile: profile,
		Skills:         loadHarnessSkills(t),
		LLMResolver:    harnessResolver(harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: window}),
		Tools:          runtime,
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, p llmwire.ChatRequest) agent.ChatStream {
			offered := describeRequest(p, true).Tools
			if slices.Contains(offered, name) && slices.Contains(offered, follow) {
				loaded = true
			}
			raw, _ := json.Marshal(p.Messages)
			if strings.Contains(string(raw), "sample-private") {
				t.Fatal("draft in subsequent request")
			}
			for _, msg := range p.Messages {
				for _, call := range msg.ToolCalls {
					if call.Name == name {
						pair = call.ID
						savedCall := variant == "saved" || variant == "effects" || (variant == "skipped" && strings.Contains(call.Args, "rule_id"))
						if !savedCall && !strings.Contains(call.Args, "[draft]") {
							t.Fatal(call.Args)
						}
					}
				}
				if pair != "" && msg.ToolCallID == pair && msg.Role == "tool" {
					reply = msg.Content
				}
			}
			return script.stream(ctx, cfg, p)
		},
	})
	err := a.Stream(t.Context(), agent.ChatRequest{UserID: userID, SessionID: uuid.NewString(), MessageID: "m", Message: question, Locale: lang}, sink)
	if err != nil || !loaded || !script.completed() || reply == "" {
		for _, req := range script.requests {
			t.Log(req.Tools, req.EstimatedBytes, req.Results)
		}
		t.Fatalf("stream %v loaded %t", err, loaded)
	}
	if variant == "skipped" {
		if !strings.Contains(reply, "per_step_limit") {
			t.Fatal(reply)
		}
	} else if variant == "invalid" {
		if !strings.Contains(reply, "invalid_input") {
			t.Fatal(reply)
		}
	} else if variant == "effects" {
		if !strings.Contains(reply, agent.RuleEffectsCheck) || !strings.Contains(reply, `"total_executable"`) || !strings.Contains(reply, `"effects"`) {
			t.Fatal(reply)
		}
	} else if !strings.Contains(reply, "total_evaluated") || !strings.Contains(reply, "conditions_only") {
		t.Fatal(reply)
	}
	limit := 1000
	if window > 4096 {
		limit = 2400
	}
	if utf8.RuneCountInString(reply) > limit {
		t.Fatalf("budget %d: %s", limit, reply)
	}
	for _, e := range sink.events {
		if e.Tool == name && (len(e.ModelArgs) > 0 || e.ModelResult != "" || strings.Contains(string(e.Args)+e.Summary, "sample-private")) {
			t.Fatal("draft or replay fields on card")
		}
	}
}
