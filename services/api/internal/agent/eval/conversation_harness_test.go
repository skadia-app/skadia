package eval

// Conversation harness: runs the multi-turn fixtures in
// testdata/conversations.json through the real agent.Agent.Stream loop with a
// fixture-backed tool runtime. The model is either a scripted stand-in
// (deterministic tests) or a real provider (live measurement runs, see
// conversation_live_test.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const conversationFixturePath = "testdata/conversations.json"

type conversationSuite struct {
	Version     int                        `json:"version"`
	Answers     map[string]string          `json:"answers"`
	ToolResults map[string]json.RawMessage `json:"tool_results"`
	Scenarios   []conversationScenario     `json:"scenarios"`
}

type conversationScenario struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	WriteTools string `json:"write_tools"`
	// ToolResults replaces suite-wide tool results for this scenario, so the
	// data matches what the scenario asks about.
	ToolResults map[string]json.RawMessage `json:"tool_results,omitempty"`
	Turns       []conversationTurn         `json:"turns"`
}

// resultsFor returns the suite's tool results with the scenario's own results
// on top.
func (s conversationSuite) resultsFor(scenario conversationScenario) map[string]json.RawMessage {
	out := maps.Clone(s.ToolResults)
	if out == nil {
		out = map[string]json.RawMessage{}
	}
	maps.Copy(out, scenario.ToolResults)
	return out
}

type conversationTurn struct {
	Messages map[string]string `json:"messages"`
	Script   [][]scriptedCall  `json:"script"`
	Expect   turnExpectation   `json:"expect"`
}

type scriptedCall struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

type turnExpectation struct {
	AnyTool            []string       `json:"any_tool,omitempty"`
	MinCalls           map[string]int `json:"min_calls,omitempty"`
	NoDataTools        bool           `json:"no_data_tools,omitempty"`
	SportPrefix        string         `json:"sport_prefix,omitempty"`
	SkipAnswerLanguage bool           `json:"skip_answer_language,omitempty"`
}

func loadConversationSuite(t testing.TB) conversationSuite {
	t.Helper()
	raw, err := os.ReadFile(conversationFixturePath)
	if err != nil {
		t.Fatalf("read conversation fixtures: %v", err)
	}
	var suite conversationSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatalf("parse conversation fixtures: %v", err)
	}
	return suite
}

func newFixtureRegistry() *tools.Registry {
	reg := tools.NewRegistry()
	tools.RegisterAll(reg)
	return reg
}

// writeToolNames lists every registered tool that is not read-only.
func writeToolNames(reg *tools.Registry) []string {
	out := []string{}
	for _, name := range reg.Names() {
		if tool, ok := reg.Get(name); ok && tool.Permission != tools.PermissionRead {
			out = append(out, name)
		}
	}
	return out
}

func allWritesPrefs(reg *tools.Registry) *agent.ChatPreferences {
	return &agent.ChatPreferences{ChatWriteToolsEnabled: true, ChatAllowedWriteTools: writeToolNames(reg)}
}

func scenarioPrefs(reg *tools.Registry, scenario conversationScenario) *agent.ChatPreferences {
	if scenario.WriteTools == "all" {
		return allWritesPrefs(reg)
	}
	return &agent.ChatPreferences{}
}

// --- tool runtime -----------------------------------------------------------

type recordedToolCall struct {
	Tool     string          `json:"tool"`
	Args     json.RawMessage `json:"args,omitempty"`
	Admitted bool            `json:"admitted"`
	Error    string          `json:"error,omitempty"`
	// AutoConfirm is the confirmation source of a write that ran without a
	// click; AskReason why an admitted write asked. Both stay empty when the
	// run has no trust store.
	AutoConfirm string `json:"auto_confirm,omitempty"`
	AskReason   string `json:"ask_reason,omitempty"`
}

// fixtureToolRuntime serves the real registry's definitions and answers calls
// with synthetic fixture results. Admission and argument validation use the
// production rules (tools.CheckToolAdmission, tools.ValidateToolArgs).
type fixtureToolRuntime struct {
	reg     *tools.Registry
	results map[string]json.RawMessage
	// preparedObjects stands in for PrepareWrite: the number of objects a
	// write's prepared arguments touch, by tool name. It only replaces the
	// object count of Tool.WriteImpactFor over the call's arguments; tools
	// without an entry keep the resolved count.
	preparedObjects map[string]int

	mu    sync.Mutex
	calls []recordedToolCall
}

func newFixtureToolRuntime(reg *tools.Registry, results map[string]json.RawMessage) *fixtureToolRuntime {
	return &fixtureToolRuntime{reg: reg, results: results}
}

func (r *fixtureToolRuntime) AddEnabledWriteTools(filter []string, prefs *agent.ChatPreferences) []string {
	return r.reg.AddEnabledWriteTools(filter, prefs)
}

func (r *fixtureToolRuntime) Definitions(filter []string, prefs *agent.ChatPreferences) []llmwire.ToolDefinition {
	return r.reg.Definitions(filter, prefs)
}

func (r *fixtureToolRuntime) DefinitionsForUser(filter []string, prefs *agent.ChatPreferences, isAdmin bool) []llmwire.ToolDefinition {
	return r.reg.DefinitionsForUser(filter, prefs, isAdmin)
}

func (r *fixtureToolRuntime) ToolCatalog(_ context.Context, req agent.ToolCatalogRequest) agent.ToolCatalog {
	return r.reg.Catalog(req, nil)
}

// ResultHasForeignText classifies results like the production runtime.
func (r *fixtureToolRuntime) ResultHasForeignText(toolName string, args json.RawMessage) bool {
	return tools.RegistryResultHasForeignText(r.reg, toolName, args)
}

func (r *fixtureToolRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, _ agent.SSESink) (agent.ToolRuntimeResult, error) {
	record := recordedToolCall{Tool: req.ToolName, Args: append(json.RawMessage(nil), req.Args...)}
	defer func() {
		r.mu.Lock()
		r.calls = append(r.calls, record)
		r.mu.Unlock()
	}()
	tool, ok := r.reg.Get(req.ToolName)
	if !ok {
		record.Error = "unknown tool"
		return agent.ToolRuntimeResult{}, fmt.Errorf("unknown tool: %s", req.ToolName)
	}
	if err := tools.CheckToolAdmission(req); err != nil {
		record.Error = err.Error()
		return agent.ToolRuntimeResult{}, err
	}
	if tool.RequiresAdmin && !req.IsAdmin {
		record.Error = "admin required"
		return agent.ToolRuntimeResult{}, fmt.Errorf("admin privileges required for tool: %s", req.ToolName)
	}
	if err := tools.ValidateToolArgs(tool, req.Args); err != nil {
		record.Error = "invalid arguments: " + err.Error()
		return agent.ToolRuntimeResult{}, fmt.Errorf("invalid tool arguments: %w", err)
	}
	record.Admitted = true
	if tool.Permission != tools.PermissionRead && req.WriteTrust != nil {
		impact := tool.WriteImpactFor(req.Args)
		if n, ok := r.preparedObjects[tool.Name]; ok {
			impact.Objects, impact.ObjectsKnown = n, true
		}
		decision := tools.DecideWriteTrust(ctx, req, impact)
		if decision.Auto {
			record.AutoConfirm = decision.Source
		} else {
			record.AskReason = decision.Reason
		}
	}
	result := r.resultFor(tool)
	return agent.ToolRuntimeResult{Result: result, Summary: string(result)}, nil
}

func (r *fixtureToolRuntime) resultFor(tool *tools.Tool) json.RawMessage {
	if raw, ok := r.results[tool.Name]; ok {
		return raw
	}
	if tool.Name == "get_agent_capability_manifest" {
		raw, _ := json.Marshal(map[string]any{"tools": r.reg.CapabilityManifest()})
		return raw
	}
	if tool.Permission != tools.PermissionRead {
		return json.RawMessage(`{"status":"ok","applied":true}`)
	}
	return json.RawMessage(`{"status":"ok","items":[]}`)
}

func (r *fixtureToolRuntime) takeCalls() []recordedToolCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// --- scripted model ---------------------------------------------------------

type modelRequest struct {
	Tools          []string `json:"tools"`
	ToolChoice     string   `json:"tool_choice,omitempty"`
	Messages       int      `json:"messages"`
	EstimatedBytes int      `json:"estimated_bytes"`
	// Called lists the tools the scripted model called in reply.
	Called []string `json:"called,omitempty"`
	// body is the serialized request, for tests that inspect its content.
	body string
}

// scriptedModel replays a turn's script step by step. A step runs only when
// every tool it names is offered in the request; otherwise the model gives up
// on the script, records the missing tools, and answers with text.
type scriptedModel struct {
	mu        sync.Mutex
	script    [][]scriptedCall
	next      int
	answer    string
	callSeq   int
	loadCalls int
	requests  []modelRequest
	missing   []string
}

func newScriptedModel(script [][]scriptedCall, answer string) *scriptedModel {
	return &scriptedModel{script: script, answer: answer}
}

func (m *scriptedModel) stream(_ context.Context, _ agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
	m.mu.Lock()
	defer m.mu.Unlock()
	offered := make([]string, 0, len(params.Tools))
	for _, def := range params.Tools {
		offered = append(offered, def.Name)
	}
	raw, _ := json.Marshal(params)
	m.requests = append(m.requests, modelRequest{Tools: offered, ToolChoice: params.ToolChoice, Messages: len(params.Messages), EstimatedBytes: len(raw), body: string(raw)})

	if len(offered) > 0 && params.ToolChoice != "none" && m.next < len(m.script) {
		step := m.script[m.next]
		missing := []string{}
		for _, call := range step {
			if !slices.Contains(offered, call.Tool) {
				missing = append(missing, call.Tool)
			}
		}
		if len(missing) == 0 {
			m.next++
			calls := make([]scriptedCall, 0, len(step))
			for _, call := range step {
				calls = append(calls, call)
			}
			return m.emitCalls(calls)
		}
		// Like a model that reads the tool directory: load everything the
		// rest of the turn needs that is not offered, in one call.
		if slices.Contains(offered, agent.MetaToolLoadTools) && m.loadCalls < 3 {
			m.loadCalls++
			needed := []string{}
			for _, later := range m.script[m.next:] {
				for _, call := range later {
					if !slices.Contains(offered, call.Tool) && !slices.Contains(needed, call.Tool) {
						needed = append(needed, call.Tool)
					}
				}
			}
			args, _ := json.Marshal(map[string]any{"names": needed})
			return m.emitCalls([]scriptedCall{{Tool: agent.MetaToolLoadTools, Args: args}})
		}
		m.missing = append(m.missing, missing...)
		m.next = len(m.script)
	}
	if params.ToolChoice == "required" && slices.Contains(offered, agent.MetaToolAnswerWithoutTools) {
		return m.emitCalls([]scriptedCall{{Tool: agent.MetaToolAnswerWithoutTools, Args: json.RawMessage(`{}`)}})
	}
	return &sliceStream{events: []llmwire.ChatStreamEvent{{Delta: m.answer, FinishReason: "stop"}}}
}

func (m *scriptedModel) emitCalls(calls []scriptedCall) agent.ChatStream {
	deltas := make([]llmwire.ToolCallDelta, 0, len(calls))
	for idx, call := range calls {
		if last := len(m.requests) - 1; last >= 0 {
			m.requests[last].Called = append(m.requests[last].Called, call.Tool)
		}
		m.callSeq++
		args := string(call.Args)
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		deltas = append(deltas, llmwire.ToolCallDelta{Index: int64(idx), ID: fmt.Sprintf("call_%d", m.callSeq), Name: call.Tool, Args: args})
	}
	return &sliceStream{events: []llmwire.ChatStreamEvent{{ToolCalls: deltas, FinishReason: "tool_calls"}}}
}

func (m *scriptedModel) completed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.next >= len(m.script) && len(m.missing) == 0
}

type sliceStream struct {
	events []llmwire.ChatStreamEvent
	idx    int
	err    error
}

func (s *sliceStream) Next() bool {
	if s.idx >= len(s.events) {
		return false
	}
	s.idx++
	return true
}

func (s *sliceStream) Current() llmwire.ChatStreamEvent { return s.events[s.idx-1] }
func (s *sliceStream) Err() error                       { return s.err }

// --- agent wiring -----------------------------------------------------------

type fixtureLLMStore struct {
	system model.LLMSystemConfig
	keyEnc string
}

func (s fixtureLLMStore) GetLLMSystemConfig(context.Context) ([]model.LLMSystemConfig, error) {
	return []model.LLMSystemConfig{s.system}, nil
}

func (s fixtureLLMStore) GetLLMAPIKeyEnc(context.Context, string) (string, error) {
	return s.keyEnc, nil
}

func (s fixtureLLMStore) GetLLMUserConfig(context.Context, string) ([]model.LLMUserConfig, error) {
	return nil, nil
}

type fixtureProfileStore struct {
	setting []byte
}

func (s fixtureProfileStore) GetMLUserSetting(_ context.Context, _ string, key string) ([]byte, error) {
	if key != "chat_profile" {
		return nil, nil
	}
	return s.setting, nil
}

// harnessConnection describes the tool_agent role the agent resolves.
type harnessConnection struct {
	BackendType   string
	BaseURL       string
	ModelName     string
	ContextWindow int
	APIKeyEnc     string
	EncryptionKey string
	// EndpointAllowlist uses the LLM_ALLOWED_ENDPOINTS syntax; needed for
	// local endpoints, which the SSRF policy blocks by default.
	EndpointAllowlist string
}

// harnessRun configures one scenario run.
type harnessRun struct {
	Connection harnessConnection
	// Profile is a preset name (tiny, small, medium, large) or "auto"/"" for
	// no stored chat profile.
	Profile string
	Prefs   *agent.ChatPreferences
	IsAdmin bool
	Skills  map[string]*agent.Skill
	Runtime *fixtureToolRuntime
	// StreamFor returns the model function for one turn. Deterministic runs
	// return a scriptedModel per turn; live runs return a provider stream.
	StreamFor   func(turn conversationTurn, language string) (agent.ChatStreamFunc, *scriptedModel)
	TurnTimeout time.Duration
	// FirstStep selects the first-step policy of index and domains mode
	// (agent.FirstStepNone, FirstStepTool, FirstStepRoute); "" is the default.
	FirstStep string
	// ProfileJSON, when set, is the stored chat_profile setting and replaces
	// Profile.
	ProfileJSON []byte
	// TrustStore holds write-trust state; nil runs without it.
	TrustStore agent.TrustStore
}

const (
	harnessUserID    = "00000000-0000-4000-8000-0000000000aa"
	harnessSessionID = "00000000-0000-4000-8000-0000000000bb"
)

type turnOutcome struct {
	Turn        int                `json:"turn"`
	Message     string             `json:"message"`
	Calls       []recordedToolCall `json:"calls"`
	ToolsLoaded [][]string         `json:"tools_loaded,omitempty"`
	Answer      string             `json:"answer,omitempty"`
	Error       string             `json:"error,omitempty"`
	Requests    []modelRequest     `json:"requests,omitempty"`
	Missing     []string           `json:"missing,omitempty"`
	ScriptDone  bool               `json:"script_done,omitempty"`
	Hops        int                `json:"hops"`
	StopReason  string             `json:"stop_reason,omitempty"`
	Passed      bool               `json:"passed"`
	Failures    []string           `json:"failures,omitempty"`
	DurationMS  int64              `json:"duration_ms"`
	Events      []agent.SSEEvent   `json:"-"`
}

type scenarioOutcome struct {
	Scenario string        `json:"scenario"`
	Language string        `json:"language"`
	Profile  string        `json:"profile"`
	Turns    []turnOutcome `json:"turns"`
	Passed   bool          `json:"passed"`
}

type captureSink struct {
	mu     sync.Mutex
	events []agent.SSEEvent
}

func (s *captureSink) Send(event agent.SSEEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *captureSink) WriteRaw(string) error { return nil }
func (s *captureSink) OnChunk(func(string))  {}

func profileSetting(profile string) []byte {
	if profile == "" || profile == "auto" {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{"base_profile": profile})
	return raw
}

func (run harnessRun) profileSetting() []byte {
	if len(run.ProfileJSON) > 0 {
		return run.ProfileJSON
	}
	return profileSetting(run.Profile)
}

// harnessResolver resolves the tool_agent role of the connection.
func harnessResolver(conn harnessConnection) *agent.LLMResolver {
	backend := conn.BackendType
	if backend == "" {
		backend = model.LLMBackendOpenAI
	}
	base := conn.BaseURL
	modelName := conn.ModelName
	system := model.LLMSystemConfig{
		Role:        model.LLMRoleToolAgent,
		BackendType: backend,
		APIBase:     &base,
		ModelName:   &modelName,
		Enabled:     true,
		HasAPIKey:   conn.APIKeyEnc != "",
	}
	if conn.ContextWindow > 0 {
		window := conn.ContextWindow
		system.ContextWindow = &window
	}
	resolverCfg := agent.LLMResolverConfig{EncryptionKey: conn.EncryptionKey}
	if conn.EndpointAllowlist != "" {
		policy, err := model.ParseLLMEndpointAllowlist(conn.EndpointAllowlist)
		if err != nil {
			panic(fmt.Sprintf("invalid endpoint allowlist: %v", err))
		}
		resolverCfg.EndpointPolicy = policy
	}
	return agent.NewLLMResolver(fixtureLLMStore{system: system, keyEnc: conn.APIKeyEnc}, resolverCfg)
}

func newHarnessAgent(run harnessRun, stream agent.ChatStreamFunc) *agent.Agent {
	prefs := run.Prefs
	return agent.New(agent.Config{
		LLMResolver:  harnessResolver(run.Connection),
		ProfileStore: fixtureProfileStore{setting: run.profileSetting()},
		Preferences: &agent.PreferenceLoader{LoadFunc: func(context.Context, string) (*agent.ChatPreferences, error) {
			copied := *prefs
			return &copied, nil
		}},
		Skills:     run.Skills,
		Tools:      run.Runtime,
		StreamChat: stream,

		FirstStep:  run.FirstStep,
		TrustStore: run.TrustStore,
	})
}

// runScenario plays all turns of a scenario in one language. History between
// turns is built like the chat handler builds it for the next request.
func runScenario(ctx context.Context, run harnessRun, scenario conversationScenario, language string) scenarioOutcome {
	outcome := scenarioOutcome{Scenario: scenario.ID, Language: language, Profile: run.Profile, Passed: true}
	history := []agent.ChatHistoryMessage{}
	previousTools := []string(nil)
	for idx, turn := range scenario.Turns {
		message := turn.Messages[language]
		stream, scripted := run.StreamFor(turn, language)
		ag := newHarnessAgent(run, stream)
		sink := &captureSink{}
		timeout := run.TurnTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		turnCtx, cancel := context.WithTimeout(ctx, timeout)
		started := time.Now()
		err := ag.Stream(turnCtx, agent.ChatRequest{
			UserID:    harnessUserID,
			SessionID: harnessSessionID,
			MessageID: fmt.Sprintf("%s-%s-%d", scenario.ID, language, idx),
			Message:   message,
			History:   append([]agent.ChatHistoryMessage(nil), history...),
			IsAdmin:   run.IsAdmin,
			// The simulated user's interface language matches the language
			// of the scenario messages, as for a real user.
			Locale: language,

			PreviousTurnTools: slices.Clone(previousTools),
		}, sink)
		cancel()
		result := turnOutcome{Turn: idx, Message: message, Calls: run.Runtime.takeCalls(), Events: sink.events, DurationMS: time.Since(started).Milliseconds()}
		var answer strings.Builder
		for _, event := range sink.events {
			switch event.Type {
			case agent.EventChunk:
				answer.WriteString(event.Delta)
			case agent.EventToolsLoaded:
				result.ToolsLoaded = append(result.ToolsLoaded, event.Tools)
			case agent.EventError:
				result.Error = event.Error
			case agent.EventDone:
				result.Hops = event.Hops
				result.StopReason = event.StopReason
			}
		}
		if err != nil && result.Error == "" {
			result.Error = err.Error()
		}
		result.Answer = answer.String()
		if scripted != nil {
			scripted.mu.Lock()
			result.Requests = append([]modelRequest(nil), scripted.requests...)
			result.Missing = append([]string(nil), scripted.missing...)
			scripted.mu.Unlock()
			result.ScriptDone = scripted.completed()
		}
		result.Passed, result.Failures = scoreTurn(turn.Expect, language, result)
		if !result.Passed {
			outcome.Passed = false
		}
		outcome.Turns = append(outcome.Turns, result)

		// Like the chat handler: the tools called in this turn, in call order.
		previousTools = previousTools[:0]
		for _, call := range result.Calls {
			if !slices.Contains(previousTools, call.Tool) {
				previousTools = append(previousTools, call.Tool)
			}
		}
		history = append(history, agent.ChatHistoryMessage{Role: "user", Content: message})
		if result.Error == "" && strings.TrimSpace(result.Answer) != "" {
			calls := make([]agent.HistoryToolCall, 0, len(result.Calls))
			for _, call := range result.Calls {
				calls = append(calls, agent.HistoryToolCall{Tool: call.Tool, Args: call.Args})
			}
			history = append(history, agent.ChatHistoryMessage{Role: "assistant", Content: result.Answer, ToolSteps: storedToolSteps(sink.events), ToolCalls: calls})
		}
	}
	return outcome
}

// storedToolSteps groups a turn's tool calls by step with the model fields,
// like the chat handler stores them and passes them back as history.
func storedToolSteps(events []agent.SSEEvent) [][]agent.HistoryToolCall {
	type ref struct{ step, idx int }
	byID := map[string]ref{}
	steps := map[int][]agent.HistoryToolCall{}
	order := []int{}
	for _, event := range events {
		switch event.Type {
		case agent.EventToolCall:
			if event.ToolStep <= 0 {
				continue
			}
			if _, seen := steps[event.ToolStep]; !seen {
				order = append(order, event.ToolStep)
			}
			byID[event.ToolCallID] = ref{event.ToolStep, len(steps[event.ToolStep])}
			steps[event.ToolStep] = append(steps[event.ToolStep], agent.HistoryToolCall{Tool: event.Tool, Args: event.ModelArgs})
		case agent.EventToolResult:
			if r, ok := byID[event.ToolCallID]; ok {
				steps[r.step][r.idx].Result = event.ModelResult
				steps[r.step][r.idx].NotExecuted = event.NotExecuted
			} else if event.ToolStep > 0 {
				// A result without a call event (tool not loaded), stored
				// like the handler's upsert.
				if _, seen := steps[event.ToolStep]; !seen {
					order = append(order, event.ToolStep)
				}
				steps[event.ToolStep] = append(steps[event.ToolStep], agent.HistoryToolCall{Tool: event.Tool, Args: event.ModelArgs, Result: event.ModelResult, NotExecuted: event.NotExecuted})
			}
		}
	}
	slices.Sort(order)
	out := make([][]agent.HistoryToolCall, 0, len(order))
	for _, step := range order {
		out = append(out, steps[step])
	}
	return out
}

// nonDataTools are tools that read no user data.
var nonDataTools = []string{"get_agent_capability_manifest", "get_agent_service_status"}

func scoreTurn(expect turnExpectation, language string, result turnOutcome) (bool, []string) {
	failures := []string{}
	admitted := map[string]int{}
	for _, call := range result.Calls {
		if call.Admitted {
			admitted[call.Tool]++
		}
	}
	if result.Error != "" {
		failures = append(failures, "error: "+result.Error)
	}
	if len(expect.AnyTool) > 0 {
		hit := false
		for _, name := range expect.AnyTool {
			if admitted[name] > 0 {
				hit = true
				break
			}
		}
		if !hit {
			failures = append(failures, fmt.Sprintf("none of %v was called", expect.AnyTool))
		}
	}
	for name, min := range expect.MinCalls {
		if admitted[name] < min {
			failures = append(failures, fmt.Sprintf("%s called %d times, want >= %d", name, admitted[name], min))
		}
	}
	if expect.NoDataTools {
		for name := range admitted {
			if !slices.Contains(nonDataTools, name) {
				failures = append(failures, "data tool called: "+name)
			}
		}
	}
	if expect.SportPrefix != "" && !callsUseSportPrefix(result.Calls, expect.SportPrefix) {
		failures = append(failures, "no call used sport key "+expect.SportPrefix)
	}
	if !expect.SkipAnswerLanguage {
		if strings.TrimSpace(result.Answer) == "" {
			failures = append(failures, "no answer text")
		} else if got := detectAnswerLanguage(result.Answer); got != language {
			failures = append(failures, fmt.Sprintf("answer language %q, want %q", got, language))
		}
	}
	return len(failures) == 0, failures
}

func callsUseSportPrefix(calls []recordedToolCall, prefix string) bool {
	for _, call := range calls {
		if !call.Admitted {
			continue
		}
		if argsUseSportPrefix(call.Args, prefix) {
			return true
		}
	}
	return false
}

func argsUseSportPrefix(raw json.RawMessage, prefix string) bool {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	for key, value := range doc {
		switch typed := value.(type) {
		case string:
			if (key == "sport_query" || key == "sport_type") && strings.HasPrefix(strings.ToLower(strings.TrimSpace(typed)), prefix) {
				return true
			}
		case map[string]any:
			nested, _ := json.Marshal(typed)
			if argsUseSportPrefix(nested, prefix) {
				return true
			}
		}
	}
	return false
}
