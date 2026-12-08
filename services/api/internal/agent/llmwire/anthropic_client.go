package llmwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	anthropicAPIVersion         = "2023-06-01"
	defaultAnthropicMaxTokens   = 4096
	maxAnthropicModelListPages  = 5
	anthropicModelListPageLimit = 100
)

// AnthropicMessagesClient implements ProviderClient natively against the
// Anthropic Messages API (POST <BaseURL>/messages, GET <BaseURL>/models).
type AnthropicMessagesClient struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client

	MaxRetries     int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	MaxRetryAfter  time.Duration
	JitterFn       func(time.Duration) time.Duration
}

func NewAnthropicMessagesClient(baseURL, apiKey string, httpClient *http.Client) *AnthropicMessagesClient {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &AnthropicMessagesClient{
		BaseURL:        strings.TrimRight(baseURL, "/"),
		APIKey:         apiKey,
		HTTPClient:     httpClient,
		MaxRetries:     defaultMaxRetries,
		InitialBackoff: defaultInitialBackoff,
		MaxBackoff:     defaultMaxBackoff,
		MaxRetryAfter:  defaultMaxRetryAfter,
	}
}

func (c *AnthropicMessagesClient) retryCfg() retryConfig {
	return effectiveRetryConfig(c.MaxRetries, c.InitialBackoff, 0, c.MaxBackoff, c.MaxRetryAfter, c.JitterFn)
}

func (c *AnthropicMessagesClient) setHeaders(req *http.Request, stream bool) {
	req.Header.Set("anthropic-version", anthropicAPIVersion)
	if c.APIKey != "" {
		req.Header.Set("x-api-key", c.APIKey)
	}
	if req.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
}

func (c *AnthropicMessagesClient) Stream(ctx context.Context, req ChatRequest) ChatStream {
	rcfg := c.retryCfg()
	return &anthropicStream{
		ctx:         ctx,
		client:      c,
		req:         req,
		retryCfg:    rcfg,
		maxAttempts: 1 + rcfg.MaxRetries,
	}
}

func (c *AnthropicMessagesClient) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	body, err := buildAnthropicRequest(req, false)
	if err != nil {
		return ChatResponse{}, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return ChatResponse{}, err
	}

	rcfg := c.retryCfg()
	maxAttempts := 1 + rcfg.MaxRetries

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/messages", bytes.NewReader(raw))
		if err != nil {
			return ChatResponse{}, err
		}
		c.setHeaders(httpReq, false)

		resp, err := c.HTTPClient.Do(httpReq)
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
			httpErr := fmt.Errorf("anthropic messages returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr)))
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
		var out anthropicMessageResponse
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxChatCompletionBodyBytes)).Decode(&out); err != nil {
			return ChatResponse{}, fmt.Errorf("decode anthropic messages response: %w", err)
		}
		var text strings.Builder
		for _, block := range out.Content {
			if block.Type == "text" {
				text.WriteString(block.Text)
			}
		}
		var usage *ChatUsage
		if out.Usage != nil {
			prompt := out.Usage.InputTokens + out.Usage.CacheReadInputTokens + out.Usage.CacheCreationInputTokens
			usage = &ChatUsage{
				PromptTokens:       prompt,
				CompletionTokens:   out.Usage.OutputTokens,
				TotalTokens:        prompt + out.Usage.OutputTokens,
				CachedPromptTokens: out.Usage.CacheReadInputTokens,
			}
		}
		return ChatResponse{
			Content:      text.String(),
			FinishReason: mapAnthropicStopReason(out.StopReason),
			Usage:        usage,
		}, nil
	}
	return ChatResponse{}, errors.New("anthropic messages failed after retries")
}

func (c *AnthropicMessagesClient) ListModels(ctx context.Context) ([]model.LLMModelInfo, error) {
	seen := make(map[string]bool)
	out := make([]model.LLMModelInfo, 0)
	afterID := ""

	for page := 0; page < maxAnthropicModelListPages; page++ {
		endpoint := fmt.Sprintf("%s/models?limit=%d", c.BaseURL, anthropicModelListPageLimit)
		if afterID != "" {
			endpoint += "&after_id=" + url.QueryEscape(afterID)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, false)

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("failed to reach Anthropic models endpoint: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			return nil, fmt.Errorf("anthropic models returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr)))
		}
		var payload struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxModelListBodyBytes)).Decode(&payload)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("parse anthropic models response: %w", err)
		}
		for _, item := range payload.Data {
			id := strings.TrimSpace(item.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, model.LLMModelInfo{
				Name:        id,
				DisplayName: strings.TrimSpace(item.DisplayName),
			})
		}
		if !payload.HasMore || strings.TrimSpace(payload.LastID) == "" || payload.LastID == afterID {
			break
		}
		afterID = strings.TrimSpace(payload.LastID)
	}
	return out, nil
}

func (c *AnthropicMessagesClient) CheckConnection(ctx context.Context) (ConnectionCheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models?limit=1", nil)
	if err != nil {
		return ConnectionCheckResult{
			Success:     false,
			MessageCode: "invalid_url",
			Message:     err.Error(),
		}, nil
	}
	c.setHeaders(req, false)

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

type anthropicStream struct {
	ctx         context.Context
	client      *AnthropicMessagesClient
	req         ChatRequest
	retryCfg    retryConfig
	sse         *AnthropicSSEStream
	body        io.Closer
	current     ChatStreamEvent
	err         error
	opened      bool
	seenEvent   bool
	attempts    int
	maxAttempts int
}

func (s *anthropicStream) Next() bool {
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
				s.err = anthropicStreamProviderError(s.current.Error)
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
		return false
	}
}

func anthropicStreamProviderError(chatErr *ChatError) error {
	if chatErr == nil {
		return nil
	}
	msg := strings.TrimSpace(chatErr.Message)
	if msg == "" {
		msg = "provider stream error"
	}
	if chatErr.Type != "" {
		return fmt.Errorf("anthropic stream error: %s (type=%s)", msg, chatErr.Type)
	}
	return fmt.Errorf("anthropic stream error: %s", msg)
}

func (s *anthropicStream) Current() ChatStreamEvent { return s.current }

func (s *anthropicStream) Err() error {
	if s.err != nil {
		return s.err
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return nil
}

func (s *anthropicStream) open() bool {
	reqBody, err := buildAnthropicRequest(s.req, true)
	if err != nil {
		s.err = err
		return false
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		s.err = err
		return false
	}

	for s.attempts < s.maxAttempts {
		s.attempts++
		attempt := s.attempts
		httpReq, err := http.NewRequestWithContext(s.ctx, http.MethodPost, s.client.BaseURL+"/messages", bytes.NewReader(raw))
		if err != nil {
			s.err = err
			return false
		}
		s.client.setHeaders(httpReq, true)

		resp, err := s.client.HTTPClient.Do(httpReq)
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
			rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			httpErr := fmt.Errorf("anthropic messages returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr)))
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
		s.sse = NewAnthropicSSEStream(resp.Body)
		return true
	}
	return false
}

func (s *anthropicStream) retryBeforeFirstEvent(attempt int, retryAfterHeader string) bool {
	if s.seenEvent || attempt >= s.maxAttempts {
		return false
	}
	delay, ok := s.retryCfg.computeDelay(attempt, retryAfterHeader)
	if !ok {
		return false
	}
	return waitRetry(s.ctx, delay)
}

func (s *anthropicStream) closeBody() {
	if s.body != nil {
		_ = s.body.Close()
		s.body = nil
	}
}

type anthropicRequest struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	Stream    bool   `json:"stream"`
	// System is a string, or a []anthropicSystemBlock when the request
	// carries cache breakpoints; nil omits it.
	System      any                  `json:"system,omitempty"`
	Messages    []anthropicMessage   `json:"messages"`
	Tools       []anthropicTool      `json:"tools,omitempty"`
	ToolChoice  *anthropicToolChoice `json:"tool_choice,omitempty"`
	Temperature *float64             `json:"temperature,omitempty"`
	TopP        *float64             `json:"top_p,omitempty"`
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicContentBlock struct {
	Type      string                `json:"type"`
	Text      string                `json:"text,omitempty"`
	Source    *anthropicImageSource `json:"source,omitempty"`
	ID        string                `json:"id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Input     json.RawMessage       `json:"input,omitempty"`
	ToolUseID string                `json:"tool_use_id,omitempty"`
	Content   string                `json:"content,omitempty"`
	IsError   bool                  `json:"is_error,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicTool struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	InputSchema  json.RawMessage        `json:"input_schema"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

// anthropicCacheControl marks a cache breakpoint: the request prefix up to
// and including the marked block (tools, then system, then messages) is
// cached. A request may carry at most 4 breakpoints; this client sets at most
// two (last tool definition, end of the stable system part).
type anthropicCacheControl struct {
	Type string `json:"type"`
}

var anthropicEphemeralCache = &anthropicCacheControl{Type: "ephemeral"}

type anthropicSystemBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicToolChoice struct {
	Type                   string `json:"type"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
}

type anthropicMessageResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      *struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

func buildAnthropicRequest(req ChatRequest, stream bool) (anthropicRequest, error) {
	maxTokens := defaultAnthropicMaxTokens
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}

	out := anthropicRequest{
		Model:     req.Model,
		MaxTokens: maxTokens,
		Stream:    stream,
	}
	// Newer Anthropic models reject requests specifying both temperature and top_p.
	if req.Temperature != nil {
		out.Temperature = req.Temperature
	} else if req.TopP != nil {
		out.TopP = req.TopP
	}

	hasTools := len(req.Tools) > 0
	if hasTools {
		out.Tools = make([]anthropicTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema := bytes.TrimSpace(t.InputSchema)
			if len(schema) == 0 || bytes.Equal(schema, []byte("null")) {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			out.Tools = append(out.Tools, anthropicTool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: schema,
			})
		}
		if req.PromptCache {
			out.Tools[len(out.Tools)-1].CacheControl = anthropicEphemeralCache
		}
		switch req.ToolChoice {
		case "required":
			out.ToolChoice = &anthropicToolChoice{
				Type:                   "any",
				DisableParallelToolUse: req.DisableParallelToolCalls,
			}
		case "none":
			out.ToolChoice = &anthropicToolChoice{Type: "none"}
		case "", "auto":
			if req.DisableParallelToolCalls {
				out.ToolChoice = &anthropicToolChoice{
					Type:                   "auto",
					DisableParallelToolUse: true,
				}
			}
		}
	}

	var systemBlocks []anthropicSystemBlock
	stableMarked := false
	var rawMessages []anthropicMessage
	// activeToolUseIDs tracks tool_use IDs emitted in the immediately preceding
	// assistant message so orphaned tool_result blocks are never sent.
	activeToolUseIDs := map[string]bool{}

	for _, msg := range req.Messages {
		switch msg.Role {
		case "system":
			// Only the first stable prefix gets a breakpoint: nothing that
			// changes per turn can precede it.
			if req.PromptCache && !stableMarked && msg.StablePrefixLen > 0 && msg.StablePrefixLen <= len(msg.Content) {
				stableMarked = true
				if stable := strings.TrimSpace(msg.Content[:msg.StablePrefixLen]); stable != "" {
					systemBlocks = append(systemBlocks, anthropicSystemBlock{Type: "text", Text: stable, CacheControl: anthropicEphemeralCache})
				}
				if rest := strings.TrimSpace(msg.Content[msg.StablePrefixLen:]); rest != "" {
					systemBlocks = append(systemBlocks, anthropicSystemBlock{Type: "text", Text: rest})
				}
				continue
			}
			if trimmed := strings.TrimSpace(msg.Content); trimmed != "" {
				systemBlocks = append(systemBlocks, anthropicSystemBlock{Type: "text", Text: trimmed})
			}

		case "user":
			activeToolUseIDs = map[string]bool{}
			blocks, err := buildAnthropicUserBlocks(msg)
			if err != nil {
				return anthropicRequest{}, err
			}
			if len(blocks) == 0 {
				continue
			}
			rawMessages = appendOrMergeAnthropicMessage(rawMessages, "user", blocks)

		case "assistant":
			blocks, toolIDs, err := buildAnthropicAssistantBlocks(msg, hasTools)
			if err != nil {
				return anthropicRequest{}, err
			}
			activeToolUseIDs = toolIDs
			if len(blocks) == 0 {
				continue
			}
			rawMessages = appendOrMergeAnthropicMessage(rawMessages, "assistant", blocks)

		case "tool":
			if !hasTools {
				// Anthropic rejects tool_result blocks when tools is omitted; degrade
				// gracefully to plain text inside a user message.
				text := fmt.Sprintf("[Tool result: %s]", msg.Content)
				rawMessages = appendOrMergeAnthropicMessage(rawMessages, "user", []anthropicContentBlock{{
					Type: "text",
					Text: text,
				}})
				continue
			}
			if msg.ToolCallID == "" || !activeToolUseIDs[msg.ToolCallID] {
				// Drop orphaned tool_result to avoid HTTP 400 "unexpected tool_use_id".
				continue
			}
			rawMessages = appendOrMergeAnthropicMessage(rawMessages, "user", []anthropicContentBlock{{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   msg.Content,
				IsError:   msg.IsError,
			}})

		default:
			activeToolUseIDs = map[string]bool{}
			if msg.Content != "" {
				rawMessages = appendOrMergeAnthropicMessage(rawMessages, "user", []anthropicContentBlock{{
					Type: "text",
					Text: msg.Content,
				}})
			}
		}
	}

	// Anthropic requires the conversation to begin with a user message.
	for len(rawMessages) > 0 && rawMessages[0].Role != "user" {
		rawMessages = rawMessages[1:]
	}
	if hasTools {
		rawMessages = sanitizeAnthropicToolPairs(rawMessages)
	}
	if len(rawMessages) == 0 {
		return anthropicRequest{}, errors.New("anthropic request requires at least one user message")
	}

	if stableMarked {
		out.System = systemBlocks
	} else if len(systemBlocks) > 0 {
		texts := make([]string, 0, len(systemBlocks))
		for _, block := range systemBlocks {
			texts = append(texts, block.Text)
		}
		out.System = strings.Join(texts, "\n\n")
	}
	out.Messages = rawMessages
	return out, nil
}

// sanitizeAnthropicToolPairs enforces Anthropic's strict bidirectional pairing
// requirement: every tool_use block in an assistant message must be answered by
// a matching tool_result in the immediately following user message, and every
// tool_result in a user message must reference a tool_use in the immediately
// preceding assistant message. Unpaired blocks degrade gracefully to text.
func sanitizeAnthropicToolPairs(messages []anthropicMessage) []anthropicMessage {
	if len(messages) == 0 {
		return messages
	}
	// Pass 1: degrade assistant tool_use blocks that have no matching tool_result
	// in the immediately following user message.
	for i := range messages {
		if messages[i].Role != "assistant" {
			continue
		}
		nextResults := map[string]bool{}
		if i+1 < len(messages) && messages[i+1].Role == "user" {
			for _, b := range messages[i+1].Content {
				if b.Type == "tool_result" && b.ToolUseID != "" {
					nextResults[b.ToolUseID] = true
				}
			}
		}
		for j, b := range messages[i].Content {
			if b.Type == "tool_use" && (b.ID == "" || !nextResults[b.ID]) {
				args := strings.TrimSpace(string(b.Input))
				if args == "" {
					args = "{}"
				}
				messages[i].Content[j] = anthropicContentBlock{
					Type: "text",
					Text: fmt.Sprintf("[Tool call: %s(%s)]", b.Name, args),
				}
			}
		}
	}
	// Pass 2: degrade user tool_result blocks that have no matching tool_use in
	// the immediately preceding assistant message (e.g. after dropping a leading
	// assistant message or interleaving a user message).
	for i := range messages {
		if messages[i].Role != "user" {
			continue
		}
		prevUses := map[string]bool{}
		if i > 0 && messages[i-1].Role == "assistant" {
			for _, b := range messages[i-1].Content {
				if b.Type == "tool_use" && b.ID != "" {
					prevUses[b.ID] = true
				}
			}
		}
		for j, b := range messages[i].Content {
			if b.Type == "tool_result" && (b.ToolUseID == "" || !prevUses[b.ToolUseID]) {
				messages[i].Content[j] = anthropicContentBlock{
					Type: "text",
					Text: fmt.Sprintf("[Tool result: %s]", b.Content),
				}
			}
		}
	}
	return messages
}

func appendOrMergeAnthropicMessage(messages []anthropicMessage, role string, blocks []anthropicContentBlock) []anthropicMessage {
	if len(blocks) == 0 {
		return messages
	}
	if len(messages) > 0 && messages[len(messages)-1].Role == role {
		messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, blocks...)
		return messages
	}
	return append(messages, anthropicMessage{Role: role, Content: blocks})
}

func buildAnthropicUserBlocks(msg ChatMessage) ([]anthropicContentBlock, error) {
	if len(msg.ContentParts) == 0 {
		if msg.Content == "" {
			return nil, nil
		}
		return []anthropicContentBlock{{Type: "text", Text: msg.Content}}, nil
	}
	blocks := make([]anthropicContentBlock, 0, len(msg.ContentParts))
	for _, part := range msg.ContentParts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				blocks = append(blocks, anthropicContentBlock{Type: "text", Text: part.Text})
			}
		case "image_url":
			if part.ImageURL == nil || strings.TrimSpace(part.ImageURL.URL) == "" {
				return nil, errors.New("image_url content part missing url")
			}
			source, err := parseAnthropicImageSource(part.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, anthropicContentBlock{Type: "image", Source: source})
		default:
			if part.Text != "" {
				blocks = append(blocks, anthropicContentBlock{Type: "text", Text: part.Text})
			}
		}
	}
	return blocks, nil
}

func parseAnthropicImageSource(rawURL string) (*anthropicImageSource, error) {
	rawURL = strings.TrimSpace(rawURL)
	if strings.HasPrefix(rawURL, "data:") {
		meta, data, ok := strings.Cut(rawURL, ",")
		if !ok || !strings.Contains(meta, ";base64") {
			return nil, errors.New("invalid base64 image data URL for Anthropic")
		}
		mediaType := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.Split(meta, ";")[0], "data:")))
		if mediaType == "image/jpg" {
			mediaType = "image/jpeg"
		}
		switch mediaType {
		case "image/jpeg", "image/png", "image/gif", "image/webp":
		default:
			return nil, fmt.Errorf("unsupported image media type %q for Anthropic (supported: image/jpeg, image/png, image/gif, image/webp)", mediaType)
		}
		if strings.TrimSpace(data) == "" {
			return nil, errors.New("empty base64 image payload for Anthropic")
		}
		return &anthropicImageSource{
			Type:      "base64",
			MediaType: mediaType,
			Data:      data,
		}, nil
	}
	if strings.HasPrefix(rawURL, "https://") {
		return &anthropicImageSource{Type: "url", URL: rawURL}, nil
	}
	return nil, fmt.Errorf("unsupported image URL scheme for Anthropic")
}

func buildAnthropicAssistantBlocks(msg ChatMessage, hasTools bool) ([]anthropicContentBlock, map[string]bool, error) {
	blocks := make([]anthropicContentBlock, 0, 1+len(msg.ToolCalls))
	toolIDs := make(map[string]bool, len(msg.ToolCalls))
	if msg.Content != "" {
		blocks = append(blocks, anthropicContentBlock{Type: "text", Text: msg.Content})
	}
	for _, tc := range msg.ToolCalls {
		if !hasTools {
			args := strings.TrimSpace(tc.Args)
			if args == "" {
				args = "{}"
			}
			blocks = append(blocks, anthropicContentBlock{
				Type: "text",
				Text: fmt.Sprintf("[Tool call: %s(%s)]", tc.Name, args),
			})
			continue
		}
		inputJSON := normalizeAnthropicToolInput(tc.Args)
		blocks = append(blocks, anthropicContentBlock{
			Type:  "tool_use",
			ID:    tc.ID,
			Name:  tc.Name,
			Input: inputJSON,
		})
		if tc.ID != "" {
			toolIDs[tc.ID] = true
		}
	}
	return blocks, toolIDs, nil
}

// normalizeAnthropicToolInput guarantees a valid JSON object for Anthropic
// tool_use.input. Malformed or truncated JSON arguments (e.g. after a length
// cutoff) degrade gracefully to {} so the turn can continue instead of failing
// the entire conversation with HTTP 400.
func normalizeAnthropicToolInput(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}
