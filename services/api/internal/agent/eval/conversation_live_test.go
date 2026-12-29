package eval

// Live measurement run of the conversation fixtures against a real model.
// Skipped unless SKADIA_CHAT_LIVE=1. Runs sequentially and writes a JSON
// report after every scenario so partial results survive an abort.
//
// Connection, one of:
//   - SKADIA_CHAT_LIVE_ENV_FILE (+ SKADIA_CHAT_LIVE_ROLE, default tool_agent):
//     read the role's stored connection read-only from the database named by
//     the env file and decrypt the API key in memory. The key is never
//     written to the report, logs, or disk.
//   - SKADIA_CHAT_LIVE_BASE_URL + SKADIA_CHAT_LIVE_MODEL
//     (+ SKADIA_CHAT_LIVE_BACKEND, default llama_server): keyless endpoint.
//
// Options: SKADIA_CHAT_LIVE_REPORT (required, output path),
// SKADIA_CHAT_LIVE_CONTEXT_WINDOW, SKADIA_CHAT_LIVE_PROFILES (comma list,
// default auto), SKADIA_CHAT_LIVE_SCENARIOS (default S1–S9 reachability,
// select M1,M2,M3 for task checks and manual answer review; never mix
// scoring versions), SKADIA_CHAT_LIVE_LANGS,
// SKADIA_CHAT_LIVE_REPEAT (default 1), SKADIA_CHAT_LIVE_MIN_INTERVAL
// (pause between model calls, e.g. 4s), SKADIA_CHAT_LIVE_TURN_TIMEOUT
// (default 5m), SKADIA_CHAT_LIVE_ALLOWED_ENDPOINTS (LLM_ALLOWED_ENDPOINTS
// syntax, e.g. host.containers.internal:8181 for a local server),
// SKADIA_CHAT_LIVE_MAX_429 (consecutive rate-limited turns
// before aborting, default 3), SKADIA_CHAT_LIVE_LABEL,
// SKADIA_CHAT_LIVE_FIRST_STEP (first-step policy of index and domains mode:
// none, tool or route; default: the agent's default).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

type liveReport struct {
	SuiteVersion int `json:"suite_version"`
	// Model is the requested model. The stream currently does not report
	// the serving model. Keep the distinction explicit even on success.
	ReportedModel *string                    `json:"reported_model"`
	Label         string                     `json:"label,omitempty"`
	Model         string                     `json:"model"`
	Backend       string                     `json:"backend"`
	ContextWindow int                        `json:"context_window"`
	Profiles      []string                   `json:"profiles"`
	Repeat        int                        `json:"repeat"`
	FirstStep     string                     `json:"first_step,omitempty"`
	StartedAt     time.Time                  `json:"started_at"`
	FinishedAt    time.Time                  `json:"finished_at"`
	Aborted       string                     `json:"aborted,omitempty"`
	ModelCalls    int                        `json:"model_calls"`
	RateLimited   int                        `json:"rate_limited_calls"`
	LastError     string                     `json:"last_upstream_error,omitempty"`
	Summary       map[string]map[string]rate `json:"summary"`
	Runs          []scenarioOutcome          `json:"runs"`
}

type rate struct {
	TechnicalFailures int     `json:"technical_failures"`
	UnratedAnswers    int     `json:"unrated_answers"`
	Turns             int     `json:"turns"`
	TurnsPassed       int     `json:"turns_passed"`
	TurnRate          float64 `json:"turn_rate"`
	Scenarios         int     `json:"scenarios"`
	ScenariosPassed   int     `json:"scenarios_passed"`
}

func summarizeRuns(runs []scenarioOutcome) map[string]map[string]rate {
	out := map[string]map[string]rate{"language": {}, "scenario": {}, "profile": {}, "all": {}}
	add := func(group, key string, run scenarioOutcome) {
		r := out[group][key]
		r.Scenarios++
		if run.Passed {
			r.ScenariosPassed++
		}
		for _, turn := range run.Turns {
			r.Turns++
			if turn.Error != "" {
				r.TechnicalFailures++
			}
			if turn.AnswerReview == "unrated" {
				r.UnratedAnswers++
			}
			if turn.Passed {
				r.TurnsPassed++
			}
		}
		if r.Turns > 0 {
			r.TurnRate = float64(r.TurnsPassed) / float64(r.Turns)
		}
		out[group][key] = r
	}
	for _, run := range runs {
		add("language", run.Language, run)
		add("scenario", run.Scenario, run)
		add("profile", run.Profile, run)
		add("all", "all", run)
	}
	return out
}

func envList(name string) []string {
	out := []string{}
	for part := range strings.SplitSeq(os.Getenv(name), ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func envInt(t *testing.T, name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

func envDuration(t *testing.T, name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

// readEnvFile parses KEY=VALUE lines. Values are kept in memory only.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open env file")
	}
	defer f.Close()
	out := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		}
		out[strings.TrimSpace(key)] = value
	}
	if scanner.Err() != nil {
		return nil, errors.New("cannot read env file")
	}
	return out, nil
}

func expandEnvRefs(value string, vars map[string]string) string {
	return os.Expand(value, func(name string) string {
		if before, after, ok := strings.Cut(name, ":-"); ok {
			if v := vars[before]; v != "" {
				return v
			}
			return after
		}
		return vars[name]
	})
}

// liveConnectionFromDB loads the role's stored connection read-only. Errors
// never carry secrets.
func liveConnectionFromDB(ctx context.Context, envPath, role string) (harnessConnection, error) {
	vars, err := readEnvFile(envPath)
	if err != nil {
		return harnessConnection{}, err
	}
	secrets, err := secretstore.NewRing(secretstore.KeysFrom(func(variable string) string { return vars[variable] }))
	if err != nil {
		return harnessConnection{}, err
	}
	if !secrets.CanOpen() {
		return harnessConnection{}, errors.New("ENCRYPTION_KEY missing in env file")
	}
	dsn := expandEnvRefs(vars["DATABASE_URL"], vars)
	if dsn == "" {
		return harnessConnection{}, errors.New("DATABASE_URL missing in env file")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		return harnessConnection{}, errors.New("DATABASE_URL is not a URL")
	}
	hostPort := os.Getenv("SKADIA_CHAT_LIVE_DB_HOSTPORT")
	if hostPort == "" {
		hostPort = net.JoinHostPort("127.0.0.1", "5432")
	}
	parsed.Host = hostPort
	conn, err := pgx.Connect(ctx, parsed.String())
	if err != nil {
		return harnessConnection{}, errors.New("database connection failed")
	}
	defer conn.Close(ctx)
	var backend, apiBase, modelName string
	var window *int
	var keyEnc *string
	err = conn.QueryRow(ctx, `
		SELECT backend_type, COALESCE(api_base, ''), COALESCE(model_name, ''), context_window, api_key_enc
		FROM llm_system_config WHERE role = $1 AND enabled`, role).Scan(&backend, &apiBase, &modelName, &window, &keyEnc)
	if err != nil {
		return harnessConnection{}, fmt.Errorf("role %q not readable", role)
	}
	out := harnessConnection{BackendType: backend, BaseURL: apiBase, ModelName: modelName}
	if window != nil {
		out.ContextWindow = *window
	}
	if keyEnc != nil {
		out.APIKey, err = model.OpenLLMKey(secrets, model.LLMSystemConfig{Role: role, BackendType: backend, APIBase: &apiBase}, *keyEnc)
		if err != nil {
			return harnessConnection{}, fmt.Errorf("API key of role %q: %w", role, err)
		}
	}
	return out, nil
}

// livePacer spaces model calls and counts rate-limit responses.
type livePacer struct {
	mu          sync.Mutex
	interval    time.Duration
	last        time.Time
	calls       int
	rateLimited int
	turn429     bool
	lastError   string
}

func (p *livePacer) wait(ctx context.Context) {
	p.mu.Lock()
	delay := time.Until(p.last.Add(p.interval))
	p.mu.Unlock()
	if delay > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	p.mu.Lock()
	p.last = time.Now()
	p.calls++
	p.mu.Unlock()
}

func (p *livePacer) noteError(msg string) {
	p.mu.Lock()
	p.lastError = truncateRunes(msg, 400)
	p.mu.Unlock()
}

func truncateRunes(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

func (p *livePacer) note429() {
	p.mu.Lock()
	p.rateLimited++
	p.turn429 = true
	p.mu.Unlock()
}

func (p *livePacer) takeTurn429() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := p.turn429
	p.turn429 = false
	return seen
}

// isRateLimited reports whether err is an upstream HTTP 429 or a stream error
// object that stands for one.
func isRateLimited(err error) bool {
	if httpErr, ok := errors.AsType[*llmwire.UpstreamHTTPError](err); ok {
		return httpErr.Status == http.StatusTooManyRequests
	}
	if streamErr, ok := errors.AsType[*llmwire.UpstreamStreamError](err); ok {
		return streamErr.Status == http.StatusTooManyRequests
	}
	return false
}

type pacedStream struct {
	inner agent.ChatStream
	pacer *livePacer
}

func (s *pacedStream) Next() bool { return s.inner.Next() }

func (s *pacedStream) Current() llmwire.ChatStreamEvent {
	event := s.inner.Current()
	if event.Error != nil {
		s.pacer.noteError(event.Error.Message)
		if isRateLimited(llmwire.NewUpstreamStreamError("chat stream", event.Error)) {
			s.pacer.note429()
		}
	}
	return event
}

func (s *pacedStream) Err() error {
	err := s.inner.Err()
	if err != nil {
		s.pacer.noteError(err.Error())
		if isRateLimited(err) {
			s.pacer.note429()
		}
	}
	return err
}

func liveStreamFunc(pacer *livePacer) agent.ChatStreamFunc {
	// testdb limits the default transport to this machine. The model may run
	// elsewhere.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.DialContext = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	httpClient := &http.Client{Transport: transport, Timeout: 10 * time.Minute}
	return func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
		pacer.wait(ctx)
		// The resolver maps loopback hosts to the container host name; the
		// test runs on the host itself.
		base := strings.Replace(cfg.BaseURL, "host.containers.internal", "127.0.0.1", 1)
		client, err := llmwire.NewProviderClient(cfg.BackendType, base, cfg.APIKey, httpClient, llmwire.Policy{
			Evaluation: true, ReasoningEffort: cfg.ReasoningEffort,
		})
		if err != nil {
			return &sliceStream{err: err}
		}
		return &pacedStream{inner: client.Stream(ctx, params), pacer: pacer}
	}
}

func TestConversationStreamCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, end, wantError string
	}{
		{"interrupted after text", "", "invalid_response"},
		{"complete", "data: [DONE]\n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Hello"}}]}`, "\n\n", tc.end)
			}))
			defer server.Close()
			pacer := &livePacer{}
			stream := liveStreamFunc(pacer)(t.Context(), agent.LLMConfig{
				BackendType: model.LLMBackendOpenAI, BaseURL: server.URL,
			}, llmwire.ChatRequest{
				Model: "fixture", Messages: []llmwire.ChatMessage{{Role: "user", Content: "Hello"}},
			})
			var answer strings.Builder
			for stream.Next() {
				answer.WriteString(stream.Current().Delta)
			}
			err := stream.Err()
			if answer.String() != "Hello" || (err != nil) != (tc.wantError != "") || pacer.lastError != tc.wantError {
				t.Fatalf("answer=%q err=%v recorded=%q", answer.String(), err, pacer.lastError)
			}
		})
	}
}

func writeLiveReport(t *testing.T, path string, report *liveReport) {
	t.Helper()
	report.Summary = summarizeRuns(report.Runs)
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write report: %v", err)
	}
}

// TestConversationRescoreReport re-scores a stored live report with its own
// suite version. Compare runs only within the same suite.
// Set SKADIA_CHAT_RESCORE=<report path>; the result is written next to it
// with the suffix .rescored.json.
func TestConversationRescoreReport(t *testing.T) {
	path := os.Getenv("SKADIA_CHAT_RESCORE")
	if path == "" {
		t.Skip("set SKADIA_CHAT_RESCORE to a live report path")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var report liveReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("parse report: %v", err)
	}
	rescoreReport(t, &report)
	writeLiveReport(t, strings.TrimSuffix(path, ".json")+".rescored.json", &report)
	summary := report.Summary
	for _, group := range []string{"all", "language", "scenario"} {
		for key, r := range summary[group] {
			t.Logf("%s %s: turns %d/%d (%.2f), scenarios %d/%d", group, key, r.TurnsPassed, r.Turns, r.TurnRate, r.ScenariosPassed, r.Scenarios)
		}
	}
}

func rescoreReport(t *testing.T, report *liveReport) {
	t.Helper()
	if report.SuiteVersion == 0 {
		report.SuiteVersion = 1
	}
	suite := loadSuiteVersion(t, report.SuiteVersion)
	scenarios := map[string]conversationScenario{}
	for _, scenario := range suite.Scenarios {
		scenarios[scenario.ID] = scenario
	}
	for runIdx := range report.Runs {
		run := &report.Runs[runIdx]
		scenario, ok := scenarios[run.Scenario]
		if !ok {
			t.Fatalf("report names unknown scenario %s", run.Scenario)
		}
		run.Passed = true
		for turnIdx := range run.Turns {
			turn := &run.Turns[turnIdx]
			if turn.Turn < 0 || turn.Turn >= len(scenario.Turns) {
				t.Fatalf("unknown turn %d in scenario %s", turn.Turn, run.Scenario)
			}
			turn.Passed, turn.Failures = scoreTurn(scenario.Turns[turn.Turn].Expect, run.Language, *turn)
			if !turn.Passed {
				run.Passed = false
			}
		}
	}
}

func TestVersionedConversationReports(t *testing.T) {
	// Old reports contain neither a suite number nor execution results.
	// Admission of these two calls earned the original reachability point.
	const old = `{"runs":[{"scenario":"S5","language":"en","turns":[{"turn":0,
 "answer":"Here is the summary for you.",
 "calls":[{"tool":"update_gear_component_status","admitted":true},
 {"tool":"update_gear_component_status","admitted":true}]}]}]}`
	var report liveReport
	if err := json.Unmarshal([]byte(old), &report); err != nil {
		t.Fatal(err)
	}
	rescoreReport(t, &report)
	if report.SuiteVersion != 1 || !report.Runs[0].Passed {
		t.Fatalf("legacy score changed: %+v", report)
	}
	report.SuiteVersion = 2
	report.Runs[0].Scenario = "M2"
	rescoreReport(t, &report)
	if report.Runs[0].Passed {
		t.Fatal("admission alone earned execution credit")
	}
}

func TestConversationLive(t *testing.T) {
	if os.Getenv("SKADIA_CHAT_LIVE") != "1" {
		t.Skip("set SKADIA_CHAT_LIVE=1 for a live measurement run")
	}
	reportPath := os.Getenv("SKADIA_CHAT_LIVE_REPORT")
	if reportPath == "" {
		t.Fatal("SKADIA_CHAT_LIVE_REPORT is required")
	}
	ctx := context.Background()

	var conn harnessConnection
	if envFile := os.Getenv("SKADIA_CHAT_LIVE_ENV_FILE"); envFile != "" {
		role := os.Getenv("SKADIA_CHAT_LIVE_ROLE")
		if role == "" {
			role = model.LLMRoleToolAgent
		}
		loaded, err := liveConnectionFromDB(ctx, envFile, role)
		if err != nil {
			t.Fatalf("load live connection: %v", err)
		}
		conn = loaded
	} else {
		conn = harnessConnection{
			BackendType: os.Getenv("SKADIA_CHAT_LIVE_BACKEND"),
			BaseURL:     os.Getenv("SKADIA_CHAT_LIVE_BASE_URL"),
			ModelName:   os.Getenv("SKADIA_CHAT_LIVE_MODEL"),
		}
		if conn.BackendType == "" {
			conn.BackendType = model.LLMBackendLlamaServer
		}
		if conn.BaseURL == "" || conn.ModelName == "" {
			t.Fatal("set SKADIA_CHAT_LIVE_ENV_FILE or SKADIA_CHAT_LIVE_BASE_URL and SKADIA_CHAT_LIVE_MODEL")
		}
	}
	conn.EndpointAllowlist = os.Getenv("SKADIA_CHAT_LIVE_ALLOWED_ENDPOINTS")
	if window := envInt(t, "SKADIA_CHAT_LIVE_CONTEXT_WINDOW", 0); window > 0 {
		conn.ContextWindow = window
	}

	switch firstStep := os.Getenv("SKADIA_CHAT_LIVE_FIRST_STEP"); firstStep {
	case "", agent.FirstStepNone, agent.FirstStepTool, agent.FirstStepRoute:
	default:
		t.Fatalf("SKADIA_CHAT_LIVE_FIRST_STEP=%q, want none, tool or route", firstStep)
	}
	profiles := envList("SKADIA_CHAT_LIVE_PROFILES")
	if len(profiles) == 0 {
		profiles = []string{"auto"}
	}
	langs := envList("SKADIA_CHAT_LIVE_LANGS")
	if len(langs) == 0 {
		langs = slices.Clone(model.SupportedUserLocales)
	}
	scenarioFilter := envList("SKADIA_CHAT_LIVE_SCENARIOS")
	repeat := envInt(t, "SKADIA_CHAT_LIVE_REPEAT", 1)
	max429 := envInt(t, "SKADIA_CHAT_LIVE_MAX_429", 3)
	pacer := &livePacer{interval: envDuration(t, "SKADIA_CHAT_LIVE_MIN_INTERVAL", 0)}
	turnTimeout := envDuration(t, "SKADIA_CHAT_LIVE_TURN_TIMEOUT", 5*time.Minute)

	version := 1
	if len(scenarioFilter) > 0 && strings.HasPrefix(scenarioFilter[0], "M") {
		version = 2
	}
	suite := loadSuiteVersion(t, version)
	for _, id := range scenarioFilter {
		if !slices.ContainsFunc(suite.Scenarios, func(s conversationScenario) bool { return s.ID == id }) {
			t.Fatalf("unknown scenario %q for suite v%d", id, version)
		}
	}
	reg := newFixtureRegistry()
	skills := loadHarnessSkills(t)
	stream := liveStreamFunc(pacer)
	report := &liveReport{
		SuiteVersion:  suite.Version,
		Label:         os.Getenv("SKADIA_CHAT_LIVE_LABEL"),
		Model:         conn.ModelName,
		Backend:       conn.BackendType,
		ContextWindow: conn.ContextWindow,
		Profiles:      profiles,
		Repeat:        repeat,
		FirstStep:     os.Getenv("SKADIA_CHAT_LIVE_FIRST_STEP"),
		StartedAt:     time.Now().UTC(),
	}
	consecutive429 := 0
run:
	for range repeat {
		for _, profile := range profiles {
			for _, scenario := range suite.Scenarios {
				if len(scenarioFilter) > 0 && !slices.Contains(scenarioFilter, scenario.ID) {
					continue
				}
				for _, lang := range langs {
					hr := harnessRun{
						Connection: conn,
						Profile:    profile,
						Access:     scenarioAccess(reg, scenario),
						Skills:     skills,
						Runtime:    suiteRuntime(reg, suite, scenario),
						StreamFor: func(conversationTurn, string) (agent.ChatStreamFunc, *scriptedModel) {
							return stream, nil
						},
						TurnTimeout: turnTimeout,
						FirstStep:   report.FirstStep,
					}
					outcome := runScenario(ctx, hr, scenario, lang)
					report.Runs = append(report.Runs, outcome)
					report.ModelCalls = pacer.calls
					report.RateLimited = pacer.rateLimited
					report.LastError = pacer.lastError
					writeLiveReport(t, reportPath, report)
					t.Logf("%s %s %s passed=%v", profile, scenario.ID, lang, outcome.Passed)
					if pacer.takeTurn429() {
						consecutive429++
					} else {
						consecutive429 = 0
					}
					if max429 > 0 && consecutive429 >= max429 {
						report.Aborted = fmt.Sprintf("aborted after %d consecutive rate-limited scenario runs", consecutive429)
						break run
					}
				}
			}
		}
	}
	report.FinishedAt = time.Now().UTC()
	writeLiveReport(t, reportPath, report)
	summary := summarizeRuns(report.Runs)
	for _, lang := range langs {
		r := summary["language"][lang]
		t.Logf("language %s: turns %d/%d, scenarios %d/%d", lang, r.TurnsPassed, r.Turns, r.ScenariosPassed, r.Scenarios)
	}
	if report.Aborted != "" {
		t.Logf("%s", report.Aborted)
	}
}
