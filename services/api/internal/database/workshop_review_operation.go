package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopReview is for a single pass of an external change. The caller
// compares the account-visible evidence before letting the journal proceed.
type WorkshopReview struct {
	Submitted time.Time
	now       time.Time
	Subject   workshop.Target
	Preflight bool
	// several marks a request with more than one installation, even if only
	// one of them is left to record.
	several bool
	Allow   func(WorkshopDecision) (bool, error)
}

var ErrWorkshopPreviewOnly = errors.New("workshop change awaiting review")

func (db *DB) ReviewWorkshopTx(ctx context.Context, tx pgx.Tx, owner string, review WorkshopReview) (*WorkshopWriter, error) {
	w, err := db.workshopWriterTx(ctx, tx, owner, &review)
	if err == nil && w == nil {
		return nil, ErrGearWritePathChanged
	}
	if err == nil {
		// Submission is timed by the database. Use the same clock to validate
		// explicit dates and generated journal times on every pass.
		err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&review.now)
	}
	return w, err
}

type WorkshopDecision struct {
	SubjectName   string                   `json:"subjectName,omitempty"`
	Kind          string                   `json:"kind"`
	Zone          string                   `json:"zone"`
	Direct        bool                     `json:"direct"`
	Changes       []WorkshopDecisionChange `json:"changes"`
	Installations []WorkshopInstallation   `json:"installations,omitempty"`
	// Uses lists where the installed parts, and those they bring along, count
	// from then on, as far as the installations do not say it themselves.
	Uses     []WorkshopNewUse  `json:"uses,omitempty"`
	Removals []WorkshopRemoval `json:"removals,omitempty"`
}

type WorkshopDecisionChange struct {
	Kind    string           `json:"kind"`
	At      time.Time        `json:"at"`
	Target  workshop.Target  `json:"target"`
	Name    string           `json:"name"`
	Before  any              `json:"before,omitempty"`
	After   any              `json:"after,omitempty"`
	Related []WorkshopDetail `json:"related,omitempty"`
}

type WorkshopDetail struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type WorkshopInstallation struct {
	Other    []WorkshopDetail `json:"other,omitempty"`
	PartID   string           `json:"partId"`
	Part     string           `json:"part"`
	GearID   string           `json:"gearId,omitempty"`
	Gear     string           `json:"gear,omitempty"`
	ParentID string           `json:"parentId,omitempty"`
	Parent   string           `json:"parent,omitempty"`
	WorkshopSpot
	Since time.Time `json:"since"`
	// Intervals lists the maintenance the part continues from an old one.
	Intervals []WorkshopContinuedInterval `json:"intervals,omitempty"`
	// Fills says what becomes of the material in an assembly it opens.
	Fills []WorkshopFillChoice `json:"fills,omitempty"`
}

// WorkshopSpot is a position as recorded. A layout of the account brings its
// own names for its positions.
type WorkshopSpot struct {
	Position string         `json:"position"`
	Labels   catalog.Labels `json:"positionLabels,omitempty"`
}

type WorkshopNewUse struct {
	PartID string `json:"partId"`
	Part   string `json:"part"`
	GearID string `json:"gearId"`
	Gear   string `json:"gear"`
	WorkshopSpot
	Since time.Time `json:"since"`
	Until time.Time `json:"until,omitzero"`
}

type WorkshopContinuedInterval struct {
	Key            string                          `json:"key,omitempty"`
	Name           string                          `json:"name"`
	Conditions     []workshop.MaintenanceCondition `json:"conditions"`
	WarningPercent *float64                        `json:"warningPercent,omitempty"`
}

type WorkshopFillChoice struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type WorkshopRemoval struct {
	Carried  bool   `json:"carried,omitempty"`
	PartID   string `json:"partId"`
	Part     string `json:"part"`
	GearID   string `json:"gearId,omitempty"`
	Gear     string `json:"gear,omitempty"`
	ParentID string `json:"parentId,omitempty"`
	Parent   string `json:"parent,omitempty"`
	WorkshopSpot
	Since time.Time `json:"since"`
	// SinceUnknown marks a mounting from older records without a known start.
	SinceUnknown bool      `json:"sinceUnknown,omitempty"`
	Until        time.Time `json:"until"`
	// State is what the part is afterwards, for one taken off itself.
	State       string  `json:"state,omitempty"`
	Activities  float64 `json:"activities"`
	DistanceM   float64 `json:"distanceM"`
	MovingTimeS float64 `json:"movingTimeS"`
	// AtLeast marks usage that the activities prove only in part.
	AtLeast   bool `json:"atLeast,omitempty"`
	Estimated bool `json:"estimated,omitempty"`
}

func (r *WorkshopReview) check(s *workshopSnapshot, preview WorkshopPreview, p workshop.Projection) error {
	if r == nil {
		return nil
	}
	decision, err := s.workshopDecision(preview, p, r.Submitted)
	if err != nil {
		return err
	}
	decision.Direct = decision.Direct && !r.several
	if r.Subject.ID != "" {
		if _, err := s.resolve(r.Subject.Kind, r.Subject.ID); err != nil {
			return err
		}
		decision.SubjectName = s.byTarget[r.Subject].Name
	}
	allow, err := r.Allow(decision)
	if err != nil {
		return err
	}
	if r.Preflight || !allow {
		return ErrWorkshopPreviewOnly
	}
	return nil
}

// Only effects proven by the planner can be direct. Even a bare removal
// must wait: otherwise two separate calls could replace a mounted part.
func (s *workshopSnapshot) workshopDecision(preview WorkshopPreview, p workshop.Projection, submitted time.Time) (WorkshopDecision, error) {
	d := WorkshopDecision{Kind: "workshop", Zone: s.zone, Changes: []WorkshopDecisionChange{}}
	loc, err := workshop.LoadZone(s.zone)
	if err != nil {
		return d, err
	}
	before := preview.MountImpact.Before
	d.Direct = len(before.Direct) == 0 && len(before.Effective) == 0
	created := map[workshop.Target]string{}
	for ref, t := range preview.References {
		created[t] = ref
	}
	for _, op := range preview.Operations {
		today := op.At.In(loc).Format(time.DateOnly) >= submitted.In(loc).Format(time.DateOnly)
		change, direct, err := s.reviewChange(op, preview, p, created[op.Target], today)
		if err != nil {
			return d, err
		}
		d.Direct = d.Direct && direct && op.Supersedes == "" && op.BeforeID == ""
		d.Changes = append(d.Changes, change)
	}
	if d.Removals, err = s.reviewRemovals(preview.MountImpact, p, submitted); err != nil {
		return d, err
	}
	d.Uses = s.reviewUses(preview.MountImpact, p, created)
	registry := p.WithRecordedTypes(s.catalog).WorkshopCatalog()
	for _, span := range preview.MountImpact.After.Direct {
		if !span.End.IsZero() {
			continue
		}
		other := s.unplacedNeighbours(registry, p, span, preview.MountImpact.After.Effective, created)
		if len(other) > 0 {
			d.Direct = false
		}
		part, gear, parent := workshopPart(span.PartID), workshopGear(span.GearID), workshopPart(span.ParentID)
		installation := WorkshopInstallation{
			PartID: cmp.Or(created[part], part.ID), Part: s.byTarget[part].Name,
			GearID: cmp.Or(created[gear], gear.ID), Gear: s.byTarget[gear].Name,
			ParentID: cmp.Or(created[parent], parent.ID), Parent: s.byTarget[parent].Name,
			WorkshopSpot: recordedSpot(p, directParent(span), span.Slot, span.Start), Since: span.Start, Other: other,
		}
		if err := s.reviewInstallation(&installation, preview.Operations, part); err != nil {
			return d, err
		}
		d.Installations = append(d.Installations, installation)
	}
	return d, nil
}

// reviewInstallation adds what the same request records with a mounting.
func (s *workshopSnapshot) reviewInstallation(i *WorkshopInstallation, ops []workshop.Operation, part workshop.Target) error {
	for _, op := range ops {
		if op.Target != part || op.Kind != "move" && op.Kind != "service" {
			continue
		}
		effects, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		for _, a := range effects.Actions {
			if a.Kind == workshop.KeepFill || a.Kind == workshop.DiscardFill {
				i.Fills = append(i.Fills, WorkshopFillChoice{a.Kind, s.byTarget[workshopPart(a.PartID)].Name})
			}
		}
		if effects.Service != nil && effects.Service.Task != nil {
			t := effects.Service.Task
			i.Intervals = append(i.Intervals, WorkshopContinuedInterval{t.Key, t.Name, t.Conditions, t.WarningPercent})
		}
	}
	return nil
}

func recordedSpot(p workshop.Projection, holder workshop.Target, position string, at time.Time) WorkshopSpot {
	spot := WorkshopSpot{Position: position}
	if layout := p.DefinitionAt(holder, at).Template; layout != nil && catalog.IsPersonal(layout.Key) {
		slot, _ := layout.Slot(position)
		spot.Labels = slot.Labels
	}
	return spot
}

// shortened reports whether a mounting was there before and ends earlier now.
func (i WorkshopMountImpact) shortened(m WorkshopMountUse) bool {
	return !m.End.IsZero() && slices.ContainsFunc(i.Before.Effective, func(old WorkshopMountUse) bool {
		return old.PartID == m.PartID && old.GearID == m.GearID && old.Start.Equal(m.Start)
	})
}

// reviewUses binds the approval to the equipment an assembly is on, also for
// the parts it carries. Rides on it can come later without a new review.
func (s *workshopSnapshot) reviewUses(impact WorkshopMountImpact, p workshop.Projection, created map[workshop.Target]string) []WorkshopNewUse {
	var out []WorkshopNewUse
	for _, m := range impact.After.Effective {
		if impact.shortened(m) || m.End.IsZero() && slices.ContainsFunc(impact.After.Direct, func(d workshop.DirectSpan) bool {
			return d.PartID == m.PartID && d.GearID == m.GearID && d.Start.Equal(m.Start) && d.End.IsZero()
		}) {
			continue
		}
		part, gear := workshopPart(m.PartID), workshopGear(m.GearID)
		out = append(out, WorkshopNewUse{
			PartID: cmp.Or(created[part], part.ID), Part: s.byTarget[part].Name,
			GearID: cmp.Or(created[gear], gear.ID), Gear: s.byTarget[gear].Name,
			WorkshopSpot: recordedSpot(p, gear, m.Position, m.Start), Since: m.Start, Until: m.End,
		})
	}
	return out
}

// Records without an exact position cannot prove that another part is not
// at the place of a new one, or of a part it brings along. Include all such
// neighbours in the approval, also parts created by this request.
func (s *workshopSnapshot) unplacedNeighbours(r catalog.Registry, p workshop.Projection, span workshop.DirectSpan, after []WorkshopMountUse, created map[workshop.Target]string) []WorkshopDetail {
	var ids []string
	add := func(d workshop.DirectSpan) {
		for _, id := range placeRivals(r, p, d) {
			if !slices.Contains(ids, id) && !broughtBy(p, id, span.PartID) {
				ids = append(ids, id)
			}
		}
	}
	add(span)
	for _, m := range after {
		if m.PartID == span.PartID || !m.End.IsZero() || !broughtBy(p, m.PartID, span.PartID) {
			continue
		}
		if member, ok := p.PartMount(m.PartID); ok {
			member.Start = m.Start
			add(member)
		}
	}
	var out []WorkshopDetail
	for _, id := range ids {
		t := workshopPart(id)
		out = append(out, WorkshopDetail{ID: cmp.Or(created[t], id), Name: s.byTarget[t].Name})
	}
	return out
}

// broughtBy reports whether a part is the assembly or sits in it today.
func broughtBy(p workshop.Projection, part, assembly string) bool {
	for part != "" && part != assembly {
		up, _ := p.PartMount(part)
		part = up.ParentID
	}
	return part == assembly
}

// placeRivals lists the parts that are or may be where a mounted part is, by
// the same rule as the list of places.
func placeRivals(r catalog.Registry, p workshop.Projection, span workshop.DirectSpan) []string {
	place := p.PlaceOf(r, span)
	if place.Several {
		return nil
	}
	var ids []string
	for _, o := range p.PlaceOccupants(r, place, p.DefinitionAt(workshopPart(span.PartID), span.Start), span.Start) {
		ids = append(ids, o.PartID)
	}
	return ids
}

func (s *workshopSnapshot) reviewChange(op workshop.Operation, preview WorkshopPreview, p workshop.Projection, ref string, today bool) (WorkshopDecisionChange, bool, error) {
	change := WorkshopDecisionChange{Kind: op.Kind, At: op.At, Target: op.Target, Name: s.byTarget[op.Target].Name}
	if ref != "" {
		change.Target.ID = ref
	}
	single := len(preview.Operations) == 1
	switch op.Kind {
	case "create":
		return change, ref != "", nil
	case "move":
		return change, ref != "" || single && s.directInstallation(preview.MountImpact.After, op.Target, today), nil
	case "status":
		change.Before = s.projection.Lifecycle.At(op.Target, op.At).State
		change.After = p.Lifecycle.At(op.Target, op.At).State
		return change, single && today, nil
	case "edit":
		old, next := s.projection.Identities[op.Target], p.Identities[op.Target]
		if old == nil || next == nil {
			return change, false, ErrWorkshopTarget
		}
		change.Name = old.Name
		change.Before, change.After = changedIdentityFields(old.IdentityInput, next.IdentityInput)
		return change, single && today, nil
	case "rotation", "service":
		return s.reviewWork(change, op.Data, p, single)
	default:
		return change, false, ErrWorkshopInvalid
	}
}

func (s *workshopSnapshot) reviewWork(change WorkshopDecisionChange, data json.RawMessage, p workshop.Projection, single bool) (WorkshopDecisionChange, bool, error) {
	var effects workshop.Effects
	if err := json.Unmarshal(data, &effects); err != nil {
		return change, false, err
	}
	if change.Kind == "rotation" && effects.Rotation != nil {
		for _, id := range effects.Rotation.Group.MemberIDs {
			change.Related = append(change.Related, WorkshopDetail{ID: id, Name: s.byTarget[workshopPart(id)].Name})
		}
		return change, single && effects.Rotation.Kind == workshop.CreateRotation, nil
	}
	if change.Kind == "service" && effects.Service != nil && effects.Service.Event != nil {
		for _, task := range p.Services.Tasks {
			if slices.Contains(effects.Service.Event.TaskIDs, task.ID) {
				change.Related = append(change.Related, WorkshopDetail{ID: task.ID, Name: task.Name})
			}
		}
		return change, single, nil
	}
	if change.Kind == "service" && effects.Service != nil && effects.Service.Task != nil {
		// The limits are part of what the user approves.
		task := effects.Service.Task
		change.Related = []WorkshopDetail{{Name: task.Name}}
		change.After = map[string]any{"conditions": task.Conditions, "warningPercent": task.WarningPercent}
	}
	return change, false, nil
}

// Adding an unused assembly can only give it usage. Once any member
// has been mounted, only a single part from today onwards is direct.
func (s *workshopSnapshot) directInstallation(after WorkshopMountChanges, target workshop.Target, today bool) bool {
	if target.Kind != workshop.PartTarget || len(after.Direct) != 1 || after.Direct[0].PartID != target.ID || !after.Direct[0].End.IsZero() {
		return false
	}
	members := map[string]bool{target.ID: true}
	for _, span := range after.Effective {
		if !span.End.IsZero() {
			return false
		}
		members[span.PartID] = true
	}
	if today && len(members) == 1 {
		return true
	}
	for _, span := range s.projection.Timeline.Effective {
		if members[span.PartID] {
			return false
		}
	}
	return true
}

func (s *workshopSnapshot) reviewRemovals(impact WorkshopMountImpact, p workshop.Projection, submitted time.Time) ([]WorkshopRemoval, error) {
	recorded := s.selection(workshopUsage{}, nil)
	recorded.indexMounts()
	starts, err := recorded.mountStarts()
	if err != nil {
		return nil, err
	}
	var out []WorkshopRemoval
	counted := map[string]bool{}
	for _, span := range impact.Before.Direct {
		until := submitted.UTC()
		for _, closed := range impact.After.Direct {
			if closed.PartID == span.PartID && closed.Start.Equal(span.Start) && !closed.End.IsZero() {
				until = closed.End
			}
		}
		out = append(out, WorkshopRemoval{PartID: span.PartID, Part: s.byTarget[workshopPart(span.PartID)].Name,
			GearID: span.GearID, Gear: s.byTarget[workshopGear(span.GearID)].Name, ParentID: span.ParentID, Parent: s.byTarget[workshopPart(span.ParentID)].Name,
			WorkshopSpot: recordedSpot(p, directParent(span), span.Slot, span.Start), Since: span.MountedSince(), Until: until,
			SinceUnknown: starts.unknown(span.PartID, span.MountedSince(), directParent(span), span.Slot),
			State:        p.Lifecycle.At(workshopPart(span.PartID), until).State})
	}
	// The new, closed spans carry usage up to the removal. The original
	// open spans would include rides after submission and invalidate approval.
	for _, m := range impact.After.Effective {
		if !impact.shortened(m) {
			continue
		}
		gear := workshopGear(m.GearID)
		use := WorkshopRemoval{PartID: m.PartID, Part: s.byTarget[workshopPart(m.PartID)].Name, GearID: m.GearID, Gear: s.byTarget[gear].Name,
			WorkshopSpot: recordedSpot(p, gear, m.Position, m.Start), Since: m.Start, Until: m.End, Activities: m.Activities, DistanceM: m.DistanceM, MovingTimeS: m.MovingTimeS,
			SinceUnknown: starts.unknown(m.PartID, m.Start, gear, recorded.position(m.PartID, m.Start))}
		use.qualifyUsage(m.Totals)
		i := slices.IndexFunc(out, func(r WorkshopRemoval) bool { return r.PartID == m.PartID })
		if use.Carried = i < 0; use.Carried {
			out = append(out, use)
			continue
		}
		use.ParentID, use.Parent, use.State = out[i].ParentID, out[i].Parent, out[i].State
		out[i] = use
		counted[m.PartID] = true
	}
	return out, s.countStored(out, counted, p)
}

// countStored adds the usage of parts taken off a stored assembly. It ended
// before the removal, so the impact does not contain it.
func (s *workshopSnapshot) countStored(removals []WorkshopRemoval, counted map[string]bool, p workshop.Projection) error {
	var usage *workshopUsage
	for i := range removals {
		r := &removals[i]
		if r.Carried || counted[r.PartID] || !r.Since.Before(r.Until) {
			continue
		}
		if usage == nil {
			all, err := s.usage(p)
			if err != nil {
				return err
			}
			usage = &all
		}
		part := workshopPart(r.PartID)
		c, err := usage.index.Counters(workshop.CounterQuery{Target: part, Mode: workshop.Period, Start: r.Since, End: r.Until, Openings: p.Openings[part]})
		if err != nil {
			return err
		}
		r.Activities, r.DistanceM, r.MovingTimeS = c[workshop.Uses].Value, c[workshop.DistanceM].Value, c[workshop.MovingTimeS].Value
		r.qualifyUsage(c)
	}
	return nil
}

// A provisional value can overstate usage, so an estimate takes precedence
// over a lower bound when the three readings share one label.
func (r *WorkshopRemoval) qualifyUsage(t WorkshopTotals) {
	r.AtLeast = r.SinceUnknown
	for _, metric := range []workshop.Metric{workshop.Uses, workshop.DistanceM, workshop.MovingTimeS} {
		switch t[metric].Certainty {
		case workshop.CertaintyEstimate:
			r.Estimated, r.AtLeast = true, false
			return
		case workshop.CertaintyMinimum:
			r.AtLeast = true
		}
	}
}

func changedIdentityFields(old, next workshop.IdentityInput) (map[string]json.RawMessage, map[string]json.RawMessage) {
	fields := func(v workshop.IdentityInput) map[string]json.RawMessage {
		b, _ := json.Marshal(v)
		var out map[string]json.RawMessage
		_ = json.Unmarshal(b, &out)
		return out
	}
	a, b := fields(old), fields(next)
	for k, v := range a {
		if string(v) == string(b[k]) {
			delete(a, k)
			delete(b, k)
		}
	}
	return a, b
}

// A status change (including a no-op) cannot be inserted behind a later
// status or move. Effective spans also catch moves of a containing assembly.
func statusOvertaken(p workshop.Projection, t workshop.Target, submitted time.Time) bool {
	for _, c := range p.Statuses {
		if c.Target == t && c.At.After(submitted) {
			return true
		}
	}
	if t.Kind != workshop.PartTarget {
		return false
	}
	for _, span := range p.Timeline.Direct {
		if span.PartID == t.ID && (span.Start.After(submitted) || span.End.After(submitted)) {
			return true
		}
	}
	for _, span := range p.Timeline.Effective {
		if span.PartID == t.ID && (span.Start.After(submitted) || span.End.After(submitted)) {
			return true
		}
	}
	return false
}
