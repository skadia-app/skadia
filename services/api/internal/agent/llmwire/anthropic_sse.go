package llmwire

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// AnthropicSSEStream parses Server-Sent Events from Anthropic's Messages API
// (POST /v1/messages with stream:true) into Skadia's canonical ChatStreamEvent
// sequence.
type AnthropicSSEStream struct {
	reader         *bufio.Reader
	current        ChatStreamEvent
	err            error
	done           bool
	sawMessageStop bool
	// Input token counts by kind: uncached input, cache reads, cache writes.
	// Their sum is the prompt size.
	inputTokens         int
	cacheReadTokens     int
	cacheCreationTokens int
	nextToolIndex       int64
	blockToToolIndex    map[int]int64
	blockHasArgs        map[int]bool
}

func NewAnthropicSSEStream(r io.Reader) *AnthropicSSEStream {
	return &AnthropicSSEStream{
		reader:           bufio.NewReader(r),
		blockToToolIndex: make(map[int]int64),
		blockHasArgs:     make(map[int]bool),
	}
}

func (s *AnthropicSSEStream) Next() bool {
	if s == nil || s.done || s.err != nil {
		return false
	}

	for {
		eventName, data, ok := s.readFrame()
		if !ok {
			if s.err == nil && !s.sawMessageStop {
				s.err = fmt.Errorf("anthropic stream ended unexpectedly before message_stop")
			}
			return false
		}
		ev, emit, stop := s.handleFrame(eventName, data)
		if s.err != nil {
			return false
		}
		if emit {
			s.current = ev
			return true
		}
		if stop {
			return false
		}
	}
}

func (s *AnthropicSSEStream) Current() ChatStreamEvent {
	if s == nil {
		return ChatStreamEvent{}
	}
	return s.current
}

func (s *AnthropicSSEStream) Err() error {
	if s == nil {
		return nil
	}
	return s.err
}

func (s *AnthropicSSEStream) readFrame() (string, string, bool) {
	var eventName string
	var data []string
	for {
		line, readErr := s.reader.ReadString('\n')
		if readErr != nil && len(line) == 0 {
			if readErr != io.EOF {
				s.err = readErr
			}
			if len(data) > 0 {
				return eventName, strings.Join(data, "\n"), true
			}
			return "", "", false
		}

		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if len(data) == 0 {
				eventName = ""
				if readErr == io.EOF {
					return "", "", false
				}
				continue
			}
			return eventName, strings.Join(data, "\n"), true
		}
		if strings.HasPrefix(line, ":") {
			if readErr == io.EOF && len(data) == 0 {
				return "", "", false
			}
			continue
		}
		if value, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(value)
		} else if value, ok := strings.CutPrefix(line, "data:"); ok {
			value = strings.TrimPrefix(value, " ")
			data = append(data, value)
		}

		if readErr == io.EOF {
			if len(data) == 0 {
				return "", "", false
			}
			return eventName, strings.Join(data, "\n"), true
		}
	}
}

func (s *AnthropicSSEStream) handleFrame(eventName, rawData string) (ChatStreamEvent, bool, bool) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(rawData), &envelope); err != nil {
		s.err = fmt.Errorf("parse anthropic stream event: %w", err)
		return ChatStreamEvent{}, false, true
	}
	eventType := envelope.Type
	if eventType == "" {
		eventType = eventName
	}

	switch eventType {
	case "ping":
		return ChatStreamEvent{}, false, false

	case "message_start":
		var payload struct {
			Message struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic message_start: %w", err)
			return ChatStreamEvent{}, false, true
		}
		s.inputTokens = payload.Message.Usage.InputTokens
		s.cacheReadTokens = payload.Message.Usage.CacheReadInputTokens
		s.cacheCreationTokens = payload.Message.Usage.CacheCreationInputTokens
		return ChatStreamEvent{}, false, false

	case "content_block_start":
		var payload struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type     string          `json:"type"`
				Text     string          `json:"text"`
				Thinking string          `json:"thinking"`
				ID       string          `json:"id"`
				Name     string          `json:"name"`
				Input    json.RawMessage `json:"input"`
			} `json:"content_block"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic content_block_start: %w", err)
			return ChatStreamEvent{}, false, true
		}
		switch payload.ContentBlock.Type {
		case "text":
			if payload.ContentBlock.Text != "" {
				return ChatStreamEvent{Delta: payload.ContentBlock.Text}, true, false
			}
			return ChatStreamEvent{}, false, false
		case "thinking":
			if payload.ContentBlock.Thinking != "" {
				return ChatStreamEvent{ReasoningDelta: payload.ContentBlock.Thinking}, true, false
			}
			return ChatStreamEvent{}, false, false
		case "tool_use":
			toolIdx := s.nextToolIndex
			s.nextToolIndex++
			s.blockToToolIndex[payload.Index] = toolIdx
			initialArgs := ""
			trimmedInput := strings.TrimSpace(string(payload.ContentBlock.Input))
			if trimmedInput != "" && trimmedInput != "null" && trimmedInput != "{}" {
				initialArgs = trimmedInput
				s.blockHasArgs[payload.Index] = true
			} else {
				s.blockHasArgs[payload.Index] = false
			}
			return ChatStreamEvent{
				ToolCalls: []ToolCallDelta{{
					Index: toolIdx,
					ID:    payload.ContentBlock.ID,
					Name:  payload.ContentBlock.Name,
					Args:  initialArgs,
				}},
			}, true, false
		default:
			// Ignore unknown block types (e.g. redacted_thinking, server_tool_use).
			return ChatStreamEvent{}, false, false
		}

	case "content_block_delta":
		var payload struct {
			Index int `json:"index"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic content_block_delta: %w", err)
			return ChatStreamEvent{}, false, true
		}
		switch payload.Delta.Type {
		case "text_delta":
			if payload.Delta.Text == "" {
				return ChatStreamEvent{}, false, false
			}
			return ChatStreamEvent{Delta: payload.Delta.Text}, true, false
		case "thinking_delta":
			if payload.Delta.Thinking == "" {
				return ChatStreamEvent{}, false, false
			}
			return ChatStreamEvent{ReasoningDelta: payload.Delta.Thinking}, true, false
		case "input_json_delta":
			toolIdx, ok := s.blockToToolIndex[payload.Index]
			if !ok || payload.Delta.PartialJSON == "" {
				return ChatStreamEvent{}, false, false
			}
			s.blockHasArgs[payload.Index] = true
			return ChatStreamEvent{
				ToolCalls: []ToolCallDelta{{
					Index: toolIdx,
					Args:  payload.Delta.PartialJSON,
				}},
			}, true, false
		default:
			// Ignore signature_delta and unknown future delta types.
			return ChatStreamEvent{}, false, false
		}

	case "content_block_stop":
		var payload struct {
			Index int `json:"index"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic content_block_stop: %w", err)
			return ChatStreamEvent{}, false, true
		}
		toolIdx, isTool := s.blockToToolIndex[payload.Index]
		hasArgs := s.blockHasArgs[payload.Index]
		delete(s.blockToToolIndex, payload.Index)
		delete(s.blockHasArgs, payload.Index)
		if isTool && !hasArgs {
			// Zero-parameter tools emit empty partial_json; normalize to "{}" so
			// downstream schema validators and tool executors always see valid JSON.
			return ChatStreamEvent{
				ToolCalls: []ToolCallDelta{{
					Index: toolIdx,
					Args:  "{}",
				}},
			}, true, false
		}
		return ChatStreamEvent{}, false, false

	case "message_delta":
		var payload struct {
			Delta struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			// Counts in message_delta are cumulative; input counts are only
			// present in some responses and then replace the message_start
			// values.
			Usage *struct {
				OutputTokens             int  `json:"output_tokens"`
				InputTokens              *int `json:"input_tokens"`
				CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic message_delta: %w", err)
			return ChatStreamEvent{}, false, true
		}
		ev := ChatStreamEvent{
			FinishReason: mapAnthropicStopReason(payload.Delta.StopReason),
		}
		if payload.Usage != nil {
			if payload.Usage.InputTokens != nil {
				s.inputTokens = *payload.Usage.InputTokens
			}
			if payload.Usage.CacheReadInputTokens != nil {
				s.cacheReadTokens = *payload.Usage.CacheReadInputTokens
			}
			if payload.Usage.CacheCreationInputTokens != nil {
				s.cacheCreationTokens = *payload.Usage.CacheCreationInputTokens
			}
			prompt := s.inputTokens + s.cacheReadTokens + s.cacheCreationTokens
			ev.Usage = &ChatUsage{
				PromptTokens:       prompt,
				CompletionTokens:   payload.Usage.OutputTokens,
				TotalTokens:        prompt + payload.Usage.OutputTokens,
				CachedPromptTokens: s.cacheReadTokens,
			}
		}
		if ev.FinishReason == "" && ev.Usage == nil {
			return ChatStreamEvent{}, false, false
		}
		return ev, true, false

	case "message_stop":
		s.sawMessageStop = true
		s.done = true
		return ChatStreamEvent{}, false, true

	case "error":
		var payload struct {
			Error *ChatError `json:"error"`
		}
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			s.err = fmt.Errorf("parse anthropic error event: %w", err)
			return ChatStreamEvent{}, false, true
		}
		if payload.Error == nil {
			payload.Error = &ChatError{Message: "anthropic stream error"}
		}
		s.sawMessageStop = true
		return ChatStreamEvent{Error: payload.Error}, true, true

	default:
		return ChatStreamEvent{}, false, false
	}
}

func mapAnthropicStopReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case "end_turn", "stop_sequence":
		return "stop"
	case "tool_use":
		return "tool_calls"
	case "max_tokens":
		return "length"
	case "refusal":
		return "content_filter"
	default:
		return strings.TrimSpace(reason)
	}
}
