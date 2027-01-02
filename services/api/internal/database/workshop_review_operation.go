package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopReview is for a single pass of an external change. The caller
// compares the account-visible evidence before letting the journal proceed.
type WorkshopReview struct {
	Submitted time.Time
	now       time.Time
	Subject   workshop.Target
	Preflight bool
	Allow     func(WorkshopDecision) (bool, error)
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
	Removals      []WorkshopRemoval        `json:"removals,omitempty"`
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
	Position string           `json:"position"`
	Since    time.Time        `json:"since"`
}

type WorkshopRemoval struct {
	Carried     bool      `json:"carried,omitempty"`
	PartID      string    `json:"partId"`
	Part        string    `json:"part"`
	GearID      string    `json:"gearId,omitempty"`
	Gear        string    `json:"gear,omitempty"`
	ParentID    string    `json:"parentId,omitempty"`
	Parent      string    `json:"parent,omitempty"`
	Position    string    `json:"position"`
	Since       time.Time `json:"since"`
	Until       time.Time `json:"until"`
	Activities  float64   `json:"activities"`
	DistanceM   float64   `json:"distanceM"`
	MovingTimeS float64   `json:"movingTimeS"`
}

func (r *WorkshopReview) check(s *workshopSnapshot, preview WorkshopPreview, p workshop.Projection) error {
	if r == nil {
		return nil
	}
	decision, err := s.workshopDecision(preview, p, r.Submitted)
	if err != nil {
		return err
	}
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
	d.Removals = s.reviewRemovals(preview.MountImpact, submitted)
	for _, span := range preview.MountImpact.After.Direct {
		if !span.End.IsZero() {
			continue
		}
		other := s.unplacedNeighbours(p, span, created)
		if len(other) > 0 {
			d.Direct = false
		}
		part, gear, parent := workshopPart(span.PartID), workshopGear(span.GearID), workshopPart(span.ParentID)
		d.Installations = append(d.Installations, WorkshopInstallation{
			PartID: cmp.Or(created[part], part.ID), Part: s.byTarget[part].Name,
			GearID: cmp.Or(created[gear], gear.ID), Gear: s.byTarget[gear].Name,
			ParentID: cmp.Or(created[parent], parent.ID), Parent: s.byTarget[parent].Name,
			Position: span.Slot, Since: span.Start, Other: other,
		})
	}
	return d, nil
}

// An unnamed position cannot prove that a second part of the same kind
// belongs alongside the first one. Include all such neighbours in the
// approval, including parts created by this request.
func (s *workshopSnapshot) unplacedNeighbours(p workshop.Projection, span workshop.DirectSpan, created map[workshop.Target]string) []WorkshopDetail {
	if span.Slot != "" {
		return nil
	}
	var out []WorkshopDetail
	for _, m := range p.Timeline.Direct {
		if m.PartID == span.PartID || !m.End.IsZero() || m.GearID != span.GearID || m.ParentID != span.ParentID {
			continue
		}
		t := workshopPart(m.PartID)
		if s.byTarget[t].TypeKey == s.byTarget[workshopPart(span.PartID)].TypeKey {
			out = append(out, WorkshopDetail{ID: cmp.Or(created[t], t.ID), Name: s.byTarget[t].Name})
		}
	}
	return out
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

func (s *workshopSnapshot) reviewRemovals(impact WorkshopMountImpact, submitted time.Time) []WorkshopRemoval {
	var out []WorkshopRemoval
	for _, span := range impact.Before.Direct {
		out = append(out, WorkshopRemoval{PartID: span.PartID, Part: s.byTarget[workshopPart(span.PartID)].Name,
			GearID: span.GearID, Gear: s.byTarget[workshopGear(span.GearID)].Name, ParentID: span.ParentID, Parent: s.byTarget[workshopPart(span.ParentID)].Name,
			Position: span.Slot, Since: span.MountedSince(), Until: submitted.UTC()})
	}
	// The new, closed spans carry usage up to the removal. The original
	// open spans would include rides after submission and invalidate approval.
	for _, m := range impact.After.Effective {
		if m.End.IsZero() {
			continue
		}
		use := WorkshopRemoval{PartID: m.PartID, Part: s.byTarget[workshopPart(m.PartID)].Name, GearID: m.GearID, Gear: s.byTarget[workshopGear(m.GearID)].Name,
			Position: m.Position, Since: m.Start, Until: m.End, Activities: m.Activities, DistanceM: m.DistanceM, MovingTimeS: m.MovingTimeS}
		joined := false
		for i, r := range out {
			if r.PartID == m.PartID {
				use.ParentID, use.Parent = r.ParentID, r.Parent
				out[i] = use
				joined = true
				break
			}
		}
		if !joined {
			use.Carried = true
			out = append(out, use)
		}
	}
	return out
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
