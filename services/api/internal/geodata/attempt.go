package geodata

import (
	"maps"
	"slices"
	"time"
)

// continueOrBegin returns the attempt to work on for w: the stored one when
// it belongs to the same work (continued), otherwise a new, empty one bound
// to w. A new revision, refresh flag or op therefore always starts from the
// first step.
func continueOrBegin(stored Attempt, w Work) (Attempt, bool) {
	if stored.Matches(w.Rev, w.RefreshAt, w.Ops) {
		return cloneAttempt(stored), true
	}
	// An OSM change of the replaced attempt that was not reported yet
	// carries over: the new attempt reports it once it is applied.
	return Attempt{Rev: w.Rev, RefreshAt: w.RefreshAt, Ops: SortOps(w.Ops), OSMChanged: stored.Begun() && stored.OSMChanged}, false
}

func cloneAttempt(a Attempt) Attempt {
	a.Ops = slices.Clone(a.Ops)
	a.Done = slices.Clone(a.Done)
	a.StepStarted = maps.Clone(a.StepStarted)
	a.Stats = maps.Clone(a.Stats)
	return a
}

// stepBegins records when step first began in this attempt; a step that is
// continued keeps its first start (cells written at or after it are kept).
func (a *Attempt) stepBegins(step StepID, now time.Time) {
	if a.StepStarted == nil {
		a.StepStarted = map[string]time.Time{}
	}
	if _, ok := a.StepStarted[string(step)]; !ok {
		a.StepStarted[string(step)] = now
	}
}

// stepDone records a step that executed and ended successfully.
func (a *Attempt) stepDone(step StepID, stats StepStats) {
	if !a.IsDone(string(step)) {
		a.Done = append(a.Done, string(step))
	}
	delete(a.StepStarted, string(step))
	if len(a.StepStarted) == 0 {
		a.StepStarted = nil
	}
	if a.Stats == nil {
		a.Stats = map[string]StepStats{}
	}
	a.Stats[string(step)] = stats
}
