package workshop

import (
	"errors"
	"slices"
	"time"
)

// ContradictionError says why a history cannot be replayed and names the
// entries that exclude each other, the latest first. A caller shows the
// recorded one among them, which the user can correct or cancel.
type ContradictionError struct {
	Entries []ContradictingEntry
	cause   error
}

// ContradictingEntry is an operation and the item it concerns here.
type ContradictingEntry struct {
	OperationID string
	Target      Target
	at          time.Time
	order       int64
}

func (e *ContradictionError) Error() string { return e.cause.Error() }

func (e *ContradictionError) Unwrap() error { return e.cause }

// contradiction keeps the entries of a cause that already names some.
func contradiction(cause error, entries ...ContradictingEntry) error {
	if _, named := errors.AsType[*ContradictionError](cause); named || cause == nil {
		return cause
	}
	slices.SortStableFunc(entries, func(a, b ContradictingEntry) int { return compareBoundary(b.at, b.order, a.at, a.order) })
	return &ContradictionError{Entries: slices.Compact(entries), cause: cause}
}

// entryAt refers to an operation by its place in the order of effect.
func entryAt(at time.Time, order int64, target Target) ContradictingEntry {
	return ContradictingEntry{Target: target, at: at.UTC(), order: order}
}
