package llmwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEvaluationStreamEvidenceAlsoGatesLearning(t *testing.T) {
	const (
		text           = "data: " + `{"choices":[{"delta":{"content":"yes"}}]}` + "\n\n"
		thinking       = "data: " + `{"choices":[{"delta":{"reasoning":"internal"}}]}` + "\n\n"
		call           = "data: " + `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"ping","arguments":"{}"}}]}}]}` + "\n\n"
		stop           = "data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
		toolEnd        = "data: " + `{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
		length         = "data: " + `{"choices":[{"delta":{},"finish_reason":"length"}]}` + "\n\n"
		filter         = "data: " + `{"choices":[{"delta":{},"finish_reason":"content_filter"}]}` + "\n\n"
		usage          = "data: " + `{"choices":[],"usage":{"total_tokens":12}}` + "\n\n"
		done           = "data: [DONE]\n\n"
		nativeText     = "data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}` + "\n\n"
		nativeFinish   = "data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n"
		nativeDone     = "data: " + `{"type":"message_stop"}` + "\n\n"
		nativeTool     = "data: " + `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"a","name":"ping","input":{}}}` + "\n\n"
		redacted       = "data: " + `{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"hidden"}}` + "\n\n"
		message        = "data: " + `{"choices":[{"message":{"content":"yes"},"finish_reason":"stop"}]}` + "\n\n"
		nativeToolStop = "data: " + `{"type":"content_block_stop","index":1}` + "\n\n"
	)
	for _, tc := range []struct {
		name, body, code string
		learn            bool
	}{
		{"finish without marker", text + stop + usage, "", true},
		{"marker without finish", ": ping\n\nid: 1\nevent: message\n" + text + done, "", true},
		{"message instead of delta", message + done, "invalid_response", false},
		{"message after text", text + message + done, "invalid_response", false},
		{"empty normal answer", stop + done, "", false},
		{"truncated text", text, "invalid_response", false},
		{"unknown finish", text + "data: {\"choices\":[{\"finish_reason\":\"mystery\"}]}\n\n" + done, "invalid_response", false},
		{"conflicting reasons", text + stop + length + done, "invalid_response", false},
		{"content after finish", stop + text + done, "invalid_response", false},
		{"only done", done, "invalid_response", false},
		{"only usage", usage + done, "invalid_response", false},
		{"only comment", ": ping\n\n", "invalid_response", false},
		{"only whitespace", "    \n\n", "invalid_response", false},
		{"foreign content", "<html>bad gateway</html>", "invalid_response", false},
		{"json success in stream", `{"choices":[{"message":{"content":"unexpected"}}]}`, "invalid_response", false},
		{"malformed after text", text + "data: {invalid\n\n" + done, "invalid_response", false},
		{"reasoning only", thinking + stop + done, "reasoning_no_output", false},
		{"reasoning limit", thinking + length + done, "reasoning_limit", false},
		{"visible limit", thinking + text + length, "token_limit", false},
		{"filter", text + filter + done, "filtered", false},
		{"tool without finish", call, "invalid_response", false},
		{"tool with marker", call + done, "", true},
		{"tool with stop", call + stop, "", true},
		{"tool end without tool", text + toolEnd + done, "invalid_response", false},
		{"native redacted only", redacted + nativeToolStop + nativeFinish + nativeDone, "reasoning_no_output", false},
		{"native redacted then text", redacted + nativeToolStop + nativeText + nativeFinish + nativeDone, "", true},
		{"native redacted length", redacted + nativeToolStop + "data: " + `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}` + "\n\n" + nativeDone, "reasoning_limit", false},
		{"native finished", nativeText + nativeFinish + nativeDone, "", true},
		{"native missing reason", nativeText + nativeDone, "", true},
		{"native truncated", nativeText + nativeFinish, "invalid_response", false},
		{"native only marker", nativeDone, "invalid_response", false},
		{"native only ping", "data: {\"type\":\"ping\"}\n\n" + nativeDone, "invalid_response", false},
		{"native open tool", nativeTool + nativeDone, "invalid_response", false},
		{"native completed tool", nativeTool + nativeToolStop + nativeDone, "", true},
		{"native bad frame", nativeText + "data: {invalid}\n\n" + nativeDone, "invalid_response", false},
		{"native refusal", nativeText + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"refusal\"}}\n\n" + nativeDone, "filtered", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := model.LLMBackendOpenAI
			if strings.HasPrefix(tc.name, "native") {
				backend = model.LLMBackendAnthropic
			}
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 {
					w.WriteHeader(422)
					fmt.Fprint(w, "Unsupported parameter: temperature")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				writeBody(t, w, tc.body)
			}))
			defer srv.Close()
			learned := false
			policy := Policy{Evaluation: true, Learn: func(context.Context, []Rule) { learned = true }}
			err := policyProbe(t, srv, backend, true, policy, ChatRequest{Temperature: new(0.7)})
			interruption, ok := errors.AsType[*InterruptedError](err)
			if (tc.code == "") != (err == nil) || tc.code != "" && (!ok || interruption.Code != tc.code) || tc.learn != learned || posts.Load() != 2 {
				t.Fatalf("posts=%d learned=%t err=%v, want learned=%t code=%q", posts.Load(), learned, err, tc.learn, tc.code)
			}
		})
	}
}

func TestEvaluationLimitsBeforeAccumulation(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendAnthropic} {
		for _, kind := range []string{"line", "frame", "answer", "text", "reasoning"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				var posts atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					posts.Add(1)
					// The client aborts oversized streams, so write errors are expected here.
					switch kind {
					case "line":
						_, _ = io.WriteString(w, ":"+strings.Repeat("x", maxEvaluationFrame))
					case "frame":
						_, _ = io.WriteString(w, strings.Repeat(": ping\n", 40000)+"\n")
					case "answer":
						_, _ = io.WriteString(w, strings.Repeat(":"+strings.Repeat("x", 65534)+"\n\n", 64))
					default:
						field, delta := "content", "text"
						count := 3
						if kind == "reasoning" {
							field, delta = "reasoning_content", "thinking"
							count = 22
						}
						chunk := strings.Repeat("x", 200000)
						for range count {
							var err error
							if backend == model.LLMBackendAnthropic {
								_, err = fmt.Fprintf(w, "data: "+`{"type":"content_block_delta","delta":{"type":"%s_delta","%s":"%s"}}`+"\n\n", delta, delta, chunk)
							} else {
								_, err = fmt.Fprintf(w, "data: "+`{"choices":[{"delta":{"%s":"%s"}}]}`+"\n\n", field, chunk)
							}
							if err != nil {
								return
							}
						}
					}
				}))
				defer srv.Close()
				err := policyProbe(t, srv, backend, true, Policy{Evaluation: true}, ChatRequest{})
				interruption, ok := errors.AsType[*InterruptedError](err)
				if !ok || interruption.Code != "response_too_large" || posts.Load() != 1 {
					t.Fatalf("posts=%d error=%v", posts.Load(), err)
				}
			})
		}
	}
}

func TestEmptyEOFOnlyAndNoReplayAfterStreamError(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendAnthropic} {
		for _, first := range []string{"", ": keepalive\n\n", "data: {invalid}\n\n", "data: {\"error\":{\"code\":429}}\n\n"} {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 {
					writeBody(t, w, first)
					return
				}
				writePolicySuccess(w, backend == model.LLMBackendAnthropic, true)
			}))
			var blocked time.Duration
			policy := Policy{Block: func(_ context.Context, _ string, d time.Duration) { blocked = d }}
			err := policyProbe(t, srv, backend, true, policy, ChatRequest{})
			srv.Close()
			if first == "" && (err != nil || posts.Load() != 2) || first != "" && (err == nil || posts.Load() != 1) || strings.Contains(first, "429") && blocked != time.Minute {
				t.Fatalf("%s first=%q error=%v posts=%d block=%v", backend, first, err, posts.Load(), blocked)
			}
		}
	}
}

func TestCloseReleasesBodyWithoutLearning(t *testing.T) {
	for _, backend := range []string{model.LLMBackendOpenAI, model.LLMBackendAnthropic} {
		t.Run(backend, func(t *testing.T) {
			var posts atomic.Int32
			closed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 {
					w.WriteHeader(400)
					writeBody(t, w, "Unsupported parameter: temperature")
					return
				}
				writePolicySuccess(w, backend == model.LLMBackendAnthropic, true)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				close(closed)
			}))
			defer srv.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c, err := NewProviderClient(backend, srv.URL, "", srv.Client(), Policy{Evaluation: true, Learn: func(context.Context, []Rule) { t.Error("early close confirmed rules") }})
			if err != nil {
				t.Fatal(err)
			}
			stream := c.Stream(ctx, ChatRequest{Temperature: new(0.6), Messages: []ChatMessage{{Role: "user", Content: "hello"}}})
			if !stream.Next() {
				t.Fatal(stream.Err())
			}
			if err := stream.(io.Closer).Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("stream body still open")
			}
			if stream.Next() {
				t.Fatal("received an event after Close")
			}
		})
	}
}
