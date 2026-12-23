package workshop

import "fmt"

// DependentOperationError names a recorded operation that a change would
// leave without its basis, such as a confirmed share whose opening moved.
// A preview shows it as a contradicting follow-up event, which the user
// corrects or cancels together with the change.
type DependentOperationError struct {
	OperationID string
	Reason      string
}

func (e *DependentOperationError) Error() string {
	return fmt.Sprintf("dependent operation %q: %s", e.OperationID, e.Reason)
}
