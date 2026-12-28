package workshop

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// LegacyServices is immutable takeover evidence. The captured zone belongs to
// the imported deadlines even after a later reporting zone change.
type LegacyServices struct {
	Zone      string                  `json:"zone"`
	Intervals []LegacyServiceInterval `json:"intervals"`
	Events    []LegacyServiceEvent    `json:"events"`
}

type LegacyServiceInterval struct {
	ID            string    `json:"id"`
	PartID        string    `json:"partId"`
	Name          string    `json:"name"`
	IntervalType  string    `json:"intervalType"`
	Metric        Metric    `json:"metric"`
	Limit         float64   `json:"limit"`
	Recurring     *bool     `json:"recurring"`
	LastServiceAt time.Time `json:"lastServiceAt,omitzero"`
	LastDistanceM *float64  `json:"lastDistanceM"`
	LastValue     *float64  `json:"lastValue"`
	NextDueAt     time.Time `json:"nextDueAt,omitzero"`
}

// MetricSnapshot and distance are observations taken at entry time. They
// cannot establish the counter at a backdated service. Monetary evidence
// remains in LegacyCost, keyed by the same service ID.
type LegacyServiceEvent struct {
	ID             string          `json:"id"`
	PartID         string          `json:"partId"`
	IntervalID     string          `json:"intervalId,omitempty"`
	At             time.Time       `json:"at"`
	DistanceM      *float64        `json:"distanceM"`
	Description    *string         `json:"description"`
	Notes          *string         `json:"notes"`
	MetricSnapshot json.RawMessage `json:"metricSnapshot"`
	CreatedAt      time.Time       `json:"createdAt,omitzero"`
	ReceiptIDs     []string        `json:"receiptIds,omitempty"`
}

func (s *LegacyServices) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	for i := range s.Intervals {
		v := &s.Intervals[i]
		r.ref(legacyInterval, &v.ID)
		r.ref(PartTarget, &v.PartID)
	}
	for i := range s.Events {
		v := &s.Events[i]
		r.ref(legacyEvent, &v.ID)
		r.ref(PartTarget, &v.PartID)
		r.ref(legacyInterval, &v.IntervalID)
		r.refs(legacyDocument, v.ReceiptIDs)
	}
	return r.err
}

// A first correction at the original time occupies the import's place,
// ahead of native entries. An explicit insertion inherits the anchor's
// place, not the other way round. Remember places even if the anchor
// later moves or is cancelled, just as the journal does for native work.
func (j decodedJournal) importPlaces(events []LegacyServiceEvent) map[string]int {
	positions := map[string]int{}
	for i, event := range events {
		positions[event.ID] = i + 1
	}
	type place struct {
		root string
		at   time.Time
	}
	slots := map[place]int{}
	byID := map[string]int{}
	for _, op := range j.recorded {
		key := place{j.roots.root(op.ID), op.At.UTC()}
		if op.BeforeID != "" {
			slots[key] = byID[op.BeforeID]
		} else if op.Supersedes == "" {
			e := j.effects[op.ID]
			if e.MergedEdit && e.Service != nil && e.Service.Legacy != nil && e.Service.Event != nil {
				if pos := positions[e.Service.Legacy.ID]; pos != 0 && events[pos-1].At.Equal(op.At) {
					slots[key] = pos
				}
			}
		}
		byID[op.ID] = slots[key]
	}
	return byID
}

// Preserve the journal's relative order inside each import place. Assign
// ranks backwards so that a new correction does not renumber later mounts.
func (j *decodedJournal) orderImports(legacy *Takeover) {
	if legacy == nil || len(legacy.Evidence.Services.Events) == 0 {
		return
	}
	events := legacy.Evidence.Services.Events
	places := j.importPlaces(events)
	groups := map[int][]int{}
	for i, op := range j.active {
		if pos := places[op.ID]; pos != 0 {
			groups[pos] = append(groups[pos], i)
		}
	}
	j.importOrder = make([]int64, len(events))
	var rank int64
	for pos := len(events); pos > 0; pos-- {
		group := groups[pos]
		j.importOrder[pos-1] = rank - 1
		rank -= int64(max(1, len(group)))
		for offset, i := range group {
			j.active[i].Order = rank + int64(offset)
		}
	}
	if len(groups) > 0 {
		slices.SortFunc(j.active, func(a, b Operation) int {
			return compareBoundary(a.At, a.Order, b.At, b.Order)
		})
	}
}

// A source is identified by its table and row, never by the display
// name or by the name of the item that now holds it.
func (s LegacyServices) sources() (map[LegacyReference]Target, error) {
	out := map[LegacyReference]Target{}
	add := func(ref LegacyReference, partID string) error {
		if ref.ID == "" || partID == "" || out[ref].ID != "" {
			return fmt.Errorf("invalid imported service identity")
		}
		out[ref] = Target{PartTarget, partID}
		return nil
	}
	for _, e := range s.Events {
		if err := add(LegacyReference{legacyEvent, e.ID}, e.PartID); err != nil {
			return nil, err
		}
	}
	for _, d := range s.Intervals {
		if err := add(LegacyReference{legacyInterval, d.ID}, d.PartID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Keep the evidence for the start separate from the resolved date. After
// pairing two logs the surviving work can have a different timestamp.
type serviceStart struct {
	interval *LegacyServiceInterval
	takeover time.Time
	stated   time.Time
	hasLog   bool
	// A recurring task joined into this interval may establish an earlier
	// start independently of the first surviving service.
	combined       time.Time
	combinedStated bool
	fromMergedLog  bool
}

func (r *careReplay) importServices(l *ServiceLedger, s LegacyServices, takeover time.Time, zone string, prior serviceSnapshot, order []int64) error {
	if len(s.Intervals) > 0 && takeover.IsZero() {
		return fmt.Errorf("missing takeover time for services")
	}
	hasLog := r.importEvents(l, s.Events, prior, order)
	if len(s.Intervals) == 0 {
		return nil
	}
	l.starts = make(map[string]serviceStart, len(s.Intervals))
	corrected := map[string]ServiceTask{}
	for _, a := range l.Tasks {
		if previous, ok := r.previous.Services.starts[a.ID]; ok && prior.tasks[a.ID].OperationID == a.OperationID {
			l.starts[a.ID] = previous
		} else if a.Source() != nil {
			corrected[a.ID] = a
		}
	}
	for i, d := range s.Intervals {
		ref := LegacyReference{legacyInterval, d.ID}
		id := ref.JournalID()
		if _, retained := l.starts[id]; !retained {
			source := serviceStart{interval: &s.Intervals[i], takeover: takeover, hasLog: hasLog[d.ID]}
			if task, ok := corrected[id]; ok && !task.UnknownStart {
				source.stated = task.Start
			}
			l.starts[id] = source
		}
		if prior.replaced[ref].ID != "" || l.Aliases[id] != "" {
			continue
		}
		l.Tasks = append(l.Tasks, r.importedTask(l, d, cmp.Or(s.Zone, zone)))
	}
	l.resolveStarts()
	return nil
}

func (l *ServiceLedger) resolveStarts() {
	if len(l.starts) == 0 {
		return
	}
	l.repeats = nil
	first := l.firstService()
	for i, a := range l.Tasks {
		source, ok := l.starts[a.ID]
		if !ok {
			continue
		}
		task, work := &l.Tasks[i], first[a.ID]
		if source.interval == nil {
			task.Start, task.StartStated = source.combined, source.combinedStated
		} else {
			l.resolveImportedStart(task, source, work)
			if !source.combined.IsZero() {
				task.includeStart(source.combined, false, source.combinedStated)
			}
		}
		if source.fromMergedLog && work != nil {
			task.includeStart(work.At, false, false)
		}
	}
}

func (r *careReplay) importEvents(l *ServiceLedger, events []LegacyServiceEvent, prior serviceSnapshot, order []int64) map[string]bool {
	hasLog := map[string]bool{}
	for i, e := range events {
		if e.IntervalID != "" {
			hasLog[e.IntervalID] = true
		}
		if prior.replaced[LegacyReference{legacyEvent, e.ID}].ID != "" || l.Aliases[e.ID] != "" {
			continue
		}
		old, ok := prior.events[e.ID]
		if !ok || old.OperationID != "" {
			old = r.importedEvent(e, int64(i-len(events)))
		}
		if len(order) > 0 {
			old.Order = order[i]
		}
		l.Events = append(l.Events, old)
	}
	slices.SortFunc(l.Events, func(a, b ServiceEvent) int { return compareBoundary(a.At, a.Order, b.At, b.Order) })
	return hasLog
}

func (l *ServiceLedger) firstService() map[string]*ServiceEvent {
	first := map[string]*ServiceEvent{}
	for i := range l.Events {
		for _, id := range l.Events[i].TaskIDs {
			if first[id] == nil {
				first[id] = &l.Events[i]
			}
		}
	}
	return first
}

func (r *careReplay) importedTask(l *ServiceLedger, d LegacyServiceInterval, zone string) ServiceTask {
	ref := LegacyReference{legacyInterval, d.ID}
	target := r.previous.current(Target{PartTarget, d.PartID})
	if d.Recurring == nil || strings.TrimSpace(d.Name) == "" {
		l.Conflicts = append(l.Conflicts, LegacyConflict{Target: target, Record: ref, Code: "service_definition_incomplete", Source: ref.Kind})
	}
	a := MaintenanceTask{ID: ref.JournalID(), Target: target, Zone: zone, OneOff: d.oneOff(),
		Conditions: []MaintenanceCondition{{Metric: gearmetrics.LimitMetric(d.Metric), Limit: d.Limit}}}
	return ServiceTask{MaintenanceTask: a, Name: d.Name}
}

func (r *careReplay) importedEvent(e LegacyServiceEvent, order int64) ServiceEvent {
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
	return ServiceEvent{ServiceWork: work, Legacy: true, ID: e.ID, Target: r.previous.holder(Target{PartTarget, e.PartID}), At: e.At, Order: order}
}
