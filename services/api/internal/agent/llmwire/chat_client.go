package llmwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	maxChatCompletionBodyBytes = 4 << 20 // 4 MiB
	maxModelListBodyBytes      = 8 << 20 // 8 MiB (accommodates large catalogs like OpenRouter)
)

type ChatCompletionsClient struct {
	Policy      Policy
	BaseURL     string
	APIKey      string
	BackendType string
	HTTPClient  *http.Client

	MaxRetries     int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	MaxRetryAfter  time.Duration
	// DefaultBackoff is a legacy test hook: when explicitly set > 0 it overrides
	// InitialBackoff. Production construction leaves it 0 so InitialBackoff applies.
	DefaultBackoff time.Duration
	JitterFn       func(time.Duration) time.Duration
}

func NewChatCompletionsClient(baseURL, apiKey string, httpClient *http.Client) *ChatCompletionsClient {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &ChatCompletionsClient{
		BaseURL:        strings.TrimRight(baseURL, "/"),
		APIKey:         apiKey,
		BackendType:    model.LLMBackendOpenAI,
		HTTPClient:     httpClient,
		MaxRetries:     defaultMaxRetries,
		InitialBackoff: defaultInitialBackoff,
		MaxBackoff:     defaultMaxBackoff,
		MaxRetryAfter:  defaultMaxRetryAfter,
	}
}

func (c *ChatCompletionsClient) retryCfg() retryConfig {
	return effectiveRetryConfig(c.MaxRetries, c.InitialBackoff, c.DefaultBackoff, c.MaxBackoff, c.MaxRetryAfter, c.JitterFn)
}

func (c *ChatCompletionsClient) inference(ctx context.Context, req ChatRequest, stream bool) *inference {
	body := chatCompletionRequestBody(req, stream)
	body.ReasoningEffort = c.Policy.ReasoningEffort
	return &inference{
		ctx: ctx, policy: c.Policy, cfg: c.retryCfg(), body: &body,
		client: c.HTTPClient, url: c.BaseURL + "/chat/completions", endpoint: "chat completions",
		headers: c.setHeaders,
	}
}

func (c *ChatCompletionsClient) setHeaders(req *http.Request, stream bool) {
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
}

func (c *ChatCompletionsClient) Stream(ctx context.Context, req ChatRequest) ChatStream {
	return &providerStream{call: c.inference(ctx, req, true)}
}

func (c *ChatCompletionsClient) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	return c.inference(ctx, req, false).complete(decodeChatCompletion)
}

func decodeChatCompletion(raw []byte) (ChatResponse, error) {
	var out chatCompletionResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return ChatResponse{}, fmt.Errorf("decode chat completions response: %w", err)
	}
	if len(out.Choices) == 0 || out.Choices[0].Message == nil {
		return ChatResponse{}, errors.New("provider returned no message")
	}
	text, err := extractJSONContentText(out.Choices[0].Message.Content)
	if err != nil {
		return ChatResponse{}, err
	}
	return ChatResponse{Content: text, FinishReason: out.Choices[0].FinishReason, Usage: out.Usage}, nil
}

func (c *ChatCompletionsClient) ListModels(ctx context.Context) ([]model.LLMModelInfo, error) {
	if c.BackendType == model.LLMBackendOllama {
		if models, err := c.listOllamaTags(ctx); err == nil {
			return models, nil
		}
	}
	return c.listOpenAIModels(ctx)
}

func (c *ChatCompletionsClient) listOllamaTags(ctx context.Context) ([]model.LLMModelInfo, error) {
	discoveryBase := strings.TrimSuffix(c.BaseURL, "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryBase+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ollama /api/tags returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Models []struct {
			Name       string `json:"name"`
			ModifiedAt string `json:"modified_at"`
			Size       int64  `json:"size"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxModelListBodyBytes)).Decode(&payload); err != nil {
		return nil, err
	}
	out := make([]model.LLMModelInfo, 0, len(payload.Models))
	for _, m := range payload.Models {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		out = append(out, model.LLMModelInfo{
			Name:       name,
			ModifiedAt: m.ModifiedAt,
			Size:       m.Size,
		})
	}
	return out, nil
}

func (c *ChatCompletionsClient) listOpenAIModels(ctx context.Context) ([]model.LLMModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to reach model list endpoint: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("models endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxModelListBodyBytes)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("parse models response: %w", err)
	}
	seen := make(map[string]bool, len(payload.Data))
	out := make([]model.LLMModelInfo, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, model.LLMModelInfo{
			Name:    id,
			OwnedBy: strings.TrimSpace(item.OwnedBy),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (c *ChatCompletionsClient) CheckConnection(ctx context.Context) (ConnectionCheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models", nil)
	if err != nil {
		return ConnectionCheckResult{
			Success:     false,
			MessageCode: "invalid_url",
			Message:     err.Error(),
		}, nil
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return ConnectionCheckResult{
			Success:     false,
			MessageCode: "connection_failed",
			Message:     err.Error(),
		}, nil
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return connectionCheckResultForStatus(resp.StatusCode), nil
}

func connectionCheckResultForStatus(statusCode int) ConnectionCheckResult {
	res := ConnectionCheckResult{
		StatusCode: statusCode,
		Message:    fmt.Sprintf("HTTP %d", statusCode),
	}
	switch {
	case statusCode >= 200 && statusCode < 300:
		res.Success = true
		res.MessageCode = "api_reachable"
	case statusCode >= 300 && statusCode < 400:
		res.Success = false
		res.MessageCode = "redirect_not_followed"
	default:
		res.Success = false
		res.MessageCode = "api_responded_with_status"
	}
	return res
}

type chatCompletionBody struct {
	ReasoningEffort     string             `json:"reasoning_effort,omitempty"`
	Model               string             `json:"model"`
	Messages            []chatMessageBody  `json:"messages"`
	Stream              bool               `json:"stream"`
	StreamOptions       *streamOptionsBody `json:"stream_options,omitempty"`
	ParallelToolCalls   *bool              `json:"parallel_tool_calls,omitempty"`
	Tools               []toolBody         `json:"tools,omitempty"`
	ToolChoice          string             `json:"tool_choice,omitempty"`
	Temperature         *float64           `json:"temperature,omitempty"`
	TopP                *float64           `json:"top_p,omitempty"`
	PresencePenalty     *float64           `json:"presence_penalty,omitempty"`
	MaxTokens           *int               `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int               `json:"max_completion_tokens,omitempty"`
}

type streamOptionsBody struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessageBody struct {
	Role             string          `json:"role"`
	Content          any             `json:"content,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	ToolCalls        []toolCallBody  `json:"tool_calls,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

type toolCallBody struct {
	ID           string           `json:"id"`
	Type         string           `json:"type"`
	Function     toolFunctionBody `json:"function"`
	ExtraContent json.RawMessage  `json:"extra_content,omitempty"`
}

type toolFunctionBody struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type toolBody struct {
	Type     string             `json:"type"`
	Function toolDefinitionBody `json:"function"`
}

type toolDefinitionBody struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message      *chatCompletionRespMessage `json:"message"`
		FinishReason string                     `json:"finish_reason"`
	} `json:"choices"`
	Usage *ChatUsage `json:"usage"`
}

type chatCompletionRespMessage struct {
	Content json.RawMessage `json:"content"`
}

// extractJSONContentText extracts plain text from an OpenAI-compatible content
// payload that may be a JSON string, null, or an array of typed content parts
// (e.g. reasoning models or multimodal responses).
func extractJSONContentText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" || p.Text != "" {
				b.WriteString(p.Text)
			}
		}
		return b.String(), nil
	}
	return "", errors.New("invalid provider content")
}

func chatCompletionRequestBody(req ChatRequest, stream bool) chatCompletionBody {
	body := chatCompletionBody{
		Model:       req.Model,
		Messages:    make([]chatMessageBody, 0, len(req.Messages)),
		Stream:      stream,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		MaxTokens:   req.MaxTokens,
	}
	if req.PresencePenalty != nil && *req.PresencePenalty != 0 {
		body.PresencePenalty = req.PresencePenalty
	}
	if stream && req.IncludeUsage {
		body.StreamOptions = &streamOptionsBody{IncludeUsage: true}
	}
	if len(req.Tools) > 0 {
		body.ToolChoice = req.ToolChoice
		if req.DisableParallelToolCalls {
			parallelToolCalls := false
			body.ParallelToolCalls = &parallelToolCalls
		}
	}
	for _, msg := range req.Messages {
		body.Messages = append(body.Messages, chatMessageRequestBody(msg))
	}
	for _, tool := range req.Tools {
		body.Tools = append(body.Tools, toolBody{
			Type: "function",
			Function: toolDefinitionBody{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.InputSchema,
			},
		})
	}
	return body
}

func chatMessageRequestBody(msg ChatMessage) chatMessageBody {
	out := chatMessageBody{
		Role:             msg.Role,
		ToolCallID:       msg.ToolCallID,
		ReasoningContent: msg.ReasoningContent,
	}
	if len(msg.ReasoningDetails) > 0 && string(msg.ReasoningDetails) != "null" {
		out.ReasoningDetails = append(json.RawMessage(nil), msg.ReasoningDetails...)
	}
	if len(msg.ContentParts) > 0 {
		out.Content = msg.ContentParts
	} else {
		out.Content = msg.Content
	}
	for _, call := range msg.ToolCalls {
		tc := toolCallBody{
			ID:   call.ID,
			Type: "function",
			Function: toolFunctionBody{
				Name:      call.Name,
				Arguments: call.Args,
			},
		}
		if len(call.ExtraContent) > 0 && string(call.ExtraContent) != "null" {
			tc.ExtraContent = append(json.RawMessage(nil), call.ExtraContent...)
		}
		out.ToolCalls = append(out.ToolCalls, tc)
	}
	return out
}
