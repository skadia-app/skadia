package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// fakeConsent are the fields with which a model can claim a consent.
const fakeConsent = `"confirmed":true,"user_confirmed":true,"consent_token":"made-up","external_consent_token":"made-up"`

var bothAccesses = []agent.AccessRef{agent.Assistant(), agent.ExternalAccess("program")}

// A tool that declares an external lookup runs only after the user answered the
// question of the core, whoever calls it and whatever the arguments claim.
func TestDeclaredExternalReadNeedsTheAnswer(t *testing.T) {
	var got []string
	reg := NewRegistry()
	reg.Register(&Tool{
		Name: "external_lookup", Group: GroupOther, ForeignText: ForeignTextExternal, Rights: rightsIn(agent.ScopePublic), Description: "Look up", Permission: PermissionRead, RateLimitPerHour: 10,
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`),
		ExternalRead: &ExternalReadRequirement{Policy: ExternalReadPolicyManualConfirm, Purpose: "external_lookup"},
		ExecuteRead: func(_ context.Context, _ *Deps, _ string, args json.RawMessage) (any, error) {
			got = append(got, string(args))
			return map[string]any{"status": "ok"}, nil
		},
	})
	for _, access := range bothAccesses {
		for _, claims := range []string{"", "," + fakeConsent} {
			got = nil
			gateway := NewGateway(reg, &Deps{Access: grantedAccess()})
			req := ReadRequest{Access: access, UserID: "user", ToolName: "external_lookup", Args: json.RawMessage(`{"query":"Synthetic"` + claims + `}`)}
			outcome, err := gateway.Read(t.Context(), req)
			if err != nil || outcome.Question != nil || outcome.Result.Outcome != agent.OutcomeBlocked || outcome.Result.Reason != agent.ReasonConsentNeeded || outcome.Result.ReasonCode != "confirmation_required" {
				t.Fatalf("%s without a way to ask: %+v, %v", access, outcome, err)
			}
			req.CanAsk = true
			for _, approve := range []bool{false, true} {
				outcome, err = gateway.Read(t.Context(), req)
				if err != nil || outcome.Question == nil || len(got) != 0 {
					t.Fatalf("%s: %+v, %v after %v", access, outcome, err, got)
				}
				if strings.Contains(fmt.Sprint(outcome.Question.Preview), "made-up") {
					t.Errorf("the question shows the claim: %v", outcome.Question.Preview)
				}
				if approve {
					outcome, err = outcome.Question.Approve(t.Context())
				} else {
					outcome.Result, err = outcome.Question.Decline("user")
				}
				if want := map[bool]string{true: agent.OutcomeSucceeded, false: agent.OutcomeDeclined}[approve]; err != nil || outcome.Result.Outcome != want {
					t.Fatalf("%s approved %t: %+v, %v", access, approve, outcome.Result, err)
				}
			}
			if len(got) != 1 || got[0] != `{"query":"Synthetic"}` {
				t.Errorf("%s: the tool got %v", access, got)
			}
		}
	}
}

// The two ways a tool treats a claimed consent, on the tools that send
// something out: geocoding gets its arguments without the claim, the weather
// refuses them. Neither asks its service.
func TestClaimedConsentReachesNoService(t *testing.T) {
	gateway, places := geocodeGateway(grantedAccess())
	registerWorking(gateway.Registry, QueryWeatherAtPointTimeTool())
	confirmLiveWeather(t, "10")
	weather := startWeatherService(t)
	runtime := NewAgentToolRuntime(gateway)
	for tool, tc := range map[string]struct {
		args   string
		reason agent.ToolReason
	}{
		"geocode_place": {`{"query":"Alpine Pass","sources":"external",` + fakeConsent + `}`, agent.ReasonConsentNeeded},
		weatherToolName: {`{"lat":47.1,"lng":11.2,"mode":"fetch_only","query_kind":"current_place",` + fakeConsent + `}`, agent.ReasonInvalidInput},
	} {
		results := map[string]agent.ToolRuntimeResult{}
		for _, access := range bothAccesses {
			outcome, _ := gateway.Read(t.Context(), ReadRequest{Access: access, UserID: "user-geocode", ToolName: tool, Args: json.RawMessage(tc.args)})
			results[access.String()] = outcome.Result
		}
		results["chat"], _ = runtime.Execute(t.Context(), agent.ToolRuntimeRequest{UserID: "user-geocode", ToolName: tool, Args: json.RawMessage(tc.args)}, nil)
		for caller, result := range results {
			if result.Reason != tc.reason || result.Outcome == agent.OutcomeSucceeded {
				t.Errorf("%s through %s: %+v", tool, caller, result)
			}
		}
	}
	if places.calls != 0 || len(weather.sent) != 0 {
		t.Errorf("%d places and %d weather requests were sent", places.calls, len(weather.sent))
	}
}

// A read call reaches the schema and the tool with the numbers that were sent.
func TestReadCallKeepsOriginalNumbers(t *testing.T) {
	var got string
	reg := NewRegistry()
	reg.Register(&Tool{
		Name: "read_numbers", Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Description: "Read numbers", Permission: PermissionRead,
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
		{"5", "5"}, {"5.0", "5"}, {"9007199254740993", "9007199254740993"}, {"0.1", "0.1"}, {"4.2e2", "420"}, {"1e-300", "1e-300"}, {"1e-400", "1e-400"},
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
		Name: "read_limit", Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Description: "Read a limit", Permission: PermissionRead,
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

// A number is written another way only if it stays exactly the same.
func TestPlainNumber(t *testing.T) {
	for number, want := range map[string]string{
		"5.0": "5", "0.0": "0", "-3.00": "-3", "4.2e2": "420", "25e-1": "2.5", "0.10": "0.1", "-0.5": "-0.5", "1e21": "1e+21",
		"9007199254740993": "9007199254740993", "9007199254740993.0": "9007199254740993", "-9223372036854775808": "-9223372036854775808",
		"0.12345678901234567890123": "0.12345678901234567890123", "123456789012345678901234567890": "123456789012345678901234567890",
		"1e-400": "1e-400", "1e400": "1e400", "1.1e-1000": "1.1e-1000", "1e999999999999": "1e999999999999",
	} {
		if got := plainNumber(json.Number(number)); string(got) != want {
			t.Errorf("%s is written as %s, want %s", number, got, want)
		}
	}
}
