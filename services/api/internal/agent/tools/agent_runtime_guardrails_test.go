package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestAgentToolRuntimeRateLimitPerUserToolPerHour(t *testing.T) {
	reg := NewRegistry()
	limitedCalls := 0
	reg.Register(&Tool{
		Name:             "limited_external_read",
		Group:            GroupOther,
		ForeignText:      ForeignTextExternal,
		Rights:           rightsIn(agent.ScopePublic),
		Description:      "Limited external read",
		InputSchema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 2,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			limitedCalls++
			return map[string]any{"status": "ok"}, nil
		},
	})
	reg.Register(&Tool{
		Name:             "other_limited_external_read",
		Group:            GroupOther,
		ForeignText:      ForeignTextExternal,
		Rights:           rightsIn(agent.ScopePublic),
		Description:      "Other limited external read",
		InputSchema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 1,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			return map[string]any{"status": "ok"}, nil
		},
	})
	reg.Register(&Tool{
		Name:        "local_read",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Local read",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			return map[string]any{"status": "ok"}, nil
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))

	first := executeGuardrailTool(t, runtime, "user-a", "limited_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, first, "ok")
	assertRateLimitState(t, first, true, 2, 1)

	second := executeGuardrailTool(t, runtime, "user-a", "limited_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, second, "ok")
	assertRateLimitState(t, second, true, 2, 0)

	blocked := executeGuardrailTool(t, runtime, "user-a", "limited_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, blocked, "rate_limited")
	if blocked.Outcome != agent.OutcomeBlocked || blocked.ReasonCode != "rate_limited" {
		t.Fatalf("unexpected result status: %+v", blocked.ResultStatus)
	}
	if got := toolResultMap(t, blocked)["blocking_reason"]; got != "rate_limited" {
		t.Fatalf("blocking_reason = %#v, want rate_limited", got)
	}
	assertRateLimitState(t, blocked, false, 2, 0)
	if limitedCalls != 2 {
		t.Fatalf("limited tool executed %d times, want 2", limitedCalls)
	}

	otherUser := executeGuardrailTool(t, runtime, "user-b", "limited_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, otherUser, "ok")
	assertRateLimitState(t, otherUser, true, 2, 1)

	otherTool := executeGuardrailTool(t, runtime, "user-a", "other_limited_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, otherTool, "ok")
	assertRateLimitState(t, otherTool, true, 1, 0)

	for range 3 {
		local := executeGuardrailTool(t, runtime, "user-a", "local_read", json.RawMessage(`{}`))
		assertToolStatus(t, local, "ok")
		if _, ok := toolResultMap(t, local)["rate_limit"]; ok {
			t.Fatalf("local non-limited tool returned rate_limit metadata: %#v", local.Result)
		}
	}
}

func TestAgentToolRuntimeTimeoutReturnsStructuredResult(t *testing.T) {
	reg := NewRegistry()
	started := make(chan struct{})
	reg.Register(&Tool{
		Name:        "slow_external_read",
		Group:       GroupOther,
		ForeignText: ForeignTextExternal,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Slow external read",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		Timeout:     10 * time.Millisecond,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))

	result := executeGuardrailTool(t, runtime, "user-a", "slow_external_read", json.RawMessage(`{}`))
	assertToolStatus(t, result, "timed_out")
	if result.Outcome != agent.OutcomeFailed || result.ReasonCode != "timeout" {
		t.Fatalf("unexpected result status: %+v", result.ResultStatus)
	}
	if got := toolResultMap(t, result)["blocking_reason"]; got != "timed_out" {
		t.Fatalf("blocking_reason = %#v, want timed_out", got)
	}
	select {
	case <-started:
	default:
		t.Fatal("slow tool did not start")
	}
}

func TestAgentToolRuntimeCancelReturnsStructuredResult(t *testing.T) {
	reg := NewRegistry()
	started := make(chan struct{})
	reg.Register(&Tool{
		Name:        "cancellable_external_read",
		Group:       GroupOther,
		ForeignText: ForeignTextExternal,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Cancellable external read",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		Timeout:     time.Second,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan agent.ToolRuntimeResult, 1)
	go func() {
		result, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{
			UserID:     "user-a",
			SessionID:  "session-a",
			MessageID:  "msg-a",
			ToolCallID: "call-a",
			ToolName:   "cancellable_external_read",
			Args:       json.RawMessage(`{}`),
		}, nil)
		if err != nil {
			t.Errorf("runtime Execute returned error: %v", err)
		}
		done <- result
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tool start")
	}
	cancel()

	select {
	case result := <-done:
		assertToolStatus(t, result, "cancelled")
		if got := toolResultMap(t, result)["blocking_reason"]; got != "cancelled" {
			t.Fatalf("blocking_reason = %#v, want cancelled", got)
		}
	case <-time.After(time.Second):
		t.Fatal("runtime did not return after cancellation")
	}
}

func TestAgentToolRuntimeEnforcesEmptyAllowedToolList(t *testing.T) {
	reg := NewRegistry()
	executed := false
	reg.Register(&Tool{
		Name:        "local_read",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Local read",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			executed = true
			return map[string]any{"status": "ok"}, nil
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))

	_, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:       "user-a",
		SessionID:    "session-a",
		MessageID:    "msg-a",
		ToolCallID:   "call-a",
		ToolName:     "local_read",
		Args:         json.RawMessage(`{}`),
		AllowedTools: nil,
		EnforceTools: true,
	}, nil)
	if err == nil {
		t.Fatal("runtime Execute returned nil error for enforced empty allowed tool list")
	}
	if executed {
		t.Fatal("tool executed despite enforced empty allowed tool list")
	}
}

func executeGuardrailTool(t *testing.T, runtime *AgentToolRuntime, userID, toolName string, args json.RawMessage) agent.ToolRuntimeResult {
	t.Helper()
	result, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     userID,
		SessionID:  "session-a",
		MessageID:  "msg-a",
		ToolCallID: "call-a",
		ToolName:   toolName,
		Args:       args,
	}, nil)
	if err != nil {
		t.Fatalf("runtime Execute(%s): %v", toolName, err)
	}
	return result
}

func assertToolStatus(t *testing.T, result agent.ToolRuntimeResult, want string) {
	t.Helper()
	if got := toolResultMap(t, result)["status"]; got != want {
		t.Fatalf("status = %#v, want %s; result=%#v", got, want, result.Result)
	}
}

func assertRateLimitState(t *testing.T, result agent.ToolRuntimeResult, allowed bool, limit, remaining int) {
	t.Helper()
	state, ok := toolResultMap(t, result)["rate_limit"].(map[string]any)
	if !ok {
		t.Fatalf("rate_limit missing or wrong type: %#v", result.Result)
	}
	if got := state["allowed"]; got != allowed {
		t.Fatalf("rate_limit.allowed = %#v, want %v", got, allowed)
	}
	if got := int(state["limit_per_hour"].(float64)); got != limit {
		t.Fatalf("rate_limit.limit_per_hour = %d, want %d", got, limit)
	}
	if got := int(state["remaining"].(float64)); got != remaining {
		t.Fatalf("rate_limit.remaining = %d, want %d", got, remaining)
	}
	if _, ok := state["reset_at"].(string); !ok {
		t.Fatalf("rate_limit.reset_at missing or wrong type: %#v", state)
	}
}

func toolResultMap(t *testing.T, result agent.ToolRuntimeResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(result.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result: %v; raw=%s", err, raw)
	}
	return out
}

type guardrailCaptureSink struct {
	mu     sync.Mutex
	events []agent.SSEEvent
	onSend func(agent.SSEEvent)
}

func (s *guardrailCaptureSink) Send(ev agent.SSEEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	fn := s.onSend
	s.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
	return nil
}

func (s *guardrailCaptureSink) WriteRaw(string) error { return nil }
func (s *guardrailCaptureSink) OnChunk(func(string))  {}

func TestExternalReadManualConfirmWeatherConfirmedAndDeclined(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "manual_confirm")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "true")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_LIMIT_PER_HOUR", "10")

	fetchCalls := 0
	replaceWeatherFetch(t, func(_ context.Context, _ enrichment.WeatherLookup, at, _ time.Time) (*model.WeatherReading, time.Time, error) {
		fetchCalls++
		return &model.WeatherReading{TempC: new(14.5), Condition: new("clear")}, at.Truncate(time.Hour), nil
	})

	reg := NewRegistry()
	registerWorking(reg, QueryWeatherAtPointTimeTool())

	// 1. A caller that cannot ask gets a structured requires_user_confirmation (never leaks internal sentinel).
	direct, err := NewGateway(reg, &Deps{Access: grantedAccess()}).Read(context.Background(), ReadRequest{
		Access: agent.Assistant(),
		UserID: "user-weather-direct", ToolName: "query_weather_at_point_time",
		Args: json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	})
	if err != nil {
		t.Fatalf("direct read error: %v", err)
	}
	if direct.Question != nil {
		t.Fatalf("a caller that cannot ask got a question: %+v", direct.Question)
	}
	directMap := direct.Result.Result.(map[string]any)
	if directMap["detail_status"] != "requires_user_confirmation" || fetchCalls != 0 {
		t.Fatalf("direct result = %#v, fetchCalls=%d", directMap, fetchCalls)
	}

	// 2. Interactive confirmed flow: prompts, fetches once, preserves provider rate_limit + puts tool quota in tool_rate_limit, burns tool quota only ONCE.
	confirm := agent.NewConfirmationManager(time.Minute)
	defer confirm.Close()
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Confirm: confirm, Access: grantedAccess()}))
	sink := &guardrailCaptureSink{
		onSend: func(ev agent.SSEEvent) {
			if ev.Type == agent.EventToolConfirmRequest {
				go confirm.ResolveChat(context.Background(), "user-weather-ok", "sess-w1", agent.ChatAnswer{ToolCallID: ev.ToolCallID, ConfirmationID: ev.ConfirmationID, Confirmed: true})
			}
		},
	}

	res, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "user-weather-ok",
		SessionID:  "sess-w1",
		MessageID:  "msg-w1",
		ToolCallID: "call-w1",
		ToolName:   "query_weather_at_point_time",
		Args:       json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	}, sink)
	if err != nil {
		t.Fatalf("confirmed Execute: %v", err)
	}
	gotMap := toolResultMap(t, res)
	if gotMap["status"] != "ok" || gotMap["source"] != weatherSourceExternal || fetchCalls != 1 {
		t.Fatalf("confirmed result = %#v, fetchCalls=%d", gotMap, fetchCalls)
	}
	// Provider rate_limit preserved AND runtime tool_rate_limit burned exactly once (120 -> 119).
	provRL, ok := gotMap["rate_limit"].(map[string]any)
	if !ok || provRL["consumed"] != true || int(provRL["limit_per_hour"].(float64)) != 10 {
		t.Fatalf("provider rate_limit clobbered: %#v", gotMap["rate_limit"])
	}
	toolRL, ok := gotMap["tool_rate_limit"].(map[string]any)
	if !ok || int(toolRL["remaining"].(float64)) != 119 {
		t.Fatalf("tool_rate_limit = %#v, want remaining=119 (single consumption across 2 passes)", gotMap["tool_rate_limit"])
	}

	// 3. Interactive declined flow: emits EventToolDeclined and does NOT call live weather provider.
	sinkDecline := &guardrailCaptureSink{
		onSend: func(ev agent.SSEEvent) {
			if ev.Type == agent.EventToolConfirmRequest {
				go confirm.ResolveChat(context.Background(), "user-weather-no", "sess-w2", agent.ChatAnswer{ToolCallID: ev.ToolCallID, ConfirmationID: ev.ConfirmationID, Confirmed: false})
			}
		},
	}
	declinedRes, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "user-weather-no",
		SessionID:  "sess-w2",
		MessageID:  "msg-w2",
		ToolCallID: "call-w2",
		ToolName:   "query_weather_at_point_time",
		Args:       json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	}, sinkDecline)
	if err != nil {
		t.Fatalf("declined Execute: %v", err)
	}
	decMap := toolResultMap(t, declinedRes)
	if declinedRes.Outcome != agent.OutcomeDeclined || declinedRes.ReasonCode != "declined" {
		t.Fatalf("unexpected result status: %+v", declinedRes.ResultStatus)
	}
	if decMap["status"] != "declined" || decMap["detail_status"] != "user_declined_external_read" || fetchCalls != 1 {
		t.Fatalf("declined result = %#v, fetchCalls=%d", decMap, fetchCalls)
	}
	// Session deletion after the decision wins over the second pass.
	lost := &guardrailCaptureSink{onSend: func(e agent.SSEEvent) {
		switch e.Type {
		case agent.EventToolConfirmRequest:
			confirm.ResolveChat(t.Context(), "user", "deleted", agent.ChatAnswer{ToolCallID: e.ToolCallID, ConfirmationID: e.ConfirmationID, Confirmed: true})
		case agent.EventToolConfirmed:
			_ = confirm.DeleteSession("user", "deleted", func() error { return nil })
		}
	}}
	failed, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{
		UserID: "user", SessionID: "deleted", ToolCallID: "call", ToolName: "query_weather_at_point_time", Args: json.RawMessage(`{"mode":"fetch_only","lat":12.3,"lng":15.6,"time":"2026-05-12T08:30:00Z"}`),
	}, lost)
	if err != nil || failed.Outcome != agent.OutcomeUnknown || fetchCalls != 1 {
		t.Fatalf("second pass after lost approval: %+v %v calls=%d", failed, err, fetchCalls)
	}

}

func TestExternalReadManualConfirmGeocodePlaceConfirmedAndDeclined(t *testing.T) {
	provider := &geocodePlaceForwardProvider{results: []geosearch.Result{{
		Name:   "Alpine Pass",
		Type:   "place",
		Lat:    47.2,
		Lng:    11.5,
		Source: geosearch.SourceExternal,
	}}}
	confirm := agent.NewConfirmationManager(time.Minute)
	defer confirm.Close()

	reg := NewRegistry()
	registerWorking(reg, GeocodePlaceTool())
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{
		Confirm:           confirm,
		Access:            grantedAccess(),
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyManualConfirm,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}))

	// Confirmed -> calls provider once.
	sinkOK := &guardrailCaptureSink{
		onSend: func(ev agent.SSEEvent) {
			if ev.Type == agent.EventToolConfirmRequest {
				go confirm.ResolveChat(context.Background(), "user-geo-ok", "sess-g1", agent.ChatAnswer{ToolCallID: ev.ToolCallID, ConfirmationID: ev.ConfirmationID, Confirmed: true})
			}
		},
	}
	resOK, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "user-geo-ok",
		SessionID:  "sess-g1",
		MessageID:  "msg-g1",
		ToolCallID: "call-g1",
		ToolName:   "geocode_place",
		Args:       json.RawMessage(`{"query":"Alpine Pass","sources":"external"}`),
	}, sinkOK)
	if err != nil {
		t.Fatalf("geocode confirmed Execute: %v", err)
	}
	okMap := toolResultMap(t, resOK)
	if okMap["status"] != "ok" || provider.calls != 1 {
		t.Fatalf("geocode ok = %#v, provider.calls=%d", okMap, provider.calls)
	}

	// Declined -> does not call provider again.
	sinkNo := &guardrailCaptureSink{
		onSend: func(ev agent.SSEEvent) {
			if ev.Type == agent.EventToolConfirmRequest {
				go confirm.ResolveChat(context.Background(), "user-geo-no", "sess-g2", agent.ChatAnswer{ToolCallID: ev.ToolCallID, ConfirmationID: ev.ConfirmationID, Confirmed: false})
			}
		},
	}
	resNo, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "user-geo-no",
		SessionID:  "sess-g2",
		MessageID:  "msg-g2",
		ToolCallID: "call-g2",
		ToolName:   "geocode_place",
		Args:       json.RawMessage(`{"query":"Other Pass","sources":"external"}`),
	}, sinkNo)
	if err != nil {
		t.Fatalf("geocode declined Execute: %v", err)
	}
	noMap := toolResultMap(t, resNo)
	if noMap["status"] != "declined" || noMap["purpose"] != "external_geocoding" || provider.calls != 1 {
		t.Fatalf("geocode declined = %#v, provider.calls=%d", noMap, provider.calls)
	}
}

func TestRequiresAdminFailClosedAcrossVisibilityAndExecution(t *testing.T) {
	reg := NewRegistry()
	readCalls := 0
	reg.Register(&Tool{
		Name:          "admin_diag_read",
		Group:         GroupCapabilities,
		ForeignText:   ForeignTextNone,
		Rights:        rightsIn(agent.ScopePublic),
		Description:   "Admin only read",
		InputSchema:   json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:    PermissionRead,
		RequiresAdmin: true,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			readCalls++
			return map[string]any{"status": "ok"}, nil
		},
	})
	reg.Register(&Tool{
		Name:          "admin_preview",
		Group:         GroupOther,
		ForeignText:   ForeignTextNone,
		Rights:        rightsIn(agent.ScopePublic),
		Description:   "Admin only preview",
		InputSchema:   json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:    PermissionRead,
		AuditMode:     AuditPreview,
		RequiresAdmin: true,
		ExecutePreview: func(context.Context, *PreviewExecutionDeps, string, json.RawMessage) (any, error) {
			return map[string]any{"status": "ok"}, nil
		},
	})

	// Visibility: offered to administrators only and never in the manifest.
	if visible := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, defaultRights(), nil).Visible; len(visible) != 0 {
		t.Fatalf("catalog leaked admin tools: %#v", visible)
	}
	if visible := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), IsAdmin: true}, defaultRights(), nil).Visible; len(visible) != 2 {
		t.Fatalf("catalog for an administrator has %d tools, want 2", len(visible))
	}
	if manifest := reg.CapabilityManifest(defaultRights(), agent.ProfileResolution{}); len(manifest) != 0 {
		t.Fatalf("CapabilityManifest leaked admin tools: %#v", manifest)
	}

	// Execution fails closed.
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))
	for _, name := range []string{"admin_diag_read", "admin_preview"} {
		result, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{UserID: "u1", ToolName: name, Args: json.RawMessage(`{}`)}, nil)
		if err == nil || !strings.Contains(err.Error(), "admin privileges required") || result.Outcome != agent.OutcomeBlocked {
			t.Fatalf("%s for a non-admin: result %+v, err = %v", name, result.ResultStatus, err)
		}
	}

	// Admin caller succeeds when no DB demotion blocks it.
	if _, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{UserID: "u1", ToolName: "admin_diag_read", Args: json.RawMessage(`{}`), IsAdmin: true}, nil); err != nil {
		t.Fatalf("runtime Execute with IsAdmin=true failed: %v", err)
	}
	if readCalls != 1 {
		t.Fatalf("readCalls = %d, want 1", readCalls)
	}
}

func TestPublicToolCallArgsSanitizesSecretsAndConsentTokens(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_with_args",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Read tool",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionRead,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) { return nil, nil },
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))

	raw, ok := runtime.PublicToolCallArgs("read_with_args", json.RawMessage(`{"query":"alps","api_key":"top-secret","consent_token":"tok-123"}`))
	if !ok {
		t.Fatal("PublicToolCallArgs returned false for read tool")
	}
	text := string(raw)
	if strings.Contains(text, "top-secret") || strings.Contains(text, "tok-123") || !strings.Contains(text, "alps") {
		t.Fatalf("PublicToolCallArgs did not sanitize secrets/tokens: %s", text)
	}
}

type failingGuardrailSink struct {
	failOnType string
	onSend     func(agent.SSEEvent)
}

func (s *failingGuardrailSink) Send(ev agent.SSEEvent) error {
	if s.onSend != nil {
		s.onSend(ev)
	}
	if ev.Type == s.failOnType {
		return errors.New("sse broken pipe")
	}
	return nil
}

func (s *failingGuardrailSink) WriteRaw(string) error { return nil }
func (s *failingGuardrailSink) OnChunk(func(string))  {}

func TestExternalReadManualConfirmTimeoutCancelAndSinkSendFailureCleanup(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "manual_confirm")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "true")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_LIMIT_PER_HOUR", "10")

	fetchCalls := 0
	replaceWeatherFetch(t, func(context.Context, enrichment.WeatherLookup, time.Time, time.Time) (*model.WeatherReading, time.Time, error) {
		fetchCalls++
		return nil, time.Time{}, nil
	})

	reg := NewRegistry()
	registerWorking(reg, QueryWeatherAtPointTimeTool())

	// 1. Timeout response produces declined/timeout without calling provider.
	confirm := agent.NewConfirmationManager(100 * time.Millisecond)
	defer confirm.Close()
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Confirm: confirm, Access: grantedAccess()}))
	timeoutSink := &guardrailCaptureSink{}
	resTO, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "u-to",
		SessionID:  "sess-to",
		MessageID:  "m-to",
		ToolCallID: "call-to",
		ToolName:   "query_weather_at_point_time",
		Args:       json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	}, timeoutSink)
	if err != nil {
		t.Fatalf("timeout Execute: %v", err)
	}
	toMap := toolResultMap(t, resTO)
	if toMap["status"] != "declined" || toMap["reason"] != "timeout" || fetchCalls != 0 {
		t.Fatalf("timeout result = %#v, fetchCalls=%d", toMap, fetchCalls)
	}

	// 2. Context cancellation cancels the pending confirmation cleanly.
	cancelCtx, cancel := context.WithCancel(context.Background())
	var cancelledID, failedID string
	cancelSink := &guardrailCaptureSink{
		onSend: func(ev agent.SSEEvent) {
			if ev.Type == agent.EventToolConfirmRequest {
				cancelledID = ev.ConfirmationID
				cancel()
			}
		},
	}
	resCancel, err := runtime.Execute(cancelCtx, agent.ToolRuntimeRequest{
		UserID:     "u-cancel",
		SessionID:  "sess-cancel",
		MessageID:  "m-cancel",
		ToolCallID: "call-cancel",
		ToolName:   "query_weather_at_point_time",
		Args:       json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	}, cancelSink)
	if err != nil {
		t.Fatalf("cancel Execute: %v", err)
	}
	cancelMap := toolResultMap(t, resCancel)
	if cancelMap["status"] != "cancelled" || fetchCalls != 0 {
		t.Fatalf("cancel result = %#v, fetchCalls=%d", cancelMap, fetchCalls)
	}
	if cancelledID == "" || confirm.ResolveChat(t.Context(), "u-cancel", "sess-cancel", agent.ChatAnswer{ToolCallID: "call-cancel", ConfirmationID: cancelledID, Confirmed: true}) {
		t.Fatal("pending confirmation remained active after ctx.Done() cancellation")
	}

	// 3. Failing sink.Send on EventToolConfirmRequest cleans up pending confirmation via Cancel.
	failSink := &failingGuardrailSink{failOnType: agent.EventToolConfirmRequest, onSend: func(ev agent.SSEEvent) { failedID = ev.ConfirmationID }}
	if _, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "u-fail",
		SessionID:  "sess-fail",
		MessageID:  "m-fail",
		ToolCallID: "call-fail",
		ToolName:   "query_weather_at_point_time",
		Args:       json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`),
	}, failSink); err == nil {
		t.Fatal("expected error when sink.Send fails")
	}
	if failedID == "" || confirm.ResolveChat(t.Context(), "u-fail", "sess-fail", agent.ChatAnswer{ToolCallID: "call-fail", ConfirmationID: failedID, Confirmed: true}) {
		t.Fatal("pending confirmation leaked after sink.Send failure")
	}
}

type stalledConfirmationSink struct {
	heartbeat bool
	release   chan struct{}
	started   chan struct{}
}

func (s *stalledConfirmationSink) Send(agent.SSEEvent) error {
	if !s.heartbeat {
		close(s.started)
		<-s.release
	}
	return nil
}
func (s *stalledConfirmationSink) WriteRaw(string) error {
	close(s.started)
	<-s.release
	return nil
}
func (s *stalledConfirmationSink) OnChunk(func(string)) {}

func TestChatConfirmationBlockedOutput(t *testing.T) {
	for _, kind := range []agent.ConfirmKind{agent.ConfirmKindWriteTool, agent.ConfirmKindExternalRead} {
		for _, heartbeat := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				m := agent.NewConfirmationManager(5 * time.Minute)
				defer m.Close()
				sink := &stalledConfirmationSink{heartbeat, make(chan struct{}), make(chan struct{})}
				ctx, join := agent.TrackConfirmationWrites(t.Context())
				start := time.Now()
				owner, err := m.RegisterChat(ctx, agent.PendingConfirm{UserID: "user", SessionID: "session", ToolCallID: "call", Tool: "example", Kind: kind, ActionID: "action"})
				if err != nil {
					t.Fatal(err)
				}
				defer owner.Detach()
				_, err = askForConfirmation(ctx, sink, owner, agent.SSEEvent{ToolCallID: "call", Tool: "example"}, nil)
				close(sink.release)
				join()
				select {
				case <-sink.started:
				default:
					t.Fatal("write did not block")
				}
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Minute+5*time.Second {
					t.Fatalf("blocked %s, heartbeat %t: %v after %v", kind, heartbeat, err, time.Since(start))
				}
				if _, _, ok := owner.Consume(ctx); ok {
					t.Fatal("consumed after blocked write")
				}
			})
		}
	}
}
