package database

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// gearSummaryRole is the role the equipment overview adds up. A further role
// on the same activity would count its distance twice.
const gearSummaryRole = "primary"

// gearSummaryCount adds up the usage of equipment. Legs count once per session:
// the readings and the use counter already follow that rule, and a session on
// several gear items is still one activity.
type gearSummaryCount struct {
	index        workshop.UsageIndex
	since, until time.Time
	out          GearSummary
	sessions     map[string]bool
}

func newGearSummaryCount(index workshop.UsageIndex, f GearSummaryFilter) (*gearSummaryCount, error) {
	since, err := summaryDay(f.Since)
	if err != nil {
		return nil, err
	}
	until, err := summaryDay(f.Until)
	if err != nil {
		return nil, err
	}
	return &gearSummaryCount{index: index, since: since, until: until, sessions: map[string]bool{}}, nil
}

func (c *gearSummaryCount) add(target workshop.Target, openings map[workshop.Metric]workshop.Opening) error {
	q := workshop.CounterQuery{Target: target, Mode: workshop.Period, Start: c.since, End: c.until, Openings: openings}
	counters, err := c.index.Counters(q)
	if err != nil {
		return err
	}
	totals := counterTotals(counters)
	c.out.TotalDistanceM += totals.Distance
	c.out.TotalElevationGainM += totals.Gain
	c.out.TotalElevationLossM += totals.Loss
	c.out.TotalMovingTimeS += totals.Moving
	c.out.TotalTimeS += totals.Elapsed
	used := false
	for u := range c.index.Uses(q) {
		used = true
		if u.FirstActivityID == u.ActivityID {
			c.sessions[u.SessionID] = true
		}
	}
	if used {
		c.out.GearCount++
	}
	return nil
}

func (c *gearSummaryCount) result() *GearSummary {
	c.out.ActivityCount = int64(len(c.sessions))
	return &c.out
}

// summaryAssignments selects the assignments the equipment overview adds up.
func summaryAssignments(rows []workshop.Assignment) []workshop.Assignment {
	return slices.DeleteFunc(slices.Clone(rows), func(a workshop.Assignment) bool {
		return a.RoleKey != gearSummaryRole
	})
}

// gearSummary adds up the usage behind the workshop totals.
func (s *workshopSnapshot) gearSummary(f GearSummaryFilter, now time.Time) (*GearSummary, error) {
	usage, err := s.usageOf(s.projection, summaryAssignments(s.assignments))
	if err != nil {
		return nil, err
	}
	summary, err := newGearSummaryCount(usage.index, f)
	if err != nil {
		return nil, err
	}
	for _, item := range s.items {
		if item.Target.Kind != workshop.GearTarget ||
			f.Scope != nil && item.Scope != *f.Scope || f.TypeKey != nil && item.TypeKey != *f.TypeKey ||
			!f.IncludeRetired && s.projection.Lifecycle.At(item.Target, now).State == workshop.StatusRetired {
			continue
		}
		if err := summary.add(item.Target, s.projection.Openings[item.Target]); err != nil {
			return nil, err
		}
	}
	return summary.result(), nil
}

// summaryDay is the start of a calendar day in UTC, as in the overview of an
// account without a workshop journal.
func summaryDay(day *string) (time.Time, error) {
	if day == nil {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.DateOnly, *day)
	if err != nil {
		return time.Time{}, fmt.Errorf("gear summary day: %w", err)
	}
	return at, nil
}

// componentHistory lists the mountings of a part with their usage, latest
// first. A mounting taken from an earlier assignment keeps its ID and notes.
func (s *workshopSnapshot) componentHistory(partID string, recorded []model.ComponentAssignment) ([]model.ComponentAssignment, error) {
	usage, err := s.usage(s.projection)
	if err != nil {
		return nil, err
	}
	mounts := workshopMounts(effectiveByPart(s.projection)[partID], &s.projection)
	out := make([]model.ComponentAssignment, 0, len(mounts))
	for _, m := range slices.Backward(mounts) {
		counters, err := usage.index.Counters(workshop.CounterQuery{Target: workshopPart(partID), Mode: workshop.Period, Start: m.Start, End: m.End,
			Openings: s.projection.Openings[workshopPart(partID)]})
		if err != nil {
			return nil, err
		}
		totals := counterTotals(counters)
		row := model.ComponentAssignment{
			ID:          uuid.NewSHA1(uuid.NameSpaceOID, []byte(partID+m.GearID+m.Start.Format(time.RFC3339Nano))).String(),
			ComponentID: partID, GearID: m.GearID, InstalledAt: assignmentTime(m.Start), Attributes: map[string]any{},
			DistanceM: totals.Distance, ElevationGainM: totals.Gain, ElevationLossM: totals.Loss,
			MovingTimeS: totals.Moving, TimeS: totals.Elapsed, ActivitiesCount: int(totals.Uses),
		}
		if !m.End.IsZero() {
			end := assignmentTime(m.End)
			row.RemovedAt = &end
		}
		for _, r := range recorded {
			if r.GearID == row.GearID && recordedAt(r.InstalledAt).Equal(m.Start) {
				row.ID, row.Notes, row.Attributes = r.ID, r.Notes, r.Attributes
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// assignmentLayouts are the forms PostgreSQL gives an instant as text: the
// offset has minutes only where the session's time zone needs them.
var assignmentLayouts = []string{"2006-01-02 15:04:05.999999-07", "2006-01-02 15:04:05.999999-07:00"}

func assignmentTime(at time.Time) string { return at.UTC().Format(assignmentLayouts[0]) }

func recordedAt(text string) time.Time {
	for _, layout := range assignmentLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at
		}
	}
	return time.Time{}
}
