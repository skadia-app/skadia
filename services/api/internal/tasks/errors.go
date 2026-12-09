package tasks

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrorClass maps a service error to an HTTP status.
type ErrorClass int

const (
	ClassInvalid         ErrorClass = iota + 1 // 400
	ClassNotFound                              // 404
	ClassConflict                              // 409
	ClassTooManyRequests                       // 429
	ClassUnprocessable                         // 422
)

// Error is a typed error of the engine's service layer. Code is a stable
// machine-readable reason (e.g. "not_running", "not_cancellable").
type Error struct {
	Class   ErrorClass
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// HTTPStatus returns the HTTP status for the error class.
func (e *Error) HTTPStatus() int {
	switch e.Class {
	case ClassInvalid:
		return http.StatusBadRequest
	case ClassNotFound:
		return http.StatusNotFound
	case ClassConflict:
		return http.StatusConflict
	case ClassTooManyRequests:
		return http.StatusTooManyRequests
	case ClassUnprocessable:
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// AsError returns the typed error inside err, if any.
func AsError(err error) (*Error, bool) { return errors.AsType[*Error](err) }

func invalid(code, format string, args ...any) *Error {
	return &Error{Class: ClassInvalid, Code: code, Message: fmt.Sprintf(format, args...)}
}

func unprocessable(code, format string, args ...any) *Error {
	return &Error{Class: ClassUnprocessable, Code: code, Message: fmt.Sprintf(format, args...)}
}

func notFound(code string) *Error { return &Error{Class: ClassNotFound, Code: code} }

func conflict(code, format string, args ...any) *Error {
	return &Error{Class: ClassConflict, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Error codes of the service layer.
const (
	ErrCodeInvalidTiming   = "invalid_timing"
	ErrCodeInvalidParams   = "invalid_params"
	ErrCodeInvalidRequest  = "invalid_request"
	ErrCodeInvalidSettings = "invalid_settings"
	ErrCodeUnknownTask     = "unknown_task"
	ErrCodeNotFound        = "not_found"
	ErrCodeDisabled        = "disabled"
	ErrCodeTaskDisabled    = "task_disabled" // run-now on a task switched off by the server configuration
	ErrCodeRetired         = "retired"
	ErrCodeBuiltin         = "builtin"
	ErrCodeUserScope       = "user_scope"
	ErrCodeTimingLocked    = "timing_locked"
	ErrCodeRequired        = "required"
	ErrCodeNotRunning      = "not_running"
	ErrCodeNotCancellable  = "not_cancellable"
	ErrCodeTooSoon         = "rate_limited"
	ErrCodeRunNowRefused   = "run_now_refused"
	ErrCodeOncePast        = "run_at_in_past"
	// ErrCodeKindNotOffered refuses a schedule timing kind the task does not
	// offer (Definition.ScheduleKinds); 422.
	ErrCodeKindNotOffered = "schedule_kind_not_offered"
)
