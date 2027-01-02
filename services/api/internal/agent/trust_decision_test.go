package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

const (
	decisionUser    = "00000000-0000-4000-8000-0000000000d1"
	decisionSession = "00000000-0000-4000-8000-0000000000d2"
)

var (
	decisionModelA = LLMConfig{BackendType: "openai", BaseURL: "https://llm.example.test/v1", Model: "model-a"}
	decisionModelB = LLMConfig{BackendType: "openai", BaseURL: "https://llm.example.test/v1", Model: "model-b"}
)

var (
	impactSingleWrite = WriteImpact{Objects: 1, ObjectsKnown: true}
	impactDestructive = WriteImpact{Destructive: true, Objects: 1, ObjectsKnown: true}
	impactBroad       = WriteImpact{Broad: true, Objects: 1, ObjectsKnown: true}
	impactThree       = WriteImpact{Objects: 3, ObjectsKnown: true}
	impactTwentyFive  = WriteImpact{Objects: 25, ObjectsKnown: true}
	impactTwentySix   = WriteImpact{Objects: 26, ObjectsKnown: true}
	impactUnknown     = WriteImpact{}
)

type decisionSetup struct {
	level         TrustLevel // stored level of model A
	cap           string     // raw instance cap; "" = not stored
	sessionGrant  bool       // session grant for model A
	foreignStored bool       // session mark set before the turn
}

func newDecisionStore(t *testing.T, setup decisionSetup) *MemoryTrustStore {
	t.Helper()
	ctx := context.Background()
	store := NewMemoryTrustStore()
	store.AddSession(decisionUser, decisionSession)
	identity, err := ModelIdentityFor(decisionModelA)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if setup.level != "" {
		if err := store.SetModelLevel(ctx, decisionUser, identity, setup.level); err != nil {
			t.Fatalf("SetModelLevel: %v", err)
		}
	}
	if setup.cap != "" {
		store.SetMaxAutoConfirmSetting(setup.cap)
	}
	if setup.sessionGrant {
		if err := store.SetSessionAutoConfirm(ctx, decisionUser, decisionSession, identity.Hash); err != nil {
			t.Fatalf("SetSessionAutoConfirm: %v", err)
		}
	}
	if setup.foreignStored {
		if err := store.MarkForeignContentSeen(ctx, decisionUser, decisionSession); err != nil {
			t.Fatalf("MarkForeignContentSeen: %v", err)
		}
	}
	return store
}

func TestWriteTrustDecisionTable(t *testing.T) {
	type tc struct {
		name       string
		setup      decisionSetup
		model      LLMConfig
		choiceStep bool
		foreignNow bool // third-party text earlier in this turn
		impact     WriteImpact
		wantAuto   bool
		wantSource string
		wantReason string
	}
	cases := []tc{
		// No level: everything asks.
		{name: "ask/single", setup: decisionSetup{level: TrustAsk}, impact: impactSingleWrite, wantReason: AutoConfirmModelNotTrusted},
		{name: "ask/unknown", setup: decisionSetup{}, impact: impactUnknown, wantReason: AutoConfirmModelNotTrusted},

		// auto_single: exactly one object, not destructive, not broad.
		{name: "auto_single/single", setup: decisionSetup{level: TrustAutoSingle}, impact: impactSingleWrite, wantAuto: true, wantSource: ConfirmSourceAutoSingle},
		{name: "auto_single/destructive", setup: decisionSetup{level: TrustAutoSingle}, impact: impactDestructive, wantReason: AutoConfirmNotSingleObject},
		{name: "auto_single/broad", setup: decisionSetup{level: TrustAutoSingle}, impact: impactBroad, wantReason: AutoConfirmNotSingleObject},
		{name: "auto_single/three objects", setup: decisionSetup{level: TrustAutoSingle}, impact: impactThree, wantReason: AutoConfirmNotSingleObject},
		{name: "auto_single/unknown count", setup: decisionSetup{level: TrustAutoSingle}, impact: impactUnknown, wantReason: AutoConfirmNotSingleObject},
		{name: "auto_single/zero objects", setup: decisionSetup{level: TrustAutoSingle}, impact: WriteImpact{Objects: 0, ObjectsKnown: true}, wantReason: AutoConfirmNotSingleObject},

		// auto_all (cap auto_all): all writes up to 25 known objects.
		{name: "auto_all/single", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactSingleWrite, wantAuto: true, wantSource: ConfirmSourceAutoAll},
		{name: "auto_all/destructive", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactDestructive, wantAuto: true, wantSource: ConfirmSourceAutoAll},
		{name: "auto_all/broad", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactBroad, wantAuto: true, wantSource: ConfirmSourceAutoAll},
		{name: "auto_all/25 objects", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactTwentyFive, wantAuto: true, wantSource: ConfirmSourceAutoAll},
		{name: "auto_all/26 objects", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactTwentySix, wantReason: AutoConfirmObjectLimit},
		{name: "auto_all/unknown count", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, impact: impactUnknown, wantReason: AutoConfirmObjectLimit},

		// Instance cap.
		{name: "cap default lowers auto_all", setup: decisionSetup{level: TrustAutoAll}, impact: impactThree, wantReason: AutoConfirmNotSingleObject},
		{name: "cap default auto_all single", setup: decisionSetup{level: TrustAutoAll}, impact: impactSingleWrite, wantAuto: true, wantSource: ConfirmSourceAutoSingle},
		{name: "cap ask", setup: decisionSetup{level: TrustAutoAll, cap: "ask"}, impact: impactSingleWrite, wantReason: AutoConfirmInstanceLimit},
		{name: "cap invalid", setup: decisionSetup{level: TrustAutoSingle, cap: "everything"}, impact: impactSingleWrite, wantReason: AutoConfirmInstanceLimit},
		{name: "cap auto_single with auto_all level", setup: decisionSetup{level: TrustAutoAll, cap: "auto_single"}, impact: impactTwentyFive, wantReason: AutoConfirmNotSingleObject},

		// Session grant: auto_single for model A, never more.
		{name: "session/single", setup: decisionSetup{sessionGrant: true}, impact: impactSingleWrite, wantAuto: true, wantSource: ConfirmSourceAutoSession},
		{name: "session/three objects", setup: decisionSetup{sessionGrant: true, cap: "auto_all"}, impact: impactThree, wantReason: AutoConfirmNotSingleObject},
		{name: "session/destructive", setup: decisionSetup{sessionGrant: true}, impact: impactDestructive, wantReason: AutoConfirmNotSingleObject},
		{name: "session/cap ask", setup: decisionSetup{sessionGrant: true, cap: "ask"}, impact: impactSingleWrite, wantReason: AutoConfirmInstanceLimit},
		{name: "session/model auto_all wins", setup: decisionSetup{sessionGrant: true, level: TrustAutoAll, cap: "auto_all"}, impact: impactThree, wantAuto: true, wantSource: ConfirmSourceAutoAll},
		{name: "session/model auto_single source", setup: decisionSetup{sessionGrant: true, level: TrustAutoSingle}, impact: impactSingleWrite, wantAuto: true, wantSource: ConfirmSourceAutoSingle},
		{name: "session/other model", setup: decisionSetup{sessionGrant: true}, model: decisionModelB, impact: impactSingleWrite, wantReason: AutoConfirmModelNotTrusted},

		// Another model starts at ask.
		{name: "other model/auto_all stored for A", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, model: decisionModelB, impact: impactSingleWrite, wantReason: AutoConfirmModelNotTrusted},

		// Choice step always asks.
		{name: "choice step/auto_single", setup: decisionSetup{level: TrustAutoSingle}, choiceStep: true, impact: impactSingleWrite, wantReason: AutoConfirmChoiceStep},
		{name: "choice step/auto_all", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, choiceStep: true, impact: impactSingleWrite, wantReason: AutoConfirmChoiceStep},
		{name: "choice step/session", setup: decisionSetup{sessionGrant: true}, choiceStep: true, impact: impactSingleWrite, wantReason: AutoConfirmChoiceStep},

		// Third-party text: every write asks, in every level.
		{name: "foreign stored/auto_single", setup: decisionSetup{level: TrustAutoSingle, foreignStored: true}, impact: impactSingleWrite, wantReason: AutoConfirmForeignContent},
		{name: "foreign stored/auto_all", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all", foreignStored: true}, impact: impactSingleWrite, wantReason: AutoConfirmForeignContent},
		{name: "foreign stored/session", setup: decisionSetup{sessionGrant: true, foreignStored: true}, impact: impactSingleWrite, wantReason: AutoConfirmForeignContent},
		{name: "foreign this turn/auto_all", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all"}, foreignNow: true, impact: impactSingleWrite, wantReason: AutoConfirmForeignContent},
		{name: "foreign and choice step", setup: decisionSetup{level: TrustAutoAll, cap: "auto_all", foreignStored: true}, choiceStep: true, impact: impactSingleWrite, wantReason: AutoConfirmForeignContent},
		{name: "foreign but not trusted", setup: decisionSetup{foreignStored: true}, impact: impactSingleWrite, wantReason: AutoConfirmModelNotTrusted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			store := newDecisionStore(t, c.setup)
			model := c.model
			if model.Model == "" {
				model = decisionModelA
			}
			turn := NewWriteTrustTurn(store, decisionUser, decisionSession, model)
			if c.foreignNow {
				turn.MarkForeignContent(ctx)
			}
			got := turn.Decide(ctx, c.choiceStep, c.impact)
			if got.Auto != c.wantAuto || got.Source != c.wantSource || got.Reason != c.wantReason {
				t.Fatalf("Decide = %+v, want auto=%v source=%q reason=%q", got, c.wantAuto, c.wantSource, c.wantReason)
			}
		})
	}
}

func TestWriteTrustPerMessageLimit(t *testing.T) {
	ctx := context.Background()
	for _, level := range []TrustLevel{TrustAutoSingle, TrustAutoAll} {
		t.Run(string(level), func(t *testing.T) {
			store := newDecisionStore(t, decisionSetup{level: level, cap: "auto_all"})
			turn := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
			for i := 1; i <= MaxAutoConfirmsPerMessage; i++ {
				if d := turn.Decide(ctx, false, impactSingleWrite); !d.Auto {
					t.Fatalf("write %d asked: %+v", i, d)
				}
			}
			if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto || d.Reason != AutoConfirmMessageLimit {
				t.Fatalf("write %d = %+v, want ask (message_limit)", MaxAutoConfirmsPerMessage+1, d)
			}
			// Asking writes do not count; a new message starts again.
			next := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
			if d := next.Decide(ctx, false, impactSingleWrite); !d.Auto {
				t.Fatalf("first write of the next message asked: %+v", d)
			}
		})
	}
}

func TestWriteTrustAskingWritesDoNotUseTheLimit(t *testing.T) {
	ctx := context.Background()
	store := newDecisionStore(t, decisionSetup{level: TrustAutoSingle})
	turn := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
	for range 10 {
		if d := turn.Decide(ctx, false, impactThree); d.Auto {
			t.Fatalf("multi-object write ran automatically: %+v", d)
		}
	}
	for i := 1; i <= MaxAutoConfirmsPerMessage; i++ {
		if d := turn.Decide(ctx, false, impactSingleWrite); !d.Auto {
			t.Fatalf("single write %d asked: %+v", i, d)
		}
	}
}

func TestWriteTrustForeignContentPersistsAcrossTurns(t *testing.T) {
	ctx := context.Background()
	store := newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"})
	first := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
	first.MarkForeignContent(ctx)
	state, err := store.SessionState(ctx, decisionUser, decisionSession)
	if err != nil || state.ForeignContentSeenAt == nil {
		t.Fatalf("session state = %+v, %v; want foreign mark stored", state, err)
	}
	next := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
	if d := next.Decide(ctx, false, impactSingleWrite); d.Auto || d.Reason != AutoConfirmForeignContent {
		t.Fatalf("next turn = %+v, want ask (foreign_content)", d)
	}
}

// failingTrustStore fails one method; the others delegate.
type failingTrustStore struct {
	TrustStore
	fail string
}

var errTrustStoreDown = errors.New("trust store down")

func (s failingTrustStore) ModelLevel(ctx context.Context, userID, hash string) (TrustLevel, error) {
	if s.fail == "model" {
		return TrustAutoAll, errTrustStoreDown
	}
	return s.TrustStore.ModelLevel(ctx, userID, hash)
}

func (s failingTrustStore) SessionState(ctx context.Context, userID, sessionID string) (SessionTrustState, error) {
	if s.fail == "session" {
		return SessionTrustState{}, errTrustStoreDown
	}
	return s.TrustStore.SessionState(ctx, userID, sessionID)
}

func (s failingTrustStore) MaxAutoConfirmLevel(ctx context.Context) (TrustLevel, error) {
	if s.fail == "cap" {
		return TrustAutoAll, errTrustStoreDown
	}
	return s.TrustStore.MaxAutoConfirmLevel(ctx)
}

func (s failingTrustStore) MarkForeignContentSeen(ctx context.Context, userID, sessionID string) error {
	if s.fail == "mark" {
		return errTrustStoreDown
	}
	return s.TrustStore.MarkForeignContentSeen(ctx, userID, sessionID)
}

func TestWriteTrustFailsClosed(t *testing.T) {
	ctx := context.Background()
	for _, fail := range []string{"model", "session", "cap"} {
		t.Run(fail, func(t *testing.T) {
			store := failingTrustStore{TrustStore: newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"}), fail: fail}
			turn := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
			if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto || d.Reason != AutoConfirmUnavailable {
				t.Fatalf("Decide = %+v, want ask (unavailable)", d)
			}
		})
	}
	t.Run("unknown session", func(t *testing.T) {
		store := newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"})
		turn := NewWriteTrustTurn(store, decisionUser, "00000000-0000-4000-8000-0000000000ff", decisionModelA)
		if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto {
			t.Fatalf("Decide for a foreign session = %+v, want ask", d)
		}
	})
	t.Run("other user", func(t *testing.T) {
		store := newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"})
		turn := NewWriteTrustTurn(store, "00000000-0000-4000-8000-0000000000ee", decisionSession, decisionModelA)
		if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto {
			t.Fatalf("Decide for another user = %+v, want ask", d)
		}
	})
	t.Run("invalid model identity", func(t *testing.T) {
		store := newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"})
		turn := NewWriteTrustTurn(store, decisionUser, decisionSession, LLMConfig{Model: "model-a"})
		if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto || d.Reason != AutoConfirmUnavailable {
			t.Fatalf("Decide = %+v, want ask (unavailable)", d)
		}
	})
	t.Run("nil store and nil turn", func(t *testing.T) {
		if d := NewWriteTrustTurn(nil, decisionUser, decisionSession, decisionModelA).Decide(ctx, false, impactSingleWrite); d.Auto {
			t.Fatalf("Decide without store = %+v", d)
		}
		var turn *WriteTrustTurn
		if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto {
			t.Fatalf("Decide on nil turn = %+v", d)
		}
		turn.MarkForeignContent(ctx)
	})
	t.Run("mark write fails", func(t *testing.T) {
		store := failingTrustStore{TrustStore: newDecisionStore(t, decisionSetup{level: TrustAutoAll, cap: "auto_all"}), fail: "mark"}
		turn := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
		turn.MarkForeignContent(ctx)
		if d := turn.Decide(ctx, false, impactSingleWrite); d.Auto || d.Reason != AutoConfirmForeignContent {
			t.Fatalf("Decide after failed mark = %+v, want ask (foreign_content)", d)
		}
	})
}

func TestWriteTrustSessionGrantOffer(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		setup  decisionSetup
		impact WriteImpact
		want   bool
	}{
		{decisionSetup{}, impactSingleWrite, true},
		{decisionSetup{}, impactThree, false},
		{decisionSetup{}, impactDestructive, false},
		{decisionSetup{cap: "ask"}, impactSingleWrite, false},
		{decisionSetup{foreignStored: true}, impactSingleWrite, false},
	}
	for i, c := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			turn := NewWriteTrustTurn(newDecisionStore(t, c.setup), decisionUser, decisionSession, decisionModelA)
			if got := turn.Decide(ctx, false, c.impact).SessionGrantOffer; got != c.want {
				t.Fatalf("SessionGrantOffer = %v, want %v", got, c.want)
			}
		})
	}
}

// TestWriteTrustDecisionNamesTheTurnModel: every decision of a turn with a
// trust store carries the identity hash of the turn's model; without a store
// or a valid identity it stays empty.
func TestWriteTrustDecisionNamesTheTurnModel(t *testing.T) {
	ctx := context.Background()
	hashA, err := ModelIdentityFor(decisionModelA)
	if err != nil {
		t.Fatalf("identity A: %v", err)
	}
	hashB, err := ModelIdentityFor(decisionModelB)
	if err != nil {
		t.Fatalf("identity B: %v", err)
	}
	cases := []struct {
		name  string
		setup decisionSetup
		model LLMConfig
		want  string
	}{
		{"asks for model A", decisionSetup{}, decisionModelA, hashA.Hash},
		{"asks for model B", decisionSetup{sessionGrant: true}, decisionModelB, hashB.Hash},
		{"auto for model A", decisionSetup{level: TrustAutoSingle}, decisionModelA, hashA.Hash},
		{"invalid identity", decisionSetup{}, LLMConfig{Model: "model-a"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			turn := NewWriteTrustTurn(newDecisionStore(t, c.setup), decisionUser, decisionSession, c.model)
			if got := turn.Decide(ctx, false, impactSingleWrite).ModelIdentityHash; got != c.want {
				t.Fatalf("ModelIdentityHash = %q, want %q", got, c.want)
			}
		})
	}
	if got := NewWriteTrustTurn(nil, decisionUser, decisionSession, decisionModelA).Decide(ctx, false, impactSingleWrite).ModelIdentityHash; got != "" {
		t.Fatalf("ModelIdentityHash without store = %q, want empty", got)
	}
	var turn *WriteTrustTurn
	if got := turn.Decide(ctx, false, impactSingleWrite).ModelIdentityHash; got != "" {
		t.Fatalf("ModelIdentityHash on nil turn = %q, want empty", got)
	}
}

func TestEffectiveTrustLevel(t *testing.T) {
	cases := []struct {
		model  TrustLevel
		grant  bool
		cap    TrustLevel
		want   TrustLevel
		source string
		reason string
	}{
		{TrustAsk, false, TrustAutoAll, TrustAsk, "", AutoConfirmModelNotTrusted},
		{TrustAutoSingle, false, TrustAutoAll, TrustAutoSingle, ConfirmSourceAutoSingle, ""},
		{TrustAutoAll, false, TrustAutoSingle, TrustAutoSingle, ConfirmSourceAutoSingle, ""},
		{TrustAutoAll, false, TrustAsk, TrustAsk, "", AutoConfirmInstanceLimit},
		{TrustAsk, true, TrustAutoAll, TrustAutoSingle, ConfirmSourceAutoSession, ""},
		{TrustAsk, true, TrustAsk, TrustAsk, "", AutoConfirmInstanceLimit},
		{TrustAutoAll, true, TrustAutoAll, TrustAutoAll, ConfirmSourceAutoAll, ""},
	}
	for _, c := range cases {
		level, source, reason := EffectiveTrustLevel(c.model, c.grant, c.cap)
		if level != c.want || source != c.source || reason != c.reason {
			t.Errorf("EffectiveTrustLevel(%s, %v, %s) = %s/%q/%q, want %s/%q/%q", c.model, c.grant, c.cap, level, source, reason, c.want, c.source, c.reason)
		}
	}
}

// --- agent loop -------------------------------------------------------------

// plainRuntime is a tool runtime without a foreign-text classifier.
type plainRuntime struct{}

func (plainRuntime) ToolCatalog(context.Context, ToolCatalogRequest) ToolCatalog {
	return ToolCatalog{}
}

func (plainRuntime) Execute(context.Context, ToolRuntimeRequest, SSESink) (ToolRuntimeResult, error) {
	return ToolRuntimeResult{}, nil
}

// classifyingRuntime classifies the listed tools as third-party text.
type classifyingRuntime struct {
	plainRuntime
	foreign map[string]bool
}

func (r classifyingRuntime) ResultHasForeignText(tool string, _ json.RawMessage, _ bool) bool {
	return r.foreign[tool]
}

func TestHistoryHasForeignText(t *testing.T) {
	a := &Agent{tools: classifyingRuntime{foreign: map[string]bool{"get_gear_documents": true}}}
	own := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolCalls: []HistoryToolCall{{Tool: "query_activities"}}}}
	if a.historyHasForeignText(own) {
		t.Fatal("own data counted as third-party text")
	}
	unstepped := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolCalls: []HistoryToolCall{{Tool: "get_gear_documents"}}}}
	if !a.historyHasForeignText(unstepped) {
		t.Fatal("stored call without step not detected")
	}
	replayed := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolSteps: [][]HistoryToolCall{{{Tool: "get_gear_documents"}}}}}
	if !a.historyHasForeignText(replayed) {
		t.Fatal("replayed step not detected")
	}
	meta := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolCalls: []HistoryToolCall{{Tool: MetaToolLoadTools}}}}
	if a.historyHasForeignText(meta) {
		t.Fatal("meta tool counted as third-party text")
	}
	unclassified := &Agent{tools: plainRuntime{}}
	if !unclassified.historyHasForeignText(own) {
		t.Fatal("runtime without classifier must count every tool result")
	}
}

// registryClassifyingRuntime classifies like the production runtime: tools
// in own carry none, those in byResult unless the stored result was cleared,
// every other name (unknown ones included) third-party text. Execute returns err for every call.
type registryClassifyingRuntime struct {
	plainRuntime
	own      map[string]bool
	byResult map[string]bool
	err      error
	calls    *[]string
}

func (r registryClassifyingRuntime) ResultHasForeignText(tool string, _ json.RawMessage, cleared bool) bool {
	return !r.own[tool] && (!r.byResult[tool] || !cleared)
}

func (r registryClassifyingRuntime) Execute(_ context.Context, req ToolRuntimeRequest, _ SSESink) (ToolRuntimeResult, error) {
	if r.calls != nil {
		*r.calls = append(*r.calls, req.ToolName)
	}
	return ToolRuntimeResult{Summary: "rows", NoForeignText: r.own[req.ToolName]}, r.err
}

func TestHistoryHasForeignTextSkipsCallsThatNeverRan(t *testing.T) {
	a := &Agent{tools: registryClassifyingRuntime{own: map[string]bool{"query_activities": true}, byResult: map[string]bool{"gear_list": true}}}
	cases := []struct {
		name string
		call HistoryToolCall
		want bool
	}{
		{"hallucinated name", HistoryToolCall{Tool: "invented_tool", NotExecuted: true}, false},
		{"external tool over the step limit", HistoryToolCall{Tool: "get_gear_documents", NotExecuted: true}, false},
		{"executed external tool", HistoryToolCall{Tool: "get_gear_documents"}, true},
		{"unknown name without marker", HistoryToolCall{Tool: "invented_tool"}, true},
		{"unreadable stored calls", HistoryToolCall{Tool: "unreadable_stored_tool_call"}, true},
		{"executed own tool", HistoryToolCall{Tool: "query_activities"}, false},
		{"result that was cleared", HistoryToolCall{Tool: "gear_list", NoForeignText: true}, false},
		{"result without a finding", HistoryToolCall{Tool: "gear_list"}, true},
		{"external tool with a finding", HistoryToolCall{Tool: "get_gear_documents", NoForeignText: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolCalls: []HistoryToolCall{tc.call}}}
			if got := a.historyHasForeignText(calls); got != tc.want {
				t.Fatalf("ToolCalls: historyHasForeignText = %v, want %v", got, tc.want)
			}
			steps := []ChatHistoryMessage{{Role: "assistant", Content: "x", ToolSteps: [][]HistoryToolCall{{tc.call}}}}
			if got := a.historyHasForeignText(steps); got != tc.want {
				t.Fatalf("ToolSteps: historyHasForeignText = %v, want %v", got, tc.want)
			}
		})
	}
}

// Earlier calls count when the loaded history leaves them out. When they cannot
// be loaded, only the running turn asks.
func TestEarlierToolCallsOfTheSessionCount(t *testing.T) {
	a := &Agent{tools: registryClassifyingRuntime{own: map[string]bool{"query_activities": true}, byResult: map[string]bool{"gear_list": true}}}
	for name, tc := range map[string]struct {
		calls      []HistoryToolCall
		err        error
		want       string
		wantStored bool
	}{
		"own data":         {calls: []HistoryToolCall{{Tool: "query_activities"}, {Tool: "gear_list", NoForeignText: true}}},
		"without finding":  {calls: []HistoryToolCall{{Tool: "query_activities"}, {Tool: "gear_list"}}, want: AutoConfirmForeignContent, wantStored: true},
		"cannot be loaded": {err: errors.New("no connection"), want: AutoConfirmUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			store := newDecisionStore(t, decisionSetup{level: TrustAutoSingle})
			turn := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
			a.checkEarlierTurns(t.Context(), ChatRequest{EarlierToolCalls: func(context.Context) ([]HistoryToolCall, error) { return tc.calls, tc.err }}, turn)
			if d := turn.Decide(t.Context(), false, impactSingleWrite); d.Auto != (tc.want == "") || !d.Auto && d.Reason != tc.want {
				t.Errorf("decision: %+v, want %q", d, tc.want)
			}
			state, err := store.SessionState(t.Context(), decisionUser, decisionSession)
			if err != nil || (state.ForeignContentSeenAt != nil) != tc.wantStored {
				t.Errorf("session: %+v, %v", state, err)
			}
		})
	}
}

// TestExecuteToolCallMarksForeignContent: a call that reached the runtime
// marks third-party text whether it succeeded or failed, like the history
// check of later turns; a call of a tool that is not offered never runs, is
// reported as not executed and marks nothing.
func TestExecuteToolCallMarksForeignContent(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		tool         string
		execErr      error
		wantMark     bool
		wantExecuted bool
	}{
		{"external tool succeeds", "get_gear_documents", nil, true, true},
		{"external tool fails", "get_gear_documents", errors.New("upstream error text"), true, true},
		{"own tool fails", "query_activities", errors.New("boom"), false, true},
		{"hallucinated tool", "invented_tool", nil, false, false},
		{"tool not loaded", "search_documents", nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newDecisionStore(t, decisionSetup{level: TrustAutoSingle})
			trust := NewWriteTrustTurn(store, decisionUser, decisionSession, decisionModelA)
			ran := []string{}
			a := &Agent{
				tools:      registryClassifyingRuntime{own: map[string]bool{"query_activities": true}, err: tc.execErr, calls: &ran},
				trustStore: store,
			}
			exposure := &exposureState{loaded: []string{"get_gear_documents", "query_activities"}}
			sink := &captureSink{}
			req := ChatRequest{UserID: decisionUser, SessionID: decisionSession, MessageID: "m1"}
			_, _, _ = a.executeToolCall(ctx, req, pendingToolCall{ID: "c1", Name: tc.tool, Args: `{}`}, 1, sink, exposure, trust, &toolTurn{limit: 1000}, false)

			if got := len(ran) == 1; got != tc.wantExecuted {
				t.Fatalf("runtime calls = %v, want executed %v", ran, tc.wantExecuted)
			}
			if trust.ForeignContentSeen() != tc.wantMark {
				t.Fatalf("turn mark = %v, want %v", trust.ForeignContentSeen(), tc.wantMark)
			}
			state, err := store.SessionState(ctx, decisionUser, decisionSession)
			if err != nil || (state.ForeignContentSeenAt != nil) != tc.wantMark {
				t.Fatalf("stored mark = %+v, %v; want %v", state, err, tc.wantMark)
			}
			var result *SSEEvent
			for i := range sink.events {
				if sink.events[i].Type == EventToolResult {
					result = &sink.events[i]
				}
			}
			if result == nil || result.NotExecuted == tc.wantExecuted {
				t.Fatalf("result event = %+v, want NotExecuted %v", result, !tc.wantExecuted)
			}
		})
	}
}

// TestNotExecutedToolCallReportIsMarked: calls over the per-step limit are
// reported with a result marked as not executed.
func TestNotExecutedToolCallReportIsMarked(t *testing.T) {
	a := &Agent{}
	sink := &captureSink{}
	if _, _, err := a.executeToolCall(t.Context(), ChatRequest{MessageID: "m1"}, pendingToolCall{ID: "c1", Name: "get_gear_documents"}, 1, sink, &exposureState{}, nil, &toolTurn{limit: 1000}, true); err != nil {
		t.Fatalf("reportNotExecutedToolCall: %v", err)
	}
	if len(sink.events) != 2 || sink.events[0].NotExecuted || !sink.events[1].NotExecuted || sink.events[1].Type != EventToolResult {
		t.Fatalf("events = %+v, want call and a result marked as not executed", sink.events)
	}
}
