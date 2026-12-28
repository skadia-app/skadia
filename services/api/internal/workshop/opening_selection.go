package workshop

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

// OpeningSelection distinguishes changes made against the merged item from
// old journal entries, which were evaluated on each record before transfer.
// Only the loss of a selected metric requires a replacement. A reference
// names a current operation version or the original target of a takeover.
type OpeningSelection struct {
	Replacements map[Metric]LegacyReference `json:"replacements,omitempty"`
}

var noOpening = LegacyReference{Kind: "none"}

type openingKey struct {
	target Target
	metric Metric
}

type openingCandidate struct {
	Opening // Target is the original record, even on a later correction.
	shares  []string
}

type openingSet struct {
	// When no opening is selected, the previous balance's cutoff still
	// bounds the unknown history, independently of the cancellation date.
	discardedAt time.Time
	selected    LegacyReference
	options     map[LegacyReference]openingCandidate
}

type openingSets map[openingKey]*openingSet

func (sets openingSets) get(k openingKey) *openingSet {
	if sets[k] == nil {
		sets[k] = &openingSet{options: map[LegacyReference]openingCandidate{}}
	}
	return sets[k]
}

type openingEdit struct {
	op       Operation
	effects  Effects
	previous Effects
}

// OpeningAlternative is a live version at the time of a replacement. The
// empty alternative has reference kind "none" and no balance.
type OpeningAlternative struct {
	Reference LegacyReference
	Opening
}

type openingChooser func(Operation, Metric, []OpeningAlternative) (LegacyReference, error)

// PlanOpenings writes the server's normalized selections to the new entries.
// The client supplies decisions only, never references in the journal payload.
func (p Projection) PlanOpenings(added []Operation, choose openingChooser) error {
	merged := p.mergePrimaries()
	var edits []openingEdit
	index := map[string]int{}
	for i, op := range added {
		if op.Kind != "opening" && op.Kind != "cancel" {
			continue
		}
		e, err := DecodeEffects(op)
		if err != nil || e.OpeningSelection != nil {
			return fmt.Errorf("invalid opening selection input")
		}
		if !merged[op.Target] {
			continue
		}
		edit, err := p.journal.openingEdit(op, e)
		if err != nil {
			return err
		}
		if edit.effects.OpeningSelection == nil {
			continue
		}
		edits = append(edits, edit)
		index[op.ID] = i
	}
	if len(edits) == 0 {
		return nil
	}
	sets := p.openingSets.copyFor(edits)
	if err := sets.revise(edits, choose); err != nil {
		return err
	}
	for _, edit := range edits {
		data, err := json.Marshal(edit.effects)
		if err != nil {
			return err
		}
		added[index[edit.op.ID]].Data = data
	}
	return nil
}

// A cancellation can concern many different kinds of entry. Only the
// server can identify cancellations that need to revisit a balance.
func (j decodedJournal) openingEdit(op Operation, e Effects) (openingEdit, error) {
	if op.Supersedes != "" {
		i, found := j.index[op.Supersedes]
		if !found || j.recorded[i].Kind != "opening" {
			if op.Kind == "opening" {
				return openingEdit{}, fmt.Errorf("incompatible opening predecessor")
			}
			return openingEdit{}, nil
		}
	}
	e.OpeningSelection = &OpeningSelection{}
	return openingEdit{op, e, j.effects[op.Supersedes]}, nil
}

func (original openingSets) copyFor(edits []openingEdit) openingSets {
	// The recorded projection is also used for the before/after comparison.
	sets := openingSets{}
	for _, edit := range edits {
		for _, metric := range usageMetrics {
			k := openingKey{edit.op.Target, metric}
			if old := original[k]; old != nil && sets[k] == nil {
				clone := *old
				clone.options = maps.Clone(old.options)
				sets[k] = &clone
			}
		}
	}
	return sets
}

// revise first replaces all versions in one atomic request. A sibling
// correction then offers its new value, and a sibling cancellation can
// never be chosen, regardless of the order of the changes.
func (sets openingSets) revise(edits []openingEdit, choose openingChooser) error {
	removed := map[openingKey]string{}
	for _, edit := range edits {
		if err := sets.apply(edit, removed); err != nil {
			return err
		}
	}
	for _, edit := range edits {
		used := 0
		for _, metric := range usageMetrics {
			k := openingKey{edit.op.Target, metric}
			if removed[k] != edit.op.ID {
				continue
			}
			if err := sets[k].replace(edit, metric, choose); err != nil {
				return err
			}
			used++
		}
		if used != len(edit.effects.OpeningSelection.Replacements) {
			return fmt.Errorf("unexpected opening replacement")
		}
	}
	return nil
}

func (sets openingSets) apply(edit openingEdit, removed map[openingKey]string) error {
	op := edit.op
	prev := LegacyReference{operationRecord, op.Supersedes}
	next := LegacyReference{operationRecord, op.ID}
	for _, metric := range usageMetrics {
		_, had := edit.previous.Balances[metric]
		value, has := edit.effects.Balances[metric]
		if !had && !has {
			continue
		}
		k := openingKey{op.Target, metric}
		set := sets.get(k)
		candidate, found := set.options[prev]
		if had && !found {
			// "None" excluded this entire line of evidence.
			continue
		}
		if !had {
			candidate.Target = op.Target
			if set.selected.Kind == operationRecord {
				return contradiction(fmt.Errorf("conflicting opening for %s", metric), op.entry(), ContradictingEntry{OperationID: set.selected.ID})
			}
		}
		delete(set.options, prev)
		if has {
			candidate.Opening = edit.balance(candidate.Target, value)
			set.options[next] = candidate
			if !had || set.selected == prev {
				set.selected = next
			}
		} else if set.selected == prev {
			removed[k] = op.ID
			set.discardedAt = candidate.At
			set.selected = LegacyReference{}
		}
	}
	return nil
}

func (set *openingSet) replace(edit openingEdit, metric Metric, choose openingChooser) error {
	s := edit.effects.OpeningSelection
	if choose != nil {
		ref, err := set.choose(edit.op, metric, choose)
		if err != nil {
			return err
		}
		if s.Replacements == nil {
			s.Replacements = map[Metric]LegacyReference{}
		}
		s.Replacements[metric] = ref
	}
	ref := s.Replacements[metric]
	if _, found := set.options[ref]; !found && ref != noOpening {
		return fmt.Errorf("missing or stale opening replacement for %s", metric)
	}
	if ref == noOpening {
		clear(set.options)
	}
	set.selected = ref
	return nil
}

func (edit openingEdit) balance(origin Target, value float64) Opening {
	return Opening{Target: origin, Value: value, At: edit.op.At.UTC(), Source: edit.op.Source, Estimated: edit.effects.Estimated}
}

func (s *openingSet) choose(op Operation, metric Metric, choose openingChooser) (LegacyReference, error) {
	if len(s.options) == 0 {
		return noOpening, nil
	}
	options := make([]OpeningAlternative, 0, len(s.options)+1)
	for ref, candidate := range s.options {
		options = append(options, OpeningAlternative{ref, candidate.Opening})
	}
	slices.SortFunc(options, func(a, b OpeningAlternative) int {
		return compareTargets(Target{a.Reference.Kind, a.Reference.ID}, Target{b.Reference.Kind, b.Reference.ID})
	})
	return choose(op, metric, append(options, OpeningAlternative{Reference: noOpening}))
}

// OpeningConflicts names the uses a changed merged balance would cover
// twice or omit. Without a balance, every recorded use counts directly.
func (p Projection) OpeningConflicts(before Projection, usage UsageIndex, target Target, metric Metric) []string {
	now, ok := p.Openings[target][metric]
	old := before.Openings[target][metric]
	if !ok || sameOpening(old, now) || !slices.ContainsFunc(p.transfers, func(t identityTransfer) bool { return t.merge && t.Target == target }) {
		return nil
	}
	conflict := usage.coveredUsage(now, metric, time.Time{}, nil).conflict
	var ids []string
	for u := range usage.Uses(CounterQuery{Target: target}) {
		covered := u.StartedAt.Before(now.At)
		if conflict && covered || !old.At.IsZero() && covered != u.StartedAt.Before(old.At) {
			ids = append(ids, u.ActivityID)
		}
	}
	return ids
}

func (e Effects) validateOpening(op Operation) error {
	if s := e.OpeningSelection; s != nil {
		if e.MergedEdit {
			return fmt.Errorf("unexpected combined opening and maintenance correction")
		}
		if err := s.validate(op, e.Merge); err != nil {
			return err
		}
	}
	if op.Kind != "opening" && op.Kind != "share" {
		return nil
	}
	if op.Kind == "share" && (e.Since.IsZero() || !e.Since.Before(op.At)) {
		return fmt.Errorf("share needs an earlier counter start")
	}
	if len(e.Balances) == 0 || !op.Target.valid() {
		return fmt.Errorf("missing opening balance")
	}
	for m, v := range e.Balances {
		if !validBalance(m, v) {
			return fmt.Errorf("invalid opening balance for %q", m)
		}
	}
	return nil
}

func (s OpeningSelection) validate(op Operation, merge *Merge) error {
	if merge != nil {
		if len(s.Replacements) != 0 {
			return fmt.Errorf("unexpected opening selection on merge")
		}
		return nil
	}
	if op.Kind != "opening" && op.Kind != "cancel" || !op.Target.valid() {
		return fmt.Errorf("unexpected opening selection")
	}
	for _, ref := range s.Replacements {
		if ref != noOpening && (ref.ID == "" || ref.Kind != operationRecord && ref.Kind != GearTarget && ref.Kind != PartTarget) {
			return fmt.Errorf("invalid opening reference")
		}
	}
	return nil
}

func (s *OpeningSelection) remap(r *remapper) {
	if s == nil {
		return
	}
	for metric, ref := range s.Replacements {
		if ref != noOpening && ref.Kind != operationRecord {
			r.required(ref.Kind, &ref.ID)
			s.Replacements[metric] = ref
		}
	}
}
