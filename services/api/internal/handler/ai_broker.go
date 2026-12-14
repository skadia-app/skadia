package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type LLMRoleResolver interface {
	Resolve(ctx context.Context, userID, role string) (agent.LLMConfig, error)
}

type aiBrokerMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type aiBrokerChatRequest struct {
	Role     string            `json:"role"`
	TaskType string            `json:"task_type"`
	Messages []aiBrokerMessage `json:"messages"`
}

type aiBrokerChatResponse struct {
	Status string `json:"status"`
	Role   string `json:"role"`
	Text   string `json:"text,omitempty"`
	Error  string `json:"error,omitempty"`
}

type aiBrokerRoleResponse struct {
	Roles map[string]aiBrokerRoleStatus `json:"roles"`
}

type aiBrokerRoleStatus struct {
	Status string `json:"status"`
}

const (
	aiBrokerServiceUserID   = "00000000-0000-0000-0000-000000000000"
	aiBrokerMaxRequestBytes = 4 << 20 // 4 MiB (accommodates 700 KB vision images base64-encoded + prompt JSON)
)

var aiBrokerAllowedRoles = map[string]bool{
	model.LLMRoleDocumentExtract: true,
	model.LLMRoleMarkdownExtract: true,
	model.LLMRoleVision:          true,
}

var aiBrokerTaskTokenLimits = map[string]map[string]int{
	model.LLMRoleDocumentExtract: {
		"document_extract": 2048,
	},
	model.LLMRoleMarkdownExtract: {
		"markdown_extract": 2048,
	},
	model.LLMRoleVision: {
		"vision":          2048,
		"document_page":   4096,
		"document_vision": 4096,
		"invoice_page":    4096,
		"invoice_parts":   2048,
	},
}

// Budget values stay safely below the ML worker's default httpx timeouts
// (invoice_ocr.py BROKER_TIMEOUT_SECONDS=120s; document extraction defaults
// ML_DOCUMENT_VISION_TIMEOUT_SECONDS=360s / ML_DOCUMENT_PAGE_TIMEOUT_SECONDS=360s)
// so broker retries never outlive or compound caller retries.
var aiBrokerTaskTimeouts = map[string]time.Duration{
	"document_page":   330 * time.Second,
	"document_vision": 330 * time.Second,
	"invoice_page":    110 * time.Second,
}

// HandleAIBrokerChat is an internal ML-service endpoint. It accepts only the
// requested Skadia role, task type, and message payload; provider URLs and
// credentials stay inside the API service.
func (h *Handler) HandleAIBrokerChat(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeAIBroker(w, r) {
		return
	}

	var req aiBrokerChatRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, aiBrokerMaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, aiBrokerChatResponse{
			Status: "bad_request",
			Error:  "invalid broker request",
		})
		return
	}
	req.Role = strings.TrimSpace(req.Role)
	req.TaskType = strings.TrimSpace(req.TaskType)
	maxTokens, validTask := aiBrokerMaxTokens(req.Role, req.TaskType)
	if !validTask || len(req.Messages) == 0 {
		httputil.WriteJSON(w, http.StatusBadRequest, aiBrokerChatResponse{
			Status: "bad_request",
			Role:   req.Role,
			Error:  "invalid role/task_type combination or messages",
		})
		return
	}
	wireMessages, err := parseAIBrokerMessages(req.Messages)
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, aiBrokerChatResponse{
			Status: "bad_request",
			Role:   req.Role,
			Error:  err.Error(),
		})
		return
	}
	if h.LLMResolver == nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, aiBrokerChatResponse{
			Status: "unavailable",
			Role:   req.Role,
			Error:  "LLM resolver unavailable",
		})
		return
	}

	cfg, err := h.LLMResolver.Resolve(r.Context(), aiBrokerServiceUserID, req.Role)
	if err != nil {
		status := aiBrokerStatusForResolveError(err)
		code := http.StatusFailedDependency
		if status == "unavailable" {
			code = http.StatusServiceUnavailable
		}
		httputil.WriteJSON(w, code, aiBrokerChatResponse{
			Status: status,
			Role:   req.Role,
			Error:  agent.ChatErrorFor(err).Code,
		})
		return
	}

	text, err := h.forwardAIBrokerChat(r.Context(), cfg, req.TaskType, wireMessages, maxTokens)
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadGateway, aiBrokerChatResponse{
			Status: "unavailable",
			Role:   req.Role,
			Error:  agent.ChatErrorFor(err).Code,
		})
		return
	}

	httputil.WriteJSON(w, http.StatusOK, aiBrokerChatResponse{
		Status: "ok",
		Role:   req.Role,
		Text:   text,
	})
}

// HandleAIBrokerRoleStatus reports internal ML role readiness without leaking
// provider URLs, model names, or API keys.
func (h *Handler) HandleAIBrokerRoleStatus(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeAIBroker(w, r) {
		return
	}
	out := aiBrokerRoleResponse{Roles: make(map[string]aiBrokerRoleStatus, len(aiBrokerAllowedRoles))}
	for _, role := range []string{model.LLMRoleDocumentExtract, model.LLMRoleMarkdownExtract, model.LLMRoleVision} {
		status := "unavailable"
		if h.LLMResolver != nil {
			if _, err := h.LLMResolver.Resolve(r.Context(), aiBrokerServiceUserID, role); err != nil {
				status = aiBrokerStatusForResolveError(err)
			} else {
				status = "configured"
			}
		}
		out.Roles[role] = aiBrokerRoleStatus{Status: status}
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) authorizeAIBroker(w http.ResponseWriter, r *http.Request) bool {
	secret := ""
	if h.Config != nil {
		secret = strings.TrimSpace(h.Config.MLLLMBrokerToken)
		if secret == "" {
			secret = strings.TrimSpace(h.Config.MLCallbackSecret)
		}
	}
	if secret == "" {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "ML service token is not configured",
		})
		return false
	}
	got := r.Header.Get("X-ML-Service-Token")
	if got == "" {
		got = r.Header.Get("X-ML-Callback-Secret")
	}
	if !aiBrokerTokenMatches(got, secret) {
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{
			"status": "unauthorized",
			"error":  "unauthorized",
		})
		return false
	}
	return true
}

func aiBrokerTokenMatches(got, secret string) bool {
	gotHash := sha256.Sum256([]byte(got))
	secretHash := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(gotHash[:], secretHash[:]) == 1
}

func aiBrokerStatusForResolveError(err error) string {
	if err == nil {
		return "configured"
	}
	if errors.Is(err, agent.ErrLLMRoleDisabled) ||
		errors.Is(err, agent.ErrLLMRoleNotApproved) ||
		errors.Is(err, agent.ErrLLMRoleIncomplete) {
		return "not_configured"
	}
	return "unavailable"
}

func parseAIBrokerMessages(in []aiBrokerMessage) ([]llmwire.ChatMessage, error) {
	out := make([]llmwire.ChatMessage, 0, len(in))
	for i, msg := range in {
		role := strings.TrimSpace(msg.Role)
		if role != "system" && role != "user" && role != "assistant" {
			return nil, fmt.Errorf("invalid message[%d] role %q", i, role)
		}
		if len(msg.Content) == 0 || string(msg.Content) == "null" {
			return nil, fmt.Errorf("message[%d] content is required", i)
		}
		var text string
		if err := json.Unmarshal(msg.Content, &text); err == nil {
			out = append(out, llmwire.ChatMessage{Role: role, Content: text})
			continue
		}
		var parts []llmwire.ChatContentPart
		if err := json.Unmarshal(msg.Content, &parts); err == nil && len(parts) > 0 {
			out = append(out, llmwire.ChatMessage{Role: role, ContentParts: parts})
			continue
		}
		return nil, fmt.Errorf("message[%d] content must be a string or content-part array", i)
	}
	return out, nil
}

func (h *Handler) forwardAIBrokerChat(
	ctx context.Context,
	cfg agent.LLMConfig,
	taskType string,
	messages []llmwire.ChatMessage,
	maxTokens int,
) (string, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
		return "", errors.New("resolved LLM config is incomplete")
	}
	backendType := strings.TrimSpace(cfg.BackendType)
	if backendType == "" {
		backendType = model.LLMBackendOpenAI
	}
	budget := aiBrokerTimeoutForTask(taskType)
	callCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	client := h.AIBrokerHTTPClient
	if client == nil {
		policy := cfg.EndpointPolicy
		if policy == nil {
			policy = h.llmEndpointPolicy()
		}
		client = llmwire.NewSSRFProtectedHTTPClientWithPolicy(budget, policy)
		defer client.CloseIdleConnections()
	}

	provider, err := llmwire.NewProviderClient(backendType, cfg.BaseURL, cfg.APIKey, client, cfg.InferencePolicy())
	if err != nil {
		return "", err
	}
	resp, err := provider.Complete(callCtx, llmwire.ChatRequest{
		Model:       cfg.Model,
		Messages:    messages,
		Temperature: new(0.1),
		MaxTokens:   new(maxTokens),
	})
	if err != nil {
		return "", err
	}
	return resp.Content, nil
}

func aiBrokerMaxTokens(role, taskType string) (int, bool) {
	tasks, ok := aiBrokerTaskTokenLimits[role]
	if !ok {
		return 0, false
	}
	maxTokens, ok := tasks[taskType]
	return maxTokens, ok
}

func aiBrokerTimeoutForTask(taskType string) time.Duration {
	if timeout, ok := aiBrokerTaskTimeouts[taskType]; ok {
		return timeout
	}
	return 110 * time.Second
}

//go:fix inline
func floatPtr(v float64) *float64 {
	return new(v)
}

//go:fix inline
func intPtr(v int) *int {
	return new(v)
}
