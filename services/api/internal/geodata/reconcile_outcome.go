package geodata

import (
	"errors"
	"fmt"
	"time"
)

// areaOutcome is how the work on one area ended.
type areaOutcome int

const (
	outcomeSkipped    areaOutcome = iota // not started (no longer eligible, window closed)
	outcomeApplied                       // finalize succeeded (or the area was deleted)
	outcomeFailed                        // a step failed; counts against the run
	outcomeNoRoom                        // insufficient_disk again: recorded, not counted
	outcomeStopped                       // the run context ended
	outcomeWindowWait                    // left for the maintenance window
	outcomeWaiting                       // map-data steps done; the grid pass finishes it
)

// Message codes of a failed run (tasks.Reporter.SetMessage). The run sets
// one just before it ends with an ordinary error, replacing an
// informational message an earlier phase set (geodata.cleanup.*); the error
// text stays as the detail.
const (
	// MessageAreasFailed: areas of the run failed. Params: failed, total
	// (the areas the run applied or failed), and landmarks_failed (true)
	// when the landmark preprocessing failed as well.
	MessageAreasFailed = "geodata.errors.areas_failed"
	// MessageLandmarksFailed: the landmark preprocessing failed. Params:
	// failures (the failures on the same tiles, which the backoff counts).
	MessageLandmarksFailed = "geodata.errors.landmarks_failed"
)

// areasFailedError is the error of a run in which areas failed.
type areasFailedError struct{ failed, total int }

func (e *areasFailedError) Error() string {
	return fmt.Sprintf("geodata: %d of %d areas failed", e.failed, e.total)
}

// failureMessage returns the message of a run that failed with err:
// MessageAreasFailed when areas failed, MessageLandmarksFailed when only the
// landmark preprocessing failed, else no code (the error text alone).
func failureMessage(err error) (string, map[string]any) {
	lm := findStepError(err, CodeLandmarksFailed)
	if af, ok := errors.AsType[*areasFailedError](err); ok {
		params := map[string]any{"failed": af.failed, "total": af.total}
		if lm != nil {
			params["landmarks_failed"] = true
		}
		return MessageAreasFailed, params
	}
	if lm != nil {
		failures := 0
		if n, ok := lm.Params["failures"].(int); ok {
			failures = n
		}
		return MessageLandmarksFailed, map[string]any{"failures": failures}
	}
	return "", nil
}

// findStepError returns the first StepError with code in err's tree
// (errors.As stops at the first StepError of any code).
func findStepError(err error, code string) *StepError {
	if err == nil {
		return nil
	}
	if se, ok := err.(*StepError); ok && se.Code == code {
		return se
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if se := findStepError(e, code); se != nil {
				return se
			}
		}
	case interface{ Unwrap() error }:
		return findStepError(u.Unwrap(), code)
	}
	return nil
}

// reconcileNopReporter is used when a run context carries no reporter (tests, tools).
type reconcileNopReporter struct{}

func (reconcileNopReporter) SetPhase(string) {}

func (reconcileNopReporter) SetTotal(int64) {}

func (reconcileNopReporter) SetProgress(int64) {}

func (reconcileNopReporter) SetMessage(string, map[string]any) {}

func (reconcileNopReporter) BeginUnit(string, time.Duration) {}

func (reconcileNopReporter) PauseDiskGuard(bool) {}
