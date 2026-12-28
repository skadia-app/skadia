package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// References recorded on the destination after conversion still use the
// stable IDs of definitions and events first recorded on the source.
func (l ServiceLedger) matchesTarget(original, requested Target) bool {
	return original.ID != "" && requested.ID != "" && (original == requested || l.destinations[original] == requested)
}

// Only events already present at confirmation can be duplicates in that
// decision. Use the original identity for corrected events and keep every
// operation in the confirming request in scope, regardless of entry order.
type servicePairing struct {
	through  map[Target]int64
	recorded map[string]int64
}

func servicePairingAtConversion(j decodedJournal) servicePairing {
	var p servicePairing
	transfer := func(op Operation) bool {
		return op.Kind == "conversion" && op.Target.Kind == GearTarget || op.Kind == "merge"
	}
	for _, op := range j.active {
		if transfer(op) {
			if p.through == nil {
				p.through = map[Target]int64{}
			}
			p.through[op.Target] = op.Sequence
		}
	}
	if len(p.through) == 0 {
		return p
	}
	p.recorded = map[string]int64{}
	end := map[string]int64{}
	for _, op := range j.recorded {
		end[op.RequestID] = max(end[op.RequestID], op.Sequence)
		if op.Kind == "service" || op.Kind == "cost" {
			p.recorded[op.ID] = op.Sequence
		}
	}
	for _, op := range j.active {
		if transfer(op) {
			p.through[op.Target] = end[op.RequestID]
		}
	}
	return p
}

func (p servicePairing) merge(t identityTransfer, events []ConversionEvent) ([]ConversionEvent, []ConversionConflict) {
	cutoff, ok := p.through[t.Source]
	if !ok {
		return t.mergeEvents(events)
	}
	atConfirmation := events[:0]
	var later []ConversionEvent
	revised := map[LegacyReference]bool{}
	for _, e := range events {
		if e.Target == t.Target && e.Record.Kind == operationRecord && p.recorded[e.Record.ID] > cutoff {
			later = append(later, e)
			continue
		}
		atConfirmation = append(atConfirmation, e)
		for _, op := range e.revisions {
			if p.recorded[op] > cutoff {
				revised[e.Record] = true
			}
		}
	}
	resolved, issues := t.pairEvents(atConfirmation, revised)
	return append(resolved, later...), issues
}

func serviceRecord(e ServiceEvent) LegacyReference {
	if e.Legacy {
		return LegacyReference{Kind: legacyEvent, ID: e.ID}
	}
	return LegacyReference{Kind: operationRecord, ID: e.ID}
}

// ConversionEvents supplies the same stable identities to preview and
// replay, even after a correction of an imported event. An unkeyed task
// cannot rule out a suspected duplicate by display name alone. Events on
// the same calendar day of the current workshop zone are suspected pairs.
func (l ServiceLedger) ConversionEvents(costs CostLedger) []ConversionEvent {
	return l.conversionEvents(costs, l.zone)
}

func (l ServiceLedger) conversionEvents(costs CostLedger, zone *time.Location) []ConversionEvent {
	tasks, series := map[string]string{}, map[string]string{}
	for _, a := range l.Tasks {
		tasks[a.ID] = a.Key
	}
	for _, a := range l.Series {
		series[a.ID] = a.Key
	}
	events := make([]ConversionEvent, 0, len(l.Events)+len(l.Points))
	for _, e := range l.Events {
		record := ConversionEvent{Record: serviceRecord(e), Target: e.Target, Kind: "service", At: e.At, revisions: []string{e.OperationID}}
		if len(e.TaskIDs) == 1 {
			record.Key = tasks[e.TaskIDs[0]]
		}
		events = append(events, record)
	}
	for _, p := range l.Points {
		events = append(events, ConversionEvent{Record: LegacyReference{Kind: operationRecord, ID: p.ID}, Target: p.Target, Kind: "measurement", At: p.At, Key: series[p.SeriesID], revisions: []string{p.OperationID}})
	}
	return withCalendarDays(costs.ConversionEvents(events), zone)
}

func (l ServiceLedger) applyTransfer(t identityTransfer, costs CostLedger) (ServiceLedger, CostLedger, error) {
	source, target := t.Source, t.Target
	// Pair in the zone in effect at confirmation, as the preview did, so a
	// later change of the workshop zone cannot reopen the decision.
	zone := l.zone
	if t.zone != nil {
		zone = t.zone
	}
	resolved, issues := l.pairing.merge(t, l.conversionEvents(costs, zone))
	if len(issues) != 0 {
		return l, costs, fmt.Errorf("unresolved conversion: %s", issues[0].Code)
	}
	aliases := maps.Clone(l.Aliases)
	if aliases == nil {
		aliases = map[string]string{}
	}
	out := ServiceLedger{
		Aliases: aliases, destinations: maps.Clone(l.destinations), pairing: l.pairing,
		starts: maps.Clone(l.starts), origins: maps.Clone(l.origins),
		zone: l.zone, Conflicts: slices.Clone(l.Conflicts), repeats: l.repeats,
	}
	delete(out.destinations, source)
	for id, original := range out.origins {
		if original == source {
			out.origins[id] = target
		}
	}
	for i, c := range out.Conflicts {
		if c.Target == source {
			out.Conflicts[i].Target = target
		}
	}
	if err := out.convertDefinitions(l, source, target); err != nil {
		return l, costs, err
	}
	pairs := map[LegacyReference]LegacyReference{}
	for _, choice := range t.EventChoices {
		if choice.Decision == "same" {
			pairs[choice.Source] = choice.Target
		}
	}
	if err := out.convertEvents(l, source, target, pairs); err != nil {
		return l, costs, err
	}
	if t.merge {
		out.resolveStarts()
	}
	if err := out.validate(); err != nil {
		return l, costs, err
	}
	// Revalidation may rediscover existing legacy warnings.
	seen := map[LegacyConflict]bool{}
	out.Conflicts = slices.DeleteFunc(out.Conflicts, func(c LegacyConflict) bool {
		duplicate := seen[c]
		seen[c] = true
		return duplicate
	})
	charges, err := costs.applyTransfer(t, resolved)
	if err != nil {
		return l, costs, err
	}
	return out, charges, nil
}

func (out *ServiceLedger) convertDefinitions(l ServiceLedger, source, target Target) error {
	tasks := map[string]int{}
	series := map[string]ServiceSeries{}
	for _, a := range l.Tasks {
		if a.Target != source {
			if a.Target == target && a.Key != "" && !a.OneOff {
				tasks[a.Key] = len(out.Tasks)
			}
			out.Tasks = append(out.Tasks, a)
		}
	}
	for _, d := range l.Series {
		if d.Target != source {
			if d.Target == target {
				series[d.Key] = d
			}
			out.Series = append(out.Series, d)
		}
	}
	for _, a := range l.Tasks {
		if a.Target != source {
			continue
		}
		a.Target = target
		idx, exists := tasks[a.Key]
		if !exists || a.OneOff {
			out.Tasks = append(out.Tasks, a)
			continue
		}
		b := &out.Tasks[idx]
		if a.Zone != b.Zone || a.InvalidDefinition || b.InvalidDefinition || !slices.Equal(a.Conditions, b.Conditions) ||
			catalog.WarningPercent(a.WarningPercent) != catalog.WarningPercent(b.WarningPercent) {
			return fmt.Errorf("conflicting recurring task %q", a.Key)
		}
		// The earlier known start keeps all historical completions valid.
		out.rememberStart(*b, a)
		b.includeStart(a.Start, a.UnknownStart, a.StartStated)
		out.Aliases[a.ID] = b.ID
	}
	for _, d := range l.Series {
		if d.Target != source {
			continue
		}
		d.Target = target
		b, exists := series[d.Key]
		if !exists {
			out.Series = append(out.Series, d)
			continue
		}
		if d.Unit != b.Unit || d.Direction != b.Direction || (d.Limit == nil) != (b.Limit == nil) || d.Limit != nil && *d.Limit != *b.Limit {
			return fmt.Errorf("conflicting measurement definition %q", d.Key)
		}
		out.Aliases[d.ID] = b.ID
	}
	return nil
}

func (a *ServiceTask) includeStart(at time.Time, unknown, stated bool) {
	if a.UnknownStart && !unknown || a.UnknownStart == unknown && at.Before(a.Start) {
		a.Start, a.UnknownStart, a.StartStated = at, unknown, stated
	}
}

func (out *ServiceLedger) rememberStart(primary, other ServiceTask) {
	if out.starts == nil || other.UnknownStart {
		return
	}
	source, tracked := out.starts[primary.ID]
	if !tracked {
		// A native task's original start must survive a temporarily earlier log.
		source.combined, source.combinedStated = primary.Start, primary.StartStated
	}
	if other.Source() != nil && !other.StartStated {
		source.fromMergedLog = true
	} else if source.combined.IsZero() || other.Start.Before(source.combined) {
		source.combined, source.combinedStated = other.Start, other.StartStated
	}
	out.starts[primary.ID] = source
}

func mergedText(first, second string) string {
	if first == "" {
		return second
	}
	if second == "" || first == second {
		return first
	}
	return first + "\n" + second
}

func (out *ServiceLedger) convertEvents(l ServiceLedger, source, target Target, pairs map[LegacyReference]LegacyReference) error {
	merged := map[LegacyReference]ServiceEvent{}
	for _, e := range l.Events {
		if e.Target == source {
			e.Target = target
		}
		if len(e.TaskIDs) > 0 {
			ids := make([]string, 0, len(e.TaskIDs))
			seen := map[string]bool{}
			for _, id := range e.TaskIDs {
				id = cmp.Or(out.Aliases[id], id)
				if !seen[id] {
					ids = append(ids, id)
					seen[id] = true
				}
			}
			e.TaskIDs = ids
		}
		if to, ok := pairs[serviceRecord(e)]; ok {
			merged[to] = e
			out.Aliases[e.ID] = to.ID
			continue
		}
		out.Events = append(out.Events, e)
	}
	for i := range out.Events {
		e := &out.Events[i]
		if earlier, ok := merged[serviceRecord(*e)]; ok {
			e.TaskIDs = unionIDs(e.TaskIDs, earlier.TaskIDs)
			e.Description = mergedText(e.Description, earlier.Description)
			e.Notes = mergedText(e.Notes, earlier.Notes)
		}
	}
	readings := map[string]ServicePoint{}
	for _, p := range l.Points {
		if p.Target == source {
			p.Target = target
		}
		p.SeriesID = cmp.Or(out.Aliases[p.SeriesID], p.SeriesID)
		if to, ok := pairs[LegacyReference{Kind: operationRecord, ID: p.ID}]; ok {
			readings[to.ID] = p
			out.Aliases[p.ID] = to.ID
			continue
		}
		out.Points = append(out.Points, p)
	}
	for _, p := range out.Points {
		if earlier, ok := readings[p.ID]; ok && (p.SeriesID != earlier.SeriesID || p.Value != earlier.Value) {
			return fmt.Errorf("conflicting measurement values for %q", p.ID)
		}
	}
	return nil
}
