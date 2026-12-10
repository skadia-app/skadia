package llmwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type upstreamCall func(t *testing.T, baseURL string, retries int) error

func upstreamCallers() map[string]upstreamCall {
	req := ChatRequest{Model: "test-model", Messages: []ChatMessage{{Role: "user", Content: "hello"}}}
	noJitter := func(time.Duration) time.Duration { return 0 }
	openAI := func(baseURL string, retries int) *ChatCompletionsClient {
		c := NewChatCompletionsClient(baseURL, "key", nil)
		c.MaxRetries = retries
		c.JitterFn = noJitter
		return c
	}
	anthropic := func(baseURL string, retries int) *AnthropicMessagesClient {
		c := NewAnthropicMessagesClient(baseURL, "key", nil)
		c.MaxRetries = retries
		c.JitterFn = noJitter
		return c
	}
	drain := func(stream ChatStream) error {
		for stream.Next() {
		}
		return stream.Err()
	}
	return map[string]upstreamCall{
		"chat completions complete": func(t *testing.T, baseURL string, retries int) error {
			_, err := openAI(baseURL, retries).Complete(context.Background(), req)
			return err
		},
		"chat completions stream": func(t *testing.T, baseURL string, retries int) error {
			return drain(openAI(baseURL, retries).Stream(context.Background(), req))
		},
		"anthropic complete": func(t *testing.T, baseURL string, retries int) error {
			_, err := anthropic(baseURL, retries).Complete(context.Background(), req)
			return err
		},
		"anthropic stream": func(t *testing.T, baseURL string, retries int) error {
			return drain(anthropic(baseURL, retries).Stream(context.Background(), req))
		},
	}
}

func TestUpstreamHTTPErrorForEveryClientPath(t *testing.T) {
	retryDate := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	cases := []struct {
		name          string
		status        int
		retryAfter    string
		minRetryAfter time.Duration
		maxRetryAfter time.Duration
	}{
		{name: "429 seconds", status: 429, retryAfter: "7", minRetryAfter: 7 * time.Second, maxRetryAfter: 7 * time.Second},
		{name: "429 date", status: 429, retryAfter: retryDate, minRetryAfter: 80 * time.Second, maxRetryAfter: 91 * time.Second},
		{name: "429 without header", status: 429},
		{name: "503", status: 503},
		{name: "529", status: 529},
		{name: "401", status: 401},
		{name: "400", status: 400},
	}
	for callerName, call := range upstreamCallers() {
		for _, tc := range cases {
			t.Run(callerName+"/"+tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.status)
					fmt.Fprint(w, `{"error":{"message":"provider secret detail"}}`)
				}))
				t.Cleanup(server.Close)

				err := call(t, server.URL, 0)
				httpErr, ok := errors.AsType[*UpstreamHTTPError](err)
				if !ok {
					t.Fatalf("err = %v (%T), want *UpstreamHTTPError", err, err)
				}
				if httpErr.Status != tc.status {
					t.Fatalf("Status = %d, want %d", httpErr.Status, tc.status)
				}
				if httpErr.RetryAfter < tc.minRetryAfter || httpErr.RetryAfter > tc.maxRetryAfter {
					t.Fatalf("RetryAfter = %v, want [%v, %v]", httpErr.RetryAfter, tc.minRetryAfter, tc.maxRetryAfter)
				}
				if !strings.Contains(httpErr.Body, "provider secret detail") {
					t.Fatalf("Body = %q, want provider text kept for logs", httpErr.Body)
				}
			})
		}
	}
}

func TestUpstreamHTTPErrorSurvivesRetries(t *testing.T) {
	for callerName, call := range upstreamCallers() {
		t.Run(callerName, func(t *testing.T) {
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			t.Cleanup(server.Close)

			err := call(t, server.URL, 1)
			if attempts != 2 {
				t.Fatalf("attempts = %d, want 2", attempts)
			}
			httpErr, ok := errors.AsType[*UpstreamHTTPError](err)
			if !ok || httpErr.Status != http.StatusTooManyRequests {
				t.Fatalf("err = %v, want *UpstreamHTTPError 429 after retries", err)
			}
		})
	}
}

func TestChatCompletionsStreamErrorObjectWithNumericOrStringCode(t *testing.T) {
	cases := []struct {
		name       string
		payload    string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "numeric code",
			payload:    `{"error":{"code":503,"message":"context full","type":"unavailable_error"}}`,
			wantStatus: 503,
			wantCode:   "503",
		},
		{
			name:       "string code",
			payload:    `{"error":{"code":"429","message":"quota exceeded","type":"rate_limit"}}`,
			wantStatus: 429,
			wantCode:   "429",
		},
		{
			name:       "named code",
			payload:    `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`,
			wantStatus: 429,
			wantCode:   "rate_limit_exceeded",
		},
		{
			name:       "unknown code",
			payload:    `{"error":{"code":"kv_cache_full","message":"no slot"}}`,
			wantStatus: 0,
			wantCode:   "kv_cache_full",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", tc.payload)
			}))
			t.Cleanup(server.Close)

			stream := NewChatCompletionsClient(server.URL, "key", nil).Stream(context.Background(), ChatRequest{
				Model:    "test-model",
				Messages: []ChatMessage{{Role: "user", Content: "hello"}},
			})
			for stream.Next() {
			}
			streamErr, ok := errors.AsType[*UpstreamStreamError](stream.Err())
			if !ok {
				t.Fatalf("err = %v (%T), want *UpstreamStreamError", stream.Err(), stream.Err())
			}
			if streamErr.Status != tc.wantStatus || streamErr.Code != tc.wantCode {
				t.Fatalf("Status/Code = %d/%q, want %d/%q", streamErr.Status, streamErr.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestAnthropicStreamErrorEventMapsType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n")
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	}))
	t.Cleanup(server.Close)

	stream := NewAnthropicMessagesClient(server.URL, "key", nil).Stream(context.Background(), ChatRequest{
		Model:    "test-model",
		Messages: []ChatMessage{{Role: "user", Content: "hello"}},
	})
	for stream.Next() {
	}
	streamErr, ok := errors.AsType[*UpstreamStreamError](stream.Err())
	if !ok || streamErr.Status != 529 {
		t.Fatalf("err = %v, want *UpstreamStreamError with status 529", stream.Err())
	}
}

func TestErrorCodeUnmarshalAcceptsStringNumberAndNull(t *testing.T) {
	cases := map[string]ErrorCode{
		`{"message":"m","code":500}`:     "500",
		`{"message":"m","code":"500"}`:   "500",
		`{"message":"m","code":"x_y"}`:   "x_y",
		`{"message":"m","code":null}`:    "",
		`{"message":"m"}`:                "",
		`{"message":"m","code":429.0}`:   "429.0",
		`{"message":"m","code":-1}`:      "-1",
		`{"message":"m","code":"  429"}`: "  429",
	}
	for raw, want := range cases {
		var got ChatError
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("Unmarshal(%s): %v", raw, err)
		}
		if got.Code != want {
			t.Fatalf("Unmarshal(%s).Code = %q, want %q", raw, got.Code, want)
		}
	}
	var bad ChatError
	if err := json.Unmarshal([]byte(`{"message":"m","code":{"a":1}}`), &bad); err == nil {
		t.Fatal("Unmarshal with object code succeeded, want error")
	}
}
