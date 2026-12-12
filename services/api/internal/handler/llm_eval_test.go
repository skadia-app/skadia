package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent/eval"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type evaluationTransport func(*http.Request) (*http.Response, error)

func (fn evaluationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func evaluationServer(t *testing.T, transport evaluationTransport) (*Handler, *httptest.Server, int64) {
	t.Helper()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	var revision int64
	if err := pool.QueryRow(t.Context(), `UPDATE llm_system_config SET enabled=true,backend_type='openai',api_base=$1,
  model_name='probe',api_key_enc=NULL,reasoning_effort='high',context_window=8000,capability_flags=ARRAY['vision'],
  eval_status='waived',eval_report='{"admin_reason":"reviewed","model_evals":[{"status":"passed","model_name":"alt"}]}'
  WHERE role='vision' RETURNING revision`, "https://"+uuid.NewString()+".example/v1").Scan(&revision); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Use(middleware.Logger)
	router.Post("/{role}/eval", func(w http.ResponseWriter, r *http.Request) {
		h.runEvaluation(w, r, eval.WireClient{HTTPClient: &http.Client{Transport: transport}}, 15*time.Millisecond)
	})
	server := httptest.NewUnstartedServer(router)
	server.Config.WriteTimeout = 70 * time.Millisecond
	server.Start()
	server.Client().Timeout = 5 * time.Second
	t.Cleanup(server.Close)
	return h, server, revision
}
func evalResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func postEvaluation(t *testing.T, s *httptest.Server, query, body string, stream bool, want int) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", s.URL+"/vision/eval"+query, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if stream {
		req.Header.Set("Accept", "application/x-ndjson")
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != want {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d, want %d: %s", resp.StatusCode, want, data)
	}
	return resp
}

func TestEvaluationStreamsProgressAndRetainsLegacyJSON(t *testing.T) {
	var posts atomic.Int32
	h, s, rev := evaluationServer(t, func(r *http.Request) (*http.Response, error) {
		var sent map[string]any
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent["max_tokens"] != float64(4096) {
			t.Errorf("budget %v: %v", sent["max_tokens"], err)
		}
		if posts.Add(1) == 1 {
			if sent["reasoning_effort"] != "high" {
				t.Error("expected effort")
			}
			return evalResponse(400, `{"error":{"code":"unsupported_parameter","param":"reasoning_effort"}}`), nil
		}
		if _, ok := sent["reasoning_effort"]; ok {
			t.Error("repeated rejected effort")
		}
		time.Sleep(140 * time.Millisecond)
		return evalResponse(200, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"visible_objects\\\":[],\\\"uncertainty\\\":0}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"), nil
	})
	get := httptest.NewRecorder()
	h.GetLLMConfig(get, httptest.NewRequest("GET", "/", nil))
	var configs []model.LLMSystemConfig
	if err := json.Unmarshal(get.Body.Bytes(), &configs); err != nil {
		t.Fatal(err)
	}
	var count int
	for _, cfg := range configs {
		if cfg.Role == "vision" {
			count = cfg.EvalCaseCount
		}
	}
	if count != 1 {
		t.Fatalf("count = %d", count)
	}
	for _, body := range []string{`{"rpm":601}`, `{"rpm":1.5}`, `{"rpm":-1}`, `{"rpm":0}{}`} {
		postEvaluation(t, s, "", body, true, 400)
	}
	body := fmt.Sprintf(`{"revision":"%d","rpm":0,"model_name":"probe"}`, rev)
	resp := postEvaluation(t, s, "?model_name=other", body, true, 200)
	scanner := bufio.NewScanner(resp.Body)
	var events []string
	var beats int
	for scanner.Scan() {
		if scanner.Text() == "" {
			beats++
			continue
		}
		var ev struct {
			Type, Phase string
			Attempts    int
			Report      eval.Report
		}
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		events = append(events, ev.Type)
		if ev.Type == "result" && (!ev.Report.Completed || ev.Report.Status != "passed" || !ev.Report.ReasoningEffortOmitted) {
			t.Fatalf("report %+v", ev.Report)
		}
		if ev.Phase == "checked" && ev.Attempts != 2 {
			t.Fatalf("attempts %d", ev.Attempts)
		}
	}
	if scanner.Err() != nil || beats < 2 || strings.Join(events, ",") != "progress,progress,progress,progress,result" {
		t.Fatalf("events %v beats %d err %v", events, beats, scanner.Err())
	}
	cfg, _, err := h.DB.GetLLMRole(t.Context(), "vision")
	if err != nil || cfg.EvalStatus != "passed" || cfg.Revision != rev+1 {
		t.Fatalf("primary result %s, err %v", cfg.EvalStatus, err)
	}
	postEvaluation(t, s, "", body, true, 409)
	for _, query := range []string{"", "?flush=1"} {
		resp := postEvaluation(t, s, query, `{"rpm":0}`, false, 200)
		data, err := io.ReadAll(resp.Body)
		var report eval.Report
		if err != nil || json.Unmarshal(data, &report) != nil || !report.Completed || !report.ReasoningEffortOmitted || (query != "" && bytes.Count(data, []byte("\n")) < 3) {
			t.Fatalf("legacy response %s err=%v", data, err)
		}
	}
	if posts.Load() != 4 {
		t.Fatalf("sent %d requests", posts.Load())
	}
}

func TestEvaluationRateLimitPreservesWaiverAndAlternatives(t *testing.T) {
	var posts atomic.Int32
	h, s, rev := evaluationServer(t, func(*http.Request) (*http.Response, error) {
		posts.Add(1)
		resp := evalResponse(429, `{"error":{"message":"private response"}}`)
		resp.Header.Set("Retry-After", "30")
		return resp, nil
	})
	resp := postEvaluation(t, s, "", `{"rpm":0,"model_name":"alt"}`, true, 200)
	data, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Contains(data, []byte(`"code":"rate_limited"`)) || !bytes.Contains(data, []byte(`"completed":false`)) || bytes.Contains(data, []byte("private")) {
		t.Fatalf("%s %v", data, err)
	}
	blocked := postEvaluation(t, s, "?flush=1", "", false, 429)
	if blocked.Header.Get("Retry-After") == "" || posts.Load() != 1 {
		t.Fatalf("missing cooldown, posts %d", posts.Load())
	}
	cfg, _, err := h.DB.GetLLMRole(t.Context(), "vision")
	if err != nil || cfg.Revision != rev || cfg.EvalStatus != "waived" || cfg.EvalReport["model_evals"] == nil {
		t.Fatalf("changed after limit: %+v %v", cfg, err)
	}
}

func TestEvaluationDisconnectCancelsProviderAndReleasesLease(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	var posts atomic.Int32
	h, s, rev := evaluationServer(t, func(r *http.Request) (*http.Response, error) {
		if posts.Add(1) > 1 {
			return evalResponse(429, ""), nil
		}
		close(started)
		<-r.Context().Done()
		close(stopped)
		return nil, context.Canceled
	})
	resp := postEvaluation(t, s, "", `{"rpm":0}`, true, 200)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no upstream request")
	}
	postEvaluation(t, s, "", "", true, 409)
	resp.Body.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("provider still running")
	}
	s.Close()
	cfg, _, err := h.DB.GetLLMRole(t.Context(), "vision")
	if err != nil || cfg.Revision != rev || cfg.EvalStatus != "waived" {
		t.Fatalf("changed after disconnect: %+v %v", cfg, err)
	}
}

func TestEvaluationRevisionChangesDuringProviderCall(t *testing.T) {
	var handler atomic.Pointer[Handler]
	var posts atomic.Int32
	h, s, rev := evaluationServer(t, func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		if _, err := handler.Load().DB.Pool.Exec(r.Context(), `UPDATE llm_system_config SET model_name='replacement' WHERE role='vision'`); err != nil {
			t.Error(err)
		}
		return evalResponse(400, `{"error":{"code":"unsupported_parameter","param":"reasoning_effort"}}`), nil
	})
	handler.Store(h)
	resp := postEvaluation(t, s, "", `{"rpm":0}`, true, 200)
	data, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Contains(data, []byte(`"code":"config_changed"`)) || posts.Load() != 1 {
		t.Fatalf("posts=%d data=%s err=%v", posts.Load(), data, err)
	}
	cfg, _, err := h.DB.GetLLMRole(t.Context(), "vision")
	if err != nil || cfg.Revision != rev+1 || cfg.EvalStatus != "waived" {
		t.Fatalf("unexpected state after rotation: %+v %v", cfg, err)
	}
}
