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

func (c *ChatCompletionsClient) Stream(ctx context.Context, req ChatRequest) ChatStream {
	rcfg := c.retryCfg()
	return &chatCompletionsStream{
		ctx:         ctx,
		client:      c,
		req:         req,
		retryCfg:    rcfg,
		maxAttempts: 1 + rcfg.MaxRetries,
	}
}

func (c *ChatCompletionsClient) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	rcfg := c.retryCfg()
	maxAttempts := 1 + rcfg.MaxRetries
	body := chatCompletionRequestBody(req, false)
	compatRetried := false

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resp, err := c.doJSONRequest(ctx, body, false)
		if err != nil {
			if attempt < maxAttempts && isRetryableTransportError(ctx, err) {
				delay, ok := rcfg.computeDelay(attempt, "")
				if ok && waitRetry(ctx, delay) {
					continue
				}
			}
			if ctx != nil && ctx.Err() != nil {
				return ChatResponse{}, ctx.Err()
			}
			return ChatResponse{}, err
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			retryAfterHeader := resp.Header.Get("Retry-After")
			resp.Body.Close()
			errMsg := strings.TrimSpace(string(rawErr))

			if !compatRetried && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
				if adjusted, changed := applyOpenAICompatFallback(body, errMsg); changed {
					body = adjusted
					compatRetried = true
					attempt-- // compatibility fallback does not consume transient retry budget
					continue
				}
			}

			httpErr := fmt.Errorf("chat completions returned HTTP %d: %s", resp.StatusCode, errMsg)
			if attempt < maxAttempts && isRetryableHTTPStatus(resp.StatusCode) {
				delay, ok := rcfg.computeDelay(attempt, retryAfterHeader)
				if ok && waitRetry(ctx, delay) {
					continue
				}
			}
			if ctx != nil && ctx.Err() != nil {
				return ChatResponse{}, ctx.Err()
			}
			return ChatResponse{}, httpErr
		}

		defer resp.Body.Close()
		var out chatCompletionResponse
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxChatCompletionBodyBytes)).Decode(&out); err != nil {
			return ChatResponse{}, fmt.Errorf("decode chat completions response: %w", err)
		}
		if len(out.Choices) == 0 {
			return ChatResponse{}, errors.New("provider returned no choices")
		}
		text, err := out.Choices[0].Message.text()
		if err != nil {
			return ChatResponse{}, err
		}
		return ChatResponse{
			Content:      text,
			FinishReason: out.Choices[0].FinishReason,
			Usage:        out.Usage,
		}, nil
	}
	return ChatResponse{}, errors.New("chat completions failed after retries")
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

type chatCompletionsStream struct {
	ctx           context.Context
	client        *ChatCompletionsClient
	req           ChatRequest
	bodyOverride  *chatCompletionBody
	compatRetried bool
	retryCfg      retryConfig
	sse           *SSEStream
	body          io.Closer
	current       ChatStreamEvent
	err           error
	opened        bool
	seenEvent     bool
	attempts      int
	maxAttempts   int
}

func (s *chatCompletionsStream) Next() bool {
	if s.err != nil {
		return false
	}
	for {
		if !s.opened {
			s.opened = true
			if !s.open() {
				return false
			}
		}
		if s.sse == nil {
			return false
		}
		if s.sse.Next() {
			s.current = s.sse.Current()
			if s.current.Error != nil {
				s.err = chatStreamProviderError(s.current.Error)
				s.closeBody()
				return false
			}
			s.seenEvent = true
			return true
		}
		err := s.sse.Err()
		s.closeBody()
		if err != nil {
			s.err = err
			return false
		}
		if !s.seenEvent && s.canRetryAfterEOF() {
			continue
		}
		if !s.seenEvent {
			s.err = fmt.Errorf("chat completions stream closed without events: %w", io.ErrUnexpectedEOF)
		}
		return false
	}
}

func chatStreamProviderError(chatErr *ChatError) error {
	if chatErr == nil {
		return nil
	}
	msg := strings.TrimSpace(chatErr.Message)
	if msg == "" {
		msg = "provider stream error"
	}
	if chatErr.Code != "" || chatErr.Type != "" {
		return fmt.Errorf("chat completions stream error: %s (type=%s code=%s)", msg, chatErr.Type, chatErr.Code)
	}
	return fmt.Errorf("chat completions stream error: %s", msg)
}

func (s *chatCompletionsStream) Current() ChatStreamEvent {
	return s.current
}

func (s *chatCompletionsStream) Err() error {
	if s.err != nil {
		return s.err
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return nil
}

func (s *chatCompletionsStream) open() bool {
	if s.bodyOverride == nil {
		b := chatCompletionRequestBody(s.req, true)
		s.bodyOverride = &b
	}
	for s.attempts < s.maxAttempts {
		s.attempts++
		attempt := s.attempts
		resp, err := s.client.doJSONRequest(s.ctx, *s.bodyOverride, true)
		if err != nil {
			if isRetryableTransportError(s.ctx, err) && s.retryBeforeFirstEvent(attempt, "") {
				continue
			}
			if s.ctx != nil && s.ctx.Err() != nil {
				err = s.ctx.Err()
			}
			s.err = err
			return false
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			retry := isRetryableHTTPStatus(resp.StatusCode)
			retryAfterHeader := resp.Header.Get("Retry-After")
			rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			errMsg := strings.TrimSpace(string(rawBody))

			if !s.compatRetried && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) {
				if adjusted, changed := applyOpenAICompatFallback(*s.bodyOverride, errMsg); changed {
					s.bodyOverride = &adjusted
					s.compatRetried = true
					s.attempts-- // compatibility fallback does not consume transient retry budget
					continue
				}
			}

			httpErr := fmt.Errorf("chat completions returned HTTP %d: %s", resp.StatusCode, errMsg)
			if retry && s.retryBeforeFirstEvent(attempt, retryAfterHeader) {
				continue
			}
			if s.ctx != nil && s.ctx.Err() != nil {
				httpErr = s.ctx.Err()
			}
			s.err = httpErr
			return false
		}
		s.body = resp.Body
		s.sse = NewSSEStream(resp.Body)
		return true
	}
	if s.err == nil {
		s.err = fmt.Errorf("chat completions stream exhausted retries without response")
	}
	return false
}

func (s *chatCompletionsStream) retryBeforeFirstEvent(attempt int, retryAfterHeader string) bool {
	if s.seenEvent || attempt >= s.maxAttempts {
		return false
	}
	delay, ok := s.retryCfg.computeDelay(attempt, retryAfterHeader)
	if !ok {
		return false
	}
	return waitRetry(s.ctx, delay)
}

func (s *chatCompletionsStream) closeBody() {
	if s.body != nil {
		_ = s.body.Close()
		s.body = nil
	}
}

func (s *chatCompletionsStream) canRetryAfterEOF() bool {
	s.sse = nil
	s.opened = false
	return s.retryBeforeFirstEvent(s.attempts, "")
}

func (c *ChatCompletionsClient) doJSONRequest(ctx context.Context, body chatCompletionBody, stream bool) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	return c.HTTPClient.Do(httpReq)
}

// applyOpenAICompatFallback performs a targeted single-retry parameter cleanup
// when an OpenAI-compatible provider rejects specific optional parameters on
// HTTP 400/422 (e.g. reasoning models requiring max_completion_tokens or
// disallowing temperature/top_p/presence_penalty/parallel_tool_calls/stream_options).
func applyOpenAICompatFallback(body chatCompletionBody, errMsg string) (chatCompletionBody, bool) {
	lower := strings.ToLower(errMsg)
	changed := false
	next := body

	if next.MaxTokens != nil && (strings.Contains(lower, "max_completion_tokens") || (strings.Contains(lower, "max_tokens") && (strings.Contains(lower, "unsupported") || strings.Contains(lower, "not supported")))) {
		next.MaxCompletionTokens = next.MaxTokens
		next.MaxTokens = nil
		changed = true
	}
	if next.Temperature != nil && strings.Contains(lower, "temperature") {
		next.Temperature = nil
		changed = true
	}
	if next.TopP != nil && strings.Contains(lower, "top_p") {
		next.TopP = nil
		changed = true
	}
	if next.PresencePenalty != nil && (strings.Contains(lower, "presence_penalty") || strings.Contains(lower, "penalty")) {
		next.PresencePenalty = nil
		changed = true
	}
	if next.ParallelToolCalls != nil && strings.Contains(lower, "parallel_tool_calls") {
		next.ParallelToolCalls = nil
		changed = true
	}
	if next.StreamOptions != nil && strings.Contains(lower, "stream_options") {
		next.StreamOptions = nil
		changed = true
	}
	return next, changed
}

type chatCompletionBody struct {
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
		Message      chatCompletionRespMessage `json:"message"`
		FinishReason string                    `json:"finish_reason"`
	} `json:"choices"`
	Usage *ChatUsage `json:"usage"`
}

type chatCompletionRespMessage struct {
	Content json.RawMessage `json:"content"`
}

func (m chatCompletionRespMessage) text() (string, error) {
	return extractJSONContentText(m.Content), nil
}

// extractJSONContentText extracts plain text from an OpenAI-compatible content
// payload that may be a JSON string, null, or an array of typed content parts
// (e.g. reasoning models or multimodal responses).
func extractJSONContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return text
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
		return b.String()
	}
	return string(trimmed)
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
