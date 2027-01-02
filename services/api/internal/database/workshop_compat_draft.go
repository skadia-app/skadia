package database

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopDraft collects the journal changes one older request stands for.
// It is built under the account's workshop lock from the state the changes
// are planned on, so nothing can change between reading and recording. What
// is recorded already adds no change.
type workshopDraft struct {
	s       *workshopSnapshot
	at      time.Time
	review  *WorkshopReview
	changes []WorkshopChange
	// recorded, if any, runs after the changes were recorded.
	recorded func(context.Context, pgx.Tx) error
}

// commitWorkshopDraft records the changes build adds to the draft in one
// request. Without any the result is empty and the journal stays as it is.
func (db *DB) commitWorkshopDraft(ctx context.Context, userID string, build func(context.Context, pgx.Tx, *workshopDraft) error) (WorkshopResult, error) {
	return db.workshopWriter(userID).draft(ctx, build)
}

func (w *WorkshopWriter) draft(ctx context.Context, build func(context.Context, pgx.Tx, *workshopDraft) error) (WorkshopResult, error) {
	var d *workshopDraft
	return w.writeWorkshopChanges(ctx, nil, workshopCommit{
		derive: func(ctx context.Context, tx pgx.Tx, s *workshopSnapshot) ([]WorkshopChange, error) {
			d = &workshopDraft{s: s, at: w.instant(), review: w.review}
			if err := build(ctx, tx, d); err != nil {
				return nil, err
			}
			if w.review != nil {
				if err := d.followRecordedEdits(); err != nil {
					return nil, err
				}
			}
			return d.changes, nil
		},
		record: func(ctx context.Context, tx pgx.Tx, _ WorkshopPreview, _ string) error {
			if d.recorded == nil {
				return nil
			}
			return d.recorded(ctx, tx)
		},
	})
}

// A metadata change is a complete identity. Inserting it before an edit
// made while approval was pending would immediately undo the approved fields.
// Follow later edits on the submission day and show that exact time. An
// edit on another day needs a new request.
func (d *workshopDraft) followRecordedEdits() error {
	if len(d.changes) != 1 || d.changes[0].Kind != "edit" {
		return nil
	}
	change := &d.changes[0]
	target := workshop.Target{Kind: change.Target.Kind, ID: change.Target.ID}
	loc, err := workshop.LoadZone(d.s.zone)
	if err != nil {
		return err
	}
	day := d.at.In(loc).Format(time.DateOnly)
	for _, op := range d.s.projection.Operations {
		if op.Target != target || op.Kind != "edit" {
			continue
		}
		change.At, err = d.following(change.At, day, op.At)
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *workshopDraft) add(change WorkshopChange, err error) error {
	if err != nil {
		return err
	}
	change.Order = int64(len(d.changes))
	d.changes = append(d.changes, change)
	return nil
}

// addData records data as a change of the given kind.
func (d *workshopDraft) addData(kind string, target workshop.Target, at time.Time, supersedes string, data any) error {
	raw, err := json.Marshal(data)
	return d.add(WorkshopChange{Kind: kind, Target: WorkshopRef{Kind: target.Kind, ID: target.ID}, At: at, Supersedes: supersedes, Data: raw}, err)
}

// addNoted records data with the reason the request gives, if any.
func (d *workshopDraft) addNoted(kind string, target WorkshopRef, at time.Time, data map[string]any, reason string) error {
	if reason = strings.TrimSpace(reason); reason != "" {
		data["reason"] = reason
	}
	raw, err := json.Marshal(data)
	return d.add(WorkshopChange{Kind: kind, Target: target, At: at, Data: raw}, err)
}

func (d *workshopDraft) state(t workshop.Target) string {
	return d.s.projection.Lifecycle.At(t, d.at).State
}

// edit changes fields of the recorded identity. typeKey, if any, is the
// type the item has from now on; details the type has no field for go.
func (d *workshopDraft) edit(t workshop.Target, typeKey string, change func(*workshop.IdentityInput)) error {
	if _, err := d.s.resolve(t.Kind, t.ID); err != nil {
		return err
	}
	current := d.s.projection.Identities[t]
	if current == nil {
		return ErrWorkshopTarget
	}
	recorded := current.IdentityInput
	recorded.ApproveProposal = false
	edited := recorded
	if typeKey != "" && typeKey != recorded.TypeKey {
		planned, err := d.s.projection.PlanType(d.s.catalog, t, typeKey, d.at)
		if err != nil {
			return invalidWorkshop(WorkshopInvalidIdentity, err)
		}
		var body struct {
			Identity workshop.IdentityInput `json:"identity"`
		}
		if err := json.Unmarshal(planned[0].Data, &body); err != nil {
			return err
		}
		edited = body.Identity
	}
	change(&edited)
	if d.sameIdentity(t, recorded, edited) {
		return nil
	}
	return d.add(workshopIdentityChange("edit", WorkshopRef{Kind: t.Kind, ID: t.ID}, d.at, 0, edited))
}

// sameIdentity compares two identities as the journal would record them.
func (d *workshopDraft) sameIdentity(t workshop.Target, a, b workshop.IdentityInput) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	c := d.s.catalog
	c.ComponentAttributeDefaults, c.GearAttributeDefaults = nil, nil
	x, err := workshop.ResolveIdentity(d.s.projection.WithRecorded(c, t, a), t, a)
	if err != nil {
		return false
	}
	y, err := workshop.ResolveIdentity(d.s.projection.WithRecorded(c, t, b), t, b)
	return err == nil && reflect.DeepEqual(x.IdentityInput, y.IdentityInput)
}

// status records a status unless the item has it. A part leaves its place
// first; putting one back into use needs a chosen place.
func (d *workshopDraft) status(t workshop.Target, state string, at time.Time) error {
	if _, err := d.s.resolve(t.Kind, t.ID); err != nil {
		return err
	}
	if d.review != nil && statusOvertaken(d.s.projection, t, d.review.Submitted) {
		return workshopConflict(WorkshopConflictOvertaken)
	}
	if t.Kind == workshop.PartTarget {
		if state != workshop.StatusStored && state != workshop.StatusRetired {
			return workshopConflict(WorkshopConflictMount)
		}
		if d.attached(t.ID, at) {
			if err := d.move(at, workshop.Move{PartID: t.ID}); err != nil {
				return err
			}
		} else if d.s.projection.Lifecycle.At(t, at).State == state {
			return nil
		}
	} else if d.s.projection.Lifecycle.At(t, at).State == state {
		return nil
	}
	return d.add(workshopStatusChange(WorkshopRef{Kind: t.Kind, ID: t.ID}, at, 0, state))
}

// statedTime reads when a change happened: a timestamp, a calendar day or now.
func (d *workshopDraft) statedTime(when string) (time.Time, error) {
	if when == "" {
		return d.at, nil
	}
	if d.review != nil {
		return workshopInstantBefore(d.s.zone, when, d.review.now)
	}
	return workshopInstantIn(d.s.zone, when)
}

// statusTime reads when an item took a status. A day names no hour, so an
// entry of the same day that states something else, such as the takeover,
// comes first.
func (d *workshopDraft) statusTime(t workshop.Target, state, when string) (time.Time, error) {
	at, err := d.statedTime(when)
	if err != nil || when == "" {
		return at, err
	}
	for _, c := range d.s.projection.Statuses {
		if c.Target != t || c.State == state {
			continue
		}
		if at, err = d.following(at, when, c.At); err != nil {
			return at, err
		}
	}
	return at, nil
}

// following returns the stated time once entry has happened. A calendar day
// covers an entry of the same day; any other later entry contradicts it.
func (d *workshopDraft) following(at time.Time, stated string, entry time.Time) (time.Time, error) {
	if !entry.After(at) {
		return at, nil
	}
	zone, err := workshop.LoadZone(d.s.zone)
	if err != nil {
		return at, err
	}
	day := at.In(zone).Format(time.DateOnly)
	if strings.TrimSpace(stated) != day || entry.In(zone).Format(time.DateOnly) != day {
		return at, workshopConflict(WorkshopConflictHistory)
	}
	return entry.Add(time.Microsecond), nil
}

func (d *workshopDraft) attached(part string, at time.Time) bool {
	return d.s.projection.Timeline.AttachedBefore(part, at, math.MaxInt64)
}

// place returns the current place of a part, if it is attached.
func (d *workshopDraft) place(part string) (workshop.DirectSpan, bool) {
	i := slices.IndexFunc(d.s.projection.Timeline.Direct, func(s workshop.DirectSpan) bool { return s.PartID == part && s.End.IsZero() })
	if i < 0 {
		return workshop.DirectSpan{}, false
	}
	return d.s.projection.Timeline.Direct[i], true
}

// settled names the position of a mount whose place leaves only one. A place
// another part holds needs a choice, unless that part is leaving.
func (d *workshopDraft) settled(m workshop.Move, part workshop.AssemblyDefinition, at time.Time, leaving string) (workshop.Move, error) {
	target := workshopGear(m.GearID)
	if m.ParentID != "" {
		target = workshopPart(m.ParentID)
	}
	parent := d.s.projection.DefinitionAt(target, at)
	m.Slot = workshop.SettlePosition(d.s.catalog.WorkshopCatalog(), parent, part, m.Slot)
	if m.Slot == "" || workshop.TakesSeveral(parent, part, m.Slot) {
		return m, nil
	}
	for _, s := range d.s.projection.Timeline.Direct {
		if s.GearID == m.GearID && s.ParentID == m.ParentID && s.Slot == m.Slot && s.PartID != m.PartID && s.PartID != leaving && s.Window().Contains(at) {
			return m, workshopConflict(WorkshopConflictMount)
		}
	}
	return m, nil
}

func (d *workshopDraft) move(at time.Time, moves ...workshop.Move) error {
	return d.add(workshopMoveChange(WorkshopRef{Kind: workshop.PartTarget, ID: moves[len(moves)-1].PartID}, at, 0, moves...))
}

// mount moves a part to its place, at the only position there is for it.
func (d *workshopDraft) mount(place workshop.Move, at time.Time) error {
	place, err := d.settled(place, d.s.projection.DefinitionAt(workshopPart(place.PartID), at), at, "")
	if err != nil {
		return err
	}
	return d.move(at, place)
}
