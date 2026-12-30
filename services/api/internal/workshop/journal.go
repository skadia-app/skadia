package workshop

import (
	"cmp"
	"container/list"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Operation is one immutable version of an atomic workshop action. Sequence
// records the account's entry order, including corrections. Order is the
// derived rank at At, shared by every effect of this action.
type Operation struct {
	ID         string          `json:"id"`
	RequestID  string          `json:"requestId"`
	Sequence   int64           `json:"sequence"`
	At         time.Time       `json:"at"`
	Order      int64           `json:"order"`
	Kind       string          `json:"kind"`
	Version    int             `json:"version"`
	Source     string          `json:"source"`
	Target     Target          `json:"target"`
	Data       json.RawMessage `json:"data"`
	Supersedes string          `json:"supersedes,omitempty"`
	BeforeID   string          `json:"beforeId,omitempty"`
	// Final tells readers of the history that the entry can be neither
	// corrected nor cancelled (Correctable). Only views fill it.
	Final bool `json:"final,omitempty"`
	// DisplayOrder numbers simultaneous entries before filtering and paging.
	// Order remains the internal rank used for placement and can be negative.
	DisplayOrder int `json:"displayOrder,omitempty"`
	// History supplies the current subject and combined values separately
	// from the immutable evidence. Neither is stored in the journal.
	EditTarget   *Target         `json:"editTarget,omitempty"`
	EditData     json.RawMessage `json:"editData,omitempty"`
	Origin       *RecordName     `json:"origin,omitempty"`
	EvidenceOnly bool            `json:"evidenceOnly,omitempty"`
	// An empty list means no metric of this share currently counts.
	ActiveShareMetrics []Metric `json:"activeShareMetrics,omitzero"`
}

type RecordName struct {
	Name   string `json:"name"`
	Number int64  `json:"number,omitempty"`
}

func (op Operation) entry() ContradictingEntry {
	return ContradictingEntry{OperationID: op.ID, Target: op.Target, at: op.At.UTC(), order: op.Order}
}

// Correctable reports whether a later entry may correct or cancel this one.
// Entries that create, join or convert records and decisions on proposals are
// permanent, since later entries refer to their outcome.
func (op Operation) Correctable() bool {
	switch op.Kind {
	case "takeover", "create", "approve", "conversion", "merge", "assignmentReview", "cancel":
		return false
	}
	return true
}

// vacated keeps the place of a correction chain at an instant it moved away
// from. It never appears in the effective history.
type vacated struct{}

type mergeRecord struct {
	target  Target
	request string
}

// Validation follows recording order. An earlier effective date does not
// undo a confirmation or authorize a correction before it was confirmed.
type journalRecords struct {
	seen     map[string]bool
	merges   map[Target]mergeRecord
	sequence int64
}

func (r *journalRecords) accept(op Operation) error {
	if op.ID == "" || r.seen[op.ID] || op.RequestID == "" || op.Sequence <= r.sequence ||
		op.At.IsZero() || op.Version != 1 || op.Kind == "" || op.Source == "" ||
		op.Target.Kind == "" || op.Target.ID == "" || !json.Valid(op.Data) {
		return fmt.Errorf("invalid workshop operation %q at sequence %d", op.ID, op.Sequence)
	}
	r.seen[op.ID] = true
	r.sequence = op.Sequence
	if op.Kind == "merge" {
		e, err := DecodeEffects(op)
		if err != nil {
			return err
		}
		r.merges[op.Target] = mergeRecord{Target{op.Target.Kind, e.Merge.PrimaryID}, op.RequestID}
	}
	return nil
}

// ActiveOperations returns the effective history without changing the audit
// records. A correction at the original instant inherits its predecessor's
// position unless it explicitly chooses another anchor. A correction that
// returns to an instant the chain left takes its former place there again.
// Cancelling an anchor does not move the entries that were placed alongside it.
func ActiveOperations(history []Operation) ([]Operation, error) {
	return make(correctionRoots).activeOperations(history)
}

// Only corrections need a mapping. The first version is its own root.
type correctionRoots map[string]string

func (roots correctionRoots) root(id string) string {
	return cmp.Or(roots[id], id)
}

func (roots correctionRoots) activeOperations(history []Operation) ([]Operation, error) {
	ordered := slices.Clone(history)
	slices.SortFunc(ordered, func(a, b Operation) int { return cmp.Compare(a.Sequence, b.Sequence) })
	records := journalRecords{seen: make(map[string]bool, len(history)), merges: map[Target]mergeRecord{}}
	live := make(map[string]*list.Element, len(history))
	byTime := map[time.Time]*list.List{}
	places := map[string]map[time.Time]*list.Element{}
	for _, op := range ordered {
		op.At = op.At.UTC()
		if err := records.accept(op); err != nil {
			return nil, err
		}
		root := op.ID
		if op.Supersedes != "" {
			root = roots.root(op.Supersedes)
			roots[op.ID] = root
		}
		bucket := byTime[op.At]
		if bucket == nil {
			bucket = list.New()
			byTime[op.At] = bucket
		}
		if op.Supersedes != "" {
			previous := live[op.Supersedes]
			if previous == nil {
				return nil, fmt.Errorf("inactive predecessor %q", op.Supersedes)
			}
			prior := previous.Value.(Operation)
			if !prior.Correctable() || !op.corrects(prior, records.merges) {
				return nil, contradiction(fmt.Errorf("incompatible predecessor %q", op.Supersedes), prior.entry())
			}
			delete(live, op.Supersedes)
			if op.Kind != "cancel" && op.BeforeID == "" && prior.At.Equal(op.At) {
				previous.Value = op
				live[op.ID] = previous
				continue
			}
			if op.Kind == "cancel" {
				byTime[prior.At].Remove(previous)
			} else {
				previous.Value = vacated{}
				if places[root] == nil {
					places[root] = map[time.Time]*list.Element{}
				}
				places[root][prior.At] = previous
			}
		}
		if op.Kind == "cancel" {
			if op.Supersedes == "" || op.BeforeID != "" {
				return nil, fmt.Errorf("invalid cancellation %q", op.ID)
			}
			continue
		}
		place := places[root][op.At]
		delete(places[root], op.At)
		switch {
		case op.BeforeID != "":
			anchor := live[op.BeforeID]
			if anchor == nil || !anchor.Value.(Operation).At.Equal(op.At) {
				return nil, fmt.Errorf("invalid order anchor %q", op.BeforeID)
			}
			if place != nil {
				bucket.Remove(place)
			}
			live[op.ID] = bucket.InsertBefore(op, anchor)
		case place != nil:
			place.Value = op
			live[op.ID] = place
		default:
			live[op.ID] = bucket.PushBack(op)
		}
	}
	times := make([]time.Time, 0, len(byTime))
	for at := range byTime {
		times = append(times, at)
	}
	slices.SortFunc(times, time.Time.Compare)
	out := make([]Operation, 0, len(live))
	for _, at := range times {
		var rank int64
		for e := byTime[at].Front(); e != nil; e = e.Next() {
			op, ok := e.Value.(Operation)
			if !ok {
				continue
			}
			rank++
			op.Order = rank
			out = append(out, op)
		}
	}
	return out, nil
}

// decodedJournal is a history whose payloads are decoded once for the whole
// replay. Keep the replaced versions needed to reconstruct earlier
// confirmations and the identity of each correction chain.
type decodedJournal struct {
	recorded    []Operation // Every version in recording order.
	active      []Operation // Live versions in order of effect.
	effects     map[string]Effects
	index       map[string]int // place of each version in recorded
	roots       correctionRoots
	importOrder []int64 // Ranks of service records without journal entries.
}

func openJournal(history []Operation) (decodedJournal, error) {
	j := decodedJournal{recorded: slices.Clone(history), effects: make(map[string]Effects, len(history)), index: make(map[string]int, len(history))}
	var err error
	j.roots = make(correctionRoots)
	if j.active, err = j.roots.activeOperations(history); err != nil {
		return j, err
	}
	slices.SortFunc(j.recorded, func(a, b Operation) int { return cmp.Compare(a.Sequence, b.Sequence) })
	live := make(map[string]bool, len(j.active))
	for _, op := range j.active {
		live[op.ID] = true
	}
	for i, op := range j.recorded {
		j.index[op.ID] = i
		if !live[op.ID] {
			switch op.Kind {
			case "service", "cost", "rotation", "opening", "cancel", "move", "work", "status":
			default:
				continue
			}
		}
		e, err := DecodeEffects(op)
		if err != nil {
			return j, err
		}
		e.measureByMovingTime()
		j.effects[op.ID] = e
	}
	if err := j.checkCrankVersions(); err != nil {
		return j, err
	}
	if len(j.recorded) > 0 {
		j.orderImports(j.effects[j.recorded[0].ID].Legacy)
	}
	return j, nil
}

// Only a cancellation can replace an entry of another kind.
func (op Operation) replacesKind(prior Operation) bool {
	return op.Kind == "cancel" || op.Kind == prior.Kind
}

// corrects reports whether an entry concerns the same item as the one it
// supersedes. A mounting of several parts may go on under another of them.
func (op Operation) corrects(prior Operation, merges map[Target]mergeRecord) bool {
	if !op.replacesKind(prior) {
		return false
	}
	if primary, merged := merges[prior.Target]; merged && prior.followsMerge() {
		return op.RequestID != primary.request && op.Target == primary.target
	}
	return op.Target == prior.Target || op.Kind == "move" && prior.Kind == "move" && op.Target.Kind == PartTarget && prior.Target.Kind == PartTarget
}

func (op Operation) followsMerge() bool {
	switch op.Kind {
	case "service", "cost", "opening", "share":
		return true
	case "move", "status":
		e, err := DecodeEffects(op)
		return err == nil && e.hasCrankLabel()
	}
	return false
}

// LeadPart puts a corrected mounting under the first part it still moves when
// the correction takes out the part that led it so far.
func LeadPart(op Operation) Operation {
	var body struct {
		Moves []Move `json:"moves"`
	}
	if op.Kind != "move" || op.Supersedes == "" || json.Unmarshal(op.Data, &body) != nil || len(body.Moves) == 0 ||
		slices.ContainsFunc(body.Moves, func(m Move) bool { return m.PartID == op.Target.ID }) {
		return op
	}
	op.Target = Target{PartTarget, body.Moves[0].PartID}
	return op
}
