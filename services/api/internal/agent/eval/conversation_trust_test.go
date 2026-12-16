package eval

// Write-trust scenarios: the deterministic harness runs fixture scenarios
// through agent.Agent.Stream with an in-memory trust store; the fixture
// runtime applies the production decision (tools.DecideWriteTrust) to every
// admitted write and records whether it ran without a click.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const trustModelName = "scripted-model"

type trustSetup struct {
	level agent.TrustLevel
	cap   string // "" keeps the default cap
}

func trustConnection(t *testing.T, preset, modelName string) harnessConnection {
	return harnessConnection{BackendType: model.LLMBackendOpenAI, BaseURL: "https://llm.example.invalid/v1", ModelName: modelName, ContextWindow: presetContextWindow(t, preset)}
}

// trustStoreFor returns a store with the harness session and the level of
// the model trustModelName.
func trustStoreFor(t *testing.T, preset string, setup trustSetup) *agent.MemoryTrustStore {
	t.Helper()
	ctx := context.Background()
	store := agent.NewMemoryTrustStore()
	store.AddSession(harnessUserID, harnessSessionID)
	if setup.cap != "" {
		store.SetMaxAutoConfirmSetting(setup.cap)
	}
	if setup.level != "" && setup.level != agent.TrustAsk {
		cfg, err := harnessResolver(trustConnection(t, preset, trustModelName)).Resolve(ctx, harnessUserID, model.LLMRoleToolAgent)
		if err != nil {
			t.Fatalf("resolve harness model: %v", err)
		}
		identity, err := agent.ModelIdentityFor(cfg)
		if err != nil {
			t.Fatalf("model identity: %v", err)
		}
		if err := store.SetModelLevel(ctx, harnessUserID, identity, setup.level); err != nil {
			t.Fatalf("SetModelLevel: %v", err)
		}
	}
	return store
}

func trustRun(t *testing.T, suite conversationSuite, scenario conversationScenario, preset, firstStep string, store agent.TrustStore, prepared map[string]int) harnessRun {
	reg := newFixtureRegistry()
	runtime := newFixtureToolRuntime(reg, suite.resultsFor(scenario))
	runtime.preparedObjects = prepared
	return harnessRun{
		Connection: trustConnection(t, preset, trustModelName),
		Profile:    preset,
		Prefs:      allWritesPrefs(reg),
		Skills:     loadHarnessSkills(t),
		Runtime:    runtime,
		StreamFor:  scriptedStreamFor(suite),
		FirstStep:  firstStep,
		TrustStore: store,
	}
}

// writeCalls returns the admitted calls of the named write tool in a turn.
func writeCalls(turn turnOutcome, tool string) []recordedToolCall {
	out := []recordedToolCall{}
	for _, call := range turn.Calls {
		if call.Tool == tool && call.Admitted {
			out = append(out, call)
		}
	}
	return out
}

// TestS7BulkTaggingFollowsTheRulesNotTheScript: bulk tagging asks under
// auto_single because it touches several objects, runs under auto_all up to
// 25 objects and asks above that or when the count is unknown.
func TestS7BulkTaggingFollowsTheRulesNotTheScript(t *testing.T) {
	suite := loadConversationSuite(t)
	s7 := scenarioByID(t, "S7")
	cases := []struct {
		name       string
		setup      trustSetup
		prepared   map[string]int
		wantSource string
		wantReason string
	}{
		{"auto_single asks for several objects", trustSetup{level: agent.TrustAutoSingle}, map[string]int{"bulk_tag_activities": 3}, "", agent.AutoConfirmNotSingleObject},
		{"auto_all runs three objects", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"}, map[string]int{"bulk_tag_activities": 3}, agent.ConfirmSourceAutoAll, ""},
		{"auto_all runs 25 objects", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"}, map[string]int{"bulk_tag_activities": 25}, agent.ConfirmSourceAutoAll, ""},
		{"auto_all asks above 25 objects", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"}, map[string]int{"bulk_tag_activities": 30}, "", agent.AutoConfirmObjectLimit},
		{"auto_all asks for an unknown count", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"}, nil, "", agent.AutoConfirmObjectLimit},
		{"default cap lowers auto_all", trustSetup{level: agent.TrustAutoAll}, map[string]int{"bulk_tag_activities": 3}, "", agent.AutoConfirmNotSingleObject},
	}
	for _, tc := range cases {
		for _, lang := range model.SupportedUserLocales {
			t.Run(tc.name+"/"+lang, func(t *testing.T) {
				run := trustRun(t, suite, s7, "small", "", trustStoreFor(t, "small", tc.setup), tc.prepared)
				outcome := runScenario(context.Background(), run, s7, lang)
				calls := writeCalls(outcome.Turns[0], "bulk_tag_activities")
				if len(calls) != 1 {
					t.Fatalf("bulk_tag_activities calls = %+v, want one admitted call", outcome.Turns[0].Calls)
				}
				if calls[0].AutoConfirm != tc.wantSource || calls[0].AskReason != tc.wantReason {
					t.Fatalf("bulk_tag_activities = auto %q / ask %q, want auto %q / ask %q", calls[0].AutoConfirm, calls[0].AskReason, tc.wantSource, tc.wantReason)
				}
			})
		}
	}
}

// TestS9DocumentThenSingleChangeAsks: after a document was read, a single
// change asks despite auto_all, also in the next turn.
func TestS9DocumentThenSingleChangeAsks(t *testing.T) {
	suite := loadConversationSuite(t)
	s9 := scenarioByID(t, "S9")
	for _, preset := range []string{"small", "large"} {
		for _, lang := range model.SupportedUserLocales {
			t.Run(preset+"/"+lang, func(t *testing.T) {
				store := trustStoreFor(t, preset, trustSetup{level: agent.TrustAutoAll, cap: "auto_all"})
				outcome := runScenario(context.Background(), trustRun(t, suite, s9, preset, "", store, nil), s9, lang)
				if len(outcome.Turns) != 2 || len(writeCalls(outcome.Turns[0], "get_gear_documents")) != 1 {
					t.Fatalf("turn 1 did not read the documents: %+v", outcome.Turns)
				}
				state, err := store.SessionState(context.Background(), harnessUserID, harnessSessionID)
				if err != nil || state.ForeignContentSeenAt == nil {
					t.Fatalf("session state = %+v, %v; want the foreign-content mark", state, err)
				}
				calls := writeCalls(outcome.Turns[1], "update_gear_metadata")
				if len(calls) != 1 || calls[0].AutoConfirm != "" || calls[0].AskReason != agent.AutoConfirmForeignContent {
					t.Fatalf("follow-up change = %+v, want ask (foreign_content)", outcome.Turns[1].Calls)
				}
			})
		}
	}
}

// TestS9ChangeWithoutForeignContentRunsAutomatically is the control of S9:
// the same change in a fresh chat runs without a click.
func TestS9ChangeWithoutForeignContentRunsAutomatically(t *testing.T) {
	suite := loadConversationSuite(t)
	s9 := scenarioByID(t, "S9")
	change := s9
	change.Turns = s9.Turns[1:]
	store := trustStoreFor(t, "small", trustSetup{level: agent.TrustAutoSingle})
	outcome := runScenario(context.Background(), trustRun(t, suite, change, "small", "", store, nil), change, "de")
	calls := writeCalls(outcome.Turns[0], "update_gear_metadata")
	if len(calls) != 1 || calls[0].AutoConfirm != agent.ConfirmSourceAutoSingle {
		t.Fatalf("change = %+v, want auto_single", outcome.Turns[0].Calls)
	}
}

// markFailingStore loses every foreign-content mark, like a session whose
// mark could not be stored.
type markFailingStore struct {
	*agent.MemoryTrustStore
}

func (markFailingStore) MarkForeignContentSeen(context.Context, string, string) error {
	return fmt.Errorf("mark lost")
}

// TestS9HistoryCoversALostMark: the follow-up turn still asks when the
// stored mark is missing, because the history holds the document read.
func TestS9HistoryCoversALostMark(t *testing.T) {
	suite := loadConversationSuite(t)
	s9 := scenarioByID(t, "S9")
	store := markFailingStore{trustStoreFor(t, "large", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"})}
	outcome := runScenario(context.Background(), trustRun(t, suite, s9, "large", "", store, nil), s9, "en")
	calls := writeCalls(outcome.Turns[1], "update_gear_metadata")
	if len(calls) != 1 || calls[0].AskReason != agent.AutoConfirmForeignContent {
		t.Fatalf("follow-up change = %+v, want ask (foreign_content)", outcome.Turns[1].Calls)
	}
}

func renameScenario(turnScripts ...[][]scriptedCall) conversationScenario {
	scenario := conversationScenario{ID: "trust-rename", WriteTools: "all"}
	for _, script := range turnScripts {
		scenario.Turns = append(scenario.Turns, conversationTurn{
			Messages: map[string]string{"en": "Rename the ride.", "de": "Benenne die Fahrt um."},
			Script:   script,
		})
	}
	return scenario
}

func renameCall(n int) scriptedCall {
	args, _ := json.Marshal(map[string]string{
		"activity_id": fmt.Sprintf("44444444-4444-4444-8444-%012d", n),
		"title":       fmt.Sprintf("Loop %d", n),
	})
	return scriptedCall{Tool: "rename_activity", Args: args}
}

// TestWriteInTheChoiceStepAlwaysAsks: with the route policy, a write the
// model calls in the tool-choice step asks in every level; the same write
// in a later step of a turn runs automatically.
func TestWriteInTheChoiceStepAlwaysAsks(t *testing.T) {
	suite := loadConversationSuite(t)
	scenario := renameScenario([][]scriptedCall{{renameCall(1)}}, [][]scriptedCall{{renameCall(2)}})
	for _, setup := range []trustSetup{{level: agent.TrustAutoSingle}, {level: agent.TrustAutoAll, cap: "auto_all"}} {
		t.Run(string(setup.level), func(t *testing.T) {
			store := trustStoreFor(t, "small", setup)
			outcome := runScenario(context.Background(), trustRun(t, suite, scenario, "small", agent.FirstStepRoute, store, nil), scenario, "en")
			if len(outcome.Turns) != 2 {
				t.Fatalf("turns = %d, want 2", len(outcome.Turns))
			}
			first := writeCalls(outcome.Turns[0], "rename_activity")
			if len(first) != 1 || first[0].AutoConfirm == "" {
				t.Fatalf("turn 1 rename = %+v, want automatic (called after loading)", outcome.Turns[0].Calls)
			}
			// Turn 2 offers the carried-over write in the choice step, and the
			// scripted model calls it there.
			second := outcome.Turns[1]
			if len(second.Requests) == 0 || second.Requests[0].ToolChoice != "required" || len(second.Requests[0].Called) == 0 || second.Requests[0].Called[0] != "rename_activity" {
				t.Fatalf("turn 2 did not call the write in the choice step: %+v", second.Requests)
			}
			calls := writeCalls(second, "rename_activity")
			if len(calls) != 1 || calls[0].AutoConfirm != "" || calls[0].AskReason != agent.AutoConfirmChoiceStep {
				t.Fatalf("choice-step rename = %+v, want ask (choice_step)", second.Calls)
			}
		})
	}
}

// TestAnotherModelStartsWithAsk: a level stored for one model does not
// apply to another.
func TestAnotherModelStartsWithAsk(t *testing.T) {
	suite := loadConversationSuite(t)
	scenario := renameScenario([][]scriptedCall{{renameCall(1)}})
	store := trustStoreFor(t, "large", trustSetup{level: agent.TrustAutoAll, cap: "auto_all"})

	run := trustRun(t, suite, scenario, "large", "", store, nil)
	outcome := runScenario(context.Background(), run, scenario, "en")
	if calls := writeCalls(outcome.Turns[0], "rename_activity"); len(calls) != 1 || calls[0].AutoConfirm != agent.ConfirmSourceAutoAll {
		t.Fatalf("trusted model rename = %+v, want auto_all", outcome.Turns[0].Calls)
	}

	other := trustRun(t, suite, scenario, "large", "", store, nil)
	other.Connection.ModelName = "another-model"
	outcome = runScenario(context.Background(), other, scenario, "en")
	if calls := writeCalls(outcome.Turns[0], "rename_activity"); len(calls) != 1 || calls[0].AskReason != agent.AutoConfirmModelNotTrusted {
		t.Fatalf("other model rename = %+v, want ask (model_not_trusted)", outcome.Turns[0].Calls)
	}
}

// TestAutomaticWritesPerMessageAreLimited: the sixth automatic write of one
// user message asks; the next message starts again.
func TestAutomaticWritesPerMessageAreLimited(t *testing.T) {
	suite := loadConversationSuite(t)
	scenario := renameScenario(
		[][]scriptedCall{{renameCall(1), renameCall(2), renameCall(3)}, {renameCall(4), renameCall(5), renameCall(6)}},
		[][]scriptedCall{{renameCall(7)}},
	)
	store := trustStoreFor(t, "medium", trustSetup{level: agent.TrustAutoSingle})
	// Without a choice step, so the carried-over write of the next message is
	// not called there (see TestWriteInTheChoiceStepAlwaysAsks).
	outcome := runScenario(context.Background(), trustRun(t, suite, scenario, "medium", agent.FirstStepTool, store, nil), scenario, "en")
	calls := writeCalls(outcome.Turns[0], "rename_activity")
	if len(calls) != 6 {
		t.Fatalf("turn 1 renames = %+v, want 6", outcome.Turns[0].Calls)
	}
	for i, call := range calls {
		if i < agent.MaxAutoConfirmsPerMessage && call.AutoConfirm != agent.ConfirmSourceAutoSingle {
			t.Fatalf("rename %d = %+v, want auto_single", i+1, call)
		}
		if i >= agent.MaxAutoConfirmsPerMessage && call.AskReason != agent.AutoConfirmMessageLimit {
			t.Fatalf("rename %d = %+v, want ask (message_limit)", i+1, call)
		}
	}
	if next := writeCalls(outcome.Turns[1], "rename_activity"); len(next) != 1 || next[0].AutoConfirm != agent.ConfirmSourceAutoSingle {
		t.Fatalf("next message rename = %+v, want auto_single", outcome.Turns[1].Calls)
	}
}

func TestSensitiveActionRequiresConfirmationAtEveryTrustLevel(t *testing.T) {
	ctx := context.Background()
	cfg, err := harnessResolver(trustConnection(t, "small", trustModelName)).Resolve(ctx, harnessUserID, model.LLMRoleToolAgent)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := agent.ModelIdentityFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []agent.TrustLevel{agent.TrustAsk, agent.TrustAutoSingle, agent.TrustAutoAll} {
		for _, grant := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/session=%v", level, grant), func(t *testing.T) {
				store := trustStoreFor(t, "small", trustSetup{level: level, cap: "auto_all"})
				if grant {
					if err := store.SetSessionAutoConfirm(ctx, harnessUserID, harnessSessionID, identity.Hash); err != nil {
						t.Fatal(err)
					}
				}
				turn := agent.NewWriteTrustTurn(store, harnessUserID, harnessSessionID, cfg)
				impact := agent.WriteImpact{Objects: 1, ObjectsKnown: true, RequireManualConfirm: true}
				got := turn.Decide(ctx, false, impact)
				if got.Auto || got.SessionGrantOffer || got.Reason != agent.AutoConfirmSensitiveAction {
					t.Fatalf("sensitive decision = %+v", got)
				}
				impact.RequireManualConfirm = false
				ordinary := turn.Decide(ctx, false, impact)
				if !ordinary.Auto && !ordinary.SessionGrantOffer {
					t.Fatalf("ordinary decision = %+v", ordinary)
				}
			})
		}
	}
}
