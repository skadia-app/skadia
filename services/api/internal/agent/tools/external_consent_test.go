package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestExternalReadConsentRequiresServerIssuedConfirmedToken(t *testing.T) {
	reg := NewRegistry()
	executed := 0
	reg.Register(&Tool{
		Name:        "external_place_lookup",
		Rights:      rightsIn(agent.ScopePublic),
		Description: "External place lookup",
		InputSchema: json.RawMessage(`{
			"type":"object",
			"properties":{"query":{"type":"string"}},
			"required":["query"],
			"additionalProperties":false
		}`),
		Permission: PermissionRead,
		ExternalRead: &ExternalReadRequirement{
			Policy:  ExternalReadPolicyManualConfirm,
			Purpose: "external_geocoding",
		},
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			executed++
			var in struct {
				Query        string `json:"query"`
				ConsentToken string `json:"consent_token"`
				Confirmed    bool   `json:"confirmed"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			if in.ConsentToken != "" || in.Confirmed {
				t.Fatalf("executor received consent control fields: %#v", in)
			}
			return map[string]any{"status": "ok", "query": in.Query}, nil
		},
	})
	consent := NewExternalReadConsentManager(time.Minute)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{ExternalConsent: consent}))

	first := executeGuardrailTool(t, runtime, "user-a", "external_place_lookup", json.RawMessage(`{"query":"Synthetic Place"}`))
	assertToolStatus(t, first, "requires_user_confirmation")
	request := consentRequestFromResult(t, first)
	if request.Token == "" {
		t.Fatalf("consent token missing: %#v", request)
	}
	if executed != 0 {
		t.Fatalf("external tool executed before confirmation")
	}

	selfApproved := executeGuardrailTool(t, runtime, "user-a", "external_place_lookup", json.RawMessage(`{
		"query":"Synthetic Place",
		"consent_token":"model-made-token",
		"confirmed":true
	}`))
	assertToolStatus(t, selfApproved, "requires_user_confirmation")
	if executed != 0 {
		t.Fatalf("external tool executed with model-supplied self-approval")
	}

	unconfirmedServerToken := executeGuardrailTool(t, runtime, "user-a", "external_place_lookup", json.RawMessage(`{
		"query":"Synthetic Place",
		"consent_token":"`+request.Token+`"
	}`))
	assertToolStatus(t, unconfirmedServerToken, "requires_user_confirmation")
	if executed != 0 {
		t.Fatalf("external tool executed with unconfirmed server token")
	}

	if !consent.Confirm("user-a", request.Token) {
		t.Fatal("Confirm returned false for server-issued token")
	}
	confirmed := executeGuardrailTool(t, runtime, "user-a", "external_place_lookup", json.RawMessage(`{
		"query":"Synthetic Place",
		"consent_token":"`+request.Token+`"
	}`))
	assertToolStatus(t, confirmed, "ok")
	if executed != 1 {
		t.Fatalf("external tool executed %d times, want 1", executed)
	}

	reused := executeGuardrailTool(t, runtime, "user-a", "external_place_lookup", json.RawMessage(`{
		"query":"Synthetic Place",
		"consent_token":"`+request.Token+`"
	}`))
	assertToolStatus(t, reused, "requires_user_confirmation")
	if executed != 1 {
		t.Fatalf("external tool executed after one-time token reuse")
	}
}

func TestExternalReadConsentRejectsTokenForDifferentUserOrArgs(t *testing.T) {
	reg := NewRegistry()
	executed := 0
	reg.Register(&Tool{
		Name:        "external_weather_lookup",
		Rights:      rightsIn(agent.ScopePublic),
		Description: "External weather lookup",
		InputSchema: json.RawMessage(`{
			"type":"object",
			"properties":{"query":{"type":"string"}},
			"required":["query"],
			"additionalProperties":false
		}`),
		Permission: PermissionRead,
		ExternalRead: &ExternalReadRequirement{
			Policy:  ExternalReadPolicyManualConfirm,
			Purpose: "live_weather",
		},
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			executed++
			return map[string]any{"status": "ok"}, nil
		},
	})
	consent := NewExternalReadConsentManager(time.Minute)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{ExternalConsent: consent}))

	first := executeGuardrailTool(t, runtime, "user-a", "external_weather_lookup", json.RawMessage(`{"query":"synthetic forecast window"}`))
	request := consentRequestFromResult(t, first)
	if !consent.Confirm("user-a", request.Token) {
		t.Fatal("Confirm returned false for server-issued token")
	}

	wrongUser := executeGuardrailTool(t, runtime, "user-b", "external_weather_lookup", json.RawMessage(`{
		"query":"synthetic forecast window",
		"consent_token":"`+request.Token+`"
	}`))
	assertToolStatus(t, wrongUser, "requires_user_confirmation")

	wrongArgs := executeGuardrailTool(t, runtime, "user-a", "external_weather_lookup", json.RawMessage(`{
		"query":"different synthetic forecast window",
		"consent_token":"`+request.Token+`"
	}`))
	assertToolStatus(t, wrongArgs, "requires_user_confirmation")
	if executed != 0 {
		t.Fatalf("external tool executed despite mismatched consent")
	}
}

func consentRequestFromResult(t *testing.T, result agent.ToolRuntimeResult) ExternalReadConsentRequest {
	t.Helper()
	raw, err := json.Marshal(toolResultMap(t, result)["consent_request"])
	if err != nil {
		t.Fatalf("marshal consent_request: %v", err)
	}
	var request ExternalReadConsentRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatalf("unmarshal consent_request: %v; raw=%s", err, raw)
	}
	return request
}

func TestExternalReadConsentRequestPrunesExpiredRequests(t *testing.T) {
	ctx := context.Background()
	consent := NewExternalReadConsentManager(time.Minute)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	consent.now = func() time.Time { return now }
	req := agentExternalReadConsentRequest{
		UserID: "user-a", SessionID: "session-a", ToolName: "synthetic_tool",
		Args: json.RawMessage(`{"q":"synthetic"}`),
	}

	var stale []string
	for range 5 {
		r, err := consent.Request(ctx, req)
		if err != nil {
			t.Fatalf("Request: %v", err)
		}
		stale = append(stale, r.Token)
	}
	longReq := req
	longReq.TTL = 10 * time.Minute
	longLived, err := consent.Request(ctx, longReq)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}

	now = now.Add(2 * time.Minute)
	fresh, err := consent.Request(ctx, req)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	consent.mu.Lock()
	n := len(consent.entries)
	_, hasStale := consent.entries[stale[0]]
	consent.mu.Unlock()
	if n != 2 || hasStale {
		t.Fatalf("entries = %d (stale kept: %v), want 2 without expired requests", n, hasStale)
	}
	// Requests within their own TTL still work.
	for _, tok := range []string{longLived.Token, fresh.Token} {
		if !consent.Confirm("user-a", tok) {
			t.Fatal("unexpired request could not be confirmed")
		}
	}
	if !consent.Consume(ctx, req, fresh.Token) {
		t.Fatal("confirmed fresh request could not be consumed")
	}
}

// A read call reaches the schema and the tool with the numbers that were sent.
func TestReadCallKeepsOriginalNumbers(t *testing.T) {
	var got string
	reg := NewRegistry()
	reg.Register(&Tool{
		Name: "read_numbers", Rights: rightsIn(agent.ScopePublic), Description: "Read numbers", Permission: PermissionRead,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"min":{"type":"number","minimum":0},"nested":{"type":"array","items":{"type":"object","properties":{"min":{"type":"number","minimum":0}}}}},"additionalProperties":false}`),
		ExecuteRead: func(_ context.Context, _ *Deps, _ string, args json.RawMessage) (any, error) {
			got = string(args)
			return map[string]any{"status": "ok"}, nil
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{}))
	for _, tc := range []struct {
		number, want string // no want: refused
	}{
		{"5", "5"}, {"5.0", "5"}, {"0.1", "0.1"}, {"4.2e2", "420"}, {"1e-300", "1e-300"}, {"1e-400", "1e-400"},
		{"1.1e-1000", ""}, {"-1.1e-1000", ""}, {"-1e-400", ""}, {"1e1001", ""}, {"1e999999999999", ""}, {"-1", ""},
	} {
		for _, form := range []string{`{"min":%s}`, `{"nested":[{"min":%s}]}`} {
			args, want := fmt.Sprintf(form, tc.number), fmt.Sprintf(form, tc.want)
			got = ""
			_, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{
				UserID: "user-a", ToolName: "read_numbers", Args: json.RawMessage(args[:len(args)-1] + `,"confirmed":true}`),
			}, nil)
			if tc.want != "" && (err != nil || got != want) || tc.want == "" && (err == nil || got != "") {
				t.Errorf("%s: tool got %q, error %v", args, got, err)
			}
			if public, _ := runtime.PublicToolCallArgs("read_numbers", json.RawMessage(args)); tc.number == "1.1e-1000" && string(public) != args {
				t.Errorf("shown arguments = %s, want %s", public, args)
			}
		}
	}
}

// Integer fields of the tools read whole numbers in every notation.
func TestReadCallTurnsWholeNumbersIntoIntegers(t *testing.T) {
	var got struct{ Limit *int }
	reg := NewRegistry()
	reg.Register(&Tool{
		Name: "read_limit", Rights: rightsIn(agent.ScopePublic), Description: "Read a limit", Permission: PermissionRead,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer"}},"additionalProperties":false}`),
		ExecuteRead: func(_ context.Context, _ *Deps, _ string, args json.RawMessage) (any, error) {
			return map[string]any{"status": "ok"}, json.Unmarshal(args, &got)
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{}))
	for _, number := range []string{"10", "10.0", "1e1"} {
		got.Limit = nil
		_, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{UserID: "user-a", ToolName: "read_limit", Args: json.RawMessage(`{"limit":` + number + `}`)}, nil)
		if err != nil || got.Limit == nil || *got.Limit != 10 {
			t.Errorf("%s: %v, %v", number, got.Limit, err)
		}
	}
}

// Consents that were given before keep matching, in every notation of the same
// call. A number that would become zero is another call.
func TestExternalReadHashKeepsGivenConsents(t *testing.T) {
	const given = "28538360826b4b0f8974a54d9ea41f0c37b0deee13716cea713ebd197f2ba52c"
	for _, args := range []string{
		`{"q":"x","n":5,"a":{"c":420,"b":[1,2.5]}}`,
		` {"a": {"b": [1.0, 25e-1], "c": 4.2e2}, "n": 5.0, "q": "\u0078", "consent_token": "t", "confirmed": true}`,
	} {
		if got := hashExternalReadArgs(json.RawMessage(args)); got != given {
			t.Errorf("hash of %s = %s, want %s", args, got, given)
		}
	}
	zero := hashExternalReadArgs(json.RawMessage(`{"n":0}`))
	for _, number := range []string{"0.0", "0e9"} {
		if hashExternalReadArgs(json.RawMessage(`{"n":`+number+`}`)) != zero {
			t.Errorf("%s does not match 0", number)
		}
	}
	for _, number := range []string{"1.1e-1000", "-1.1e-1000", "1e1001"} {
		if hashExternalReadArgs(json.RawMessage(`{"n":`+number+`}`)) == zero {
			t.Errorf("%s matches a consent for 0", number)
		}
	}
}
