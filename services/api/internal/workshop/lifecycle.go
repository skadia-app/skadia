package workshop

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

const (
	StatusNew      = "new"
	StatusStored   = "stored"
	StatusActive   = "active"
	StatusRetired  = "retired"
	StatusConsumed = "consumed"
	// Mounted is derived from the physical links. Unknown means the
	// requested time predates any evidence for the target, or that the
	// records name a gear for the part without proving the mount.
	StatusMounted = "mounted"
	StatusUnknown = "unknown"
)

type StatusChange struct {
	Target Target    `json:"target"`
	At     time.Time `json:"at"`
	Order  int64     `json:"order"`
	State  string    `json:"state"`
	Source string    `json:"source,omitempty"`
	// GearID names the presumed gear of a part whose place is unknown.
	GearID string `json:"gearId,omitempty"`
}

// Availability keeps a part's physical attachment separate from whether
// its gear is in use. A stored assembly can have attached children.
type Availability struct {
	State     string `json:"state"`
	Source    string `json:"source,omitempty"`
	GearID    string `json:"gearId,omitempty"`
	ParentID  string `json:"parentId,omitempty"`
	GearState string `json:"gearState,omitempty"`
	// PresumedGearID names the gear the records state for a part of unknown
	// place. It is a hint for review, never a mount.
	PresumedGearID string `json:"presumedGearId,omitempty"`
	Free           bool   `json:"free"`
	Active         bool   `json:"active"`
	Reminders      bool   `json:"reminders"`
}

// Lifecycle indexes one account's evidence at ordered operation boundaries.
type Lifecycle struct {
	statuses map[Target][]StatusChange
	direct   map[string][]DirectSpan
	active   map[string][]Window
}

func compareBoundary(a time.Time, i int64, b time.Time, j int64) int {
	return cmp.Or(a.Compare(b), cmp.Compare(i, j))
}

// BuildLifecycle expects the complete result of BuildTimeline. Status and
// mounting changes at the same instant and order take effect atomically.
func BuildLifecycle(t Timeline, changes []StatusChange) (Lifecycle, error) {
	l := Lifecycle{
		statuses: make(map[Target][]StatusChange),
		direct:   make(map[string][]DirectSpan),
		active:   make(map[string][]Window),
	}
	for _, d := range t.Direct {
		l.direct[d.PartID] = append(l.direct[d.PartID], d)
	}
	ordered := slices.Clone(changes)
	for i := range ordered {
		ordered[i].At = ordered[i].At.UTC()
	}
	slices.SortFunc(ordered, func(a, b StatusChange) int {
		return cmp.Or(compareBoundary(a.At, a.Order, b.At, b.Order), compareTargets(a.Target, b.Target))
	})
	for _, c := range ordered {
		if err := l.addStatus(c); err != nil {
			entries := []ContradictingEntry{entryAt(c.At, c.Order, c.Target)}
			if history := l.statuses[c.Target]; len(history) > 0 {
				prev := history[len(history)-1]
				entries = append(entries, entryAt(prev.At, prev.Order, c.Target))
			} else if mounts := l.direct[c.Target.ID]; c.State == StatusNew && len(mounts) > 0 {
				entries = append(entries, entryAt(mounts[0].Start, mounts[0].StartOrder, c.Target))
			}
			return Lifecycle{}, contradiction(fmt.Errorf("%s %q at %s order %d: %w", c.Target.Kind, c.Target.ID, c.At, c.Order, err), entries...)
		}
	}
	for _, d := range t.Direct {
		if err := l.checkMount(d, d.PartID); err != nil {
			return Lifecycle{}, err
		}
		if d.ParentID != "" {
			if err := l.checkMount(d, d.ParentID); err != nil {
				return Lifecycle{}, err
			}
		}
	}
	l.indexActive()
	return l, nil
}

func (l Lifecycle) addStatus(c StatusChange) error {
	if c.Target.ID == "" || c.At.IsZero() {
		return fmt.Errorf("missing target or time")
	}
	history := l.statuses[c.Target]
	if len(history) > 0 {
		prev := history[len(history)-1]
		if prev.At.Equal(c.At) && prev.Order == c.Order {
			return fmt.Errorf("ambiguous status changes")
		}
		if prev.State == StatusConsumed {
			return fmt.Errorf("consumption is final")
		}
		if c.Target.Kind == PartTarget && prev.State == StatusRetired && c.State != StatusStored {
			return fmt.Errorf("reactivate retired part in storage first")
		}
	}
	switch c.Target.Kind {
	case GearTarget:
		if c.State != StatusActive && c.State != StatusStored && c.State != StatusRetired {
			return fmt.Errorf("invalid gear status %q", c.State)
		}
	case PartTarget:
		switch c.State {
		case StatusNew:
			mounts := l.direct[c.Target.ID]
			if len(history) > 0 || (len(mounts) > 0 && compareBoundary(mounts[0].Start, mounts[0].StartOrder, c.At, c.Order) < 0) {
				return fmt.Errorf("only an unused part may be new")
			}
		case StatusStored, StatusConsumed, StatusRetired:
		case StatusUnknown:
			if c.GearID == "" {
				return fmt.Errorf("unknown place needs a presumed gear")
			}
		default:
			return fmt.Errorf("invalid part status %q", c.State)
		}
	default:
		return fmt.Errorf("invalid target")
	}
	l.statuses[c.Target] = append(history, c)
	return nil
}

// Search up to and including the last operation at this boundary.
func statusIndex(changes []StatusChange, at time.Time, order int64) int {
	return sort.Search(len(changes), func(i int) bool { return compareBoundary(changes[i].At, changes[i].Order, at, order) > 0 }) - 1
}

// Only the state at installation and later transitions within this direct
// mount can invalidate it. Retired assemblies may retain their children. A
// transition at the instant the mount ends leaves no time out of use, whichever
// of the two was recorded first; within one instant their order counts.
func (l Lifecycle) checkMount(d DirectSpan, id string) error {
	history := l.statuses[Target{PartTarget, id}]
	first := max(0, statusIndex(history, d.Start, d.StartOrder))
	for _, c := range history[first:] {
		if !d.End.IsZero() && (compareBoundary(c.At, c.Order, d.End, d.EndOrder) >= 0 || c.At.Equal(d.End) && d.Start.Before(d.End)) {
			break
		}
		retainsChild := id == d.ParentID && compareBoundary(c.At, c.Order, d.Start, d.StartOrder) > 0
		if c.State == StatusConsumed || (c.State == StatusRetired && !retainsChild) {
			return contradiction(fmt.Errorf("part %q is %s during mount of %q starting %s order %d", id, c.State, d.PartID, d.Start, d.StartOrder),
				entryAt(c.At, c.Order, Target{PartTarget, id}), entryAt(d.Start, d.StartOrder, Target{PartTarget, d.PartID}))
		}
	}
	return nil
}

func (l Lifecycle) status(target Target, at time.Time, order int64) StatusChange {
	history := l.statuses[target]
	if i := statusIndex(history, at, order); i >= 0 {
		return history[i]
	}
	return StatusChange{State: StatusUnknown}
}

// At observes all operations at an instant, like an activity starting then.
func (l Lifecycle) At(target Target, at time.Time) Availability {
	return l.AtOrder(target, at, math.MaxInt64)
}

// AtOrder observes the result of the specified operation, including its
// status changes. Walk direct links because a gear span can be continuous
// across multiple changes of immediate parent at the very same instant.
func (l Lifecycle) AtOrder(target Target, at time.Time, order int64) Availability {
	at = at.UTC()
	c := l.status(target, at, order)
	a := Availability{State: c.State, Source: c.Source, Reminders: c.State != StatusRetired && c.State != StatusConsumed}
	if target.Kind == GearTarget {
		a.Active = c.State == StatusActive
		return a
	}
	if target.Kind != PartTarget || !a.Reminders {
		return a
	}
	a.PresumedGearID = c.GearID
	for id := target.ID; id != ""; {
		history := l.direct[id]
		i := sort.Search(len(history), func(i int) bool {
			return compareBoundary(history[i].Start, history[i].StartOrder, at, order) > 0
		}) - 1
		if i < 0 {
			break
		}
		d := history[i]
		ended := !d.End.IsZero() && compareBoundary(d.End, d.EndOrder, at, order) <= 0
		if ended && id == target.ID && c.GearID != "" && compareBoundary(d.End, d.EndOrder, c.At, c.Order) <= 0 {
			// An earlier mount does not tell where the part went afterwards.
			break
		}
		a.State, a.PresumedGearID = StatusStored, ""
		if ended {
			break
		}
		if id == target.ID {
			a.ParentID = d.ParentID
		}
		if d.GearID != "" {
			a.State = StatusMounted
			a.GearID = d.GearID
			a.GearState = l.status(Target{GearTarget, d.GearID}, at, order).State
			a.Active = a.GearState == StatusActive
			a.Reminders = a.GearState != StatusRetired
			return a
		}
		id = d.ParentID
		if l.status(Target{PartTarget, id}, at, order).State == StatusRetired {
			a.Reminders = false
			return a
		}
	}
	a.Free = a.ParentID == "" && (a.State == StatusNew || a.State == StatusStored)
	return a
}
