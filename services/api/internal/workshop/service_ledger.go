package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// IDs point to the first version, OperationID to the version to supersede.
// Imported records have no operation until their first correction.
type ServiceTask struct {
	MaintenanceTask
	Key                string `json:"key,omitempty"`
	OperationID        string `json:"operationId,omitempty"`
	Name               string `json:"name"`
	InvalidDefinition  bool   `json:"invalidDefinition,omitempty"`
	ImportedCompletion bool   `json:"importedCompletion,omitempty"`
	UnknownStart       bool   `json:"unknownStart,omitempty"`
	StartStated        bool   `json:"startStated,omitempty"`
}

type ServiceEvent struct {
	ServiceWork
	// Work is the kind of assembly work, such as a refill, that settled the
	// tasks. It names the entry, which has no description of its own.
	Work        string    `json:"work,omitempty"`
	Legacy      bool      `json:"legacy,omitempty"`
	ID          string    `json:"id"`
	OperationID string    `json:"operationId,omitempty"`
	Target      Target    `json:"target"`
	At          time.Time `json:"at"`
	Order       int64     `json:"order"`
}

// Definition returns the settings of the task as a correction states them.
func (t ServiceTask) Definition() TaskDefinition {
	// A first service supplies a usable start only while that event exists.
	open := t.UnknownStart || !t.StartStated && t.Date == "" && t.Source() != nil
	return TaskDefinition{Key: t.Key, Name: t.Name, Start: t.Start, UnknownStart: open, StartStated: t.StartStated, Zone: t.Zone, OneOff: t.OneOff,
		Date: t.Date, LeadDays: t.LeadDays, WarningPercent: t.WarningPercent, Conditions: slices.Clone(t.Conditions)}
}

// Source names the imported interval behind the task, if any.
func (t ServiceTask) Source() *LegacyReference {
	ref, err := ParseLegacyID(t.ID)
	if err != nil {
		return nil
	}
	return ref
}

// Source names the imported record behind the event, if any.
func (e ServiceEvent) Source() *LegacyReference {
	if !e.Legacy {
		return nil
	}
	return &LegacyReference{Kind: legacyEvent, ID: e.ID}
}

// AssemblyWork reports whether the event is part of a recorded assembly
// step, which carries it and can only be corrected as a whole.
func (e ServiceEvent) AssemblyWork() bool { return strings.Contains(e.ID, ":") }

type ServiceSeries struct {
	MeasurementSeries
	OperationID string `json:"operationId"`
	Name        string `json:"name"`
}

type ServicePoint struct {
	MeasurementPoint
	OperationID string `json:"operationId"`
	Target      Target `json:"target"`
}

type ServiceLedger struct {
	// Aliases preserve links to definitions and readings combined by a confirmed conversion.
	Aliases      map[string]string `json:"aliases,omitempty"`
	destinations map[Target]Target
	pairing      servicePairing
	// origins holds the target of every recorded event, cancelled or not.
	origins map[string]Target
	// Capture repeated completions before transfers can combine events.
	repeats []repeatedCompletion
	// zone is the current workshop zone; it dates events for pairing.
	zone *time.Location

	Tasks     []ServiceTask    `json:"tasks"`
	Events    []ServiceEvent   `json:"events"`
	Series    []ServiceSeries  `json:"series"`
	Points    []ServicePoint   `json:"points"`
	Conflicts []LegacyConflict `json:"conflicts,omitempty"`
}

type serviceVersion struct {
	id     string
	change *ServiceChange
}

func (s *ServiceChange) compatible(prev *ServiceChange) bool {
	if s.Legacy != nil || prev.Legacy != nil {
		return s.Legacy != nil && prev.Legacy != nil && *s.Legacy == *prev.Legacy
	}
	switch {
	case s.Task != nil && prev.Task != nil:
		return s.Task.Zone == prev.Task.Zone
	case s.Series != nil && prev.Series != nil:
		// Never reinterpret existing readings as a different quantity or unit.
		return s.Series.Key == prev.Series.Key && s.Series.Unit == prev.Series.Unit
	case s.Point != nil && prev.Point != nil:
		return s.Point.SeriesID == prev.Point.SeriesID
	default:
		return s.Event != nil && prev.Event != nil
	}
}

// Resolve correction chains in recording order, including superseded
// definitions. References from earlier events survive a rename.
func serviceVersions(j decodedJournal) (map[string]serviceVersion, error) {
	versions := map[string]serviceVersion{}
	for _, op := range j.recorded {
		prev, wasService := versions[op.Supersedes]
		if op.Kind != "service" {
			if wasService && op.Kind != "cancel" {
				return nil, contradiction(fmt.Errorf("service replaced by unrelated action"), op.entry())
			}
			continue
		}
		id, s := op.ID, j.effects[op.ID].Service
		if op.Supersedes != "" {
			if !wasService || !s.compatible(prev.change) {
				return nil, contradiction(fmt.Errorf("incompatible service correction"), op.entry())
			}
			id = prev.id
		}
		versions[op.ID] = serviceVersion{id, s}
	}
	return versions, nil
}

// MeasuredSeries returns the measurement series ever set up in the history,
// each with its latest definition, by the ID readings refer to. It includes
// cancelled series, since the audit trail still shows their readings.
func MeasuredSeries(history []Operation) (map[string]SeriesDefinition, error) {
	series := map[string]SeriesDefinition{}
	roots := map[string]string{}
	for _, op := range history {
		if op.Kind != "service" {
			continue
		}
		e, err := DecodeEffects(op)
		if err != nil {
			return nil, err
		}
		if e.Service.Series == nil {
			continue
		}
		root := cmp.Or(roots[op.Supersedes], op.ID)
		roots[op.ID] = root
		series[root] = *e.Service.Series
	}
	return series, nil
}

func buildServices(j decodedJournal, legacy LegacyServices, takeover time.Time, zone string, work []AssemblyEvent, transfers []identityTransfer) (ServiceLedger, error) {
	var l ServiceLedger
	if len(transfers) > 0 {
		l.destinations = map[Target]Target{}
		for _, t := range transfers {
			if _, exists := l.destinations[t.Source]; exists {
				return l, fmt.Errorf("duplicate service conversion")
			}
			l.destinations[t.Source] = t.Target
		}
	}
	l.pairing = servicePairingAtConversion(j)
	versions, err := serviceVersions(j)
	if err != nil {
		return l, err
	}
	l.origins = map[string]Target{}
	for _, op := range j.recorded {
		if v, ok := versions[op.ID]; ok && v.change.Event != nil && v.change.Legacy == nil {
			l.origins[v.id] = op.Target
		}
	}
	replaced := map[LegacyReference]Target{}
	for _, op := range j.active {
		if op.Kind != "service" {
			continue
		}
		v := versions[op.ID]
		id, s := v.id, v.change
		if ref := s.Legacy; ref != nil {
			if _, exists := replaced[*ref]; exists {
				return l, contradiction(fmt.Errorf("duplicate service correction"), op.entry())
			}
			replaced[*ref] = op.Target
			id = ref.ID
			if ref.Kind == legacyInterval {
				id = ref.JournalID()
			}
		}
		switch {
		case s.Task != nil:
			l.Tasks = append(l.Tasks, ServiceTask{MaintenanceTask: s.Task.task(id, op.Target), OperationID: op.ID, Name: s.Task.Name, Key: s.Task.Key, UnknownStart: s.Task.UnknownStart, StartStated: s.Task.StartStated})
		case s.Event != nil:
			l.Events = append(l.Events, ServiceEvent{ServiceWork: *s.Event, Legacy: s.Legacy != nil, ID: id, OperationID: op.ID, Target: op.Target, At: op.At, Order: op.Order})
		case s.Series != nil:
			l.Series = append(l.Series, ServiceSeries{MeasurementSeries: s.Series.series(id, op.Target), OperationID: op.ID, Name: s.Series.Name})
		case s.Point != nil:
			p := MeasurementPoint{ID: id, SeriesID: s.Point.SeriesID, At: op.At, Order: int(op.Order), Value: *s.Point.Value}
			l.Points = append(l.Points, ServicePoint{MeasurementPoint: p, OperationID: op.ID, Target: op.Target})
		}
	}
	for _, e := range work {
		if len(e.TaskIDs) == 0 {
			continue
		}
		l.Events = append(l.Events, ServiceEvent{TaskIDs: e.TaskIDs, Notes: e.Note, Work: e.Kind, ID: e.ChangeID + ":" + e.PartID, OperationID: e.ChangeID, Target: Target{PartTarget, e.PartID}, At: e.At, Order: e.Order})
	}
	if err := l.importServices(legacy, takeover, zone, replaced); err != nil {
		return l, err
	}
	err = l.validate()
	return l, err
}

func (l *ServiceLedger) importServices(s LegacyServices, takeover time.Time, zone string, replaced map[LegacyReference]Target) error {
	seen := map[LegacyReference]bool{}
	skip := func(ref LegacyReference, partID string) (bool, error) {
		if ref.ID == "" || partID == "" || seen[ref] {
			return false, fmt.Errorf("invalid imported service identity")
		}
		seen[ref] = true
		t, ok := replaced[ref]
		if ok && t != (Target{PartTarget, partID}) {
			return false, fmt.Errorf("service correction targets different part")
		}
		delete(replaced, ref)
		return ok, nil
	}
	// A cached last-service date can establish a boundary only when the
	// original interval has no log. Removing an event must not revive its cache.
	hasLog := map[string]bool{}
	for i, e := range s.Events {
		if e.IntervalID != "" {
			hasLog[e.IntervalID] = true
		}
		if omit, err := skip(LegacyReference{legacyEvent, e.ID}, e.PartID); err != nil {
			return err
		} else if omit {
			continue
		}
		work := ServiceWork{DistanceM: e.DistanceM}
		if e.Description != nil {
			work.Description = *e.Description
		}
		if e.Notes != nil {
			work.Notes = *e.Notes
		}
		if e.IntervalID != "" {
			work.TaskIDs = []string{LegacyTaskID(e.IntervalID)}
		}
		l.Events = append(l.Events, ServiceEvent{ServiceWork: work, Legacy: true, ID: e.ID, Target: Target{PartTarget, e.PartID}, At: e.At, Order: int64(i - len(s.Events))})
	}
	slices.SortFunc(l.Events, func(a, b ServiceEvent) int { return compareBoundary(a.At, a.Order, b.At, b.Order) })
	first := map[string]*ServiceEvent{}
	for i := range l.Events {
		for _, id := range l.Events[i].TaskIDs {
			if first[id] == nil {
				first[id] = &l.Events[i]
			}
		}
	}
	corrections := map[string]int{}
	for i, a := range l.Tasks {
		if a.Source() != nil {
			corrections[a.ID] = i
		}
	}
	if len(s.Intervals) > 0 && takeover.IsZero() {
		return fmt.Errorf("missing takeover time for services")
	}
	for _, d := range s.Intervals {
		ref := LegacyReference{legacyInterval, d.ID}
		id := ref.JournalID()
		if omit, err := skip(ref, d.PartID); err != nil {
			return err
		} else if omit {
			if i, ok := corrections[id]; ok {
				l.resolveImportedStart(&l.Tasks[i], d, first[id], takeover, hasLog[d.ID])
			}
			continue
		}
		target := Target{PartTarget, d.PartID}
		a := MaintenanceTask{ID: id, Target: target, Zone: cmp.Or(s.Zone, zone), OneOff: d.oneOff(),
			Conditions: []MaintenanceCondition{{Metric: gearmetrics.LimitMetric(d.Metric), Limit: d.Limit}}}
		if d.Recurring == nil || strings.TrimSpace(d.Name) == "" {
			l.Conflicts = append(l.Conflicts, LegacyConflict{Target: target, Record: ref, Code: "service_definition_incomplete", Source: ref.Kind})
		}
		task := ServiceTask{MaintenanceTask: a, Name: d.Name}
		l.resolveImportedStart(&task, d, first[id], takeover, hasLog[d.ID])
		l.Tasks = append(l.Tasks, task)
	}
	if len(replaced) > 0 {
		return fmt.Errorf("unknown imported service")
	}
	return nil
}

func (d LegacyServiceInterval) oneOff() bool {
	return d.Recurring != nil && !*d.Recurring
}

// A correction can name a start or leave it to the surviving work. A cached
// date is evidence only if the original interval never had its own log.
func (l *ServiceLedger) resolveImportedStart(a *ServiceTask, d LegacyServiceInterval, work *ServiceEvent, takeover time.Time, hasLog bool) {
	var first time.Time
	if work != nil {
		first = work.At
	}
	cached := !hasLog && !d.LastServiceAt.IsZero()
	corrected := a.OperationID != ""
	// Decide from the definition before backdated work can move an inferred start.
	completed := a.OneOff && cached && (!corrected || d.oneOff() && (a.UnknownStart || a.Start.Equal(d.LastServiceAt)))
	switch {
	case corrected && !a.UnknownStart:
		// Older corrections could name a start without the separate flag.
		a.StartStated = true
	case cached && (first.IsZero() || !d.LastServiceAt.After(first)):
		a.Start, a.UnknownStart, a.StartStated = d.LastServiceAt, false, true
	case !first.IsZero():
		a.Start, a.UnknownStart, a.StartStated = first, false, false
	default:
		a.Start, a.UnknownStart, a.StartStated = takeover, true, false
	}
	// Older journals may already contain work after a correction. Keep that
	// entry visible and check its identity only when planning a write.
	if completed && corrected && work != nil {
		l.repeats = append(l.repeats, repeatedCompletion{a.ID, a.entry(), work.entry()})
		return
	}
	a.ImportedCompletion = completed
}

func (t ServiceTask) entry() ContradictingEntry {
	return ContradictingEntry{OperationID: t.OperationID, Target: t.Target, at: t.Start}
}

func (e ServiceEvent) entry() ContradictingEntry {
	return ContradictingEntry{OperationID: e.OperationID, Target: e.Target, at: e.At, order: e.Order}
}

func (l *ServiceLedger) validate() error {
	tasks := map[string]ServiceTask{}
	type definitionKey struct {
		target Target
		key    string
	}
	taskKeys := map[definitionKey]ContradictingEntry{}
	for i, a := range l.Tasks {
		if _, ok := tasks[a.ID]; ok {
			return contradiction(fmt.Errorf("duplicate task"), a.entry())
		}
		if a.Key != "" && !a.OneOff {
			k := definitionKey{a.Target, a.Key}
			if _, taken := taskKeys[k]; taken {
				return contradiction(fmt.Errorf("duplicate recurring task key for target"), a.entry(), taskKeys[k])
			}
			taskKeys[k] = a.entry()
		}
		tasks[a.ID] = a
		z, err := LoadZone(a.Zone)
		if err != nil {
			return err
		}
		if _, err := a.validate(z); err != nil {
			// Older clients accepted fractional whole-unit limits. Keep the
			// original definition and log accessible for explicit repair.
			if a.OperationID != "" {
				return contradiction(err, a.entry())
			}
			ref := LegacyReference{Kind: legacyInterval, ID: SourceTaskID(a.ID)}
			l.Conflicts = append(l.Conflicts, LegacyConflict{Target: a.Target, Record: ref, Code: "invalid_service_interval", Source: ref.Kind})
			a.InvalidDefinition = true
			l.Tasks[i] = a
			tasks[a.ID] = a
		}
	}
	events := map[string]bool{}
	completed := map[string]ContradictingEntry{}
	completedManually := map[string]bool{}
	for _, e := range l.Events {
		if events[e.ID] || e.At.IsZero() {
			return contradiction(fmt.Errorf("invalid service event"), e.entry())
		}
		events[e.ID] = true
		for _, id := range e.TaskIDs {
			a, ok := tasks[id]
			if !ok || !l.matchesTarget(a.Target, e.Target) || e.At.Before(a.Start) || a.InvalidDefinition && e.OperationID != "" {
				return contradiction(fmt.Errorf("invalid or already completed service task %q", id), e.entry(), a.entry())
			}
			if _, done := completed[id]; a.OneOff && (done || a.ImportedCompletion) {
				if e.OperationID != "" || a.OperationID != "" || a.ImportedCompletion || completedManually[id] {
					return contradiction(fmt.Errorf("already completed service task %q", id), e.entry(), completed[id])
				}
				l.Conflicts = append(l.Conflicts, LegacyConflict{Target: a.Target, Record: LegacyReference{Kind: legacyEvent, ID: e.ID}, Code: "repeated_service_completion", Source: legacyEvent})
			}
			completed[id] = e.entry()
			completedManually[id] = e.OperationID != ""
		}
	}
	series := map[string]Target{}
	keys := map[definitionKey]ContradictingEntry{}
	for _, s := range l.Series {
		k := definitionKey{s.Target, s.Key}
		if _, taken := keys[k]; taken {
			return contradiction(fmt.Errorf("duplicate measurement key for target"), ContradictingEntry{OperationID: s.OperationID, Target: s.Target}, keys[k])
		}
		keys[k] = ContradictingEntry{OperationID: s.OperationID, Target: s.Target}
		series[s.ID] = s.Target
	}
	for _, p := range l.Points {
		if !l.matchesTarget(series[p.SeriesID], p.Target) {
			return contradiction(fmt.Errorf("unknown or unrelated measurement series"), ContradictingEntry{OperationID: p.OperationID, Target: p.Target, at: p.At, order: int64(p.Order)})
		}
	}
	return nil
}
