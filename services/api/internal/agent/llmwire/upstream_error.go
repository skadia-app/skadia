package llmwire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// maxUpstreamErrorBodyRunes bounds the provider text kept in an upstream
// error. The text is meant for logs only and never reaches the browser.
const maxUpstreamErrorBodyRunes = 512

// UpstreamHTTPError is a non-success HTTP response of the model endpoint.
type UpstreamHTTPError struct {
	limitCode string
	// Status is the HTTP status code of the response.
	Status int
	// RetryAfter is the delay the Retry-After header asked for (seconds or
	// HTTP date); 0 when the header is absent, unparseable or in the past.
	RetryAfter time.Duration
	// Endpoint names the called API in the error text.
	Endpoint string
	// Body is the start of the response body, for logs only.
	Body string
}

func (e *UpstreamHTTPError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d: %s", e.Endpoint, e.Status, e.Body)
}

func newUpstreamHTTPError(endpoint string, status int, retryAfter time.Duration, body []byte) *UpstreamHTTPError {
	providerErr, _ := providerError(body)
	return &UpstreamHTTPError{
		limitCode:  limitCode(status, providerErr),
		Status:     status,
		RetryAfter: retryAfter,
		Endpoint:   endpoint,
		Body:       truncateUpstreamText(strings.TrimSpace(string(body))),
	}
}

// UpstreamStreamError is an error object the provider sent inside a stream
// after the HTTP response had already started successfully.
type UpstreamStreamError struct {
	limitCode  string
	RetryAfter time.Duration
	// Status is the HTTP status the error's code or type stands for; 0 when
	// it names none.
	Status int
	Code   string
	Type   string
	// Message is the provider's text, for logs only.
	Message string
	// Endpoint names the called API in the error text.
	Endpoint string
}

func (e *UpstreamStreamError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = "provider stream error"
	}
	switch {
	case e.Code != "" && e.Type != "":
		return fmt.Sprintf("%s stream error: %s (type=%s code=%s)", e.Endpoint, msg, e.Type, e.Code)
	case e.Code != "":
		return fmt.Sprintf("%s stream error: %s (code=%s)", e.Endpoint, msg, e.Code)
	case e.Type != "":
		return fmt.Sprintf("%s stream error: %s (type=%s)", e.Endpoint, msg, e.Type)
	default:
		return fmt.Sprintf("%s stream error: %s", e.Endpoint, msg)
	}
}

// NewUpstreamStreamError turns a stream error object into an
// *UpstreamStreamError; endpoint names the API in the error text.
func NewUpstreamStreamError(endpoint string, chatErr *ChatError) error {
	if chatErr == nil {
		return nil
	}
	code := strings.TrimSpace(string(chatErr.Code))
	typ := strings.TrimSpace(chatErr.Type)
	status := streamErrorStatus(code, typ)
	if status == 0 {
		status = streamErrorStatus(string(chatErr.Status), "")
	}
	return &UpstreamStreamError{
		limitCode: limitCode(0, chatErr),
		Status:    status,
		Code:      code,
		Type:      typ,
		Message:   truncateUpstreamText(strings.TrimSpace(chatErr.Message)),
		Endpoint:  endpoint,
	}
}

// streamErrorStatusByName maps error types and codes of stream error objects
// to the HTTP status they stand for.
var streamErrorStatusByName = map[string]int{
	"rate_limit":            429,
	"rate_limit_error":      429,
	"rate_limit_exceeded":   429,
	"overloaded_error":      529,
	"authentication_error":  401,
	"invalid_api_key":       401,
	"permission_error":      403,
	"invalid_request_error": 400,
	"not_found_error":       404,
	"request_too_large":     413,
	"api_error":             500,
	"server_error":          500,
}

// streamErrorStatus returns the HTTP status of a stream error object: a code
// that is itself an HTTP error status wins, then a known code or type.
func streamErrorStatus(code, typ string) int {
	if n, err := strconv.Atoi(code); err == nil && n >= 400 && n <= 599 {
		return n
	}
	if status, ok := streamErrorStatusByName[strings.ToLower(code)]; ok {
		return status
	}
	if status, ok := streamErrorStatusByName[strings.ToLower(typ)]; ok {
		return status
	}
	return 0
}

// ErrorCode is the code of a provider error object. Providers send it as a
// string or as a number; both are kept as their decimal or string text.
type ErrorCode string

func (c *ErrorCode) UnmarshalJSON(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		*c = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		*c = ErrorCode(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("error code is neither string nor number: %w", err)
	}
	*c = ErrorCode(n.String())
	return nil
}

func truncateUpstreamText(value string) string {
	if utf8.RuneCountInString(value) <= maxUpstreamErrorBodyRunes {
		return value
	}
	count := 0
	for idx := range value {
		if count == maxUpstreamErrorBodyRunes {
			return value[:idx] + "..."
		}
		count++
	}
	return value
}
