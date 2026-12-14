package llmwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func writeBody(t *testing.T, w io.Writer, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write response: %v", err)
	}
}

func policyProbe(t *testing.T, srv *httptest.Server, backend string, stream bool, policy Policy, req ChatRequest) error {
	t.Helper()
	c, err := NewProviderClient(backend, srv.URL, "", srv.Client(), policy)
	if err != nil {
		t.Fatal(err)
	}
	switch c := c.(type) {
	case *ChatCompletionsClient:
		c.JitterFn = func(time.Duration) time.Duration { return 0 }
	case *AnthropicMessagesClient:
		c.JitterFn = func(time.Duration) time.Duration { return 0 }
	}
	if req.Messages == nil {
		req.Messages = []ChatMessage{{Role: "user", Content: "hello"}}
	}
	if !stream {
		_, err := c.Complete(t.Context(), req)
		return err
	}
	s := c.Stream(t.Context(), req)
	for s.Next() {
		if policy.Evaluation && (s.Current().ReasoningDelta != "" || len(s.Current().ReasoningDetails) > 0) {
			t.Error("evaluation retained reasoning")
		}
	}
	return s.Err()
}

func writePolicySuccess(w http.ResponseWriter, native, stream bool) {
	switch {
	case native && stream:
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
	case native:
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	case stream:
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	default:
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}
}

func TestPolicyLearnsOnlyAfterSuccessAcrossCallModes(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendOllama, model.LLMBackendLlamaServer, model.LLMBackendAnthropic} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", backend, stream), func(t *testing.T) {
				native := backend == model.LLMBackendAnthropic
				var attempts atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					n := attempts.Add(1)
					if native && (body["reasoning_effort"] != nil || body["top_p"] != nil || body["max_tokens"] != float64(321)) {
						t.Errorf("unexpected native body %v", body)
					}
					if n == 1 {
						if body["temperature"] != 0.7 || !native && body["reasoning_effort"] != "high" {
							t.Errorf("missing options %v", body)
						}
						w.WriteHeader(400)
						fmt.Fprint(w, `{"error":{"code":"unsupported_value","param":"temperature","message":"Unsupported value: 'temperature' does not support 0.7 with this model."}}`)
						return
					}
					if body["temperature"] != nil {
						t.Error("retried rejected value")
					}
					if !native && n == 2 {
						w.WriteHeader(422)
						if stream {
							fmt.Fprint(w, `{"error":{"message":"Unsupported parameters: top_p, presence_penalty and max_tokens. Unsupported value: reasoning_effort."}}`)
							return
						}
						fmt.Fprint(w, `{"error":{"message":"Unsupported parameter: top_p. Penalty is not enabled for this model. Unsupported parameter: max_tokens. Unsupported value: reasoning_effort."}}`)
						return
					}
					if !native && (body["max_completion_tokens"] != float64(321) || body["max_tokens"] != nil || body["presence_penalty"] != nil || body["top_p"] != nil || body["reasoning_effort"] != nil) {
						t.Errorf("unexpected final body %v", body)
					}
					writePolicySuccess(w, native, body["stream"] == true)
				}))
				defer server.Close()
				var learned []Rule
				var loads, commits, posts, fallbacks int
				policy := Policy{
					ReasoningEffort: "high",
					Load: func(_ context.Context, values []string) []Rule {
						loads++
						if !slices.Contains(values, "0.7") || slices.Contains(values, "high") == native {
							t.Errorf("wrong candidate values: %v", values)
						}
						return learned
					},
					Learn:      func(_ context.Context, rules []Rule) { commits++; learned = rules },
					Before:     func(context.Context) error { posts++; return nil },
					OnFallback: func() { fallbacks++ },
				}
				req := ChatRequest{Model: "probe", Temperature: new(0.7), TopP: new(0.2), PresencePenalty: new(-0.2), MaxTokens: new(321)}
				for _, mode := range []bool{stream, !stream} {
					if err := policyProbe(t, server, backend, mode, policy, req); err != nil {
						t.Fatal(err)
					}
				}
				want := []Rule{{Name: "temperature", Value: "0.7"}}
				postsWant, fallbacksWant := 3, 0
				if !native {
					want = append(want, Rule{Name: "top_p"}, Rule{Name: "presence_penalty"}, Rule{Name: "max_tokens"}, Rule{Name: "reasoning_effort", Value: "high"})
					postsWant, fallbacksWant = 4, 2
				}
				if !slices.Equal(learned, want) || commits != 1 || loads != 2 || posts != postsWant || posts != int(attempts.Load()) || fallbacks != fallbacksWant {
					t.Fatalf("learned %v, commits=%d loads=%d posts=%d fallback=%d", learned, commits, loads, posts, fallbacks)
				}
			})
		}
	}
}

func TestPolicyNeverCorrectsUnrelatedFailures(t *testing.T) {
	for _, body := range []string{
		`{"error":{"message":"Please check temperature and top_p"}}`,
		`{"error":{"param":"temperature","code":"invalid_request_error","message":"temperature must be between 0 and 1"}}`,
		`{"error":{"code":"context_length_exceeded","message":"Unsupported parameter: temperature"}}`,
		`{"error":{"message":"Unsupported parameter: temperature. Invalid schema."}}`,
		`{"error":{"type":"authentication_error","message":"Unsupported parameter: temperature"}}`,
		`{"error":{"message":"Unsupported value: temperature does not support 0.9 with this model"}}`,
		`{"error":{"message":"Unsupported parameter: tools"}}`,
		`{"error":{"message":"Penalty reduction not supported"}}`,
		`{"error":{"message":"Consider max_completion_tokens instead"}}`,
		`{"error":{"message":"` + strings.Repeat("x", 4096) + `. Unsupported parameter: temperature"}}`,
	} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.WriteHeader(400)
			fmt.Fprint(w, body)
		}))
		err := policyProbe(t, srv, model.LLMBackendOpenAI, true, Policy{}, ChatRequest{Temperature: new(0.1), TopP: new(0.4), MaxTokens: new(128), PresencePenalty: new(0.3)})
		srv.Close()
		if err == nil || posts.Load() != 1 {
			t.Fatalf("unexpected correction %d posts: %.150s", posts.Load(), body)
		}
	}
}

func TestPolicyStaleTokenMappingReversalAndValueIsolation(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if body["temperature"] != 0.8 || body["reasoning_effort"] != "low" {
				t.Error("value rule removed unrelated values")
			}
			if posts.Add(1) == 1 {
				if body["max_completion_tokens"] != float64(4096) {
					t.Errorf("mapped budget %v", body)
				}
				w.WriteHeader(422)
				writeBody(t, w, "Unsupported parameter: max_completion_tokens. Use max_tokens instead.")
				return
			}
			if body["max_tokens"] != float64(4096) || body["max_completion_tokens"] != nil {
				t.Errorf("reversed budget %v", body)
			}
			if rejected {
				w.WriteHeader(400)
				writeBody(t, w, "Unsupported parameter: max_tokens")
				return
			}
			writePolicySuccess(w, false, true)
		}))
		var learned []Rule
		policy := Policy{
			ReasoningEffort: "low",
			Load: func(context.Context, []string) []Rule {
				return []Rule{{Name: "max_tokens", Version: 93}, {Name: "temperature", Value: "0.7"}, {Name: "reasoning_effort", Value: "high"}}
			},
			Learn: func(_ context.Context, rules []Rule) { learned = rules },
		}
		err := policyProbe(t, srv, model.LLMBackendOpenAI, true, policy, ChatRequest{MaxTokens: new(4096), Temperature: new(0.8)})
		srv.Close()
		if posts.Load() != 2 || (err != nil) != rejected || rejected && len(learned) != 0 || !rejected && !slices.Equal(learned, []Rule{{Name: "max_tokens", Remove: true, Version: 93}}) {
			t.Fatalf("posts=%d rejected=%t learned=%v err=%v", posts.Load(), rejected, learned, err)
		}
	}
}

func TestPolicyRetryBudgetAndCorrectionsPersist(t *testing.T) {
	for _, tc := range []struct {
		status  []int
		eval    bool
		want    int
		success bool
	}{
		{[]int{400, 503, 422, 200}, false, 4, true},
		{[]int{400, 503, 422, 200}, true, 3, false},
		{[]int{503, 503, 200}, true, 2, false},
		{[]int{400, 422, 503, 503, 200}, false, 4, false},
		{[]int{400, 422, 400, 200}, false, 3, false},
	} {
		for _, stream := range []bool{false, true} {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				i := int(posts.Add(1)) - 1
				if i > 0 && tc.status[0] == 400 && body["temperature"] != nil {
					t.Error("lost correction")
				}
				status := tc.status[i]
				w.WriteHeader(status)
				switch status {
				case 400:
					if i == 0 {
						writeBody(t, w, "Unsupported parameter: temperature")
					} else {
						writeBody(t, w, "Unsupported parameter: presence_penalty")
					}
				case 422:
					writeBody(t, w, "top_p is not supported")
				case 200:
					writePolicySuccess(w, false, stream)
				}
			}))
			learned := false
			policy := Policy{Evaluation: tc.eval, Learn: func(context.Context, []Rule) { learned = true }}
			err := policyProbe(t, srv, model.LLMBackendOpenAI, stream, policy, ChatRequest{Temperature: new(0.4), TopP: new(0.6), PresencePenalty: new(1.0)})
			srv.Close()
			if (err == nil) != tc.success || int(posts.Load()) != tc.want || learned != tc.success {
				t.Fatalf("cases=%v stream=%t err=%v posts=%d learned=%t", tc, stream, err, posts.Load(), learned)
			}
		}
	}
}

func TestPolicyLimitClassification(t *testing.T) {
	for _, tc := range []struct {
		status             int
		header, body, code string
		wait               time.Duration
	}{
		{429, "", "", rateLimited, time.Minute},
		{429, "1", `{"error":{"code":"insufficient_quota"}}`, quotaExhausted, time.Second},
		{429, "999999999999999999999999", "", rateLimited, 24 * time.Hour},
		{422, "", `{"error":{"type":"rate_limit_error","message":"Unsupported parameter: top_p"}}`, rateLimited, time.Minute},
		{503, "", `{"error":{"status":"RESOURCE_EXHAUSTED","code":429}}`, rateLimited, time.Minute},
		{200, "", `{"error":{"code":"insufficient_quota"},"choices":[{"message":{"content":"ignore"}}],"content":[]}`, quotaExhausted, 15 * time.Minute},
		{200, "2", "{\n \"error\":{\"code\":503,\"type\":\"rate_limit_exceeded\"}\n}", rateLimited, 2 * time.Second},
		{200, "", `{"error":{"code":429,"status":"quota_exhausted"}}`, quotaExhausted, 15 * time.Minute},
	} {
		for _, backend := range []string{model.LLMBackendAnthropic, model.LLMBackendOpenAI} {
			for _, stream := range []bool{false, true} {
				var posts atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					posts.Add(1)
					w.Header().Set("Retry-After", tc.header)
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				}))
				var blocked string
				var wait time.Duration
				policy := Policy{Evaluation: true, Block: func(_ context.Context, c string, d time.Duration) { blocked, wait = c, d }}
				err := policyProbe(t, srv, backend, stream, policy, ChatRequest{TopP: new(0.5)})
				srv.Close()
				code, _ := Limit(fmt.Errorf("call: %w", err))
				validWait := wait == tc.wait
				if tc.status == 429 && tc.code == quotaExhausted && tc.header != "" {
					validWait = wait > 0 && wait <= tc.wait
				}
				if blocked != tc.code || !validWait || code != tc.code || posts.Load() != 1 {
					t.Fatalf("%s stream=%t case=%v blocked=%q wait=%v code=%q posts=%d error=%v", backend, stream, tc, blocked, wait, code, posts.Load(), err)
				}
			}
		}
	}
}

func TestPolicyShortRetryRechecksCooldownAndStopsAfterOne(t *testing.T) {
	for _, blockAgain := range []bool{true, false} {
		t.Run(fmt.Sprint(blockAgain), func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(429)
			}))
			defer srv.Close()
			start := time.Now()
			attempts := 0
			policy := Policy{Before: func(context.Context) error {
				attempts++
				if attempts > 1 && blockAgain {
					return &LimitError{Code: rateLimited, RetryAfter: time.Minute}
				}
				return nil
			}}
			err := policyProbe(t, srv, model.LLMBackendOpenAI, true, policy, ChatRequest{})
			_, isBlock := errors.AsType[*LimitError](err)
			code, _ := Limit(err)
			if code != rateLimited || isBlock != blockAgain || attempts != 2 || posts.Load() != map[bool]int32{true: 1, false: 2}[blockAgain] || time.Since(start) < time.Second {
				t.Fatalf("err=%v posts=%d attempts=%d", err, posts.Load(), attempts)
			}
		})
	}
}

func TestPolicyCancellationAndEarlierRetryBudgets(t *testing.T) {
	for _, kind := range []string{"backoff", "disabled", "deadline", "quota", "long 503", "cancelled 429"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if kind == "deadline" {
				var timeoutCancel context.CancelFunc
				ctx, timeoutCancel = context.WithTimeout(ctx, 2*time.Second)
				defer timeoutCancel()
			}
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				switch kind {
				case "disabled":
					w.WriteHeader(400)
					writeBody(t, w, "Unsupported parameter: top_p")
				case "deadline":
					w.Header().Set("Retry-After", "3")
					w.WriteHeader(429)
				case "quota":
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(429)
					writeBody(t, w, `{"error":{"code":"insufficient_quota"}}`)
				case "cancelled 429":
					w.WriteHeader(429)
				case "long 503":
					w.Header().Set("Retry-After", "999999999999999999999")
					w.WriteHeader(503)
				default:
					w.WriteHeader(503)
				}
			}))
			defer srv.Close()
			c := NewChatCompletionsClient(srv.URL, "", srv.Client())
			if kind == "disabled" {
				c.MaxRetries = 0
			}
			c.JitterFn = func(time.Duration) time.Duration { cancel(); return time.Minute }
			c.Policy.Block = func(context.Context, string, time.Duration) {
				if kind == "cancelled 429" {
					cancel()
				}
			}
			_, err := c.Complete(ctx, ChatRequest{TopP: new(0.7)})
			if posts.Load() != 1 || err == nil || errors.Is(err, context.Canceled) != (kind == "backoff" || kind == "cancelled 429") {
				t.Fatalf("posts=%d err=%v", posts.Load(), err)
			}
		})
	}
}

func TestPolicyDoesNotLearnFromIncompleteSuccess(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendAnthropic} {
		for _, body := range []string{
			`{}`,
			`{"error":{"code":"rate_limit_exceeded"},"content":[],"choices":[]}`,
			`{"content":[],"choices":[{"message":{}}]}{}`,
			`{"content":[{"type":"text","text":"ok"}],"stop_reason":"max_tokens","choices":[{"message":{"content":"ok"},"finish_reason":"length"}]}`,
		} {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 {
					w.WriteHeader(400)
					writeBody(t, w, "Unsupported parameter: temperature")
					return
				}
				writeBody(t, w, body)
			}))
			learned := false
			policy := Policy{Learn: func(context.Context, []Rule) { learned = true }}
			err := policyProbe(t, srv, backend, false, policy, ChatRequest{Temperature: new(0.6)})
			srv.Close()
			if learned || posts.Load() != 2 || err == nil && !strings.Contains(body, "max_tokens") {
				t.Fatalf("backend=%s body=%s err=%v learned=%t posts=%d", backend, body, err, learned, posts.Load())
			}
		}
	}
}

func TestPolicyAppliesOnlySentOptionsAndPreservesTools(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["tools"] == nil || body["tool_choice"] != "required" || body["max_tokens"] != float64(200) {
			t.Errorf("required fields changed %v", body)
		}
		if posts.Add(1) == 1 {
			if body["parallel_tool_calls"] != false || body["stream_options"] == nil {
				t.Errorf("missing options %v", body)
			}
			w.WriteHeader(422)
			writeBody(t, w, "Unknown parameters: parallel_tool_calls, stream_options and temperature")
			return
		}
		if body["parallel_tool_calls"] != nil || body["stream_options"] != nil {
			t.Errorf("rejected options remained %v", body)
		}
		writePolicySuccess(w, false, true)
	}))
	defer srv.Close()
	var learned []Rule
	req := ChatRequest{MaxTokens: new(200), Tools: []ToolDefinition{{Name: "ping", InputSchema: json.RawMessage(`{"type":"object"}`)}}, ToolChoice: "required", IncludeUsage: true, DisableParallelToolCalls: true}
	err := policyProbe(t, srv, model.LLMBackendOpenAI, true, Policy{Learn: func(_ context.Context, rules []Rule) { learned = rules }}, req)
	if err != nil || posts.Load() != 2 || !slices.Equal(learned, []Rule{{Name: "parallel_tool_calls"}, {Name: "stream_options"}}) {
		t.Fatalf("posts=%d rules=%v err=%v", posts.Load(), learned, err)
	}
}

func TestPolicyNeverReplaysErrorAfterStreamingContent(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendAnthropic} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.Header().Set("Retry-After", "1")
			if backend == model.LLMBackendAnthropic {
				writeBody(t, w, "data: "+`{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`+"\n\n")
			} else {
				writeBody(t, w, "data: "+`{"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
			}
			writeBody(t, w, "event: error\ndata: "+`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`+"\n\n")
		}))
		var blocked time.Duration
		err := policyProbe(t, srv, backend, true, Policy{Block: func(_ context.Context, _ string, d time.Duration) { blocked = d }}, ChatRequest{})
		srv.Close()
		code, delay := Limit(err)
		if code != rateLimited || delay != time.Second || blocked != delay || posts.Load() != 1 {
			t.Fatalf("posts=%d blocked=%v code=%s delay=%v err=%v", posts.Load(), blocked, code, delay, err)
		}
	}
}

func TestPolicyBlocksAt429HeadersAndOnlyRefinesForQuota(t *testing.T) {
	for _, quota := range []bool{false, true} {
		t.Run(fmt.Sprint(quota), func(t *testing.T) {
			t.Parallel()
			published := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(429)
				w.(http.Flusher).Flush()
				select {
				case <-published:
				case <-time.After(time.Second):
					t.Error("cooldown was not published until after reading the body")
				}
				if quota {
					writeBody(t, w, `{"error":{"code":"insufficient_quota"}}`)
				}
			}))
			defer srv.Close()
			var codes []string
			var durations []time.Duration
			policy := Policy{Block: func(_ context.Context, code string, d time.Duration) {
				codes = append(codes, code)
				durations = append(durations, d)
				if len(codes) == 1 {
					close(published)
				}
			}}
			err := policyProbe(t, srv, model.LLMBackendOpenAI, true, policy, ChatRequest{})
			want := []string{rateLimited}
			if quota {
				want = append(want, quotaExhausted)
			}
			code, _ := Limit(err)
			if !slices.Equal(codes, want) || code != want[len(want)-1] || durations[0] != time.Minute || quota && durations[1] != 15*time.Minute {
				t.Fatalf("codes=%v durations=%v error=%v", codes, durations, err)
			}
		})
	}
}

func TestPolicyRespectsOuterAndInnerLimits(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, code string
	}{
		{503, `{"code":429,"error":{"code":"busy"}}`, rateLimited},
		{429, `{"code":"insufficient_quota","error":{"code":429}}`, quotaExhausted},
		{200, `{"status":"insufficient_quota","error":{"status":"RESOURCE_EXHAUSTED"}}`, quotaExhausted},
		{200, `{"type":"rate_limit","error":{"type":"insufficient_quota"}}`, quotaExhausted},
	} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			if tc.status == 429 {
				w.Header().Set("Retry-After", "1")
			}
			w.WriteHeader(tc.status)
			writeBody(t, w, tc.body)
		}))
		var blocked string
		policy := Policy{Block: func(_ context.Context, code string, d time.Duration) { blocked = code }}
		err := policyProbe(t, srv, model.LLMBackendOpenAI, true, policy, ChatRequest{})
		srv.Close()
		code, _ := Limit(err)
		if code != tc.code || blocked != tc.code || posts.Load() != 1 {
			t.Errorf("status=%d body=%s code=%q blocked=%q posts=%d", tc.status, tc.body, code, blocked, posts.Load())
		}
	}
}

func TestPolicyValueRejectionWithoutStructuredParam(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if posts.Add(1) == 1 {
			w.WriteHeader(400)
			writeBody(t, w, `{"error":{"code":"unsupported_value","message":"temperature is not supported"}}`)
			return
		}
		writePolicySuccess(w, false, false)
	}))
	defer srv.Close()
	var learned []Rule
	err := policyProbe(t, srv, model.LLMBackendOpenAI, false, Policy{Learn: func(_ context.Context, rules []Rule) { learned = rules }}, ChatRequest{Temperature: new(0.7)})
	if err != nil || !slices.Equal(learned, []Rule{{Name: "temperature", Value: "0.7"}}) {
		t.Fatalf("rules=%v err=%v", learned, err)
	}
}
