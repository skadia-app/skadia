package database

// Older endpoints, imports and the assistant keep working after an account
// has switched to the workshop. A request with exactly one meaning becomes a
// journal change planned and committed with the same validation as the
// workshop itself. Only a request that needs a choice (where a part goes,
// which records a removal affects, which currency a price uses) or that the
// plan rejects ends in a WorkshopConflictError.

// Reasons for a WorkshopConflictError. Clients show a matching explanation.
const (
	// The request rewrites or removes recorded history.
	WorkshopConflictHistory = "history"
	// The request needs a position, an assembly or a time that only the
	// workshop can choose.
	WorkshopConflictMount = "mount"
	// A price needs a currency and payer that the request does not state.
	WorkshopConflictCost = "cost"
	// The task or rotation has several limits and the request does not tell
	// which one it means.
	WorkshopConflictLimit = "limit"
	// The planned change raises a blocking issue; it lists the issues.
	WorkshopConflictReview = "review"
)

// WorkshopConflictError explains why a request needs a workshop preview.
// errors.Is(err, ErrWorkshopPreviewRequired) holds for it.
type WorkshopConflictError struct {
	Reason string
	Issues []WorkshopIssue
}

func (e *WorkshopConflictError) Error() string {
	return ErrWorkshopPreviewRequired.Error() + ": " + e.Reason
}

func (e *WorkshopConflictError) Is(target error) bool { return target == ErrWorkshopPreviewRequired }

func workshopCompatConflict(preview WorkshopPreview) error {
	blocking := preview.blocking()
	if len(blocking) == 0 {
		// Warnings stay with the account and appear in the workshop review,
		// as they do after the takeover.
		return nil
	}
	return &WorkshopConflictError{Reason: WorkshopConflictReview, Issues: blocking}
}
