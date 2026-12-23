package database

import (
	"context"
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
	changes []WorkshopChange
	// recorded, if any, runs after the changes were recorded.
	recorded func(context.Context, pgx.Tx) error
}

// commitWorkshopDraft records the changes build adds to the draft in one
// request. Without any the result is empty and the journal stays as it is.
func (db *DB) commitWorkshopDraft(ctx context.Context, userID string, build func(context.Context, pgx.Tx, *workshopDraft) error) (WorkshopResult, error) {
	var d *workshopDraft
	return db.commitWorkshopCompatWith(ctx, userID, nil, workshopCommit{
		derive: func(ctx context.Context, tx pgx.Tx, s *workshopSnapshot) ([]WorkshopChange, error) {
			d = &workshopDraft{s: s, at: time.Now().UTC()}
			err := build(ctx, tx, d)
			return d.changes, err
		},
		record: func(ctx context.Context, tx pgx.Tx, _ WorkshopPreview, _ string) error {
			if d.recorded == nil {
				return nil
			}
			return d.recorded(ctx, tx)
		},
	})
}

func (d *workshopDraft) add(change WorkshopChange, err error) error {
	if err != nil {
		return err
	}
	change.Order = int64(len(d.changes))
	d.changes = append(d.changes, change)
	return nil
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
	if m.Slot == "" || workshop.TakesSeveral(parent, m.Slot) {
		return m, nil
	}
	for _, s := range d.s.projection.Timeline.Direct {
		if s.GearID == m.GearID && s.ParentID == m.ParentID && s.Slot == m.Slot && s.PartID != m.PartID && s.PartID != leaving && s.Window().Contains(at) {
			return m, workshopConflict(WorkshopConflictMount)
		}
	}
	return m, nil
}
