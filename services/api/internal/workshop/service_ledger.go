package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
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
	starts       map[string]serviceStart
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
	joint  bool
}

func (s *ServiceChange) compatible(prev *ServiceChange, aliases map[string]string) bool {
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
		return s.Point.SeriesID == cmp.Or(aliases[prev.Point.SeriesID], prev.Point.SeriesID)
	default:
		return s.Event != nil && prev.Event != nil
	}
}

// Resolve correction chains in recording order, including superseded
// definitions. References from earlier events survive a rename.
func (r *careReplay) recordServices(j decodedJournal, legacy LegacyServices) error {
	if r.serviceVersions == nil {
		var err error
		if r.sources, err = legacy.sources(); err != nil {
			return err
		}
		r.serviceVersions = map[string]serviceVersion{}
	}
	for _, op := range j.recorded {
		if op.Sequence <= r.through {
			continue
		}
		if err := r.recordService(op, j.effects[op.ID]); err != nil {
			return contradiction(err, op.entry())
		}
	}
	return nil
}

func (r *careReplay) recordService(op Operation, e Effects) error {
	prev, wasService := r.serviceVersions[op.Supersedes]
	if wasService && r.previous.Services.Aliases[prev.id] != "" {
		return fmt.Errorf("service evidence already merged")
	}
	joint := prev.joint || e.MergedEdit
	if wasService && !prev.change.allowsCancel() && r.sources[*prev.change.Legacy] != op.Target {
		// Only the new journal permits a correction on another target.
		joint = true
	}
	// Older journals could undo a correction and reveal the import.
	// Once marked, the source-only version is a permanent removal.
	if joint && !prev.change.allowsCancel() && (op.Kind == "cancel" || prev.change.Task == nil && prev.change.Event == nil) {
		return fmt.Errorf("cannot undo imported service replacement")
	}
	if op.Kind != "service" {
		return nil
	}
	next, err := r.serviceVersion(op, e.Service, prev)
	if err != nil {
		return err
	}
	next.joint = joint
	r.serviceVersions[op.ID] = next
	return nil
}

func (ref LegacyReference) serviceID() string {
	if ref.Kind == legacyInterval {
		return ref.JournalID()
	}
	return ref.ID
}

func (r *careReplay) serviceVersion(op Operation, s *ServiceChange, prev serviceVersion) (serviceVersion, error) {
	v := serviceVersion{id: op.ID, change: s}
	if op.Supersedes != "" {
		if prev.change == nil || !s.compatible(prev.change, r.previous.Services.Aliases) {
			return v, fmt.Errorf("incompatible service correction")
		}
		v.id = prev.id
	}
	if ref := s.Legacy; ref != nil {
		if op.Target != r.previous.current(r.sources[*ref]) {
			return v, fmt.Errorf("unknown or unrelated service source")
		}
		v.id = ref.serviceID()
		if r.previous.Services.Aliases[v.id] != "" {
			return v, fmt.Errorf("imported evidence already merged")
		}
	}
	return v, nil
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

func (r *careReplay) buildServices(j decodedJournal, legacy LegacyServices, takeover time.Time, zone string, work []AssemblyEvent, transfers []identityTransfer) (ServiceLedger, error) {
	l := ServiceLedger{Aliases: r.previous.Services.Aliases, origins: map[string]Target{}}
	if err := r.serviceDestinations(&l, transfers); err != nil {
		return l, err
	}
	l.pairing = servicePairingAtConversion(j)
	if err := r.recordServices(j, legacy); err != nil {
		return l, err
	}
	for _, op := range j.recorded {
		if v, ok := r.serviceVersions[op.ID]; ok && v.change.Event != nil && v.change.Legacy == nil {
			l.origins[v.id] = r.previous.holder(op.Target)
		}
	}
	prior := newServiceSnapshot(r.previous.Services)
	if err := r.addServices(j, &l, prior); err != nil {
		return l, err
	}
	l.addWork(j, work, prior.events)
	if err := r.importServices(&l, legacy, takeover, zone, prior, j.importOrder); err != nil {
		return l, err
	}
	err := l.validate()
	return l, err
}

func (r *careReplay) serviceDestinations(l *ServiceLedger, transfers []identityTransfer) error {
	for _, t := range transfers {
		// A future merge cannot make an earlier cross-item reference valid.
		if t.merge && !r.legacy {
			continue
		}
		if l.destinations == nil {
			l.destinations = map[Target]Target{}
		}
		if _, exists := l.destinations[t.Source]; exists {
			return fmt.Errorf("duplicate service conversion")
		}
		l.destinations[t.Source] = t.Target
	}
	return nil
}

// An untouched version keeps the complete values confirmed at the last
// merge, including selections and text contributed by the other evidence.
type serviceSnapshot struct {
	events   map[string]ServiceEvent
	tasks    map[string]ServiceTask
	replaced map[LegacyReference]Target
}

func newServiceSnapshot(l ServiceLedger) serviceSnapshot {
	s := serviceSnapshot{events: map[string]ServiceEvent{}, tasks: map[string]ServiceTask{}, replaced: map[LegacyReference]Target{}}
	for _, e := range l.Events {
		s.events[e.ID] = e
	}
	for _, a := range l.Tasks {
		s.tasks[a.ID] = a
	}
	return s
}

func (r *careReplay) addServices(j decodedJournal, l *ServiceLedger, prior serviceSnapshot) error {
	for _, op := range j.active {
		if op.Kind != "service" {
			continue
		}
		v := r.serviceVersions[op.ID]
		id, s := v.id, v.change
		subject := r.previous.holder(op.Target)
		if ref := s.Legacy; ref != nil {
			if _, exists := prior.replaced[*ref]; exists {
				return contradiction(fmt.Errorf("duplicate service correction"), op.entry())
			}
			prior.replaced[*ref] = subject
		}
		if l.Aliases[id] != "" {
			continue
		}
		prior.append(l, op, v, subject, r.through)
	}
	return nil
}

func (prior serviceSnapshot) append(l *ServiceLedger, op Operation, v serviceVersion, subject Target, through int64) {
	id, s := v.id, v.change
	switch {
	case s.Task != nil:
		a := ServiceTask{MaintenanceTask: s.Task.task(id, subject), OperationID: op.ID, Name: s.Task.Name, Key: s.Task.Key, UnknownStart: s.Task.UnknownStart, StartStated: s.Task.StartStated}
		if old := prior.tasks[id]; old.OperationID == op.ID && s.Legacy == nil {
			a = old
		}
		l.Tasks = append(l.Tasks, a)
	case s.Event != nil:
		e := ServiceEvent{ServiceWork: *s.Event, Legacy: s.Legacy != nil, ID: id, OperationID: op.ID, Target: subject, At: op.At, Order: op.Order}
		if old := prior.events[id]; old.OperationID == op.ID {
			e.ServiceWork = old.ServiceWork
			e.Target = old.Target
		}
		l.Events = append(l.Events, e)
	case s.Series != nil:
		l.Series = append(l.Series, ServiceSeries{MeasurementSeries: s.Series.series(id, subject), OperationID: op.ID, Name: s.Series.Name})
	case s.Point != nil:
		p := MeasurementPoint{ID: id, SeriesID: s.Point.SeriesID, At: op.At, Order: int(op.Order), Value: *s.Point.Value}
		if op.Sequence <= through {
			p.SeriesID = cmp.Or(l.Aliases[p.SeriesID], p.SeriesID)
		}
		l.Points = append(l.Points, ServicePoint{MeasurementPoint: p, OperationID: op.ID, Target: subject})
	}
}

func (d LegacyServiceInterval) oneOff() bool {
	return d.Recurring != nil && !*d.Recurring
}

// A correction can name a start or leave it to the surviving work. A cached
// date is evidence only if the original interval never had its own log.
func (l *ServiceLedger) resolveImportedStart(a *ServiceTask, source serviceStart, work *ServiceEvent) {
	var first time.Time
	if work != nil {
		first = work.At
	}
	d := source.interval
	cached := !source.hasLog && !d.LastServiceAt.IsZero()
	corrected := a.OperationID != ""
	// Decide from the definition before backdated work can move an inferred start.
	completed := a.OneOff && cached && (!corrected || d.oneOff() && (source.stated.IsZero() || source.stated.Equal(d.LastServiceAt)))
	switch {
	case !source.stated.IsZero():
		// Older corrections could name a start without the separate flag.
		a.Start, a.UnknownStart, a.StartStated = source.stated, false, true
	case cached && (first.IsZero() || !d.LastServiceAt.After(first)):
		a.Start, a.UnknownStart, a.StartStated = d.LastServiceAt, false, true
	case !first.IsZero():
		a.Start, a.UnknownStart, a.StartStated = first, false, false
	default:
		a.Start, a.UnknownStart, a.StartStated = source.takeover, true, false
	}
	// Older journals may already contain work after a correction. Keep that
	// entry visible and check its identity only when planning a write.
	if completed && corrected && work != nil {
		l.repeats = append(l.repeats, repeatedCompletion{a.ID, work.ID, a.entry(), work.entry()})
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
