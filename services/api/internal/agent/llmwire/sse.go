package llmwire

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type SSEStream struct {
	frames  frameReader
	current ChatStreamEvent
	err     error
	done    bool
}

func NewSSEStream(r io.Reader) *SSEStream {
	return &SSEStream{frames: frameReader{reader: bufio.NewReader(r)}}
}

func (s *SSEStream) Next() bool {
	if s == nil || s.done || s.err != nil {
		return false
	}

	name, data, err := s.frames.next()
	if err != nil {
		if err != io.EOF {
			s.err = err
		}
		return false
	}
	if name == "error" {
		detail, err := providerError(data)
		if err != nil {
			s.err = fmt.Errorf("parse chat stream event: %w", err)
			return false
		}
		if detail == nil {
			detail = new(ChatError)
			if err := json.Unmarshal(data, detail); err != nil {
				s.err = err
				return false
			}
		}
		s.current = ChatStreamEvent{Error: detail}
		return true
	}
	return s.parseEvent(data)
}

func (s *SSEStream) Current() ChatStreamEvent {
	if s == nil {
		return ChatStreamEvent{}
	}
	return s.current
}

func (s *SSEStream) Err() error {
	if s == nil {
		return nil
	}
	return s.err
}

func (s *SSEStream) parseEvent(data []byte) bool {
	if strings.TrimSpace(string(data)) == "[DONE]" {
		s.done = true
		return false
	}
	event, err := parseChatStreamEvent(data)
	if err != nil {
		s.err = err
		return false
	}
	s.current = event
	return true
}

func parseChatStreamEvent(raw []byte) (ChatStreamEvent, error) {
	detail, err := providerError(raw)
	if err != nil {
		return ChatStreamEvent{}, fmt.Errorf("parse chat stream event: %w", err)
	}
	if detail != nil {
		return ChatStreamEvent{Error: detail}, nil
	}
	var chunk chatCompletionChunk
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return ChatStreamEvent{}, fmt.Errorf("parse chat stream event: %w", err)
	}
	if len(chunk.Choices) > 1 || len(chunk.Choices) == 1 && chunk.Choices[0].Index != 0 {
		return ChatStreamEvent{}, fmt.Errorf("parse chat stream event: unexpected choice")
	}
	if chunk.Choices == nil && chunk.Usage == nil {
		return ChatStreamEvent{}, fmt.Errorf("parse chat stream event: missing choices or usage")
	}

	event := ChatStreamEvent{Usage: chunk.Usage}
	if len(chunk.Choices) == 0 {
		return event, nil
	}
	choice := chunk.Choices[0]
	if choice.Message != nil {
		return ChatStreamEvent{}, fmt.Errorf("parse chat stream event: non-streaming message in choice")
	}
	event.Delta, err = extractJSONContentText(choice.Delta.Content)
	if err != nil {
		return ChatStreamEvent{}, err
	}
	if choice.Delta.ReasoningContent != "" {
		event.ReasoningDelta = choice.Delta.ReasoningContent
		event.ReasoningField = "reasoning_content"
	} else if choice.Delta.Reasoning != "" {
		event.ReasoningDelta = choice.Delta.Reasoning
		event.ReasoningField = "reasoning"
	}
	if len(choice.Delta.ReasoningDetails) > 0 && string(choice.Delta.ReasoningDetails) != "null" {
		event.ReasoningDetails = append(json.RawMessage(nil), choice.Delta.ReasoningDetails...)
	}
	event.FinishReason = choice.FinishReason
	for _, tc := range choice.Delta.ToolCalls {
		var extra json.RawMessage
		if len(tc.ExtraContent) > 0 && string(tc.ExtraContent) != "null" {
			extra = append(json.RawMessage(nil), tc.ExtraContent...)
		}
		event.ToolCalls = append(event.ToolCalls, ToolCallDelta{
			Index:        tc.Index,
			ID:           tc.ID,
			Name:         tc.Function.Name,
			Args:         tc.Function.Arguments,
			ExtraContent: extra,
		})
	}
	return event, nil
}

type chatCompletionChunk struct {
	Choices []struct {
		Index   int       `json:"index"`
		Message *struct{} `json:"message"`
		Delta   struct {
			Content          json.RawMessage `json:"content"`
			ReasoningContent string          `json:"reasoning_content"`
			Reasoning        string          `json:"reasoning"`
			ReasoningDetails json.RawMessage `json:"reasoning_details"`
			ToolCalls        []struct {
				Index        int64           `json:"index"`
				ID           string          `json:"id"`
				ExtraContent json.RawMessage `json:"extra_content"`
				Function     struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *ChatUsage `json:"usage"`
}
