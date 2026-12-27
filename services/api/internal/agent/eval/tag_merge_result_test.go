package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// To exercise the prior-action path, finish the confirmed action before
// the chat resumes. The chat then reads the same action by its ID.
type tagConfirmationSink struct {
	captureSink
	ctx         context.Context
	runtime     *tools.AgentToolRuntime
	user        string
	finishFirst bool
}

func (s *tagConfirmationSink) Send(e agent.SSEEvent) error {
	switch e.Type {
	case agent.EventToolConfirmRequest:
		if !s.runtime.Deps.Confirm.ResolveForUser(s.ctx, s.user, harnessSessionID, e.ToolCallID, agent.ConfirmResponse{Confirmed: true}) {
			return errors.New("confirmation not pending")
		}
	case agent.EventToolConfirmed:
		if s.finishFirst {
			_, err := s.runtime.ExecuteConfirmed(s.ctx, tools.ToolExecutionRequest{UserID: s.user, SessionID: harnessSessionID, ToolName: e.Tool, ToolCallID: e.ToolCallID})
			if err != nil {
				return err
			}
		}
	}
	return s.captureSink.Send(e)
}

func TestTagMergeResultBudget(t *testing.T) {
	for _, prior := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior=%t", prior), func(t *testing.T) {
			ctx := t.Context()
			pool := testdb.Open(t)
			seed := testdb.SeedOutings(t, pool)
			db := &database.DB{Pool: pool}
			source, err := db.CreateTag(ctx, seed.UserID, "Empty", "#111111", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			reg := newFixtureRegistry()
			runtime := productionRuntime(reg, writeSettings(reg)["writes_on_all"])
			runtime.Deps.DB = db
			runtime.Deps.Audit = agent.NewAuditWriter(db)
			runtime.Deps.Confirm = agent.NewConfirmationManager(time.Minute)
			args := fmt.Appendf(nil, `{"source_tag_id":%q,"target_tag_id":%q}`, source.ID, seed.Brick)
			script := newScriptedModel([][]scriptedCall{{{Tool: "merge_tags", Args: args}}}, "done")
			var reply string
			a := agent.New(agent.Config{
				LLMResolver:  harnessResolver(harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000}),
				ProfileStore: fixtureProfileStore{setting: []byte(`{"base_profile":"custom","overrides":{"tool_exposure":"full","tool_result_limit":1}}`)}, Tools: runtime,
				StreamChat: func(ctx context.Context, cfg agent.LLMConfig, p llmwire.ChatRequest) agent.ChatStream {
					for _, m := range p.Messages {
						if m.Role == "tool" && m.ToolCallID == "call_1" {
							reply = m.Content
						}
					}
					return script.stream(ctx, cfg, p)
				},
			})
			sink := &tagConfirmationSink{ctx: ctx, runtime: runtime, user: seed.UserID, finishFirst: prior}
			if err := a.Stream(ctx, agent.ChatRequest{UserID: seed.UserID, SessionID: harnessSessionID, MessageID: "m", Message: "Merge these tags.", Locale: "en"}, sink); err != nil {
				t.Fatal(err)
			}
			var status agent.ResultStatus
			if err := json.Unmarshal([]byte(reply), &status); err != nil || status.Outcome != agent.OutcomeSucceeded || (status.Source == agent.SourcePriorAction) != prior || status.ReasonCode != "" || utf8.RuneCountInString(reply) > 200 || strings.Contains(reply, "warning") {
				t.Fatalf("model reply=%s err=%v", reply, err)
			}
		})
	}
}
