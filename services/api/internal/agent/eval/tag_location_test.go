package eval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type locationConfirmation struct {
	captureSink
	handle func(agent.SSEEvent) error
}

func (s *locationConfirmation) Send(e agent.SSEEvent) error {
	if err := s.handle(e); err != nil {
		return err
	}
	return s.captureSink.Send(e)
}

func TestUpdateTagLocationModelResult(t *testing.T) {
	for _, mode := range []string{"live", "prior_action", "first_link"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			pool := testdb.Open(t)
			seed := testdb.SeedOutings(t, pool)
			var tag string
			if err := pool.QueryRow(ctx, `INSERT INTO tags(user_id,name,lat,lng) VALUES ($1,'Studio',42.876543,41.765432) RETURNING id`, seed.UserID).Scan(&tag); err != nil {
				t.Fatal(err)
			}
			db := &database.DB{Pool: pool}
			reg := newFixtureRegistry()
			runtime := productionRuntime(reg, writeSettings(reg)["writes_on_all"])
			runtime.Deps.DB = db
			runtime.Deps.Audit = agent.NewAuditWriter(db)
			runtime.Deps.Confirm = agent.NewConfirmationManager(time.Minute)
			args := json.RawMessage(`{"tag_id":"` + tag + `","fields":{"lat":null,"lng":null}}`)
			sink := &locationConfirmation{handle: func(e agent.SSEEvent) error {
				switch e.Type {
				case agent.EventToolConfirmRequest:
					if !runtime.Deps.Confirm.ResolveChat(ctx, seed.UserID, harnessSessionID, agent.ChatAnswer{ToolCallID: e.ToolCallID, ConfirmationID: e.ConfirmationID, Confirmed: true}) {
						return errors.New("not confirmed")
					}
				case agent.EventToolConfirmed:
					if mode == "first_link" {
						if _, err := db.AssignActivitiesToTag(ctx, tag, seed.UserID, []string{seed.Activities["triathlon"]}); err != nil {
							return err
						}
					}
				}
				return nil
			}}
			model := newScriptedModel([][]scriptedCall{{{Tool: "update_tag", Args: args}}}, "done")
			var reply string
			a := agent.New(agent.Config{
				LLMResolver:  harnessResolver(harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000}),
				ProfileStore: fixtureProfileStore{setting: []byte(`{"base_profile":"custom","overrides":{"tool_exposure":"full","tool_result_limit":1}}`)}, Tools: runtime,
				StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
					for _, m := range params.Messages {
						if m.Role == "tool" && m.ToolCallID == "call_1" {
							reply = m.Content
						}
					}
					return model.stream(ctx, cfg, params)
				},
			})
			// Complete the first turn through its original owner before replay.
			if mode == "prior_action" {
				if _, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{UserID: seed.UserID, SessionID: harnessSessionID, ToolName: "update_tag", ToolCallID: "call_1", Args: args}, sink); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.Stream(ctx, agent.ChatRequest{UserID: seed.UserID, SessionID: harnessSessionID, MessageID: "m", Message: "Remove the location from my tag.", Locale: "en"}, sink); err != nil {
				t.Fatal(err)
			}
			var status agent.ResultStatus
			if json.Unmarshal([]byte(reply), &status) != nil || utf8.RuneCountInString(reply) > 200 {
				t.Fatalf("invalid result %s", reply)
			}
			if mode == "first_link" {
				if status.ReasonCode != "invalid_input" || !strings.Contains(reply, "new request") {
					t.Fatal(reply)
				}
			} else if status.Outcome != "succeeded" || status.Source != mode {
				t.Fatal(reply)
			}
			history, err := json.Marshal(sink.events)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range []string{"42.876543", "41.765432"} {
				if strings.Contains(reply+string(history), marker) {
					t.Fatal("stored coordinate in chat")
				}
			}
		})
	}
}
