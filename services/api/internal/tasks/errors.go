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
// machine-readable reason (e.g. "not_running", "not_cancellable"); Details
// carries the values a client needs to explain it (e.g. {"limit": 10} for
// schedule_limit), nil when there are none.
type Error struct {
	Class   ErrorClass
	Code    string
	Message string
	Details map[string]any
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
	// ErrCodeScheduleLimit refuses a user schedule beyond the per-user limit;
	// 409 with details {"limit"}.
	ErrCodeScheduleLimit = "schedule_limit"
	// ErrCodeEventScheduleExists refuses a second event schedule of one
	// user, task and event key; 409.
	ErrCodeEventScheduleExists = "event_schedule_exists"
	// ErrCodeIntervalBelowMinimum refuses a user schedule that would run
	// more often than the task's MinInterval; 422 with details
	// {"min_interval_s"}.
	ErrCodeIntervalBelowMinimum = "interval_below_minimum"
	// ErrCodeOnceTooClose refuses a user once schedule within MinInterval/4
	// of the user's last run of the task or of another pending once schedule
	// of it; 422 with details {"min_gap_s", "conflict": "last_run" |
	// "pending_once"}.
	ErrCodeOnceTooClose = "once_too_close"
	// ErrCodeRunNowNotOffered refuses run-now on an event schedule: it runs
	// when its event arrives, a full run is a direct start; 409. A rule
	// request (RuleRunNow) also gets it for a once schedule.
	ErrCodeRunNowNotOffered = "run_now_not_offered"
	// ErrCodeRuleMarker answers RuleRunNow when a rule already requested a
	// run of the schedule within the hour; nothing was requested and callers
	// skip it silently; 429.
	ErrCodeRuleMarker = "rule_marker"
)
