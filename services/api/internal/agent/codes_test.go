package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "i/o timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func TestChatErrorForMapsEveryCode(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantCode   string
		wantParams map[string]any
	}{
		{name: "nil", err: nil, wantCode: CodeUnknown},
		{name: "cancelled", err: fmt.Errorf("stream: %w", context.Canceled), wantCode: CodeCancelled},
		{name: "deadline", err: fmt.Errorf("stream: %w", context.DeadlineExceeded), wantCode: CodeTimeout},
		{name: "net timeout", err: fmt.Errorf("read: %w", timeoutNetError{}), wantCode: CodeTimeout},
		{name: "chat disabled", err: ErrChatProfileDisabled, wantCode: CodeChatDisabled},
		{name: "role disabled", err: wrapLLMResolveError(ErrLLMRoleDisabled, "role off"), wantCode: CodeLLMRoleDisabled},
		{name: "role not approved", err: wrapLLMResolveError(ErrLLMRoleNotApproved, "not approved"), wantCode: CodeLLMRoleDisabled},
		{name: "role incomplete", err: wrapLLMResolveError(ErrLLMRoleIncomplete, "incomplete"), wantCode: CodeLLMRoleIncomplete},
		{name: "role invalid", err: wrapLLMResolveError(ErrLLMRoleInvalid, "invalid"), wantCode: CodeLLMRoleIncomplete},
		{
			name:       "context window too small",
			err:        fmt.Errorf("exposure: %w", &ContextWindowTooSmallError{Required: 9000, Configured: 4096}),
			wantCode:   CodeContextWindowTooSmall,
			wantParams: map[string]any{ParamRequired: 9000, ParamConfigured: 4096},
		},
		{name: "context window exceeded", err: ErrContextWindowExceeded, wantCode: CodeContextWindowExceeded},
		{name: "truncated tool call", err: fmt.Errorf("tool call aborted (length): %w", ErrTruncatedMaxTokens), wantCode: CodeTruncatedMaxTokens},
		{name: "truncated reasoning", err: ErrTruncatedReasoning, wantCode: CodeTruncatedReasoning},
		{name: "content filter", err: fmt.Errorf("tool call aborted (content_filter): %w", ErrContentFiltered), wantCode: CodeContentFilter},
		{
			name:       "429 with retry after",
			err:        &llmwire.UpstreamHTTPError{Status: 429, RetryAfter: 2500 * time.Millisecond, Body: "secret"},
			wantCode:   CodeRateLimited,
			wantParams: map[string]any{ParamRetryAfterS: 3},
		},
		{name: "quota exhausted", err: &llmwire.UpstreamStreamError{Code: "insufficient_quota", Message: "secret"}, wantCode: CodeQuotaExhausted},
		{name: "429 without retry after", err: &llmwire.UpstreamHTTPError{Status: 429}, wantCode: CodeRateLimited},
		{name: "503", err: &llmwire.UpstreamHTTPError{Status: 503}, wantCode: CodeProviderOverloaded},
		{name: "529", err: &llmwire.UpstreamHTTPError{Status: 529}, wantCode: CodeProviderOverloaded},
		{name: "401", err: &llmwire.UpstreamHTTPError{Status: 401}, wantCode: CodeUpstreamAuth},
		{name: "403", err: &llmwire.UpstreamHTTPError{Status: 403}, wantCode: CodeUpstreamAuth},
		{name: "400", err: &llmwire.UpstreamHTTPError{Status: 400}, wantCode: CodeUpstreamRejected},
		{name: "404", err: &llmwire.UpstreamHTTPError{Status: 404}, wantCode: CodeUpstreamRejected},
		{name: "500", err: &llmwire.UpstreamHTTPError{Status: 500}, wantCode: CodeUnavailable},
		{name: "wrapped 429", err: fmt.Errorf("hop: %w", &llmwire.UpstreamHTTPError{Status: 429}), wantCode: CodeRateLimited},
		{name: "stream 429", err: &llmwire.UpstreamStreamError{Status: 429, Message: "secret"}, wantCode: CodeRateLimited},
		{name: "stream 503", err: &llmwire.UpstreamStreamError{Status: 503}, wantCode: CodeProviderOverloaded},
		{name: "stream unknown status", err: &llmwire.UpstreamStreamError{Code: "kv_cache_full"}, wantCode: CodeUnavailable},
		{name: "other", err: errors.New("dial tcp: connection refused"), wantCode: CodeUnavailable},
	}
	specs := map[string]AgentCodeSpec{}
	for _, spec := range AgentCodes() {
		specs[spec.Code] = spec
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := ChatErrorFor(tc.err)
			if info.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q", info.Code, tc.wantCode)
			}
			if !maps.Equal(info.Params, tc.wantParams) {
				t.Fatalf("Params = %v, want %v", info.Params, tc.wantParams)
			}
			if info.Text == "" || strings.Contains(info.Text, "secret") {
				t.Fatalf("Text = %q, want non-empty English fallback without provider text", info.Text)
			}
			spec, ok := specs[info.Code]
			if !ok || spec.Event != EventError {
				t.Fatalf("code %q is not listed in AgentCodes as a chat.error code", info.Code)
			}
			for param := range info.Params {
				if !slices.Contains(spec.Params, param) && !slices.Contains(spec.OptionalParams, param) {
					t.Fatalf("param %q of %q is not listed in AgentCodes", param, info.Code)
				}
			}
			for _, param := range spec.Params {
				if _, ok := info.Params[param]; !ok {
					t.Fatalf("required param %q of %q missing", param, info.Code)
				}
			}
			ev := info.Event("m1")
			if ev.Type != EventError || ev.Code != info.Code || ev.Error != info.Text {
				t.Fatalf("Event = %+v, want chat.error with code and text", ev)
			}
		})
		covered[tc.wantCode] = true
	}
	for code, spec := range specs {
		if spec.Event == EventError && !covered[code] {
			t.Errorf("chat.error code %q has no mapping case", code)
		}
	}
}

func TestAgentStreamUpstreamRateLimitSendsCodeWithoutProviderText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"provider secret quota detail"}}`)
	}))
	t.Cleanup(server.Close)

	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		Tools:       &fakeToolRuntime{},
		StreamChat: func(ctx context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
			client := llmwire.NewChatCompletionsClient(server.URL, "key", nil)
			client.MaxRetries = 0
			return client.Stream(ctx, params)
		},
	})
	sink := &captureSink{}
	err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "hello"}, sink)
	if _, ok := errors.AsType[*llmwire.UpstreamHTTPError](err); !ok {
		t.Fatalf("Stream err = %v, want *UpstreamHTTPError", err)
	}
	var errEvent *SSEEvent
	for i := range sink.events {
		if sink.events[i].Type == EventError {
			errEvent = &sink.events[i]
		}
	}
	if errEvent == nil {
		t.Fatal("no chat.error event")
	}
	if errEvent.Code != CodeRateLimited || errEvent.Params[ParamRetryAfterS] != 12 {
		t.Fatalf("chat.error = %+v, want rate_limited with retry_after_s 12", *errEvent)
	}
	raw, _ := json.Marshal(errEvent)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "HTTP 429") {
		t.Fatalf("chat.error leaks provider text: %s", raw)
	}
}

func TestAgentStreamErrorObjectInStreamSendsCode(t *testing.T) {
	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		Tools:       &fakeToolRuntime{},
		StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				Error: &llmwire.ChatError{Code: "503", Message: "provider secret slot detail"},
			}}}
		},
	})
	sink := &captureSink{}
	_ = a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "hello"}, sink)
	last := sink.events[len(sink.events)-1]
	if last.Type != EventError || last.Code != CodeProviderOverloaded {
		t.Fatalf("last event = %+v, want chat.error provider_overloaded", last)
	}
	if strings.Contains(last.Error, "secret") {
		t.Fatalf("chat.error text leaks provider text: %q", last.Error)
	}
}

func TestAgentStreamSendsProgressCodes(t *testing.T) {
	hop := 0
	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		Tools:       &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"count":1}`}},
		StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
			hop++
			if hop == 1 {
				return &fakeStream{events: []llmwire.ChatStreamEvent{{
					ReasoningDelta: "hm",
					ToolCalls:      []llmwire.ToolCallDelta{{Index: 0, ID: "tc-1", Name: "query_activities", Args: `{}`}},
					FinishReason:   "tool_calls",
				}}}
			}
			return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "done", FinishReason: "stop"}}}
		},
	})
	sink := &captureSink{}
	if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "show activities"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	seen := map[string]SSEEvent{}
	for _, ev := range sink.events {
		if ev.Type == EventThinking {
			if ev.Code == "" {
				t.Fatalf("chat.thinking without code: %+v", ev)
			}
			seen[ev.Code] = ev
		}
	}
	for _, code := range []string{CodeAnalyze, CodeReasoning, CodeHop} {
		if _, ok := seen[code]; !ok {
			t.Fatalf("no chat.thinking with code %q in %v", code, seen)
		}
	}
	hopEvent := seen[CodeHop]
	if hopEvent.Params[ParamHopN] != 1 || hopEvent.Params[ParamHopMax] == nil {
		t.Fatalf("hop params = %v, want n=1 and max", hopEvent.Params)
	}
}

func TestAgentUserQuestionCarriesCode(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{
		AskUser:        true,
		Question:       `The tag "T" does not exist yet. Should I create it first?`,
		QuestionCode:   CodeCreateMissingObject,
		QuestionParams: map[string]any{ParamObject: MissingObjectTag, ParamName: "T"},
	}}
	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		Tools:       runtime,
		StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "tc-1", Name: "query_activities", Args: `{}`}},
				FinishReason: "tool_calls",
			}}}
		},
	})
	sink := &captureSink{}
	if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "tag it"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	last := sink.events[len(sink.events)-1]
	if last.Type != EventUserQuestion || last.Code != CodeCreateMissingObject || last.Params[ParamName] != "T" || last.Params[ParamObject] != MissingObjectTag {
		t.Fatalf("last event = %+v, want chat.user_question create_missing_object", last)
	}
}

// codeKeyVariants mirrors VARIANTS in frontend/src/components/chat/agentCodes.ts:
// an optional param selects the key <code><suffix> when it is present.
var codeKeyVariants = map[string]string{
	ParamRetryAfterS: "_retry",
	ParamName:        "_named",
}

// untranslatedCodes may lack a frontend key; the browser then shows the
// English fallback text.
var untranslatedCodes = map[string]bool{}

// additionalTranslatedCodes is the extension point for further code groups
// that must have frontend keys (for example the keys of write tool previews).
func additionalTranslatedCodes() []AgentCodeSpec { return nil }

var placeholderPattern = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)[^}]*\}\}`)

func placeholders(text string) []string {
	var out []string
	for _, m := range placeholderPattern.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestAgentCodesHaveTranslations(t *testing.T) {
	agentCodesTS, err := os.ReadFile("../../../../frontend/src/components/chat/agentCodes.ts")
	if err != nil {
		t.Fatalf("read agentCodes.ts: %v", err)
	}
	for param, suffix := range codeKeyVariants {
		if !strings.Contains(string(agentCodesTS), fmt.Sprintf("param: '%s', suffix: '%s'", param, suffix)) {
			t.Fatalf("agentCodes.ts has no variant %s -> %s; update codeKeyVariants", param, suffix)
		}
	}

	specs := append(AgentCodes(), additionalTranslatedCodes()...)
	for _, locale := range model.SupportedUserLocales {
		t.Run(locale, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../../../frontend/src/i18n/locales", locale+".json"))
			if err != nil {
				t.Fatalf("read locale: %v", err)
			}
			var catalog struct {
				ChatPage struct {
					Codes map[string]json.RawMessage `json:"codes"`
				} `json:"chatPage"`
			}
			if err := json.Unmarshal(raw, &catalog); err != nil {
				t.Fatalf("parse locale: %v", err)
			}
			codes := catalog.ChatPage.Codes
			text := func(key string) (string, bool) {
				value, ok := codes[key]
				if !ok {
					return "", false
				}
				var s string
				if err := json.Unmarshal(value, &s); err != nil {
					t.Fatalf("chatPage.codes.%s is not a string", key)
				}
				return s, true
			}
			checkPlaceholders := func(key, value string, allowed []string) {
				for _, name := range placeholders(value) {
					if !slices.Contains(allowed, name) {
						t.Errorf("chatPage.codes.%s uses {{%s}}, which is not sent (sent: %v)", key, name, allowed)
					}
				}
			}
			for _, spec := range specs {
				base, ok := text(spec.Code)
				if !ok {
					if !untranslatedCodes[spec.Code] {
						t.Errorf("chatPage.codes.%s missing", spec.Code)
					}
					continue
				}
				checkPlaceholders(spec.Code, base, spec.Params)
				for _, optional := range spec.OptionalParams {
					suffix, ok := codeKeyVariants[optional]
					if !ok {
						t.Errorf("optional param %q of %q has no key variant", optional, spec.Code)
						continue
					}
					key := spec.Code + suffix
					variant, ok := text(key)
					if !ok {
						t.Errorf("chatPage.codes.%s missing", key)
						continue
					}
					allowed := append(slices.Clone(spec.Params), optional)
					checkPlaceholders(key, variant, allowed)
					if !slices.Contains(placeholders(variant), optional) {
						t.Errorf("chatPage.codes.%s does not use {{%s}}", key, optional)
					}
				}
				if slices.Contains(spec.Params, ParamObject) {
					var objects map[string]string
					if err := json.Unmarshal(codes["objects"], &objects); err != nil {
						t.Fatalf("chatPage.codes.objects: %v", err)
					}
					for _, kind := range MissingObjectKinds {
						if objects[kind] == "" {
							t.Errorf("chatPage.codes.objects.%s missing", kind)
						}
					}
				}
			}
		})
	}
}
