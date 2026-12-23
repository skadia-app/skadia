package workshop

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// indexActive joins the consecutive active statuses of each gear. Usage and
// rotation still use the original uninterrupted mount spans.
func (l Lifecycle) indexActive() {
	for target, changes := range l.statuses {
		if target.Kind != GearTarget {
			continue
		}
		var spans []Window
		for i, c := range changes {
			if c.State != StatusActive {
				continue
			}
			var end time.Time
			if i+1 < len(changes) {
				end = changes[i+1].At
				if end.Equal(c.At) {
					continue
				}
			}
			if len(spans) > 0 && spans[len(spans)-1].End.Equal(c.At) {
				spans[len(spans)-1].End = end
				continue
			}
			spans = append(spans, Window{Start: c.At, End: end})
		}
		l.active[target.ID] = spans
	}
}

// AssignmentState applies to manual and automatic assignments alike.
// Active permits assignment, stored or retired blocks assignment until the
// discrepancy is resolved. Unknown, as before the takeover, turns only an
// automatic assignment into a proposal; a recorded one is its own evidence.
func (l Lifecycle) AssignmentState(gearID string, at time.Time) string {
	return l.status(Target{GearTarget, gearID}, at.UTC(), math.MaxInt64).State
}

type AssignmentConflict struct {
	GearID     string    `json:"gearId"`
	ActivityID string    `json:"activityId"`
	StartedAt  time.Time `json:"startedAt"`
	State      string    `json:"state"`
}

// CheckAssignments reports one issue per activity and gear across all roles.
// Callers must resolve conflicts before writing. For established history,
// retain the evidence for ResolveUsage. Only a proven contradiction makes
// existing counts provisional or asks for review. A gap in the status
// history, such as every day before the takeover, contradicts nothing: the
// recorded assignment is itself evidence of use.
func (l Lifecycle) CheckAssignments(rows []Assignment) ([]Assignment, []AssignmentConflict) {
	out := slices.Clone(rows)
	seen := make(map[assignmentKey]bool)
	var conflicts []AssignmentConflict
	for i, r := range out {
		if r.IsGroupSecondary {
			continue
		}
		state := l.AssignmentState(r.GearID, r.StartedAt)
		if state == StatusActive || state == StatusUnknown {
			continue
		}
		out[i].Provisional = true
		k := assignmentKey{r.GearID, r.ActivityID}
		if !seen[k] {
			seen[k] = true
			conflicts = append(conflicts, AssignmentConflict{r.GearID, r.ActivityID, r.StartedAt.UTC(), state})
		}
	}
	slices.SortFunc(conflicts, func(a, b AssignmentConflict) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.ActivityID, b.ActivityID), cmp.Compare(a.GearID, b.GearID))
	})
	return out, conflicts
}
