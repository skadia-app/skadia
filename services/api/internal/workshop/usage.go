package workshop

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// Assignment is one role on an activity, with effective totals before lift
// subtraction. Nil distinguishes a missing measurement from a measured zero.
// ParentID identifies the whole session for an individually assigned leg.
type Assignment struct {
	AssignmentID, RoleKey                     string
	GearID, ActivityID, ParentID              string
	StartedAt, EndedAt                        time.Time
	IsGroupSecondary, ExcludeLiftSubtraction  bool
	ExcludeFromUsage                          bool
	DistanceM, ElevationGainM, ElevationLossM *float64
	LiftDistanceM, LiftAscentM, LiftDescentM  *float64
	MovingTimeS, ElapsedTimeS                 *int64
	DistanceMOverride                         *float64
	MovingTimeSOverride                       *int64
	// Provisional keeps an existing assignment visible during status review.
	Provisional bool
}

type Target struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// valid reports whether the target names a piece of equipment or a part.
func (t Target) valid() bool {
	return t.ID != "" && (t.Kind == GearTarget || t.Kind == PartTarget)
}

func compareTargets(a, b Target) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}

const (
	GearTarget = "gear"
	PartTarget = "part"
)

// Metric and its keys come from the shared registry.
type Metric = gearmetrics.Metric

const (
	DistanceM      = gearmetrics.DistanceM
	MovingTimeS    = gearmetrics.MovingTimeS
	ElapsedTimeS   = gearmetrics.ElapsedTimeS
	ElevationGainM = gearmetrics.ElevationGainM
	ElevationLossM = gearmetrics.ElevationLossM
	Uses           = gearmetrics.Uses
	UseDays        = gearmetrics.UseDays
	ElapsedDays    = gearmetrics.ElapsedDays
)

type ReadingSource string

const (
	Missing     ReadingSource = ""
	Recorded    ReadingSource = "recorded"
	Net         ReadingSource = "lift_adjusted"
	Override    ReadingSource = "override"
	Conflicting ReadingSource = "conflicting_overrides"
	Suppressed  ReadingSource = "assigned_legs"
)

type Reading struct {
	Value  float64       `json:"value"`
	Source ReadingSource `json:"source"`
}

// ActivityUsage is shared read-only by a gear item and the parts it carried.
type ActivityUsage struct {
	GearID, ActivityID, SessionID         string
	StartedAt, EndedAt                    time.Time
	Suppressed, Provisional               bool
	distance, moving, elapsed, gain, loss Reading
}

// Use links a target to the activity at its start and to the first leg
// credited with a use. A suppressed parent remains visible on the gear only.
type Use struct {
	*ActivityUsage
	Target                    Target
	Position, FirstActivityID string
}

func (u Use) Reading(metric Metric) Reading {
	if u.Suppressed {
		return Reading{Source: Suppressed}
	}
	switch metric {
	case DistanceM:
		return u.distance
	case MovingTimeS:
		return u.moving
	case ElapsedTimeS:
		return u.elapsed
	case ElevationGainM:
		return u.gain
	case ElevationLossM:
		return u.loss
	case Uses:
		if u.FirstActivityID == u.ActivityID {
			return Reading{1, Recorded}
		}
		return Reading{0, Recorded}
	default:
		return Reading{}
	}
}

// ResolveUsage expects one account's complete assignments, including sibling
// legs outside the requested period. Resolve parent precedence before matching
// mounts, and count sessions before applying any reporting filters.
func ResolveUsage(rows []Assignment, spans []Span) ([]Use, error) {
	activities, sessions, err := resolveRoles(rows)
	if err != nil {
		return nil, err
	}
	uses, err := matchMounts(activities, spans)
	if err != nil {
		return nil, err
	}

	type key struct {
		target  Target
		session string
	}
	first := make(map[key]string)
	for i := range uses {
		u := &uses[i]
		if u.Suppressed {
			continue
		}
		u.FirstActivityID = u.ActivityID
		if sessions[u.SessionID] {
			k := key{u.Target, u.SessionID}
			if id, seen := first[k]; seen {
				u.FirstActivityID = id
			} else {
				first[k] = u.ActivityID
			}
		}
	}
	return uses, nil
}

type assignmentKey struct{ gear, activity string }

func resolveRoles(rows []Assignment) ([]*ActivityUsage, map[string]bool, error) {
	byGearActivity := make(map[assignmentKey]*ActivityUsage, len(rows))
	activities := make([]*ActivityUsage, 0, len(rows))
	sessions := make(map[string]bool)
	assignedLegs := make(map[assignmentKey]bool)
	firstRow := make(map[string]int, len(rows))
	for i, r := range rows {
		if r.IsGroupSecondary || r.ExcludeFromUsage {
			continue
		}
		if r.GearID == "" || r.ActivityID == "" || r.StartedAt.IsZero() || r.ParentID == r.ActivityID || !r.validMeasurements() {
			return nil, nil, fmt.Errorf("invalid assignment for activity %q", r.ActivityID)
		}
		if j, seen := firstRow[r.ActivityID]; seen {
			if rows[j].activity() != r.activity() {
				return nil, nil, fmt.Errorf("inconsistent evidence for activity %q", r.ActivityID)
			}
		} else {
			firstRow[r.ActivityID] = i
		}
		if r.ParentID != "" {
			sessions[r.ParentID] = true
			assignedLegs[assignmentKey{r.GearID, r.ParentID}] = true
		}
		k := assignmentKey{r.GearID, r.ActivityID}
		u := byGearActivity[k]
		if u == nil {
			base := r.activity()
			base.GearID = r.GearID
			u = &base
			byGearActivity[k] = u
			activities = append(activities, u)
		}
		u.Provisional = u.Provisional || r.Provisional
		if r.DistanceMOverride != nil {
			u.distance.applyOverride(*r.DistanceMOverride)
		}
		if r.MovingTimeSOverride != nil {
			u.moving.applyOverride(float64(*r.MovingTimeSOverride))
		}
	}
	for k, u := range byGearActivity {
		u.Suppressed = assignedLegs[k]
	}
	slices.SortFunc(activities, func(a, b *ActivityUsage) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.ActivityID, b.ActivityID), cmp.Compare(a.GearID, b.GearID))
	})
	return activities, sessions, nil
}

func (r Assignment) activity() ActivityUsage {
	return ActivityUsage{
		ActivityID: r.ActivityID, SessionID: cmp.Or(r.ParentID, r.ActivityID), StartedAt: r.StartedAt.UTC(), EndedAt: r.EndedAt.UTC(),
		distance: netReading(r.DistanceM, r.LiftDistanceM, r.ExcludeLiftSubtraction),
		gain:     netReading(r.ElevationGainM, r.LiftAscentM, r.ExcludeLiftSubtraction),
		loss:     netReading(r.ElevationLossM, r.LiftDescentM, r.ExcludeLiftSubtraction),
		moving:   secondsReading(r.MovingTimeS),
		elapsed:  secondsReading(r.ElapsedTimeS),
	}
}

func (r Assignment) validMeasurements() bool {
	for _, v := range []*float64{r.DistanceM, r.LiftDistanceM, r.ElevationGainM, r.LiftAscentM, r.ElevationLossM, r.LiftDescentM, r.DistanceMOverride} {
		if v != nil && !validAmount(*v) {
			return false
		}
	}
	for _, v := range []*int64{r.MovingTimeS, r.ElapsedTimeS, r.MovingTimeSOverride} {
		if v != nil && (*v < 0 || *v > 1<<53) {
			return false
		}
	}
	return true
}

// maxReading bounds a single stored reading. Up to here seconds are exact, and
// no sum of readings can overflow.
const maxReading = 1 << 53

// PossibleReadings leaves out readings no activity can have, such as NaN from
// an imported file. Stored rows pass through it, so that such a reading is
// missing evidence for its metric and does not stop the whole account.
func (r Assignment) PossibleReadings() Assignment {
	possible := func(v **float64) bool {
		if *v == nil || validAmount(**v) && **v <= maxReading {
			return true
		}
		*v = nil
		return false
	}
	for _, m := range []struct{ total, lift **float64 }{
		{&r.DistanceM, &r.LiftDistanceM}, {&r.ElevationGainM, &r.LiftAscentM}, {&r.ElevationLossM, &r.LiftDescentM},
	} {
		// Without its lift part, a total would count the lift as own usage.
		if possible(m.total); !possible(m.lift) && !r.ExcludeLiftSubtraction {
			*m.total = nil
		}
	}
	possible(&r.DistanceMOverride)
	for _, v := range []**int64{&r.MovingTimeS, &r.ElapsedTimeS, &r.MovingTimeSOverride} {
		if *v != nil && (**v < 0 || **v > maxReading) {
			*v = nil
		}
	}
	return r
}

func validAmount(v float64) bool { return v >= 0 && !math.IsInf(v, 1) }

func netReading(v, lift *float64, exclude bool) Reading {
	if v == nil {
		return Reading{}
	}
	if !exclude && lift != nil && *lift > 0 {
		return Reading{max(0, *v-*lift), Net}
	}
	return Reading{*v, Recorded}
}

func secondsReading(v *int64) Reading {
	if v == nil {
		return Reading{}
	}
	return Reading{float64(*v), Recorded}
}

func (r *Reading) applyOverride(value float64) {
	if r.Source == Conflicting || (r.Source == Override && r.Value != value) {
		*r = Reading{Source: Conflicting}
		return
	}
	*r = Reading{value, Override}
}

// Index starts per gear. Two binary searches locate all activities in a
// span, so replay visits only matching pairs, even for long periods in storage.
func matchMounts(activities []*ActivityUsage, spans []Span) ([]Use, error) {
	byGear := make(map[string][]int)
	for i, a := range activities {
		if !a.Suppressed {
			byGear[a.GearID] = append(byGear[a.GearID], i)
		}
	}

	ordered := slices.Clone(spans)
	slices.SortFunc(ordered, func(a, b Span) int { return cmp.Or(cmp.Compare(a.PartID, b.PartID), a.Start.Compare(b.Start)) })
	matches := make([][]int, len(ordered))
	offset := make([]int, len(activities))
	total := len(activities)
	for i, s := range ordered {
		if s.PartID == "" || s.GearID == "" || s.Start.IsZero() || (!s.End.IsZero() && !s.End.After(s.Start)) {
			return nil, fmt.Errorf("invalid mount for part %q", s.PartID)
		}
		if i > 0 {
			prev := ordered[i-1]
			if prev.PartID == s.PartID && (prev.End.IsZero() || s.Start.Before(prev.End)) {
				return nil, fmt.Errorf("overlapping mounts for part %q", s.PartID)
			}
		}
		indices := byGear[s.GearID]
		firstAt := func(t time.Time) int {
			return sort.Search(len(indices), func(i int) bool { return !activities[indices[i]].StartedAt.Before(t) })
		}
		end := len(indices)
		if !s.End.IsZero() {
			end = firstAt(s.End)
		}
		matches[i] = indices[firstAt(s.Start):end]
		total += len(matches[i])
		for _, j := range matches[i] {
			offset[j]++
		}
	}

	// Reserve one block per activity, with the gear first and parts in ID order.
	out := make([]Use, total)
	next := 0
	for i, a := range activities {
		out[next] = Use{ActivityUsage: a, Target: Target{GearTarget, a.GearID}}
		count := offset[i]
		offset[i] = next + 1
		next += count + 1
	}
	for i, indices := range matches {
		s := ordered[i]
		for _, j := range indices {
			out[offset[j]] = Use{ActivityUsage: activities[j], Target: Target{PartTarget, s.PartID}, Position: s.Position}
			offset[j]++
		}
	}
	return out, nil
}
