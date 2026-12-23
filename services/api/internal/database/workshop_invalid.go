package database

import (
	"fmt"
)

// Conditions a workshop request can violate. They are part of the API: the
// client explains each of them and offers the matching next step.
const (
	WorkshopInvalidRequest   = "request"          // IDs, revision or form of the request
	WorkshopInvalidTooMany   = "too_many_changes" // more than MaxWorkshopChanges
	WorkshopInvalidQuery     = "query"            // selection of a view, including its dates
	WorkshopInvalidTime      = "time"             // no time, a future time or changes out of order
	WorkshopInvalidInactive  = "not_active"       // the account does not use the workshop yet
	WorkshopInvalidData      = "data"             // content that does not fit the kind of change
	WorkshopInvalidIdentity  = "identity"         // fields of gear or a part
	WorkshopInvalidDecision  = "decision"         // an answer to a question the preview does not ask
	WorkshopInvalidDecided   = "already_decided"  // the proposal is no longer open
	WorkshopInvalidActivity  = "activity_time"    // the chosen activity starts or ends at another time
	WorkshopInvalidHistory   = "history"          // contradicts the recorded history
	WorkshopInvalidUnsettled = "unsettled"        // a commit while the preview has blocking issues
)

// WorkshopInvalidError is an ErrWorkshopInvalid that names the violated
// condition and, for WorkshopInvalidUnsettled, the issues to settle.
type WorkshopInvalidError struct {
	Condition string
	Issues    []WorkshopIssue
	// Details name what a WorkshopInvalidHistory contradicts: partId or
	// gearId, and operationId, kind and at of the recorded entry. names maps
	// the item's ID to its name, like the names of a preview.
	Details map[string]any
	cause   error
}

func (e *WorkshopInvalidError) Error() string {
	if e.cause == nil {
		return ErrWorkshopInvalid.Error() + ": " + e.Condition
	}
	return ErrWorkshopInvalid.Error() + ": " + e.Condition + ": " + e.cause.Error()
}

// Is makes the error an ErrWorkshopInvalid. The cause stays text only: a
// caller must not take a refused request for, say, a missing row.
func (e *WorkshopInvalidError) Is(target error) bool { return target == ErrWorkshopInvalid }

func invalidWorkshop(condition string, cause error) error {
	return &WorkshopInvalidError{Condition: condition, cause: cause}
}

func invalidWorkshopf(condition, format string, args ...any) error {
	return invalidWorkshop(condition, fmt.Errorf(format, args...))
}
