package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

type toolContextProbeKey struct{}

type toolContextProbeRuntime struct {
	fakeToolRuntime
	onCatalog func(context.Context)
	onExecute func(context.Context) error
}

func (r *toolContextProbeRuntime) ToolCatalog(ctx context.Context, req ToolCatalogRequest) ToolCatalog {
	r.onCatalog(ctx)
	return r.fakeToolRuntime.ToolCatalog(ctx, req)
}

func (r *toolContextProbeRuntime) Execute(ctx context.Context, req ToolRuntimeRequest, sink SSESink) (ToolRuntimeResult, error) {
	if err := r.onExecute(ctx); err != nil {
		return ToolRuntimeResult{}, err
	}
	return r.fakeToolRuntime.Execute(ctx, req, sink)
}

func TestAgentToolRuntimeContextContinuity(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelInCall bool
	}{
		{name: "normal callback"},
		{name: "callback observes cancellation", cancelInCall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := new(int)
			deadline := time.Now().Add(time.Hour)
			ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), toolContextProbeKey{}, marker), deadline)
			defer cancel()

			checkContext := func(stage string, got context.Context) {
				t.Helper()
				if got.Value(toolContextProbeKey{}) != marker {
					t.Errorf("%s: context marker is missing", stage)
				}
				if gotDeadline, ok := got.Deadline(); !ok || !gotDeadline.Equal(deadline) {
					t.Errorf("%s: deadline = %v, %t; want %v", stage, gotDeadline, ok, deadline)
				}
				if err := got.Err(); err != nil {
					t.Errorf("%s: context ended before the callback: %v", stage, err)
				}
			}

			var catalogCalls, executeCalls int
			runtime := &toolContextProbeRuntime{
				defs:   []llmwire.ToolDefinition{{Name: "context_probe", Description: "Context probe", InputSchema: json.RawMessage(`{"type":"object"}`)}},
				result: ToolRuntimeResult{Result: map[string]any{"ok": true}, Summary: `{"ok":true}`},
				onCatalog: func(got context.Context) {
					catalogCalls++
					checkContext("catalog", got)
				},
				onExecute: func(got context.Context) error {
					executeCalls++
					checkContext("execute", got)
					if tc.cancelInCall {
						cancel()
						select {
						case <-got.Done():
							if !errors.Is(got.Err(), context.Canceled) {
								t.Errorf("callback context error = %v; want cancellation", got.Err())
							}
						default:
							t.Error("callback context did not observe cancellation")
						}
						return got.Err()
					}
					return nil
				},
			}
			streams := []ChatStream{
				&fakeStream{events: []llmwire.ChatStreamEvent{{
					ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "probe-call", Name: "context_probe", Args: `{}`}},
					FinishReason: "tool_calls",
				}}},
				&fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Done.", FinishReason: "stop"}}},
			}
			a := New(Config{
				LLMResolver:    NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{ContextWindow: 32000}),
				DefaultProfile: "large",
				Tools:          runtime,
				StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
					if len(streams) == 0 {
						t.Fatal("unexpected extra stream call")
					}
					next := streams[0]
					streams = streams[1:]
					return next
				},
			})

			err := a.Stream(ctx, ChatRequest{Message: "Run the context probe.", Locale: "en"}, &captureSink{})
			if !tc.cancelInCall && err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if catalogCalls == 0 || executeCalls != 1 {
				t.Errorf("catalog calls = %d, execute calls = %d; want catalog and one execute", catalogCalls, executeCalls)
			}
		})
	}
}
