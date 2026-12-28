package workshop

import (
	"fmt"
	"maps"
	"slices"
)

// Before the first selection-aware edit, journals evaluated the last
// version on each original record, then applied the transfers. Preserve
// exactly that starting point, including a manual balance masking a
// takeover. Later edits and merges act on the then-current result.
func (p *Projection) replayOpenings() error {
	j := p.journal
	p.openingSets = openingSets{}
	for target, balances := range p.Openings {
		for metric, opening := range balances {
			set := p.openingSets.get(openingKey{target, metric})
			set.selected = LegacyReference(target)
			set.options[set.selected] = openingCandidate{Opening: opening}
		}
	}
	replaced, revised, err := j.openingVersions()
	if err != nil {
		return err
	}
	for _, op := range j.recorded {
		e := j.effects[op.ID]
		if op.Kind != "opening" || replaced[op.ID] || e.OpeningSelection != nil {
			continue
		}
		for metric, value := range e.Balances {
			set := p.openingSets.get(openingKey{op.Target, metric})
			if set.selected.Kind == operationRecord {
				other := j.recorded[j.index[set.selected.ID]]
				return contradiction(fmt.Errorf("conflicting opening for %s on %s", metric, op.Target.ID), op.entry(), other.entry())
			}
			set.selected = LegacyReference{operationRecord, op.ID}
			b := openingEdit{op: op, effects: e}.balance(op.Target, value)
			set.options[set.selected] = openingCandidate{Opening: b}
			p.publishOpening(openingKey{op.Target, metric}, set)
		}
	}
	own := maps.Clone(p.Openings)
	if err := p.replayOpeningTransfers(); err != nil {
		return err
	}
	return p.projectShares(own, revised)
}

// A marker starts the new interpretation only for its own primary.
// Unmarked corrections on that primary may precede, never follow it.
func (j decodedJournal) openingVersions() (map[string]bool, map[Target]bool, error) {
	replaced := map[string]bool{}
	revised := map[Target]bool{}
	for _, op := range j.recorded {
		e := j.effects[op.ID]
		if e.OpeningSelection != nil {
			if e.Merge != nil {
				revised[e.Merge.transfer(op.Target).Target] = true
			} else {
				revised[op.Target] = true
			}
			continue
		}
		if op.Kind == "opening" && revised[op.Target] {
			return nil, nil, fmt.Errorf("missing opening selection")
		}
		if op.Supersedes == "" {
			continue
		}
		prior := j.recorded[j.index[op.Supersedes]]
		if prior.Kind == "opening" && (prior.Target != op.Target || revised[op.Target]) {
			return nil, nil, fmt.Errorf("missing opening selection")
		}
		if prior.Kind == "share" && prior.Target != op.Target {
			revised[op.Target] = true
		}
		replaced[op.Supersedes] = true
	}
	return replaced, revised, nil
}

func (p *Projection) publishOpening(k openingKey, set *openingSet) {
	candidate, found := set.options[set.selected]
	if !found {
		delete(p.Openings[k.target], k.metric)
		if len(p.Openings[k.target]) == 0 {
			delete(p.Openings, k.target)
		}
		return
	}
	if p.Openings[k.target] == nil {
		p.Openings[k.target] = map[Metric]Opening{}
	}
	b := candidate.Opening
	b.Target = k.target
	p.Openings[k.target][k.metric] = b
}

// Bind each live share at the position of its first version. A correction
// can change the amount but cannot move a share to a different opening.
func (j decodedJournal) openingShares() map[string]Operation {
	shares := map[string]Operation{}
	for _, op := range j.active {
		if op.Kind != "share" {
			continue
		}
		root := op
		for root.Supersedes != "" {
			root = j.recorded[j.index[root.Supersedes]]
		}
		shares[root.ID] = op
	}
	return shares
}

func (p *Projection) replayOpeningTransfers() error {
	j := p.journal
	shares := j.openingShares()
	merged := map[Target]bool{}
	for start := 0; start < len(j.recorded); {
		end := start + 1
		for end < len(j.recorded) && j.recorded[end].RequestID == j.recorded[start].RequestID {
			end++
		}
		batch := j.recorded[start:end]
		if err := p.applyOpeningBatch(batch, merged); err != nil {
			return err
		}
		for _, root := range batch {
			if share, ok := shares[root.ID]; ok {
				if err := p.bindOpeningShare(root.Target, share, merged[root.Target]); err != nil {
					return err
				}
			}
		}
		start = end
	}
	return nil
}

func (p *Projection) bindOpeningShare(target Target, op Operation, merged bool) error {
	for m := range p.journal.effects[op.ID].Balances {
		set := p.openingSets.get(openingKey{target, m})
		b, ok := set.options[set.selected]
		if !ok {
			if merged {
				return missingShareOpening(op, m, target)
			}
			continue
		}
		b.shares = append(b.shares, op.ID)
		set.options[set.selected] = b
	}
	return nil
}

func (p *Projection) applyOpeningBatch(batch []Operation, merged map[Target]bool) error {
	j := p.journal
	var edits []openingEdit
	for _, op := range batch {
		e := j.effects[op.ID]
		switch {
		case e.Merge != nil:
			t := e.Merge.transfer(op.Target)
			if e.OpeningSelection != nil && len(t.OpeningChoices) != len(OpeningChoicesNeeded(*p, t.Source, t.Target)) {
				return fmt.Errorf("unmatched opening choice on merge")
			}
			if err := p.transferOpenings(t); err != nil {
				return err
			}
			merged[t.Target] = true
		case e.Conversion != nil && e.Conversion.Action != "keep":
			if err := p.transferOpenings(e.Conversion.transfer()); err != nil {
				return err
			}
		case e.OpeningSelection != nil:
			if !merged[op.Target] || op.Supersedes != "" && j.recorded[j.index[op.Supersedes]].Kind != "opening" {
				return fmt.Errorf("unmatched opening selection")
			}
			edits = append(edits, openingEdit{op, e, j.effects[op.Supersedes]})
		}
	}
	return p.applyOpeningEdits(edits)
}

func (p *Projection) applyOpeningEdits(edits []openingEdit) error {
	if len(edits) == 0 {
		return nil
	}
	if err := p.openingSets.revise(edits, nil); err != nil {
		return err
	}
	for _, edit := range edits {
		for _, metric := range usageMetrics {
			k := openingKey{edit.op.Target, metric}
			if set := p.openingSets[k]; set != nil {
				p.publishOpening(k, set)
			}
		}
	}
	return nil
}

// applyOpenings remains the authority for validating transfer decisions.
// Track the corresponding evidence, including equal balances whose shares
// were accepted together, without crediting a second balance.
func (p *Projection) transferOpenings(t identityTransfer) error {
	if err := t.applyOpenings(p); err != nil {
		return err
	}
	for _, metric := range usageMetrics {
		k := openingKey{t.Source, metric}
		from := p.openingSets[k]
		if from == nil {
			continue
		}
		delete(p.openingSets, k)
		to := p.openingSets.get(openingKey{t.Target, metric})
		a, hasA := from.options[from.selected]
		b, hasB := to.options[to.selected]
		if hasA && (!hasB || t.OpeningChoices[metric] == "source") {
			to.selected = from.selected
		} else if hasA && hasB && sameOpening(a.Opening, b.Opening) {
			b.shares = append(b.shares, a.shares...)
			to.options[to.selected] = b
		}
		if t.merge {
			maps.Copy(to.options, from.options)
		} else if hasA && to.selected == from.selected {
			// A conversion does not make the discarded gear readings into
			// separate alternatives on the part.
			to.options[from.selected] = a
		}
	}
	return nil
}

// Effects binds shares to the selected evidence on every new merge.
// Without the marker an old journal compares the original balance to
// the final one, which can match an unrelated, later selection.
func (m *Merge) Effects() Effects {
	return Effects{Merge: m, OpeningSelection: &OpeningSelection{}}
}

func (p *Projection) projectShares(own map[Target]map[Metric]Opening, revised map[Target]bool) error {
	p.shares = map[shareKey]map[Metric]float64{}
	p.shareIDs = map[shareKey]map[Metric]string{}
	for _, op := range p.journal.active {
		if op.Kind != "share" {
			continue
		}
		e := p.journal.effects[op.ID]
		key := shareKey{p.holder(op.Target), e.Since.UTC()}
		for _, m := range slices.Sorted(maps.Keys(e.Balances)) {
			if revised[key.Target] {
				set := p.openingSets[openingKey{key.Target, m}]
				if set == nil || !slices.Contains(set.options[set.selected].shares, op.ID) {
					continue
				}
			} else if original, ok := own[op.Target][m]; ok && key.Target != op.Target && original.At.Equal(op.At) && !sameOpening(original, p.Openings[key.Target][m]) {
				continue
			}
			if err := p.confirmShare(op, key, m, e.Balances[m]); err != nil {
				return err
			}
		}
	}
	return nil
}

func missingShareOpening(op Operation, metric Metric, target Target) error {
	return &DependentOperationError{OperationID: op.ID, Reason: fmt.Sprintf("share for %s on %s has no opening at its time", metric, target.ID)}
}

func (p *Projection) confirmShare(op Operation, key shareKey, metric Metric, value float64) error {
	if p.shares[key] == nil {
		p.shares[key] = map[Metric]float64{}
		p.shareIDs[key] = map[Metric]string{}
	}
	if _, exists := p.shares[key][metric]; exists {
		return &DependentOperationError{OperationID: op.ID, Reason: fmt.Sprintf("duplicate share for %s on %s", metric, key.Target.ID)}
	}
	if !p.Openings[key.Target][metric].At.Equal(op.At) {
		return missingShareOpening(op, metric, key.Target)
	}
	p.shares[key][metric] = value
	p.shareIDs[key][metric] = op.ID
	return nil
}
