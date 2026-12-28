package database

import (
	"cmp"
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x *workshopSelection) evidence() error {
	q, v := x.q, x.v
	if q.Part == "" && q.Gear == "" {
		return nil
	}
	target := workshopGear(q.Gear)
	if q.Part != "" {
		target = workshopPart(q.Part)
	}
	var interval workshop.Window
	if q.Interval != "" {
		start, err := time.Parse(time.RFC3339Nano, q.Interval)
		if err != nil {
			return invalidWorkshop(WorkshopInvalidQuery, err)
		}
		// A mounting first, then a span at a position within it.
		spans := make([]workshop.Span, 0, len(x.mounts[q.Part])+len(x.effective[q.Part]))
		for _, m := range x.mounts[q.Part] {
			spans = append(spans, m.Span)
		}
		for _, s := range append(spans, x.effective[q.Part]...) {
			if s.Start.Equal(start) && x.matchSpan(s) && v.Range.Overlaps(s.Window()) {
				interval = v.Range.Clip(s.Window())
				v.IntervalTotals, err = x.usage.index.Counters(workshop.CounterQuery{Target: target, Mode: workshop.Period, Start: interval.Start, End: interval.End,
					Openings: x.projection.Openings[target]})
				if err != nil {
					return err
				}
				break
			}
		}
		if interval.Start.IsZero() {
			return ErrWorkshopTarget
		}
	}
	// Inspect all role overrides for the requested page, without repeating
	// the assignment scan for each activity.
	type key struct{ activity, gear string }
	page := map[key]int{}
	// Preserve a suppressed parent assignment in the gear evidence only. Its
	// readings explain the exclusion, even if the legs are outside the period.
	uses := x.usage.uses
	for i := range uses {
		u := uses[i]
		if q.Order == "desc" {
			u = uses[len(uses)-1-i]
		}
		if u.Target != target || !x.matchGear(u.GearID) || !v.Range.Contains(u.StartedAt) || !interval.Contains(u.StartedAt) {
			continue
		}
		// A chosen interval decides the location, even where its
		// position was not documented yet.
		if q.Part != "" && q.Position != "" && q.Position != u.Position && interval.Start.IsZero() {
			continue
		}
		if !x.include("evidence", &v.Counts.Evidence) {
			continue
		}
		e := WorkshopEvidence{Target: u.Target, GearID: u.GearID, Position: u.Position, ActivityID: u.ActivityID,
			FirstActivityID: u.FirstActivityID, SessionID: u.SessionID, StartedAt: u.StartedAt, EndedAt: u.EndedAt, Suppressed: u.Suppressed,
			Provisional: u.Provisional, Readings: map[workshop.Metric]workshop.Reading{}}
		for _, metric := range workshop.UsageMetrics() {
			e.Readings[metric] = u.Reading(metric)
			if !u.Suppressed && u.StartedAt.Before(x.projection.Openings[target][metric].At) {
				e.CoveredByOpening = append(e.CoveredByOpening, metric)
			}
		}
		page[key{u.ActivityID, u.GearID}] = len(v.Evidence)
		v.Evidence = append(v.Evidence, e)
	}
	if len(page) > 0 {
		for _, a := range x.assignments {
			if a.DistanceMOverride == nil && a.MovingTimeSOverride == nil {
				continue
			}
			if i, ok := page[key{a.ActivityID, a.GearID}]; ok {
				e := &v.Evidence[i]
				e.Overrides = append(e.Overrides, WorkshopOverride{AssignmentID: a.AssignmentID, RoleKey: a.RoleKey, DistanceM: a.DistanceMOverride, MovingTimeS: a.MovingTimeSOverride})
			}
		}
	}
	return nil
}

func (x *workshopSelection) conflicts() {
	q, v := x.q, x.v
	v.Proposals = []WorkshopProposal{}
	for _, r := range x.proposals {
		if q.Part != "" || q.Gear != "" && q.Gear != r.GearID || q.Activity != "" && q.Activity != r.ActivityID {
			continue
		}
		if x.include("proposals", &v.Counts.Proposals) {
			v.Proposals = append(v.Proposals, r)
		}
	}
	for _, c := range x.usage.conflicts {
		if !x.matchGear(c.GearID) || !v.Range.Contains(c.StartedAt) {
			continue
		}
		if q.Part != "" {
			loc := x.location(workshopPart(q.Part), c.StartedAt)
			if c.GearID != loc.GearID || q.Position != "" && q.Position != loc.Position {
				continue
			}
		}
		if x.include("conflicts", &v.Counts.Conflicts) {
			v.Conflicts = append(v.Conflicts, c)
		}
	}
	if x.projection.Legacy == nil {
		return
	}
	review := x.projection.NewLegacyReview(x.usage.index, x.usage.conflicts)
	for _, c := range slices.Concat(x.projection.Legacy.Conflicts, x.projection.Services.Conflicts) {
		if !x.legacyOpen(review, c) {
			continue
		}
		if q.Part != "" && c.Target != workshopPart(q.Part) {
			continue
		}
		if q.Gear != "" && c.Target != workshopGear(q.Gear) && !x.selected[c.Target] {
			continue
		}
		if x.include("legacyConflicts", &v.Counts.LegacyConflicts) {
			v.LegacyConflicts = append(v.LegacyConflicts, review.Described(c))
		}
	}
	for _, c := range x.unplacedPositions() {
		if q.Part != "" && c.Target != workshopPart(q.Part) || q.Gear != "" && c.Target != workshopGear(q.Gear) {
			continue
		}
		if x.include("legacyConflicts", &v.Counts.LegacyConflicts) {
			v.LegacyConflicts = append(v.LegacyConflicts, c.Described())
		}
	}
}

// legacyOpen reports whether a review point still needs the user. A deleted
// receipt has nothing left to sort, and an unconfirmed item ends with its
// confirmation or removal. The history answers the others.
func (x *workshopSelection) legacyOpen(review *workshop.LegacyReview, c workshop.LegacyConflict) bool {
	switch c.Code {
	case "cost_review":
		return !x.deletedReceipts[c.Record.ID] && review.Open(c)
	case "unconfirmed_item":
		return x.byTarget[c.Target].Review == workshop.ReviewPending
	}
	return review.Open(c)
}

// unplacedPositions lists gear, or an assembly in storage, whose layout has
// a place for mounted parts that hold none yet. The takeover placed every
// part its evidence decided; the rest wait for the user, in a single review
// point per gear that ends once each part has its position. A part whose
// type the layout has no position for is not listed: no position could
// resolve it.
func (x *workshopSelection) unplacedPositions() []workshop.LegacyConflict {
	var out []workshop.LegacyConflict
	seen := map[workshop.Target]bool{}
	for _, span := range x.projection.Timeline.Direct {
		parent := directParent(span)
		if !span.End.IsZero() || !x.needsPosition(span, x.v.Now, false) {
			continue
		}
		// A part inside an assembly is listed with the gear it sits on.
		target := parent
		for _, s := range x.effective[span.PartID] {
			if span.ParentID != "" && s.End.IsZero() && s.GearID != "" {
				target = workshopGear(s.GearID)
			}
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		kind := "gear"
		if target.Kind == workshop.PartTarget {
			kind = "gear_components"
		}
		out = append(out, workshop.LegacyConflict{Target: target, Record: workshop.LegacyReference{Kind: kind, ID: target.ID}, Code: workshop.LegacyPositionsUnresolved, Source: "workshop"})
	}
	slices.SortFunc(out, func(a, b workshop.LegacyConflict) int {
		return cmp.Or(cmp.Compare(a.Target.Kind, b.Target.Kind), cmp.Compare(a.Target.ID, b.Target.ID))
	})
	return out
}

// Merged records are absent from the selectable inventory. Supply their
// names only for entries on the requested page.
func (s *workshopSnapshot) withOrigin(op workshop.Operation) workshop.Operation {
	if _, merged := s.projection.Merges[op.Target]; merged {
		if item, ok := s.byTarget[op.Target]; ok {
			op.Origin = &WorkshopName{Name: item.Name, Number: item.Number}
		}
	}
	return op
}

func (x *workshopSelection) operations() error {
	var edits workshop.Corrections
	if x.q.Section == "operations" {
		edits = x.projection.Corrections()
	}
	v := x.v
	moves := map[string][]workshop.Move{}
	for _, change := range x.projection.Changes {
		moves[change.ID] = slices.Clone(change.Moves)
	}
	// Include work recorded alongside a swap on each affected part.
	for _, event := range x.projection.Assembly.Events {
		moves[event.ChangeID] = append(moves[event.ChangeID], workshop.Move{PartID: event.PartID}, workshop.Move{PartID: event.ParentID})
	}
	ops := x.projection.Operations
	for i := range ops {
		index := i
		if x.q.Order == "desc" {
			index = len(ops) - 1 - i
		}
		op := ops[index]
		if !v.Range.Contains(op.At) || !x.affects(op, moves[op.ID]) {
			continue
		}
		if !x.include("operations", &v.Counts.Operations) {
			continue
		}
		// The archived takeover includes the whole account, including historical
		// receipts. Only its occurrence belongs in the shared timeline.
		if op.Kind == "takeover" {
			op.Data = json.RawMessage("{}")
		}
		op, err := edits.History(op)
		if err != nil {
			return err
		}
		op.DisplayOrder = historyEntryNumber(ops, index)
		v.Operations = append(v.Operations, x.withOrigin(op))
	}
	return nil
}

// Only materialized rows need a number. Find the start of the instant in
// the full ascending history, even on a descending page of a single item.
func historyEntryNumber(ops []workshop.Operation, index int) int {
	at := ops[index].At
	if index > 0 && ops[index-1].At.Equal(at) {
		first := sort.Search(index, func(i int) bool { return !ops[i].At.Before(at) })
		return index - first + 1
	}
	if index+1 < len(ops) && ops[index+1].At.Equal(at) {
		return 1
	}
	return 0
}

// readings names the measurement series behind the readings of the page. A
// reading itself stores only the ID of its series.
func (x *workshopSelection) readings() error {
	v := x.v
	var ids []string
	for _, op := range v.entries() {
		if op.Kind != "service" {
			continue
		}
		// A separate reading can now belong to a combined series. Keep
		// the original definition for the audit trail on the same page.
		for _, data := range []json.RawMessage{op.Data, op.EditData} {
			if data == nil {
				continue
			}
			op.Data = data
			e, err := workshop.DecodeEffects(op)
			if err != nil {
				return err
			}
			if p := e.Service.Point; p != nil {
				ids = append(ids, p.SeriesID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	series, err := workshop.MeasuredSeries(x.history)
	if err != nil {
		return err
	}
	v.MeasurementSeries = map[string]workshop.SeriesDefinition{}
	for _, id := range ids {
		if d, ok := series[id]; ok {
			v.MeasurementSeries[id] = d
		}
	}
	return nil
}

// A transfer belongs on both equipment timelines. Trace the selected part's
// parent chain on both sides of the atomic change for indirect moves too.
func (x *workshopSelection) affects(op workshop.Operation, moves []workshop.Move) bool {
	q := x.q
	if q.Part == "" && q.Gear == "" && q.Activity == "" {
		return true
	}
	if op.Target.Kind == workshop.GearTarget {
		return q.Part == "" && (x.matchGear(op.Target.ID) || x.matchGear(x.projection.Merges[op.Target].ID))
	}
	if op.Target.Kind != workshop.PartTarget {
		return false
	}
	for _, order := range []int64{op.Order - 1, op.Order} {
		at := func(id string) workshop.Availability {
			return x.projection.Lifecycle.AtOrder(workshopPart(id), op.At, order)
		}
		if q.Part == "" {
			if x.matchGear(at(cmp.Or(x.projection.Merges[op.Target].ID, op.Target.ID)).GearID) {
				return true
			}
			for _, m := range moves {
				if x.matchGear(at(m.PartID).GearID) {
					return true
				}
			}
			continue
		}
		loc := at(q.Part)
		if (q.Gear != "" || x.activityGear != nil) && !x.matchGear(loc.GearID) {
			continue
		}
		if op.Target == workshopPart(q.Part) || x.projection.Merges[op.Target] == workshopPart(q.Part) {
			return true
		}
		if len(moves) == 0 {
			continue
		}
		for id := q.Part; id != ""; id = at(id).ParentID {
			for _, m := range moves {
				if m.PartID == id {
					return true
				}
			}
		}
	}
	return false
}

// A cancelled transfer no longer appears in the effective graph. Keep all
// versions in the correction trail when any version touches the selected
// equipment or part. Use the original destination as well as today's replay.
func (x *workshopSelection) audit() error {
	roots := map[string]string{}
	included := map[string]bool{}
	for _, op := range x.history {
		if op.Supersedes == "" {
			continue
		}
		root := roots[op.Supersedes]
		if root == "" {
			root = op.Supersedes
			roots[root] = root
		}
		roots[op.ID] = root
	}
	for _, op := range x.history {
		root := roots[op.ID]
		if root == "" || included[root] {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		if x.affects(op, e.Moves) {
			included[root] = true
			continue
		}
		for _, a := range e.Actions {
			if x.q.Part != "" && (x.q.Part == a.PartID || x.q.Part == a.ParentID || x.q.Part == a.ReplacementPartID) && x.q.Gear == "" && x.q.Activity == "" {
				included[root] = true
				break
			}
		}
		for _, m := range e.Moves {
			if x.q.Part != "" && m.PartID == x.q.Part && x.q.Gear == "" && x.q.Activity == "" {
				included[root] = true
				break
			}
			if (x.q.Part == "" || x.q.Part == m.PartID) && x.matchGear(m.GearID) {
				included[root] = true
				break
			}
		}
	}
	for _, op := range slices.Backward(x.history) {
		if included[roots[op.ID]] && x.v.Range.Contains(op.At) && x.include("audit", &x.v.Counts.Audit) {
			x.v.Audit = append(x.v.Audit, x.withOrigin(op))
		}
	}
	return nil
}

// changes adds to the entries of the page what they replaced: the entry a
// cancellation took back and the master data before an edit.
func (x *workshopSelection) changes() {
	v := x.v
	next := make(map[string]workshop.Operation)
	for _, op := range x.history {
		if op.Supersedes != "" {
			next[op.Supersedes] = op
		}
	}
	for _, op := range v.Audit {
		if op.Kind != "cancel" {
			continue
		}
		i := slices.IndexFunc(x.history, func(h workshop.Operation) bool { return h.ID == op.Supersedes })
		if i < 0 {
			continue
		}
		if v.Cancelled == nil {
			v.Cancelled = map[string]workshop.Operation{}
		}
		v.Cancelled[op.ID] = x.withOrigin(x.history[i])
	}
	for _, op := range v.entries() {
		if op.Kind != "edit" {
			continue
		}
		// Only the last version of a corrected edit is in force.
		last := op
		for n, ok := next[last.ID]; ok && n.Kind != "cancel"; n, ok = next[last.ID] {
			last = n
		}
		if before := x.projection.IdentityBefore(last); before != nil {
			if v.PriorIdentities == nil {
				v.PriorIdentities = map[string]*workshop.Identity{}
			}
			v.PriorIdentities[op.ID] = before
		}
	}
}
