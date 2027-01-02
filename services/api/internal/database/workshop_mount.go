package database

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopPlacement installs a stored part from a day on.
type WorkshopPlacement struct {
	Part   string
	Holder workshop.Target
	// Slot and Side may be empty if they leave only one place.
	Slot, Side string
	Day        string
	// Replaces names every part that leaves its place for the new one.
	Replaces []WorkshopReplacement
	// Fill is workshop.KeepFill or workshop.DiscardFill where a replacement
	// opens an assembly with a fill.
	Fill string
	// FreshIntervals leaves the intervals of a replaced part behind.
	FreshIntervals bool
}

// WorkshopReplacement says what becomes of a replaced part: workshop.StatusStored
// or workshop.StatusRetired.
type WorkshopReplacement struct{ Part, State string }

type WorkshopMountReason string

const (
	WorkshopMountTwice      WorkshopMountReason = "twice"
	WorkshopMountDay        WorkshopMountReason = "day"
	WorkshopMountFuture     WorkshopMountReason = "future"
	WorkshopMountPurchase   WorkshopMountReason = "purchase"
	WorkshopMountNotStored  WorkshopMountReason = "notStored"
	WorkshopMountLater      WorkshopMountReason = "later"
	WorkshopMountRotation   WorkshopMountReason = "rotation"
	WorkshopMountHolder     WorkshopMountReason = "holder"
	WorkshopMountNoPlace    WorkshopMountReason = "noPlace"
	WorkshopMountPlaces     WorkshopMountReason = "places"
	WorkshopMountGap        WorkshopMountReason = "gap"
	WorkshopMountOccupied   WorkshopMountReason = "occupied"
	WorkshopMountNotThere   WorkshopMountReason = "notThere"
	WorkshopMountFillChoice WorkshopMountReason = "fillChoice"
	WorkshopMountNoFill     WorkshopMountReason = "noFill"
	WorkshopMountIntervals  WorkshopMountReason = "intervals"
	WorkshopMountPreview    WorkshopMountReason = "preview"
)

// WorkshopMountError refuses a request. Nothing was recorded.
type WorkshopMountError struct {
	Reason WorkshopMountReason
	// Index is the installation in the request that caused it, -1 if the
	// whole plan was refused.
	Index int
	// Slots lists the keys to choose from.
	Slots []string
	cause error
}

func (e *WorkshopMountError) Error() string {
	text := "workshop installation refused: " + string(e.Reason)
	if e.cause != nil {
		text += ": " + e.cause.Error()
	}
	return text
}

func mountRefused(reason WorkshopMountReason) error { return &WorkshopMountError{Reason: reason} }

// mountStep is an installation with everything resolved that it needs.
type mountStep struct {
	WorkshopPlacement
	index      int
	definition workshop.AssemblyDefinition
	place      workshop.MountPlace
	at         time.Time
	// leaving are the parts to take off the place.
	leaving []WorkshopReplacement
	fills   []workshop.AffectedFill
}

// mountPlanner adds installations to a draft.
type mountPlanner struct {
	*workshopDraft
	registry  catalog.Registry
	usage     *workshopUsage
	discarded map[string]bool
	installed []string
}

func (d *workshopDraft) mountPlanner() *mountPlanner {
	return &mountPlanner{workshopDraft: d, registry: d.s.projection.WithRecordedTypes(d.s.catalog).WorkshopCatalog(), discarded: map[string]bool{}}
}

// MountParts installs parts in one plan: all of them or none. It returns the
// parts it installed, without those that have their place already.
func (w *WorkshopWriter) MountParts(ctx context.Context, mounts []WorkshopPlacement) ([]string, error) {
	var installed []string
	_, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		planner := d.mountPlanner()
		err := planner.planMounts(mounts)
		installed = planner.installed
		return err
	})
	if refused := mountPlanRefused(err); refused != nil {
		err = refused
	}
	if err != nil {
		return nil, err
	}
	return installed, nil
}

// mountPlanRefused translates what the planner would ask the user or cannot
// bring into line with the history. It returns nil for any other error.
func mountPlanRefused(err error) error {
	if _, ok := errors.AsType[*WorkshopMountError](err); err == nil || ok {
		return nil
	}
	invalid, ok := errors.AsType[*WorkshopInvalidError](err)
	if IsWorkshopPreviewRequired(err) && !IsWorkshopBusy(err) || ok && (invalid.Condition == WorkshopInvalidHistory || invalid.Condition == WorkshopInvalidUnsettled) {
		return &WorkshopMountError{Reason: WorkshopMountPreview, Index: -1, cause: err}
	}
	return nil
}

func (d *mountPlanner) planMounts(mounts []WorkshopPlacement) error {
	refuse := func(i int, err error) error {
		if e, ok := errors.AsType[*WorkshopMountError](err); ok {
			e.Index = i
		}
		return err
	}
	seen := map[string]bool{}
	for i, m := range mounts {
		ids := []string{m.Part}
		for _, r := range m.Replaces {
			ids = append(ids, r.Part)
		}
		for _, id := range ids {
			if seen[id] {
				return refuse(i, mountRefused(WorkshopMountTwice))
			}
			seen[id] = true
		}
	}
	var steps []mountStep
	for i, m := range mounts {
		step, err := d.resolveMount(m)
		if err != nil {
			return refuse(i, err)
		}
		if step == nil {
			continue
		}
		step.index = i
		d.installed = append(d.installed, m.Part)
		if slices.ContainsFunc(steps, func(s mountStep) bool { return s.place.SamePlace(step.place) }) {
			return refuse(i, mountRefused(WorkshopMountTwice))
		}
		steps = append(steps, *step)
	}
	if d.review != nil && len(mounts) > 1 && len(steps) > 0 {
		d.review.several = true
	}
	slices.SortStableFunc(steps, func(a, b mountStep) int { return a.at.Compare(b.at) })
	for _, s := range steps {
		if err := d.addMount(s); err != nil {
			return refuse(s.index, err)
		}
	}
	return nil
}

// resolveMount resolves an installation against the recorded state. It returns
// nil if the part has been there since the stated day.
func (d *mountPlanner) resolveMount(m WorkshopPlacement) (*mountStep, error) {
	part := workshopPart(m.Part)
	for _, t := range []workshop.Target{part, m.Holder} {
		if _, err := d.s.resolve(t.Kind, t.ID); err != nil {
			return nil, err
		}
	}
	start, err := d.mountDay(m.Day)
	if err != nil {
		return nil, err
	}
	s := &mountStep{WorkshopPlacement: m, at: start, definition: d.s.projection.DefinitionAt(part, start)}
	places := d.s.projection.MountPlaces(d.registry, m.Holder, s.definition, start)
	places = slices.DeleteFunc(places, func(p workshop.MountPlace) bool { return p.Holder != m.Holder })
	if there, err := d.mountedThere(m); there || err != nil {
		return nil, err
	}
	if err := d.mountable(part, m.Day); err != nil {
		return nil, err
	}
	if s.place, err = m.choosePlace(places); err != nil {
		return nil, err
	}
	if s.place.Editor {
		return nil, mountRefused(WorkshopMountPreview)
	}
	if s.at, err = d.mountInstant(s, m.Day); err != nil {
		return nil, err
	}
	s.leaving, err = d.leavingParts(s)
	return s, err
}

// mountDay returns the first instant of a day in the time zone of the workshop.
func (d *mountPlanner) mountDay(day string) (time.Time, error) {
	zone, err := workshop.LoadZone(d.s.zone)
	if err != nil {
		return time.Time{}, err
	}
	start, end, err := timezone.CivilRange(day, day, zone)
	if err != nil || !start.Before(end) {
		return time.Time{}, mountRefused(WorkshopMountDay)
	}
	now := d.at
	if d.review != nil && !d.review.now.IsZero() {
		now = d.review.now
	}
	if start.After(now) {
		return time.Time{}, mountRefused(WorkshopMountFuture)
	}
	return start.UTC(), nil
}

// mountedThere reports whether the part has had this place since that day.
// What the request says about other parts no longer matters then.
func (d *mountPlanner) mountedThere(m WorkshopPlacement) (bool, error) {
	span, mounted := d.s.projection.PartMount(m.Part)
	if !mounted {
		return false, nil
	}
	day, err := d.workshopDay(span.MountedSince())
	if err != nil {
		return false, err
	}
	// The side of an assembly can have changed since. Its own place has not.
	side := cmp.Or(workshop.SlotSide(span.BikePosition), workshop.SlotSide(span.Slot), m.Side)
	if day != m.Day || directParent(span) != m.Holder || m.Slot != "" && m.Slot != span.Slot && m.Slot != span.BikePosition || m.Side != "" && m.Side != side {
		return false, mountRefused(WorkshopMountNotStored)
	}
	return true, nil
}

func (d *workshopDraft) workshopDay(at time.Time) (string, error) {
	zone, err := workshop.LoadZone(d.s.zone)
	return at.In(zone).Format(time.DateOnly), err
}

// mountable refuses parts that are not simply in storage.
func (d *mountPlanner) mountable(part workshop.Target, day string) error {
	p := d.s.projection
	if !p.Lifecycle.At(part, d.at).Free {
		return mountRefused(WorkshopMountNotStored)
	}
	if slices.ContainsFunc(p.Rotations, func(g workshop.RotationGroup) bool { return slices.Contains(g.MemberIDs, part.ID) }) {
		return mountRefused(WorkshopMountRotation)
	}
	if workshop.IsFill(d.registry, p.DefinitionAt(part, d.at)) {
		return mountRefused(WorkshopMountPreview)
	}
	if i := p.Identities[part]; i != nil && i.PurchasedAt != "" && day < i.PurchasedAt {
		return mountRefused(WorkshopMountPurchase)
	}
	return nil
}

// choosePlace returns the only place the request leaves.
func (m WorkshopPlacement) choosePlace(places []workshop.MountPlace) (workshop.MountPlace, error) {
	var slots []string
	places = slices.DeleteFunc(slices.Clone(places), func(p workshop.MountPlace) bool {
		return m.Slot != "" && p.Slot != m.Slot || m.Side != "" && p.Side != m.Side
	})
	for _, p := range places {
		slots = append(slots, p.Slot)
	}
	switch len(places) {
	case 0:
		return workshop.MountPlace{}, mountRefused(WorkshopMountNoPlace)
	case 1:
		return places[0], nil
	}
	return workshop.MountPlace{}, &WorkshopMountError{Reason: WorkshopMountPlaces, Slots: slots}
}

// mountInstant follows the entries of the same day about the part, the place
// and everything the place is in. A later entry about the part itself would
// put the installation into a gap.
func (d *mountPlanner) mountInstant(s *mountStep, day string) (time.Time, error) {
	at := s.at
	own, near := d.mountEntries(s)
	for i, entry := range append(own, near...) {
		if !entry.After(at) {
			continue
		}
		date, err := d.workshopDay(entry)
		if err != nil {
			return at, err
		}
		// A holder that came or went on another day is a matter for the planner.
		if date == day {
			at = entry.Add(time.Microsecond)
		} else if i < len(own) {
			return at, mountRefused(WorkshopMountLater)
		}
	}
	// Nothing fits behind an entry at the very end of the day.
	if date, err := d.workshopDay(at); err != nil || date != day {
		return at, cmp.Or(err, mountRefused(WorkshopMountPreview))
	}
	holder := d.s.projection.Lifecycle.At(s.Holder, at)
	if holder.State == workshop.StatusRetired || holder.State == workshop.StatusConsumed || holder.GearState == workshop.StatusRetired {
		return at, mountRefused(WorkshopMountHolder)
	}
	return at, nil
}

// mountEntries returns when the part itself changed its place or status after
// it was created, and when its place, the occupants or a holder did.
func (d *mountPlanner) mountEntries(s *mountStep) (own, near []time.Time) {
	p, part := d.s.projection, workshopPart(s.Part)
	around := map[workshop.Target]bool{}
	for t, ok := s.Holder, true; ok; {
		around[t] = true
		var up workshop.DirectSpan
		if up, ok = p.PartMount(t.ID); ok {
			t = directParent(up)
		}
	}
	created := map[time.Time]bool{}
	for _, op := range p.Operations {
		if op.Target == part && op.Kind == "create" {
			created[op.At] = true
		}
	}
	for _, c := range p.Statuses {
		switch {
		case c.Target == part && !created[c.At]:
			own = append(own, c.At)
		case around[c.Target]:
			near = append(near, c.At)
		}
	}
	occupants := map[string]bool{}
	for _, o := range p.PlaceOccupants(d.registry, s.place, s.definition, s.at) {
		occupants[o.PartID] = true
	}
	for _, span := range p.Timeline.Direct {
		switch {
		case span.PartID == s.Part:
			own = append(own, span.Start, span.End)
		case occupants[span.PartID] || around[workshopPart(span.PartID)]:
			near = append(near, span.Start, span.End)
		}
	}
	for _, e := range p.Assembly.Events {
		if e.ParentID == s.Holder.ID {
			near = append(near, e.At)
		}
	}
	return own, near
}

// leavingParts checks the parts at the place from the day until today against
// those the request names. Only a part with the place all that time can go.
func (d *mountPlanner) leavingParts(s *mountStep) ([]WorkshopReplacement, error) {
	p := d.s.projection
	there, unclear := map[string]bool{}, map[string]bool{}
	for _, o := range p.PlaceOccupants(d.registry, s.place, s.definition, s.at) {
		switch {
		case o.Unclear:
			unclear[o.PartID] = o.PartID != "" && !o.Start.IsZero() && !o.Start.After(s.at) && o.End.IsZero()
		case s.place.Several:
			there[o.PartID] = o.End.IsZero() && !o.Start.After(s.at)
		case o.Start.After(s.at) || !o.End.IsZero():
			return nil, mountRefused(WorkshopMountGap)
		default:
			there[o.PartID] = true
		}
	}
	named := map[string]bool{}
	for _, r := range s.Replaces {
		if _, err := d.s.resolve(workshop.PartTarget, r.Part); err != nil {
			return nil, err
		}
		if !there[r.Part] && !unclear[r.Part] {
			return nil, mountRefused(WorkshopMountNotThere)
		}
		named[r.Part] = true
	}
	if !s.place.Several {
		for id := range there {
			if !named[id] {
				return nil, mountRefused(WorkshopMountOccupied)
			}
		}
	}
	if len(s.Replaces) == 0 {
		return nil, nil
	}
	for _, id := range append([]string{s.Part}, slices.Sorted(maps.Keys(named))...) {
		// The parts on a handlebar or frame, and a fill, need decisions of their own.
		def := p.DefinitionAt(workshopPart(id), s.at)
		if workshop.BikeCarrier(d.registry, def) != "" || workshop.IsFill(d.registry, def) {
			return nil, mountRefused(WorkshopMountPreview)
		}
	}
	s.fills = d.openedFills(s.Replaces, s.at)
	return s.Replaces, nil
}

// openedFills lists the fills in the assemblies that the parts leave open.
func (d *mountPlanner) openedFills(leaving []WorkshopReplacement, at time.Time) []workshop.AffectedFill {
	var out []workshop.AffectedFill
	for _, r := range leaving {
		for _, f := range d.s.projection.AffectedFills(d.registry, r.Part, at) {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// addMount records the swap itself, then what becomes of the old parts and
// the intervals the new one continues.
func (d *mountPlanner) addMount(s mountStep) error {
	var effects workshop.Effects
	for _, r := range s.leaving {
		effects.Moves = append(effects.Moves, workshop.Move{PartID: r.Part})
	}
	open := slices.DeleteFunc(slices.Clone(s.fills), func(f workshop.AffectedFill) bool { return d.discarded[f.PartID] })
	switch {
	case s.Fill == "" && len(open) > 0:
		return mountRefused(WorkshopMountFillChoice)
	case s.Fill != "" && len(s.fills) == 0, s.Fill == workshop.KeepFill && len(open) == 0:
		return mountRefused(WorkshopMountNoFill)
	}
	for _, f := range open {
		if s.Fill == workshop.DiscardFill {
			d.discarded[f.PartID] = true
			effects.Moves = append(effects.Moves, workshop.Move{PartID: f.PartID})
		}
		effects.Actions = append(effects.Actions, workshop.AssemblyAction{Kind: s.Fill, PartID: f.PartID, ParentID: f.ParentID})
	}
	move := workshop.Move{PartID: s.Part, Slot: s.place.Slot}
	if s.Holder.Kind == workshop.PartTarget {
		move.ParentID = s.Holder.ID
	} else {
		move.GearID = s.Holder.ID
	}
	effects.Moves = append(effects.Moves, move)
	part := workshopPart(s.Part)
	if err := d.addData("move", part, s.at, "", effects); err != nil {
		return err
	}
	for _, r := range s.leaving {
		if r.State == workshop.StatusRetired {
			if err := d.add(workshopStatusChange(WorkshopRef{Kind: workshop.PartTarget, ID: r.Part}, s.at, 0, r.State)); err != nil {
				return err
			}
		}
	}
	if s.FreshIntervals || len(s.leaving) == 0 {
		return nil
	}
	return d.continueIntervals(s)
}

func (d *mountPlanner) continueIntervals(s mountStep) error {
	if d.usage == nil {
		usage, err := d.s.usage(d.s.projection)
		if err != nil {
			return err
		}
		d.usage = &usage
	}
	part, p := workshopPart(s.Part), d.s.projection
	lifetime, err := d.usage.lifetime(p, part)
	if err != nil {
		return err
	}
	var tasks []workshop.TaskDefinition
	for _, r := range s.leaving {
		old := workshopPart(r.Part)
		if !p.Services.TakesOverIntervals(d.registry, p.DefinitionAt(old, s.at), s.definition, lifetime) {
			continue
		}
		for _, t := range p.Services.Tasks {
			if t.Target == old && t.Recurring() {
				tasks = append(tasks, t.Continue(s.at, d.s.zone))
			}
		}
	}
	if tasks, err = mergedIntervals(tasks); err != nil {
		return err
	}
	for _, task := range tasks {
		if err := d.service(part, s.at, "", workshop.ServiceChange{Task: &task}); err != nil {
			return err
		}
	}
	return nil
}

// mergedIntervals keeps one of the intervals that several replaced parts had
// in common. Different rules for the same interval leave no answer.
func mergedIntervals(tasks []workshop.TaskDefinition) ([]workshop.TaskDefinition, error) {
	var out []workshop.TaskDefinition
	for _, task := range tasks {
		i := slices.IndexFunc(out, func(o workshop.TaskDefinition) bool { return task.Key != "" && o.Key == task.Key })
		if i < 0 {
			out = append(out, task)
		} else if !reflect.DeepEqual(out[i].Conditions, task.Conditions) || !reflect.DeepEqual(out[i].WarningPercent, task.WarningPercent) {
			return nil, mountRefused(WorkshopMountIntervals)
		}
	}
	return out, nil
}
