package llmwire

import (
	"errors"
	"io"
	"net"
	"strings"
)

// InterruptedError carries a closed, provider-independent evaluation code.
type InterruptedError struct {
	Code string
}

func (e *InterruptedError) Error() string { return e.Code }

type eventStream interface {
	ChatStream
	// End reports a protocol marker, an incomplete tool block and whether
	// EOF was seen before even one byte (including comments).
	end() (marker, incomplete, empty bool)
}

func (s *SSEStream) end() (bool, bool, bool) {
	return s.done, false, s.frames.total == 0 && s.err == nil
}

func (s *AnthropicSSEStream) end() (bool, bool, bool) {
	return s.sawMessageStop, len(s.blockToToolIndex) > 0, s.frames.total == 0 && s.err == errMissingMessageStop
}

type providerStream struct {
	call     *inference
	body     io.Closer
	parser   eventStream
	header   string
	current  ChatStreamEvent
	err      error
	closed   bool
	evidence streamEvidence
}

func (s *providerStream) Current() ChatStreamEvent { return s.current }

func (s *providerStream) Err() error {
	if s.err != nil {
		return s.err
	}
	return s.call.ctx.Err()
}

func (s *providerStream) Close() error {
	s.closed = true
	return s.closeBody()
}

func (s *providerStream) closeBody() error {
	if s.body != nil {
		body := s.body
		s.body = nil
		return body.Close()
	}
	return nil
}

func (s *providerStream) open() error {
	resp, err := s.call.open(true)
	if err != nil {
		return err
	}
	s.header = resp.Header.Get("Retry-After")
	s.body = resp.Body
	if s.call.native {
		parser := NewAnthropicSSEStream(resp.Body)
		parser.frames.evaluation = s.call.policy.Evaluation
		s.parser = parser
	} else {
		parser := NewSSEStream(resp.Body)
		parser.frames.evaluation = s.call.policy.Evaluation
		s.parser = parser
	}
	return nil
}

func (s *providerStream) Next() bool {
	if s.closed || s.err != nil {
		return false
	}
	for {
		if s.parser == nil {
			if s.err = s.open(); s.err != nil {
				return false
			}
		}
		if s.parser.Next() {
			event := s.parser.Current()
			if event.Error != nil {
				s.err = s.call.providerFailure(event.Error, s.header)
				s.Close()
				return false
			}
			if s.call.policy.Evaluation || len(s.call.pending) > 0 {
				s.err = s.evidence.observe(event, s.call.policy.Evaluation)
			} else {
				s.evidence.seen = true
			}
			if s.err != nil {
				s.Close()
				return false
			}
			if s.call.policy.Evaluation {
				event.ReasoningDelta = ""
				event.ReasoningDetails = nil
			}
			s.current = event
			return true
		}

		marker, incomplete, empty := s.parser.end()
		// The stream is fully read; a failing Close has no effect on the result.
		_ = s.closeBody()
		if empty && s.call.retryTransient("") {
			s.parser = nil
			continue
		}
		s.closed = true
		s.err = s.finish(marker, incomplete)
		return false
	}
}

func (s *providerStream) finish(marker, incomplete bool) error {
	if err := s.call.ctx.Err(); err != nil {
		return err
	}
	if err := s.parser.Err(); err != nil {
		if !s.call.policy.Evaluation {
			return err
		}
		if _, ok := errors.AsType[*InterruptedError](err); ok {
			return err
		}
		if n, ok := errors.AsType[net.Error](err); ok && n.Timeout() {
			return err
		}
		return &InterruptedError{Code: "invalid_response"}
	}
	code := s.evidence.interruption(marker, incomplete)
	if code == "" && s.evidence.useful() {
		s.call.confirm()
	}
	if code != "" && s.call.policy.Evaluation {
		return &InterruptedError{Code: code}
	}
	if !s.evidence.seen {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// Observe the original finish evidence before downstream tool normalization.
// This is shared by evaluation and the decision to persist new rules.
type streamEvidence struct {
	seen, visible, reasoning, conflict bool
	finish                             string
	output                             int
	tools                              *ToolCallAccumulator
}

func (e *streamEvidence) observe(event ChatStreamEvent, evaluation bool) error {
	e.seen = true
	reasoning := event.redactedThinking || event.ReasoningDelta != "" || len(event.ReasoningDetails) > 0 && string(event.ReasoningDetails) != "[]"
	if e.finish != "" && (event.FinishReason != "" && e.finish != event.FinishReason || event.Delta != "" || reasoning || len(event.ToolCalls) > 0) {
		e.conflict = true
	}
	if event.FinishReason != "" {
		e.finish = event.FinishReason
	}
	e.visible = e.visible || strings.TrimSpace(event.Delta) != ""
	e.reasoning = e.reasoning || reasoning
	e.output += len(event.Delta)
	for _, tc := range event.ToolCalls {
		e.output += len(tc.ID) + len(tc.Name) + len(tc.Args) + len(tc.ExtraContent)
	}
	if evaluation && e.output > maxEvaluationOutput {
		return &InterruptedError{Code: "response_too_large"}
	}
	for _, tc := range event.ToolCalls {
		if e.tools == nil {
			e.tools = NewToolCallAccumulator(32)
		}
		// The caller assembles the actual arguments. Keep a single nonempty
		// fragment for each field, using the same index and ID resolution for split calls.
		slot, err := e.tools.resolveSlot(tc)
		if err != nil || tc.Index < 0 {
			e.conflict = true
			continue
		}
		if strings.TrimSpace(tc.Name) != "" {
			slot.Name = tc.Name
		}
		if strings.TrimSpace(tc.Args) != "" {
			slot.Args = tc.Args
		}
		if evaluation && tc.Index > 32 {
			e.conflict = true
		}
	}
	return nil
}

func (e *streamEvidence) useful() bool {
	return e.visible || e.reasoning || e.tools != nil
}

func (e *streamEvidence) interruption(marker, incomplete bool) string {
	if e.conflict {
		return "invalid_response"
	}
	thinkingOnly := e.reasoning && !e.visible && e.tools == nil
	switch e.finish {
	case "length":
		if thinkingOnly {
			return "reasoning_limit"
		}
		return "token_limit"
	case "content_filter":
		return "filtered"
	case "tool_calls":
		if e.tools == nil {
			return "invalid_response"
		}
	case "stop":
	case "":
		if !marker || !e.useful() {
			return "invalid_response"
		}
	default:
		return "invalid_response"
	}
	if thinkingOnly {
		return "reasoning_no_output"
	}
	if incomplete {
		return "invalid_response"
	}
	if e.tools != nil {
		for _, tool := range e.tools.Finalize() {
			if strings.TrimSpace(tool.Name) == "" || strings.TrimSpace(tool.Args) == "" {
				return "invalid_response"
			}
		}
	}
	return ""
}
