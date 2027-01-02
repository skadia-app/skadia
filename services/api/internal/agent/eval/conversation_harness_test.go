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
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

const conversationFixturePath = "testdata/conversations.json"

type conversationSuite struct {
	Version     int                        `json:"version"`
	Answers     map[string]string          `json:"answers"`
	ToolResults map[string]json.RawMessage `json:"tool_results"`
	Scenarios   []conversationScenario     `json:"scenarios"`
}

type conversationScenario struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	WriteTools    string `json:"write_tools"`
	ConfirmStatus bool   `json:"confirm_status,omitempty"`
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
	Answers  map[string]string `json:"answers,omitempty"`
	Script   [][]scriptedCall  `json:"script"`
	Expect   turnExpectation   `json:"expect"`
}

type scriptedCall struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

type turnExpectation struct {
	Task               string         `json:"task,omitempty"`
	Reference          string         `json:"reference,omitempty"`
	AnyTool            []string       `json:"any_tool,omitempty"`
	MinCalls           map[string]int `json:"min_calls,omitempty"`
	NoDataTools        bool           `json:"no_data_tools,omitempty"`
	SportPrefix        string         `json:"sport_prefix,omitempty"`
	SkipAnswerLanguage bool           `json:"skip_answer_language,omitempty"`
}

func loadConversationSuite(t testing.TB) conversationSuite {
	t.Helper()
	return loadSuiteVersion(t, 1)
}

func loadSuiteVersion(t testing.TB, version int) conversationSuite {
	t.Helper()
	path := conversationFixturePath
	if version == 2 {
		path = "testdata/conversations_v2.json"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read conversation fixtures: %v", err)
	}
	var suite conversationSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatalf("parse conversation fixtures: %v", err)
	}
	if suite.Version != version {
		t.Fatalf("fixture version %d, want %d", suite.Version, version)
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

// allWrites are the default rights with every write tool enabled.
func allWrites(reg *tools.Registry) agent.AccessSettings {
	settings := agent.DefaultAccessSettings()
	settings.WriteEnabled = true
	settings.AllowedWriteTools = writeToolNames(reg)
	return settings
}

func scenarioAccess(reg *tools.Registry, scenario conversationScenario) agent.AccessSettings {
	if scenario.WriteTools == "all" {
		return allWrites(reg)
	}
	return agent.DefaultAccessSettings()
}

func fixedAccess(settings agent.AccessSettings) agent.AccessLoader {
	return func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil }
}

// --- tool runtime -----------------------------------------------------------

type recordedToolCall struct {
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Source     string          `json:"source,omitempty"`
	ModelCall  int             `json:"model_call,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	Confirmed  bool            `json:"confirmed,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Tool       string          `json:"tool"`
	Args       json.RawMessage `json:"args,omitempty"`
	Admitted   bool            `json:"admitted"`
	Error      string          `json:"error,omitempty"`
	// AutoConfirm is the confirmation source of a write that ran without a
	// click. AskReason records why the runtime required confirmation.
	AutoConfirm string `json:"auto_confirm,omitempty"`
	AskReason   string `json:"ask_reason,omitempty"`
}

// fixtureToolRuntime serves the real registry's definitions and answers calls
// with synthetic fixture results. Admission and argument validation use the
// production rules (tools.CheckToolAdmission, tools.Gateway.Authorize).
type fixtureToolRuntime struct {
	modelCall int // one-based request that proposed the current batch
	gear      *gearFixture
	reg       *tools.Registry
	gateway   *tools.Gateway
	results   map[string]json.RawMessage
	// preparedObjects stands in for PrepareWrite: the number of objects a
	// write's prepared arguments touch, by tool name. It only replaces the
	// object count of Tool.WriteImpactFor over the call's arguments; tools
	// without an entry keep the resolved count.
	preparedObjects map[string]int

	mu    sync.Mutex
	calls []recordedToolCall
}

func newFixtureToolRuntime(reg *tools.Registry, results map[string]json.RawMessage) *fixtureToolRuntime {
	runtime := &fixtureToolRuntime{reg: reg, results: results}
	runtime.setAccess(agent.DefaultAccessSettings())
	return runtime
}

// setAccess installs the rights of a run. The gateway decides with them like
// in production; only the execution is replaced.
func (r *fixtureToolRuntime) setAccess(settings agent.AccessSettings) {
	r.gateway = tools.NewGateway(r.reg, &tools.Deps{Access: fixedAccess(settings)})
}

func (r *fixtureToolRuntime) ToolCatalog(ctx context.Context, req agent.ToolCatalogRequest) agent.ToolCatalog {
	return tools.NewAgentToolRuntime(r.gateway).ToolCatalog(ctx, req)
}

// ResultHasForeignText classifies results like the production runtime.
func (r *fixtureToolRuntime) ResultHasForeignText(toolName string, args json.RawMessage, cleared bool) bool {
	return tools.RegistryStoredResultHasForeignText(r.reg, toolName, args, cleared)
}

func (r *fixtureToolRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	result, err := r.execute(ctx, req, sink)
	result.NoForeignText = !tools.RegistryResultHasForeignText(r.reg, req.ToolName, req.Args, result.Result)
	return result, err
}

func (r *fixtureToolRuntime) execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	record := recordedToolCall{ModelCall: r.modelCall, Outcome: "not_executed", Tool: req.ToolName, Args: append(json.RawMessage(nil), req.Args...)}
	defer func() {
		r.mu.Lock()
		r.calls = append(r.calls, record)
		r.mu.Unlock()
	}()
	tool, ok := r.reg.Get(req.ToolName)
	if !ok {
		record.Error = "unknown tool"
		return agent.ToolRuntimeResult{}, fmt.Errorf("%w: %s", agent.ErrUnknownTool, req.ToolName)
	}
	if err := tools.CheckToolAdmission(req); err != nil {
		record.Error = err.Error()
		return agent.ToolRuntimeResult{}, err
	}
	if err := r.gateway.Authorize(ctx, tools.ToolExecutionRequest{Access: agent.Assistant(), UserID: req.UserID, ToolName: req.ToolName, Args: req.Args, IsAdmin: req.IsAdmin}); err != nil {
		record.Error = err.Error()
		return agent.ToolRuntimeResult{}, err
	}
	record.Admitted = true
	if r.gear != nil {
		r.gear.mu.Lock()
		defer r.gear.mu.Unlock()
		record.ToolCallID, record.Source = req.ToolCallID, agent.SourceLive
		if tool.AuditMode == tools.AuditWrite {
			key := fixtureActionKey{req.UserID, req.SessionID, req.ToolCallID}
			if previous, ok := r.gear.actions[key]; ok {
				return priorFixtureAction(previous, &record)
			}
			defer func() { r.gear.actions[key] = record }()
		}
	}
	if tool.Permission != tools.PermissionRead {
		impact := tool.WriteImpactFor(req.Args)
		if n, ok := r.preparedObjects[tool.Name]; ok {
			impact.Objects, impact.ObjectsKnown = n, true
		}
		decision := tools.DecideWriteTrust(ctx, req, impact)
		if decision.Auto {
			record.AutoConfirm = decision.Source
		} else {
			record.AskReason = decision.Reason
			event := agent.SSEEvent{
				Type: agent.EventToolConfirmRequest, ID: req.MessageID,
				ToolCallID: req.ToolCallID, Tool: req.ToolName, AutoConfirmReason: decision.Reason,
			}
			if err := sink.Send(event); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			if r.gear == nil || !r.gear.confirmStatus || tool.Name != statusTool {
				record.Outcome = "declined"
				event.Type = agent.EventToolDeclined
				if err := sink.Send(event); err != nil {
					return agent.ToolRuntimeResult{}, err
				}
				return agent.ToolRuntimeResult{Outcome: agent.OutcomeDeclined, ReasonCode: "declined", Summary: "USER_DECLINED: declined"}, nil
			}
			event.Type = agent.EventToolConfirmed
			if err := sink.Send(event); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			record.Confirmed = true
		}
	}
	var result json.RawMessage
	if r.gear != nil {
		var err error
		result, err = r.gear.execute(tool.Name, req.Args)
		if err != nil {
			record.Outcome, record.Error = "failed", err.Error()
			return agent.ToolRuntimeResult{}, err
		}
		record.Result = result
	} else {
		result = r.resultFor(ctx, tool)
	}
	record.Outcome = "succeeded"
	return agent.ToolRuntimeResult{Outcome: agent.OutcomeSucceeded, PreviewOnly: tool.AuditMode == tools.AuditPreview, Result: result, Summary: string(result)}, nil
}

func (r *fixtureToolRuntime) resultFor(ctx context.Context, tool *tools.Tool) json.RawMessage {
	if raw, ok := r.results[tool.Name]; ok {
		return raw
	}
	if tool.Name == "get_agent_capability_manifest" {
		raw, _ := json.Marshal(map[string]any{"tools": r.reg.CapabilityManifest(agent.NewAccessRights(agent.DefaultAccessSettings()), agent.ProfileResolutionFrom(ctx))})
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
	Results        []string `json:"results,omitempty"`
	ToolChoice     string   `json:"tool_choice,omitempty"`
	Messages       int      `json:"messages"`
	EstimatedBytes int      `json:"estimated_bytes"`
	// Called lists the tools the scripted model called in reply.
	Called []string `json:"called,omitempty"`
	// body is the serialized request, for tests that inspect its content.
	body string
}

// Save the actual tool messages so a reviewer can check an answer against
// the visible projection. Full request bodies stay in scripted tests only.
func describeRequest(params llmwire.ChatRequest, scripted bool) modelRequest {
	raw, _ := json.Marshal(params)
	request := modelRequest{ToolChoice: params.ToolChoice, Messages: len(params.Messages), EstimatedBytes: len(raw)}
	if scripted {
		request.body = string(raw)
	}
	for _, def := range params.Tools {
		request.Tools = append(request.Tools, def.Name)
	}
	for _, msg := range params.Messages {
		if msg.Role == "tool" {
			request.Results = append(request.Results, msg.Content)
		}
	}
	return request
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
	request := describeRequest(params, true)
	m.requests = append(m.requests, request)
	offered := request.Tools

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
			calls = append(calls, step...)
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

func (s fixtureLLMStore) GetLLMRole(context.Context, string) (model.LLMSystemConfig, string, error) {
	return s.system, s.keyEnc, nil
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
	APIKey        string
	// EndpointAllowlist uses the LLM_ALLOWED_ENDPOINTS syntax; needed for
	// local endpoints, which the SSRF policy blocks by default.
	EndpointAllowlist string
}

// harnessRun configures one scenario run.
type harnessRun struct {
	Now        func() time.Time
	Connection harnessConnection
	// Profile is a preset name (tiny, small, medium, large) or "auto"/"" for
	// no stored chat profile.
	Profile string
	Access  agent.AccessSettings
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
	Skipped      []string           `json:"skipped,omitempty"`
	ModelCalls   int                `json:"model_calls"`
	FirstTextMS  *int64             `json:"first_text_ms"`
	Usage        *agent.TokenUsage  `json:"usage,omitempty"`
	AnswerReview string             `json:"answer_review,omitempty"`
	Reference    string             `json:"reference,omitempty"`
	ErrorCode    string             `json:"error_code,omitempty"`
	Exposure     string             `json:"exposure,omitempty"`
	Turn         int                `json:"turn"`
	Message      string             `json:"message"`
	Calls        []recordedToolCall `json:"calls"`
	ToolsLoaded  [][]string         `json:"tools_loaded,omitempty"`
	Answer       string             `json:"answer,omitempty"`
	Error        string             `json:"error,omitempty"`
	Requests     []modelRequest     `json:"requests,omitempty"`
	Missing      []string           `json:"missing,omitempty"`
	ScriptDone   bool               `json:"script_done,omitempty"`
	Hops         int                `json:"hops"`
	StopReason   string             `json:"stop_reason,omitempty"`
	Passed       bool               `json:"passed"`
	Failures     []string           `json:"failures,omitempty"`
	DurationMS   int64              `json:"duration_ms"`
	Events       []agent.SSEEvent   `json:"-"`
}

type scenarioOutcome struct {
	Scenario string        `json:"scenario"`
	Language string        `json:"language"`
	Profile  string        `json:"profile"`
	Turns    []turnOutcome `json:"turns"`
	Passed   bool          `json:"passed"`
}

type captureSink struct {
	started     time.Time
	firstTextMS *int64
	mu          sync.Mutex
	events      []agent.SSEEvent
}

func (s *captureSink) Send(event agent.SSEEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	visible := event.Type == agent.EventChunk && strings.TrimSpace(event.Delta) != "" ||
		event.Type == agent.EventUserQuestion && strings.TrimSpace(event.Question) != ""
	if s.firstTextMS == nil && !s.started.IsZero() && visible {
		ms := time.Since(s.started).Milliseconds()
		s.firstTextMS = &ms
	}
	s.events = append(s.events, event)
	return nil
}

func (s *captureSink) StoreModelResult(callIndex int, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.events {
		e := &s.events[i]
		if e.Type == agent.EventToolResult && e.CallIndex == callIndex {
			if e.ModelResult == "" {
				e.ModelResult = result
			}
			return
		}
	}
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
		HasAPIKey:   conn.APIKey != "",
	}
	if conn.ContextWindow > 0 {
		window := conn.ContextWindow
		system.ContextWindow = &window
	}
	secrets, keyEnc := secretstoretest.Ring(1), ""
	if conn.APIKey != "" {
		place, err := model.LLMKeyBinding(system.Role, backend, &base)
		if err == nil {
			keyEnc, err = secrets.Seal(place, conn.APIKey)
		}
		if err != nil {
			panic(fmt.Sprintf("seal the API key: %v", err))
		}
	}
	resolverCfg := agent.LLMResolverConfig{Secrets: secrets}
	if conn.EndpointAllowlist != "" {
		policy, err := model.ParseLLMEndpointAllowlist(conn.EndpointAllowlist)
		if err != nil {
			panic(fmt.Sprintf("invalid endpoint allowlist: %v", err))
		}
		resolverCfg.EndpointPolicy = policy
	}
	return agent.NewLLMResolver(fixtureLLMStore{system: system, keyEnc: keyEnc}, resolverCfg)
}

func newHarnessAgent(run harnessRun, stream agent.ChatStreamFunc) *agent.Agent {
	run.Runtime.setAccess(run.Access)
	return agent.New(agent.Config{
		Now:          run.Now,
		LLMResolver:  harnessResolver(run.Connection),
		ProfileStore: fixtureProfileStore{setting: run.profileSetting()},
		Skills:       run.Skills,
		Tools:        run.Runtime,
		StreamChat:   stream,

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
		var requests []modelRequest
		run.Runtime.modelCall = 0
		ag := newHarnessAgent(run, func(ctx context.Context, cfg agent.LLMConfig, p llmwire.ChatRequest) agent.ChatStream {
			run.Runtime.modelCall++
			if scripted == nil && turn.Expect.Task != "" {
				requests = append(requests, describeRequest(p, false))
			}
			return stream(ctx, cfg, p)
		})
		sink := &captureSink{}
		timeout := run.TurnTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		turnCtx, cancel := context.WithTimeout(ctx, timeout)
		started := time.Now()
		sink.started = started
		err := ag.Stream(turnCtx, agent.ChatRequest{
			UserID:    harnessUserID,
			SessionID: harnessSessionID,
			MessageID: fmt.Sprintf("%s-%s-%d", scenario.ID, language, idx),
			Message:   message,
			History:   append([]agent.ChatHistoryMessage(nil), history...),
			IsAdmin:   run.IsAdmin,
			// The simulated user's interface language matches the language
			// of the scenario messages, as for a real user.
			Locale: language, AccountZone: new("UTC"),

			PreviousTurnTools: slices.Clone(previousTools),
		}, sink)
		cancel()
		result := turnOutcome{
			Turn: idx, Message: message, Calls: run.Runtime.takeCalls(), Events: sink.events,
			ModelCalls: run.Runtime.modelCall, FirstTextMS: sink.firstTextMS, DurationMS: time.Since(started).Milliseconds(),
		}
		var answer strings.Builder
		for _, event := range sink.events {
			switch event.Type {
			case agent.EventChunk:
				answer.WriteString(event.Delta)
			case agent.EventToolResult:
				if event.NotExecuted {
					result.Skipped = append(result.Skipped, event.Tool)
				}
			case agent.EventUserQuestion:
				q := strings.TrimSpace(event.Question)
				if q == "" {
					continue
				}
				if answer.Len() > 0 {
					answer.WriteString("\n\n")
				}
				answer.WriteString(q)
			case agent.EventToolsLoaded:
				result.Exposure = event.Mode
				result.ToolsLoaded = append(result.ToolsLoaded, event.Tools)
			case agent.EventError:
				result.Error = event.Error
				result.ErrorCode = event.Code
			case agent.EventDone:
				result.Hops = event.Hops
				result.Usage = event.Usage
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
		if turn.Expect.Task != "" {
			result.AnswerReview, result.Reference = "unrated", turn.Expect.Reference
			if scripted == nil {
				result.Requests = requests
			}
		}
		result.Passed, result.Failures = scoreTurn(turn.Expect, language, result)
		if !result.Passed {
			outcome.Passed = false
		}
		outcome.Turns = append(outcome.Turns, result)

		// Like the chat handler: the tools called in this turn, in call order.
		previousTools = previousTools[:0]
		calls, steps := storedHistory(sink.events)
		for _, call := range calls {
			if call.Tool != "" && !slices.Contains(previousTools, call.Tool) {
				previousTools = append(previousTools, call.Tool)
			}
		}
		history = append(history, agent.ChatHistoryMessage{Role: "user", Content: message})
		if text := strings.TrimSpace(result.Answer); result.Error == "" && text != "" && !strings.HasPrefix(text, "(Fehler)") {
			history = append(history, agent.ChatHistoryMessage{Role: "assistant", Content: result.Answer, ToolSteps: steps, ToolCalls: calls})
		}
	}
	return outcome
}

func storedToolSteps(events []agent.SSEEvent) [][]agent.HistoryToolCall {
	_, steps := storedHistory(events)
	return steps
}

// Replay uses the model fields alone. The trust check also receives calls
// without replay data, with their public arguments. Pair only open calls:
// an unplanned result with a reused ID must never overwrite an earlier pair.
func storedHistory(events []agent.SSEEvent) ([]agent.HistoryToolCall, [][]agent.HistoryToolCall) {
	var stored []agent.StoredToolCall
	for _, e := range events {
		stored = agent.StoreToolEvent(stored, e)
	}
	var calls []agent.HistoryToolCall
	for _, c := range stored {
		args := c.ModelArgs
		if len(args) == 0 {
			args = c.Args
		}
		calls = append(calls, agent.HistoryToolCall{Tool: c.Tool, Args: args, NotExecuted: c.NotExecuted, NoForeignText: c.NoForeignText})
	}
	return calls, agent.StoredToolSteps(stored)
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
	if expect.Task != "" {
		if err := checkGearTask(expect.Task, result); err != nil {
			failures = append(failures, err.Error())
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
