package llmwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	rateLimited    = "rate_limited"
	quotaExhausted = "quota_exhausted"
)

// LimitError represents a cooldown already in force before the POST.
type LimitError struct {
	Code       string
	RetryAfter time.Duration
}

func (e *LimitError) Error() string { return e.Code }

// Limit reports only known limit codes and the supplied retry hint. The
// conservative local cooldown is not a prediction of a provider's reset time.
func Limit(err error) (code string, wait time.Duration) {
	if e, ok := errors.AsType[*LimitError](err); ok {
		code, wait = e.Code, e.RetryAfter
	} else if e, ok := errors.AsType[*UpstreamHTTPError](err); ok {
		code, wait = e.limitCode, e.RetryAfter
		if code == "" {
			detail, _ := providerError([]byte(e.Body))
			code = limitCode(e.Status, detail)
		}
	} else if e, ok := errors.AsType[*UpstreamStreamError](err); ok {
		code, wait = e.limitCode, e.RetryAfter
		if code == "" {
			code = limitCode(e.Status, &ChatError{Code: ErrorCode(e.Code), Type: e.Type})
		}
	}
	if code != rateLimited && code != quotaExhausted {
		return "", 0
	}
	return code, min(max(wait, 0), 24*time.Hour)
}

func limitCode(status int, detail *ChatError) string {
	limited := status == 429
	if detail != nil {
		if detail.outerLimit == quotaExhausted {
			return quotaExhausted
		}
		limited = limited || detail.outerLimit == rateLimited
		for _, raw := range []string{string(detail.Code), string(detail.Status), detail.Type} {
			key := strings.ToLower(strings.TrimSpace(raw))
			key = strings.ReplaceAll(key, "-", "_")
			switch key {
			case "insufficient_quota", "quota_exhausted", "quota_exceeded", "billing_hard_limit_reached":
				return quotaExhausted
			case "429", "429.0", "rate_limit", "rate_limited", "rate_limit_error", "rate_limit_exceeded", "rate_limit_reached",
				"ratelimit", "ratelimited", "ratelimiterror", "ratelimitexceeded", "too_many_requests", "resource_exhausted":
				limited = true
			}
		}
	}
	if limited {
		return rateLimited
	}
	return ""
}

// Decode the error independently, before attempting to interpret any success
// fields. Some endpoints return a JSON error in place of event-stream data.
func providerError(raw []byte) (*ChatError, error) {
	var envelope struct {
		Error  json.RawMessage `json:"error"`
		Type   string          `json:"type"`
		Code   ErrorCode       `json:"code"`
		Status ErrorCode       `json:"status"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	outer := ChatError{Code: envelope.Code, Type: envelope.Type, Status: envelope.Status}
	outerLimit := limitCode(0, &outer)
	if len(envelope.Error) == 0 || bytes.Equal(envelope.Error, []byte("null")) {
		if outer.Type != "error" && outerLimit == "" &&
			streamErrorStatus(string(outer.Code), outer.Type) == 0 && streamErrorStatus(string(outer.Status), "") == 0 {
			return nil, nil
		}
		envelope.Error = raw
	}
	var detail ChatError
	if envelope.Error[0] == '"' {
		if err := json.Unmarshal(envelope.Error, &detail.Message); err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(envelope.Error, &detail); err != nil {
		return nil, err
	}
	// A nested code may obscure a different limit on the envelope.
	// Keep both signals so that either can establish quota exhaustion.
	detail.outerLimit = outerLimit
	if detail.Code == "" {
		detail.Code = envelope.Code
	}
	if detail.Status == "" {
		detail.Status = envelope.Status
	}
	if detail.Type == "" && envelope.Type != "error" {
		detail.Type = envelope.Type
	}
	return &detail, nil
}
