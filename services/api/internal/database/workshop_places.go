package database

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopPlace is a position a part can take, with what is there.
type WorkshopPlace struct {
	workshop.MountPlace
	State     WorkshopPlaceState
	Occupants []WorkshopOccupant
	// HasFill says that replacing the part there opens an assembly with a fill.
	HasFill bool
}

type WorkshopOccupant struct {
	workshop.PlaceOccupant
	WorkshopLabel
	// SinceUnknown marks a mounting from older records, whose start is only
	// the day they were taken over.
	SinceUnknown bool
}

type WorkshopPlaceState string

const (
	// WorkshopPlaceFree is continuously free from the day until today, or has
	// room for more parts.
	WorkshopPlaceFree WorkshopPlaceState = "free"
	// WorkshopPlaceOccupied has one part all that time, which can be replaced.
	WorkshopPlaceOccupied WorkshopPlaceState = "occupied"
	// WorkshopPlaceUnclear may be taken by a part without an exact position.
	WorkshopPlaceUnclear WorkshopPlaceState = "unclear"
	// WorkshopPlaceEditor leaves the installation to the workshop itself.
	WorkshopPlaceEditor WorkshopPlaceState = "workshop_only"
)

// readPlaces lists where a part, or any part of a type, can be installed on
// the gear. Every place of an existing part is planned like an installation.
func (x *workshopSelection) readPlaces(ctx context.Context, tx pgx.Tx, q WorkshopRead, page *WorkshopPage) error {
	d := (&workshopDraft{s: x.workshopSnapshot, at: page.Now}).mountPlanner()
	page.Day = q.Day
	if page.Day == "" {
		var err error
		if page.Day, err = d.workshopDay(page.Now); err != nil {
			return err
		}
	}
	start, err := d.mountDay(page.Day)
	if err != nil {
		return err
	}
	part, existing := page.Targets["part"]
	var definition workshop.AssemblyDefinition
	if existing {
		definition = x.projection.DefinitionAt(part, start)
		if refused, ok := errors.AsType[*WorkshopMountError](d.mountable(part, page.Day)); ok {
			page.NotMountable = refused.Reason
		}
	} else {
		if _, known := d.registry.ComponentTypes[q.TypeKey]; !known {
			return invalidWorkshop(WorkshopInvalidQuery, nil)
		}
		definition = workshop.LegacyDefinition(x.catalog, workshopPart(""), q.TypeKey, "", nil)
	}
	x.indexMounts()
	for _, place := range x.projection.MountPlaces(d.registry, page.Targets["gear"], definition, start) {
		if !page.include(q) {
			continue
		}
		row, err := x.mountPlace(d, mountStep{Part: part.ID, Holder: place.Holder, Day: page.Day, definition: definition, place: place, at: start})
		if err != nil {
			return err
		}
		if existing && page.NotMountable == "" && row.State != WorkshopPlaceEditor {
			if err := x.tryPlace(ctx, tx, page, part.ID, &row); err != nil {
				return err
			}
		}
		x.addLabel(page, place.Holder)
		page.Places = append(page.Places, row)
	}
	return nil
}

func (x *workshopSelection) mountPlace(d *mountPlanner, s mountStep) (WorkshopPlace, error) {
	row := WorkshopPlace{MountPlace: s.place, State: WorkshopPlaceFree}
	starts, err := x.mountStarts()
	if err != nil {
		return row, err
	}
	if s.at, err = d.mountInstant(&s, s.Day); err != nil {
		if _, refused := errors.AsType[*WorkshopMountError](err); !refused {
			return row, err
		}
		row.State = WorkshopPlaceEditor
	}
	if s.place.Editor {
		row.State = WorkshopPlaceEditor
	}
	var leaving []WorkshopReplacement
	for _, o := range x.projection.PlaceOccupants(d.registry, s.place, s.definition, s.at) {
		label := WorkshopLabel{}
		if item, ok := x.byTarget[workshopPart(o.PartID)]; ok && workshop.Confirmed(item.Review) {
			label = WorkshopLabel{item.Name, item.TypeKey}
		}
		row.Occupants = append(row.Occupants, WorkshopOccupant{o, label, starts.unknown(o.PartID, o.MountedSince(), directParent(o.DirectSpan), o.Slot)})
		switch {
		case row.State == WorkshopPlaceEditor:
		case o.Unclear:
			if row.State == WorkshopPlaceFree {
				row.State = WorkshopPlaceUnclear
			}
		case s.place.Several:
		case o.Start.After(s.at) || !o.End.IsZero():
			row.State = WorkshopPlaceEditor
		default:
			row.State = WorkshopPlaceOccupied
			leaving = append(leaving, WorkshopReplacement{Part: o.PartID})
		}
	}
	row.HasFill = row.State == WorkshopPlaceOccupied && len(d.openedFills(leaving, s.at)) > 0
	return row, nil
}

// tryPlace plans the installation at a place without recording it. What the
// planner would ask the user stays with the workshop.
func (x *workshopSelection) tryPlace(ctx context.Context, tx pgx.Tx, page *WorkshopPage, part string, row *WorkshopPlace) error {
	m := WorkshopPlacement{Part: part, Holder: row.Holder, Slot: row.Slot, Day: page.Day, FreshIntervals: true}
	if row.State == WorkshopPlaceOccupied {
		for _, o := range row.Occupants {
			if !o.Unclear {
				m.Replaces = append(m.Replaces, WorkshopReplacement{o.PartID, workshop.StatusStored})
			}
		}
		if row.HasFill {
			m.Fill = workshop.DiscardFill
		}
	}
	d := &workshopDraft{s: x.workshopSnapshot, at: page.Now}
	err := d.mountPlanner().planMounts([]WorkshopPlacement{m})
	if err == nil {
		err = x.tryChanges(ctx, tx, page.Now, d.changes)
	}
	if refused := mountPlanRefused(err); refused != nil {
		err = refused
	}
	if _, refused := errors.AsType[*WorkshopMountError](err); refused {
		row.State, err = WorkshopPlaceEditor, nil
	}
	return err
}

func (x *workshopSelection) tryChanges(ctx context.Context, tx pgx.Tx, now time.Time, changes []WorkshopChange) error {
	s := *x.workshopSnapshot
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: s.revision, Changes: slices.Clone(changes), source: WorkshopSourceAssistant, now: now}
	hash, err := r.hash(s.owner)
	if err != nil {
		return err
	}
	preview, _, err := s.planRequest(ctx, tx, r, hash)
	if err != nil {
		return err
	}
	return workshopCompatConflict(preview)
}
