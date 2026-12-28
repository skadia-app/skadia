package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// planMerge previews the confirmation that two records of the same kind are
// one physical item. The request carries a single change; the client names
// only the primary record. Every choice is an issue with permitted values
// and is answered through the request decisions:
//
//	merge:<source>:opening:<metric>                    source | primary
//	merge:<source>:event:<kind>:<id>:<kind>:<id>       same | separate
//
// All other merge issues block until the records are corrected. The
// evidence moved with the merge is read again under the confirmation lock.
func (s *workshopSnapshot) planMerge(ctx context.Context, tx pgx.Tx, preview WorkshopPreview, op workshop.Operation, hash string, decisions map[string]string) (WorkshopPreview, workshop.Projection, error) {
	p := s.projection
	var input struct {
		PrimaryID string `json:"primaryId"`
	}
	if op.At.Before(*s.takeover) || op.Target.Kind != workshop.GearTarget && op.Target.Kind != workshop.PartTarget ||
		op.BeforeID != "" || op.Supersedes != "" || workshop.DecodeStrict(op.Data, &input) != nil || input.PrimaryID == op.Target.ID || input.PrimaryID == "" {
		return preview, p, invalidWorkshop(WorkshopInvalidData, nil)
	}
	source, primary := op.Target, workshop.Target{Kind: op.Target.Kind, ID: input.PrimaryID}
	for _, target := range []workshop.Target{source, primary} {
		if _, err := s.resolve(target.Kind, target.ID); err != nil || p.IdentityAt(target, op.At) == nil {
			return preview, p, ErrWorkshopTarget
		}
	}
	gear := source.Kind == workshop.GearTarget
	block := func(code, ref string, params map[string]any) {
		key := "merge:" + source.ID + ":" + code
		if ref != "" {
			key += ":" + ref
		}
		for _, issue := range preview.Issues {
			if issue.Key == key {
				return
			}
		}
		preview.Issues = append(preview.Issues, WorkshopIssue{Key: key, Code: code, Target: source, Severity: WorkshopBlocking, Parameters: params})
	}
	evidence := workshop.Conversion{SourceGearID: source.ID}
	if gear {
		issues, err := workshopConversionDependencies(ctx, tx, s.owner, source.ID)
		if err != nil {
			return preview, p, err
		}
		// Open proposals follow the merge. A part cannot take them over.
		issues = slices.DeleteFunc(issues, func(i WorkshopIssue) bool { return i.Code == "conversionPendingAssignment" })
		preview.Issues = slices.Concat(preview.Issues, issues, openImportedRotations(p, source))
		if err := loadWorkshopConversionEvidence(ctx, tx, s.owner, &evidence); err != nil {
			return preview, p, err
		}
	} else {
		rows, err := tx.Query(ctx, `SELECT id::text,processing_status='pending' FROM gear_documents
 WHERE user_id=$1 AND component_id=$2 ORDER BY id`, s.owner, source.ID)
		if err != nil {
			return preview, p, err
		}
		type document struct {
			ID      string
			Pending bool
		}
		docs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[document])
		if err != nil {
			return preview, p, err
		}
		for _, d := range docs {
			evidence.DocumentIDs = append(evidence.DocumentIDs, d.ID)
			if d.Pending {
				block("mergeDocumentProcessing", d.ID, map[string]any{"id": d.ID})
			}
		}
	}
	a, b := s.byTarget[source], s.byTarget[primary]
	if a.TypeKey != b.TypeKey || gear && (a.Scope != b.Scope || workshop.ClassifyGearType(s.projection.WithRecordedTypes(s.catalog), a.TypeKey) != "") {
		block("mergeType", "", map[string]any{"source": a.TypeKey, "primary": b.TypeKey})
	}
	s.planMergeHistory(p, op, source, primary, block)
	var shared sharedGearUse
	if gear {
		// An activity recorded with both counts once afterwards. Only
		// contradicting details need a decision about that activity first.
		var err error
		if shared, err = loadSharedGearUse(ctx, tx, s.owner, primary.ID, source.ID); err != nil {
			return preview, p, err
		}
		if len(shared.conflicting) > 0 {
			block("mergeSharedActivities", "", map[string]any{"activityIds": shared.conflicting})
		}
	}

	m := workshop.Merge{PrimaryID: primary.ID, ActivityIDs: []string{}, DocumentIDs: slices.Concat([]string{}, evidence.DocumentIDs)}
	for _, row := range evidence.Assignments {
		m.ActivityIDs = append(m.ActivityIDs, row.ActivityID)
	}
	slices.Sort(m.ActivityIDs)
	m.ActivityIDs = slices.Compact(m.ActivityIDs)
	used := 0
	choose := func(key, code string, params map[string]any, choices ...string) (string, error) {
		choice, ok := decisions[key]
		if !ok {
			preview.Issues = append(preview.Issues, WorkshopIssue{Key: key, Code: code, Target: source, Severity: WorkshopBlocking, Parameters: params, Choices: choices})
			return "", nil
		}
		if !slices.Contains(choices, choice) {
			return "", invalidWorkshop(WorkshopInvalidDecision, nil)
		}
		used++
		return choice, nil
	}
	for _, metric := range workshop.OpeningChoicesNeeded(p, source, primary) {
		choice, err := choose("merge:"+source.ID+":opening:"+string(metric), "mergeOpening",
			map[string]any{"metric": metric, "source": p.Openings[source][metric], "primary": p.Openings[primary][metric]}, "source", "primary")
		if err != nil {
			return preview, p, err
		}
		if choice != "" {
			if m.OpeningChoices == nil {
				m.OpeningChoices = map[workshop.Metric]string{}
			}
			m.OpeningChoices[metric] = choice
		}
	}
	events := p.Services.ConversionEvents(p.Costs)
	_, pairs := m.MergeEvents(source, events)
	for _, pair := range pairs {
		if pair.Code != "conversionDuplicateEvent" {
			return preview, p, fmt.Errorf("unexpected merge conflict %s", pair.Code)
		}
		x, y := pair.Source.Record, pair.Target.Record
		choice, err := choose("merge:"+source.ID+":event:"+x.Kind+":"+x.ID+":"+y.Kind+":"+y.ID, "mergeDuplicateEvent",
			map[string]any{"source": pair.Source, "primary": pair.Target}, "same", "separate")
		if err != nil {
			return preview, p, err
		}
		if choice != "" {
			m.EventChoices = append(m.EventChoices, workshop.ConversionChoice{Source: x, Target: y, Decision: choice})
		}
	}
	if used != len(decisions) {
		return preview, p, invalidWorkshop(WorkshopInvalidDecision, nil)
	}
	if len(m.EventChoices) > 0 {
		_, conflicts := m.MergeEvents(source, events)
		for _, c := range conflicts {
			switch c.Code {
			case "conversionCostConflict":
				block("mergeCostConflict", c.Source.Record.Kind+":"+c.Source.Record.ID, map[string]any{"source": c.Source, "primary": c.Target})
			case "conversionInvalidEventChoice":
				block("mergeAmbiguousEvent", "", nil)
			}
		}
	}
	old, err := s.usage(p)
	if err != nil {
		return preview, p, err
	}
	planMergeCoverage(p, old, m, source, primary, block)
	if preview.Merge, err = s.mergeSummary(m, source, primary, len(shared.activities), events, old); err != nil {
		return preview, p, err
	}
	op.Data, err = json.Marshal(m.Effects())
	if err != nil {
		return preview, p, err
	}
	preview.Operations = []workshop.Operation{op}
	recorded := s.assignments
	var current workshopUsage
	if len(preview.blocking()) == 0 {
		if gear {
			s.assignments = slices.Clone(s.assignments)
			for i, r := range s.assignments {
				if r.GearID == source.ID {
					s.assignments[i].GearID = primary.ID
				}
			}
		}
		after, err := workshop.Replay(append(slices.Clone(s.history), op))
		if dep, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
			return s.dependentPreview(preview, s.history, nil, dep, hash, &old.index)
		} else if err != nil {
			block("mergeIncompatible", "", map[string]any{"detail": err.Error()})
		} else if parts := mergedMountDifference(p.Timeline.Direct, after.Timeline.Direct, source, primary); len(parts) > 0 {
			preview.Issues = append(preview.Issues, s.bikeHistoryIssues(after, preview.Operations)...)
			block("mergeMounts", "", map[string]any{"partIds": parts})
		} else {
			p = after
			preview.Issues = append(preview.Issues, s.bikeHistoryIssues(p, preview.Operations)...)
			applyEffectiveOrder(preview.Operations, p)
			if current, err = s.evaluateImpact(&preview, p, old); err != nil {
				return preview, p, err
			}
			if err := p.CheckShares(s.projection, preview.Operations, current.index); err != nil {
				return s.mergeShareConflict(preview, p, current, hash, err)
			}
			preview.checkMergeCounters(block)
			preview.Issues = append(preview.Issues, s.anchorIssues...)
		}
	}
	if len(preview.blocking()) == 0 {
		s.merge, s.mergeSource = &m, source
		result, err := current.merge(p, primary)
		if err != nil {
			return preview, p, err
		}
		preview.Merge.Result = &result
	}
	preview.Digest, err = workshopDigest(hash, s.items, recorded, evidence, preview)
	return preview, p, err
}

// Name the share and the combined usage under their prospective holder.
func (s workshopSnapshot) mergeShareConflict(preview WorkshopPreview, p workshop.Projection, current workshopUsage, hash string, err error) (WorkshopPreview, workshop.Projection, error) {
	dep, ok := errors.AsType[*workshop.DependentOperationError](err)
	if !ok {
		return preview, p, err
	}
	s.projection = p
	return s.dependentPreview(preview, s.history, nil, dep, hash, &current.index)
}

func (preview WorkshopPreview) checkMergeCounters(block func(string, string, map[string]any)) {
	for _, impact := range preview.Impact {
		for _, metric := range slices.Sorted(maps.Keys(impact.After)) {
			if impact.After[metric].Conflict && !impact.Before[metric].Conflict {
				block("mergeCounterConflict", string(metric), map[string]any{"metric": metric, "target": impact.Target})
			}
		}
	}
}

// mergeSummary states both records and what moves, before the merge applies.
func (s *workshopSnapshot) mergeSummary(m workshop.Merge, source, primary workshop.Target, shared int, events []workshop.ConversionEvent, old workshopUsage) (*MergeSummary, error) {
	summary := MergeSummary{SharedActivities: shared, KeepsAlias: true,
		Moved: map[string]int{"activities": len(m.ActivityIDs), "documents": len(m.DocumentIDs)}}
	for target, record := range map[workshop.Target]*MergeRecord{source: &summary.Source, primary: &summary.Primary} {
		item := s.byTarget[target]
		usage, err := old.merge(s.projection, target)
		if err != nil {
			return nil, err
		}
		*record = MergeRecord{Target: target, Number: item.Number, Name: item.Name, Brand: item.Brand, Model: item.Model, TypeKey: item.TypeKey, MergeUsage: usage}
	}
	parts := map[string]bool{}
	for _, d := range s.projection.Timeline.Direct {
		if source.Kind == workshop.GearTarget && d.GearID == source.ID && d.ParentID == "" || source.Kind == workshop.PartTarget && d.ParentID == source.ID {
			parts[d.PartID] = true
		}
	}
	summary.Moved["parts"] = len(parts)
	for _, item := range s.items {
		if source.Kind == workshop.GearTarget && item.proposedGear == source.ID {
			summary.Moved["parts"]++
		}
	}
	for _, e := range events {
		if e.Target == source && e.Kind == "service" {
			summary.Moved["maintenance"]++
		}
		if e.Target == source && e.Kind == "measurement" {
			summary.Moved["measurements"]++
		}
		if e.PostingID != "" && (e.Target == source || source.Kind == workshop.GearTarget && e.PayerGearID == source.ID) {
			summary.Moved["costs"]++
		}
	}
	for _, task := range s.projection.Services.Tasks {
		if task.Target == source {
			summary.Moved["tasks"]++
		}
	}
	return &summary, nil
}

func (u workshopUsage) merge(p workshop.Projection, target workshop.Target) (MergeUsage, error) {
	totals, err := u.lifetime(p, target)
	return MergeUsage{Totals: totals, LastUsedAt: lastUse(u.uses, target)}, err
}

// History that the merge cannot transfer verbatim blocks it with a reason:
// status changes, rotation groups, assembly work and earlier merges.
func (s *workshopSnapshot) planMergeHistory(p workshop.Projection, op workshop.Operation, source, primary workshop.Target, block func(string, string, map[string]any)) {
	for from, to := range p.Merges {
		if to == source {
			block("mergeChain", from.ID, map[string]any{"mergedId": from.ID})
		}
	}
	for _, v := range p.Conversions {
		if source.Kind == workshop.PartTarget && v.Action != "keep" && v.PartID == source.ID {
			block("mergeChain", v.SourceGearID, map[string]any{"mergedId": v.SourceGearID})
		}
	}
	recorded := map[string]workshop.Operation{}
	ownStatus := false
	for _, o := range p.Operations {
		recorded[o.ID] = o
		ownStatus = ownStatus || o.Target == source && o.Kind == "status"
	}
	// Cancelling its own status changes gives the source another status, so
	// the two are compared only after that.
	if source.Kind == workshop.GearTarget && !ownStatus && p.Lifecycle.At(source, op.At).State != p.Lifecycle.At(primary, op.At).State {
		block("mergeStatus", "", map[string]any{"source": p.Lifecycle.At(source, op.At).State, "primary": p.Lifecycle.At(primary, op.At).State})
	}
	for _, o := range p.Operations {
		if o.Target != source {
			continue
		}
		switch o.Kind {
		case "status":
			block("mergeStatusHistory", o.ID, operationParameters(o))
		case "rotation", "work":
			if o.Kind == "rotation" && !p.SetsRotation(o) {
				continue // a dismissed review point says nothing about the gear
			}
			block("mergeAssembly", o.ID, operationParameters(o))
		}
	}
	for _, g := range p.Rotations {
		if source.Kind == workshop.GearTarget && g.GearID == source.ID || source.Kind == workshop.PartTarget && slices.Contains(g.MemberIDs, source.ID) {
			block("mergeRotation", g.ID, map[string]any{"groupId": g.ID})
		}
	}
	for _, e := range p.Assembly.Events {
		if source.Kind == workshop.PartTarget && (e.PartID == source.ID || e.ParentID == source.ID || e.ReplacementPartID == source.ID) ||
			source.Kind == workshop.GearTarget && e.PurchaseGearID == source.ID {
			parameters := map[string]any{"operationId": e.ChangeID}
			if o, ok := recorded[e.ChangeID]; ok {
				parameters = operationParameters(o)
			}
			block("mergeAssembly", e.ChangeID, parameters)
		}
	}
}

// An opening covers every earlier use of its own record. Taking it over for
// the merged item must not silently absorb earlier uses recorded only on the
// other record. Such uses need a corrected opening or assignment first.
func planMergeCoverage(p workshop.Projection, u workshopUsage, m workshop.Merge, source, primary workshop.Target, block func(string, string, map[string]any)) {
	for _, metric := range workshop.UsageMetrics() {
		x, hasX := p.Openings[source][metric]
		y, hasY := p.Openings[primary][metric]
		var chosen workshop.Opening
		var origin workshop.Target
		switch {
		case hasX && hasY && m.OpeningChoices[metric] == "":
			if workshop.OpeningChoiceNeeded(x, y) {
				continue // not chosen yet
			}
			chosen, origin = y, primary
		case hasY && m.OpeningChoices[metric] != "source":
			chosen, origin = y, primary
		case hasX:
			chosen, origin = x, source
		default:
			continue
		}
		var ids []string
		for _, side := range []workshop.Target{source, primary} {
			own, covered := p.Openings[side][metric]
			if side == origin {
				continue
			}
			for _, use := range u.uses {
				if use.Target == side && use.StartedAt.Before(chosen.At) && (!covered || !use.StartedAt.Before(own.At)) {
					ids = append(ids, use.ActivityID)
				}
			}
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			block("mergeOpeningCoverage", string(metric), map[string]any{"metric": metric, "openingAt": chosen.At, "activityIds": slices.Compact(ids)})
		}
	}
}

// mergedMountDifference lists the parts whose mounting history changes
// beyond the renaming of the merged record.
func mergedMountDifference(before, after []workshop.DirectSpan, source, primary workshop.Target) []string {
	key := func(d workshop.DirectSpan) string {
		return strings.Join([]string{d.PartID, d.GearID, d.ParentID, d.Slot, d.Start.UTC().String(), fmt.Sprint(d.StartOrder), d.End.UTC().String(), fmt.Sprint(d.EndOrder)}, "|")
	}
	count := map[string]int{}
	part := map[string]string{}
	for _, d := range before {
		d = workshop.RenameMerged(d, source, primary)
		count[key(d)]++
		part[key(d)] = d.PartID
	}
	for _, d := range after {
		count[key(d)]--
		part[key(d)] = d.PartID
	}
	var parts []string
	for k, n := range count {
		if n != 0 {
			parts = append(parts, part[k])
		}
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}

// applyMerge retires the merged record as an alias. Its UUID, external
// import keys and its purchase and origin fields (purchase date, price,
// currency, source document) stay on the alias row as provenance: the
// primary keeps its own master data, and a recorded purchase reaches the
// primary only through the cost ledger, where the preview pairs two
// purchases of the same item for an explicit decision.
func (s *workshopSnapshot) applyMerge(ctx context.Context, tx pgx.Tx) error {
	source, primary := s.mergeSource, s.merge.PrimaryID
	if source.Kind == workshop.GearTarget {
		tag, err := tx.Exec(ctx, `UPDATE gear SET review_status='converted',status='retired',is_retired=true
 WHERE user_id=$1 AND id=$2 AND `+workshop.ConfirmedSQL, s.owner, source.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkshopStale
		}
		return moveMergedEvidenceTx(ctx, tx, s.owner, source, primary)
	}
	tag, err := tx.Exec(ctx, `UPDATE gear_components SET review_status='converted',status='retired',is_retired=true,
 gear_id=NULL,parent_component_id=NULL,slot_key=NULL
 WHERE user_id=$1 AND id=$2 AND `+workshop.ConfirmedSQL, s.owner, source.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkshopStale
	}
	return moveMergedEvidenceTx(ctx, tx, s.owner, source, primary)
}

// moveMergedEvidenceTx moves what refers to a merged record to its primary.
func moveMergedEvidenceTx(ctx context.Context, tx pgx.Tx, owner string, source workshop.Target, primary string) error {
	if source.Kind == workshop.GearTarget {
		return moveGearReferencesTx(ctx, tx, owner, primary, source.ID, true)
	}
	_, err := tx.Exec(ctx, `UPDATE gear_documents SET component_id=$2 WHERE user_id=$1 AND component_id=$3`, owner, primary, source.ID)
	return err
}

// mergedGearSQL selects the gear that the given gear was merged into. It
// follows only a confirmed, same-account equipment merge. A conversion to a
// component is not an alias for assignable equipment.
func mergedGearSQL(owner, source string) string {
	return `SELECT p.id FROM workshop_operations op
 JOIN gear p ON p.user_id=op.user_id AND p.id::text=op.payload#>>'{merge,primaryId}'
 WHERE op.user_id=` + owner + ` AND op.target_kind='gear' AND op.target_id=` + source + ` AND op.kind='merge' AND p.` + workshop.ConfirmedSQL
}

// MergedGearID returns the gear that source was merged into, or "".
func (db *DB) MergedGearID(ctx context.Context, owner, source string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx, mergedGearSQL("$1", "$2"), owner, source).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}
