package workshop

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
