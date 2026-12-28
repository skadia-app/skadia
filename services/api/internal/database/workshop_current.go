package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Existing equipment readers still need the current root and legacy counters.
// Direct attachments and lifetime usage have different boundaries: a wheel
// in storage can retain its tyre, and moving it never resets either total.
type currentWorkshopRow struct {
	ID        string     `json:"id"`
	Gear      string     `json:"gear,omitempty"`
	Parent    string     `json:"parent,omitempty"`
	Slot      string     `json:"slot,omitempty"`
	Installed *time.Time `json:"installed,omitempty"`
	Removed   *time.Time `json:"removed,omitempty"`
	State     string     `json:"state"`
	Retired   string     `json:"retired,omitempty"`
	storedTotals
}

// projectCurrent writes the current state of all parts and of the gear named
// by gearIDs, or of all gear when nil.
func (s *workshopSnapshot) projectCurrent(ctx context.Context, q Querier, p workshop.Projection, gearIDs []string) error {
	u, err := s.usage(p)
	if err != nil {
		return err
	}
	zone, err := workshop.LoadZone(p.Zone)
	if err != nil {
		return err
	}
	last := map[string]workshop.DirectSpan{}
	for _, d := range p.Timeline.Direct {
		last[d.PartID] = d
	}
	// A position documented only from some instant on, as at the takeover,
	// does not end the mounting it continues: the installation date stays.
	installed := map[string]time.Time{}
	mounts := mountsByPart(p, effectiveByPart(p))
	for part, list := range mounts {
		for _, m := range list {
			if d, ok := last[part]; ok && d.PositionReason == "" && !m.PositionFrom.IsZero() && m.PositionFrom.Equal(d.Start) {
				installed[part] = m.Start
			}
		}
	}
	retired := map[workshop.Target]string{}
	for _, c := range p.Statuses {
		if c.State == workshop.StatusRetired {
			retired[c.Target] = c.At.In(zone).Format(time.DateOnly)
		}
	}
	var gear, parts []currentWorkshopRow
	now := time.Now()
	for _, item := range s.items {
		if !workshop.Confirmed(item.Review) {
			continue
		}
		t := item.Target
		if t.Kind == workshop.GearTarget && gearIDs != nil && !slices.Contains(gearIDs, t.ID) {
			continue
		}
		a := p.Lifecycle.At(t, now)
		counters, err := u.lifetime(p, t)
		if err != nil {
			return err
		}
		row := currentWorkshopRow{ID: t.ID, State: a.State, storedTotals: counterTotals(counters)}
		if a.State == workshop.StatusUnknown {
			row.State = workshop.StatusStored
		}
		if t.Kind == workshop.GearTarget {
			if a.State == workshop.StatusRetired {
				row.Retired = retired[t]
			}
			gear = append(gear, row)
			continue
		}
		switch a.State {
		case workshop.StatusConsumed:
			row.State = workshop.StatusRetired
		case workshop.StatusMounted:
			row.State = workshop.StatusActive
		case workshop.StatusNew:
			row.State = workshop.StatusStored
		}
		row.Gear = a.GearID
		if d, ok := last[t.ID]; ok {
			since := d.MountedSince()
			row.Installed = &since
			if start, ok := installed[t.ID]; ok {
				row.Installed = &start
			}
			if d.End.IsZero() {
				row.Parent = d.ParentID
				row.Slot = d.Slot
			} else {
				row.Removed = &d.End
			}
		}
		parts = append(parts, row)
	}
	if len(gear) > 0 {
		if _, err = q.Exec(ctx, `UPDATE gear g SET status=r.state, is_retired=r.state='retired', retired_at=r.retired,
    total_distance_m=r.distance,total_moving_time_s=r.moving,total_time_s=r.elapsed,total_activities=r.uses,
    total_elevation_gain_m=r.gain,total_elevation_loss_m=r.loss
    FROM jsonb_to_recordset($2::jsonb) r(id uuid,state text,retired date,distance float8,moving bigint,elapsed bigint,uses integer,gain float8,loss float8)
    WHERE g.user_id=$1 AND g.id=r.id AND
    (g.status,g.is_retired,g.retired_at,g.total_distance_m,g.total_moving_time_s,g.total_time_s,g.total_activities,g.total_elevation_gain_m,g.total_elevation_loss_m)
    IS DISTINCT FROM (r.state,r.state='retired',r.retired,r.distance,r.moving,r.elapsed,r.uses,r.gain,r.loss)`, s.owner, gear); err != nil {
			return fmt.Errorf("project gear: %w", err)
		}
	}
	if len(parts) > 0 {
		if _, err = q.Exec(ctx, `UPDATE gear_components c SET gear_id=r.gear,parent_component_id=r.parent,slot_key=r.slot,
    installed_at=r.installed,removed_at=r.removed,status=r.state,is_retired=r.state='retired',
    total_distance_m=r.distance,total_moving_time_s=r.moving,total_time_s=r.elapsed,total_activities=r.uses,
    total_elevation_gain_m=r.gain,total_elevation_loss_m=r.loss
    FROM jsonb_to_recordset($2::jsonb) r(id uuid,gear uuid,parent uuid,slot text,installed timestamptz,removed timestamptz,state text,
      distance float8,moving bigint,elapsed bigint,uses integer,gain float8,loss float8)
    WHERE c.user_id=$1 AND c.id=r.id AND
    (c.gear_id,c.parent_component_id,c.slot_key,c.installed_at,c.removed_at,c.status,c.is_retired,
     c.total_distance_m,c.total_moving_time_s,c.total_time_s,c.total_activities,c.total_elevation_gain_m,c.total_elevation_loss_m)
    IS DISTINCT FROM (r.gear,r.parent,r.slot,r.installed,r.removed,r.state,r.state='retired',r.distance,r.moving,r.elapsed,r.uses,r.gain,r.loss)`, s.owner, parts); err != nil {
			return fmt.Errorf("project parts: %w", err)
		}
	}
	return nil
}
