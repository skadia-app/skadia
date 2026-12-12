package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmstate"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEvaluationStopsOnProviderFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, code string
		attempts   int
	}{
		{"rate limit", 429, "private", "rate_limited", 1},
		{"quota", 400, `{"error":{"code":"insufficient_quota","message":"private"}}`, "quota_exhausted", 1},
		{"stream quota", 200, "data: {\"error\":{\"type\":\"rate_limit_error\",\"message\":\"private\"}}\n\n", "rate_limited", 1},
		{"overloaded", 503, "private", "provider_error", 2},
		{"truncated", 200, "data: {\"choices\":[{\"delta\":{\"content\":\"{}\"},\"finish_reason\":\"length\"}]}\n\n", "token_limit", 1},
		{"empty", 200, "", "invalid_response", 2},
		{"broken", 200, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n", "invalid_response", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Add(1) == 1 {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
					return
				}
				if tc.status == 429 {
					w.Header().Set("Retry-After", "1")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			store := testRunStore()
			client := server.Client()
			client.Transport = redirectTransport{target: server.URL, base: client.Transport}
			var last Progress
			runner := NewRunner(store, WireClient{HTTPClient: client}, RunnerOptions{Cases: []Case{{ID: "first"}, {ID: "second"}, {ID: "third"}}, Progress: func(p Progress) error { last = p; return nil }})
			report, err := runner.Run(t.Context(), model.LLMRoleToolAgent)
			if err != nil || report.Completed || report.Code != tc.code || report.Status != "interrupted" || len(report.Cases) != 1 || store.lastRole != "" || int(posts.Load()) != tc.attempts+1 || last.Attempts != int(posts.Load()) || last.Finished != 1 {
				t.Fatalf("err=%v report=%+v progress=%+v posts=%d", err, report, last, posts.Load())
			}
			raw, _ := json.Marshal(report)
			if strings.Contains(string(raw), "private") {
				t.Fatal("provider error in report")
			}
		})
	}
}

// Keep the role's normal endpoint validation and direct only the test transport
// to the local HTTP fixture.
type redirectTransport struct {
	target string
	base   http.RoundTripper
}

func (rt redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Scheme = "http"
	r.URL.Host = strings.TrimPrefix(rt.target, "http://")
	return rt.base.RoundTrip(r)
}
func testRunStore() *fakeStore {
	base, name := "https://backend.example/v1", "sample"
	return &fakeStore{system: []model.LLMSystemConfig{{Role: model.LLMRoleToolAgent, BackendType: model.LLMBackendOpenAI, APIBase: &base, ModelName: &name, Enabled: true, EvalStatus: model.LLMEvalStatusWaived}}}
}

type probeFunc func(context.Context, Candidate, Case) (Transcript, error)

func (f probeFunc) RunCase(ctx context.Context, c Candidate, tc Case) (Transcript, error) {
	return f(ctx, c, tc)
}

func TestEvaluationCancellationAndTimeoutDoNotCommit(t *testing.T) {
	for _, code := range []string{"canceled", "timeout"} {
		t.Run(code, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store := testRunStore()
			client := probeFunc(func(probe context.Context, c Candidate, tc Case) (Transcript, error) {
				deadline, ok := probe.Deadline()
				if !ok || time.Until(deadline) > CaseTimeout {
					t.Fatal("missing probe deadline")
				}
				if code == "timeout" {
					return Transcript{}, context.DeadlineExceeded
				}
				cancel()
				return Transcript{Content: "ok"}, nil
			})
			report, err := NewRunner(store, client, RunnerOptions{Cases: []Case{{ID: "only"}}, ModelNameOverride: "other"}).Run(ctx, model.LLMRoleToolAgent)
			if err != nil || report.Completed || report.Code != code || store.lastModelEvalRole != "" || store.lastRole != "" {
				t.Fatalf("%+v %v", report, err)
			}
		})
	}
}
func TestProbeBudget(t *testing.T) {
	msg := llmwire.ChatMessage{Role: "user", Content: "hello"}
	full, err := probeBudget(0, msg, nil, false)
	if full != 4096 || err != nil {
		t.Fatalf("default budget %d %v", full, err)
	}
	small, _ := probeBudget(1024, msg, nil, false)
	image, err := probeBudget(1024, msg, nil, true)
	if err != nil || small >= 1024-256 || image != small-512 {
		t.Fatalf("budget %d, image %d, err=%v", small, image, err)
	}
	msg.Content = strings.Repeat("ü", 400)
	if _, err := probeBudget(1024, msg, nil, true); err == nil {
		t.Fatal("accepted oversized input")
	}
}
func TestPublicEvaluationReportDropsLegacyDiagnostics(t *testing.T) {
	tc := DefaultCases()[0]
	old := map[string]any{"identity": map[string]any{"model_name": "probe", "detail": "private"}, "admin_reason": "reviewed", "error": "private", "failed_cases": []any{tc.ID}, "cases": []any{map[string]any{"id": tc.ID, "name": "private", "failures": []any{"private", "invalid_sql"}}}}
	got := PublicReport(map[string]any{"error": "private", "model_evals": []any{old}})
	data, _ := json.Marshal(got)
	text := string(data)
	if strings.Contains(text, "private") || !strings.Contains(text, "reviewed") || !strings.Contains(text, "invalid_sql") || !strings.Contains(text, tc.ID) || !strings.Contains(text, "probe") {
		t.Fatal(text)
	}
}

type unavailableRoleStore struct{ *fakeStore }

func (s unavailableRoleStore) GetLLMRole(ctx context.Context, role string) (model.LLMSystemConfig, string, error) {
	return model.LLMSystemConfig{}, "", errors.New("connection unavailable")
}

func TestEvaluationUnavailableRoleSnapshot(t *testing.T) {
	r := NewRunner(unavailableRoleStore{testRunStore()}, WireClient{}, RunnerOptions{})
	if _, err := r.Run(t.Context(), model.LLMRoleToolAgent); !errors.Is(err, llmstate.ErrUnavailable) {
		t.Fatalf("expected a transient coordination error, got %v", err)
	}
}

func TestEvaluationSlowProgressDoesNotDelayReservedAttempt(t *testing.T) {
	posted := make(chan struct{})
	var attempts atomic.Int32
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	store := testRunStore()
	client := probeFunc(func(probe context.Context, c Candidate, _ Case) (Transcript, error) {
		if err := c.policy.Before(probe); err != nil {
			return Transcript{}, err
		}
		attempts.Add(1)
		close(posted)
		<-probe.Done()
		return Transcript{}, probe.Err()
	})
	r := NewRunner(store, client, RunnerOptions{Cases: []Case{{ID: "only"}}, Progress: func(p Progress) error {
		if p.Attempts == 0 {
			return nil
		}
		select {
		case <-posted:
			return errors.New("client disconnected")
		case <-ctx.Done():
			t.Error("reservation was held up by progress output")
			return ctx.Err()
		}
	}})
	report, err := r.Run(ctx, model.LLMRoleToolAgent)
	if err != nil || report.Code != "canceled" || attempts.Load() != 1 || store.lastRole != "" {
		t.Fatalf("report=%+v, posts=%d, err=%v", report, attempts.Load(), err)
	}
}
