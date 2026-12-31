package llmwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// Policy binds one resolved backend/model to its shared capability and quota
// state. All hooks are optional. A new attempt budget is created per call.
type Policy struct {
	Evaluation      bool
	ReasoningEffort string
	Load            func(context.Context, []string) []Rule
	Learn           func(context.Context, []Rule)
	Before          func(context.Context) error
	Block           func(context.Context, string, time.Duration)
	OnFallback      func()
}

type inference struct {
	ctx           context.Context
	policy        Policy
	cfg           retryConfig
	client        *http.Client
	url, endpoint string
	headers       func(*http.Request, bool)
	body          requestBody
	native        bool

	attempts, corrections, transients int
	retriedLimit                      bool
	mapped                            *Rule
	pending                           []Rule
}

func (c *inference) canRetry() bool {
	maxRetries := min(3, c.cfg.MaxRetries)
	if c.policy.Evaluation {
		maxRetries = min(2, maxRetries)
	}
	return c.ctx.Err() == nil && c.attempts <= maxRetries
}

func (c *inference) retryTransient(header string) bool {
	if !c.canRetry() || c.policy.Evaluation && c.transients > 0 {
		return false
	}
	c.transients++
	delay, ok := c.cfg.computeDelay(c.transients, header)
	return ok && waitRetry(c.ctx, delay)
}

func (c *inference) recordLimit(code string, wait time.Duration) {
	if code != "" && c.policy.Block != nil {
		cooldown := wait
		if cooldown <= 0 {
			cooldown = time.Minute
			if code == quotaExhausted {
				cooldown = 15 * time.Minute
			}
		}
		c.policy.Block(c.ctx, code, cooldown)
	}
}

func (c *inference) apply(rule Rule) bool {
	if !c.body.apply(rule) {
		return false
	}
	if rule.Name == "reasoning_effort" && c.policy.OnFallback != nil {
		c.policy.OnFallback()
	}
	return true
}

func (c *inference) correct(raw []byte) bool {
	if !c.canRetry() || c.corrections >= 2 {
		return false
	}
	changed := false
	for _, rule := range rejectedOptions(raw, c.body, c.mapped) {
		if c.apply(rule) {
			changed = true
			c.pending = append(c.pending, rule)
		}
	}
	if changed {
		c.corrections++
	}
	return changed
}

func (c *inference) confirm() {
	if c.ctx.Err() == nil && c.policy.Learn != nil && len(c.pending) > 0 {
		c.policy.Learn(c.ctx, c.pending)
	}
}

func (c *inference) retryHTTP(resp *http.Response) (bool, error) {
	status := resp.StatusCode
	header := resp.Header.Get("Retry-After")
	hint, _ := outbound.RetryAfter(header, time.Now())
	received := time.Now()
	if status == http.StatusTooManyRequests {
		// The body may stall or never arrive. Protect other callers now.
		c.recordLimit(rateLimited, hint)
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	err := newUpstreamHTTPError(c.endpoint, status, hint, raw)
	code, wait := Limit(err)
	if status != http.StatusTooManyRequests {
		c.recordLimit(code, wait)
	} else if code == quotaExhausted {
		// Upgrade the classification without restarting a supplied delay.
		if hint == 0 {
			c.recordLimit(code, 0)
		} else if remaining := hint - time.Since(received); remaining > 0 {
			c.recordLimit(code, remaining)
		}
	}
	switch {
	case !c.canRetry() || readErr != nil:
		return false, err
	case code != "":
		if c.policy.Evaluation || c.retriedLimit || code != rateLimited || wait <= 0 || wait > min(defaultMaxRetryAfter, c.cfg.MaxRetryAfter) {
			return false, err
		}
		c.retriedLimit = true
		if status == http.StatusTooManyRequests {
			wait -= time.Since(received)
		}
		return waitRetry(c.ctx, wait), err
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return c.correct(raw), err
	case isRetryableHTTPStatus(status):
		return c.retryTransient(header), err
	default:
		return false, err
	}
}

// open owns every POST attempt, including retries of zero-byte streams.
// Request changes survive a transient failure but never escape this call.
func (c *inference) open(stream bool) (*http.Response, error) {
	if c.attempts == 0 && c.policy.Load != nil && c.ctx.Err() == nil {
		var values []string
		for _, name := range []string{"temperature", "top_p", "presence_penalty", "reasoning_effort"} {
			if v := c.body.value(name); v != "" {
				values = append(values, v)
			}
		}
		for _, rule := range c.policy.Load(c.ctx, values) {
			if rule.Remove || !c.apply(rule) {
				continue
			}
			if rule.Name == "max_tokens" {
				c.mapped = &rule
			}
		}
	}
	for {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(c.body)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.url, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		c.headers(req, stream)
		if c.policy.Before != nil {
			if err := c.policy.Before(c.ctx); err != nil {
				return nil, err
			}
		}
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		c.attempts++
		resp, err := c.client.Do(req)
		if err != nil {
			if isRetryableTransportError(c.ctx, err) && c.retryTransient("") {
				continue
			}
		} else if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		} else {
			var retry bool
			retry, err = c.retryHTTP(resp)
			if retry {
				continue
			}
		}
		if c.ctx.Err() != nil {
			return nil, c.ctx.Err()
		}
		return nil, err
	}
}

func (c *inference) providerFailure(detail *ChatError, header string) error {
	err := NewUpstreamStreamError(c.endpoint, detail)
	if e, ok := errors.AsType[*UpstreamStreamError](err); ok {
		e.RetryAfter, _ = outbound.RetryAfter(header, time.Now())
	}
	c.recordLimit(Limit(err))
	return err
}

func (c *inference) complete(decode func([]byte) (ChatResponse, error)) (ChatResponse, error) {
	resp, err := c.open(false)
	if err != nil {
		return ChatResponse{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxChatCompletionBodyBytes+1))
	resp.Body.Close()
	if err != nil {
		return ChatResponse{}, err
	}
	if len(raw) > maxChatCompletionBodyBytes {
		return ChatResponse{}, &InterruptedError{Code: "response_too_large"}
	}
	detail, err := providerError(raw)
	if err != nil || !utf8.Valid(raw) {
		return ChatResponse{}, &InterruptedError{Code: "invalid_response"}
	}
	if detail != nil {
		return ChatResponse{}, c.providerFailure(detail, resp.Header.Get("Retry-After"))
	}
	out, err := decode(raw)
	if err != nil {
		return ChatResponse{}, err
	}
	if err := c.ctx.Err(); err != nil {
		return ChatResponse{}, err
	}
	if out.Content != "" && (out.FinishReason == "stop" || out.FinishReason == "") {
		c.confirm()
	}
	return out, nil
}
