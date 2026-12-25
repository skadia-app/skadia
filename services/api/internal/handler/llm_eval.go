package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent/eval"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmstate"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type evaluationRequest struct {
	ModelName string `json:"model_name"`
	Revision  *int64 `json:"revision,string"`
	RPM       *int   `json:"rpm"`
}

func (h *Handler) PostLLMConfigEval(w http.ResponseWriter, r *http.Request) {
	client := llmwire.NewSSRFProtectedHTTPClientWithPolicy(eval.CaseTimeout, h.llmEndpointPolicy())
	defer client.CloseIdleConnections()
	h.runEvaluation(w, r, eval.WireClient{HTTPClient: client}, 15*time.Second)
}

func (h *Handler) runEvaluation(w http.ResponseWriter, r *http.Request, client eval.Client, heartbeat time.Duration) {
	role := chi.URLParam(r, "role")
	if !model.IsValidLLMRole(role) {
		httputil.WriteError(w, 400, "Bad Request", "invalid role", r.URL.Path)
		return
	}
	var req evaluationRequest
	if r.Body != nil && r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if err := dec.Decode(&req); err != io.EOF && (err != nil || dec.Decode(new(any)) != io.EOF) {
			httputil.WriteError(w, 400, "Bad Request", "invalid JSON", r.URL.Path)
			return
		}
	}
	name := strings.TrimSpace(req.ModelName)
	if name == "" {
		name = strings.TrimSpace(r.URL.Query().Get("model_name"))
	}
	if len(name) > 200 || req.RPM != nil && (*req.RPM < 0 || *req.RPM > 600) || req.Revision != nil && *req.Revision < 0 {
		httputil.WriteError(w, 400, "Bad Request", "invalid model_name, rpm or revision", r.URL.Path)
		return
	}
	stream := false
	for item := range strings.SplitSeq(r.Header.Get("Accept"), ",") {
		mime, _, _ := strings.Cut(item, ";")
		if strings.EqualFold(strings.TrimSpace(mime), "application/x-ndjson") {
			stream = true
		}
	}
	if stream && !canStream(w) {
		evalHTTPError(w, 503, "coordination_unavailable", 0)
		return
	}
	if h.DB == nil || h.DB.Pool == nil {
		evalHTTPError(w, http.StatusServiceUnavailable, "coordination_unavailable", 0)
		return
	}
	out := newEvaluationWriter(w, stream, stream || r.URL.Query().Get("flush") == "1" && canStream(w))
	ctx, cancel := context.WithDeadline(r.Context(), out.deadline)
	defer cancel()
	policy := h.llmEndpointPolicy()

	runner := eval.NewRunner(h.DB, client, eval.RunnerOptions{
		Pool: h.DB.Pool, Revision: req.Revision, RPM: req.RPM, Secrets: h.secrets(),
		ModelNameOverride: name, ContextWindowFallback: h.llmContextWindowFallback(), EndpointPolicy: policy,
		Progress: out.progress,
	})
	stop := out.heartbeat(ctx, cancel, heartbeat)
	report, err := runner.Run(ctx, role)
	stop()
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, llmstate.ErrChanged):
			evalHTTPError(w, 409, "config_changed", 0)
		case errors.Is(err, llmstate.ErrBusy):
			evalHTTPError(w, 409, "busy", 0)
		case errors.Is(err, llmstate.ErrUnavailable):
			evalHTTPError(w, 503, "coordination_unavailable", 0)
		default:
			if code, wait := llmwire.Limit(err); code != "" {
				evalHTTPError(w, 429, code, int((wait+time.Second-1)/time.Second))
				return
			}
			evalHTTPError(w, 400, "invalid_configuration", 0)
		}
		return
	}
	_ = out.result(report)
}

func evalHTTPError(w http.ResponseWriter, status int, code string, wait int) {
	body := map[string]any{"error": code, "code": code}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		body["retry_after_s"] = wait
	}
	httputil.WriteJSON(w, status, body)
}

func canStream(w http.ResponseWriter) bool {
	for {
		if wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
			w = wrapped.Unwrap()
			continue
		}
		_, flusher := w.(http.Flusher)
		_, flushErr := w.(interface{ FlushError() error })
		return flusher || flushErr
	}
}

// Only progress starts the response, after role and backend preflight. The
// heartbeat and the runner serialize writes and never outlive the handler.
type evaluationWriter struct {
	w                                 http.ResponseWriter
	ctrl                              *http.ResponseController
	stream, flush, started, deadlines bool
	deadline                          time.Time
	mu                                sync.Mutex
}

func newEvaluationWriter(w http.ResponseWriter, stream, flush bool) *evaluationWriter {
	out := &evaluationWriter{w: w, ctrl: http.NewResponseController(w), stream: stream, flush: flush, deadline: time.Now().Add(eval.RoleTimeout)}
	out.deadlines = out.ctrl.SetWriteDeadline(out.deadline) == nil
	if !out.deadlines {
		out.deadline = time.Now().Add(9 * time.Minute)
	}
	return out
}

func (out *evaluationWriter) heartbeat(ctx context.Context, cancel context.CancelFunc, interval time.Duration) func() {
	if !out.flush {
		return func() {}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				out.mu.Lock()
				if out.started && out.write(nil) != nil {
					cancel()
					out.mu.Unlock()
					return
				}
				out.mu.Unlock()
			}
		}
	}()
	return func() { close(done); <-stopped }
}
func (out *evaluationWriter) progress(p eval.Progress) error {
	if !out.flush {
		return nil
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	if out.stream {
		return out.write(p)
	}
	if !out.started {
		return out.write(nil)
	}
	return nil
}
func (out *evaluationWriter) result(report eval.Report) error {
	if out.stream {
		return out.write(eval.Result{Type: "result", Report: report})
	}
	return out.write(report)
}
func (out *evaluationWriter) write(data any) error {
	if !out.started {
		out.started = true
		contentType := "application/json"
		if out.stream {
			contentType = "application/x-ndjson"
		}
		out.w.Header().Set("Content-Type", contentType)
		httpcache.Set(out.w.Header(), httpcache.NoStore)
		out.w.Header().Set("X-Accel-Buffering", "no")
	}
	if out.deadlines {
		if err := out.ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
	}
	var err error
	if data == nil {
		_, err = io.WriteString(out.w, "\n")
	} else {
		err = json.NewEncoder(out.w).Encode(data)
	}
	if err == nil && out.flush {
		err = out.ctrl.Flush()
	}
	if err == nil && out.deadlines {
		err = out.ctrl.SetWriteDeadline(out.deadline)
	}
	return err
}
