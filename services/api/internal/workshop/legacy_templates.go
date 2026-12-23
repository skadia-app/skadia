package workshop

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// LegacyTemplate records a layout the takeover applied to a legacy entry
// that had none.
type LegacyTemplate struct {
	Target Target `json:"target"`
	Key    string `json:"key"`
}

// Assemble completes a reconciled report with what the catalog says about its
// entries: their layouts, the positions these decide, and the rotations. The
// inferred layouts are added to definitions.
func (r *LegacyReport) Assemble(registry catalog.Registry, definitions map[Target]AssemblyDefinition) error {
	r.Templates = InferLegacyTemplates(registry, definitions, r.Evidence.Items, r.Evidence.Rotations)
	r.PlaceRotations(registry, definitions)
	if err := r.PlaceLegacyChildren(registry, definitions); err != nil {
		return err
	}
	if err := r.openSharedPositions(registry, definitions); err != nil {
		return err
	}
	groups, conflicts, err := ImportLegacyRotations(*r, registry, definitions)
	if err != nil {
		return err
	}
	r.Rotations = groups
	r.Conflicts = append(r.Conflicts, conflicts...)
	return r.reviewUnfitPlaces(registry, definitions)
}

// reviewUnfitPlaces puts every part under review whose recorded place the
// replay would refuse. The older records never compared the types of a part
// and its gear, and the type of either may have changed since.
func (r *LegacyReport) reviewUnfitPlaces(registry catalog.Registry, definitions map[Target]AssemblyDefinition) error {
	replay := newAssemblyReplay(catalog.Registry{}, registry, maps.Clone(definitions))
	for _, c := range r.Baseline {
		c.Moves = slices.Clone(c.Moves)
		if err := replay.resolveMounts(&c, nil, true); err != nil {
			return err
		}
	}
	for _, issue := range replay.history.Issues {
		if issue.Blocking {
			r.conflict(Target{PartTarget, issue.PartID}, LegacyReference{legacyComponent, issue.PartID}, LegacyUnfitPlace)
		}
	}
	return nil
}

// unfitParts names the parts reviewUnfitPlaces reported.
func (t *Takeover) unfitParts() map[string]bool {
	out := map[string]bool{}
	for _, c := range t.Conflicts {
		if c.Code == LegacyUnfitPlace {
			out[c.Target.ID] = true
		}
	}
	return out
}

// InferLegacyTemplates gives a legacy part, and a gear with a rotation, the
// layout of its type when the catalog has exactly one for it. Every
// current child of a part needs a slot in it; gear takes any child of a
// known type, as children without a slot stay where they are. A recorded
// slot must exist in the layout and take the child. Legacy entries carry no layout, so without
// one a wheel cannot take part in assembly work such as renewing a fill,
// and a rotation has no position. Other gear keeps its free layout, so
// that its recorded slots stay valid. Definitions are updated in place.
func InferLegacyTemplates(registry catalog.Registry, definitions map[Target]AssemblyDefinition, items []LegacyItem, rotations []LegacyRotation) []LegacyTemplate {
	rotating := map[Target]bool{}
	for _, g := range rotations {
		rotating[Target{GearTarget, g.GearID}] = true
	}
	slots := map[Target]string{}
	children := map[Target][]Target{}
	for _, item := range items {
		slots[item.Target] = item.Slot
		if item.Target.Kind != PartTarget || item.State == "retired" || !item.RemovedAt.IsZero() {
			continue
		}
		switch {
		case item.ParentID != "":
			parent := Target{PartTarget, item.ParentID}
			children[parent] = append(children[parent], item.Target)
		case item.GearID != "":
			gear := Target{GearTarget, item.GearID}
			children[gear] = append(children[gear], item.Target)
		}
	}
	keys := slices.SortedFunc(maps.Keys(definitions), compareTargets)
	var out []LegacyTemplate
	for _, target := range keys {
		d := definitions[target]
		if d.Template != nil || target.Kind == PartTarget && d.Defaults == nil || target.Kind == GearTarget && !rotating[target] {
			continue
		}
		t, ok := catalogLayout(registry, d)
		if !ok {
			continue
		}
		fits := true
		for _, child := range children[target] {
			c, ok := definitions[child]
			slot, known := t.Slot(slots[child])
			if !ok || c.Defaults == nil || slots[child] != "" && (!known || !c.matches(registry, slot.ComponentType)) {
				fits = false
				break
			}
			if fitting, _ := (AssemblyDefinition{Template: &t}).fittingSlots(registry, c); target.Kind == PartTarget && len(fitting) == 0 {
				fits = false
				break
			}
		}
		if !fits {
			continue
		}
		d.Template = &t
		definitions[target] = d
		out = append(out, LegacyTemplate{Target: target, Key: t.Key})
	}
	return out
}

// catalogLayout is the one layout the catalog has for a type, if there is
// exactly one. Layouts the account added are further choices: they do not
// make the shared layout of a type ambiguous, and one of them only counts for
// a type without a shared layout.
func catalogLayout(registry catalog.Registry, d AssemblyDefinition) (catalog.WorkshopTemplate, bool) {
	var match, personal []catalog.WorkshopTemplate
	for _, t := range registry.Templates {
		if d.Target.Kind == GearTarget && t.GearType != "" && d.matches(registry, t.GearType) ||
			d.Target.Kind == PartTarget && t.ComponentType != "" && d.matches(registry, t.ComponentType) {
			if catalog.IsPersonal(t.Key) {
				personal = append(personal, t)
			} else {
				match = append(match, t)
			}
		}
	}
	if len(match) == 0 {
		match = personal
	}
	if len(match) != 1 {
		return catalog.WorkshopTemplate{}, false
	}
	return match[0], true
}

// withCatalogLayout lets gear without a recorded layout, such as gear from
// before the takeover, offer the positions of its type. The recorded
// definition stays as it is, and so do mounts outside these positions.
func (d AssemblyDefinition) withCatalogLayout(registry catalog.Registry) AssemblyDefinition {
	if d.Template == nil {
		if t, ok := catalogLayout(registry, d); ok {
			d.Template = &t
		}
	}
	return d
}

// legacySides maps the legacy part types that name their side to it. The
// legacy catalog offered a front and a rear tyre type before parts had
// positions; such a type is recorded evidence, unlike the part's name.
var legacySides = map[string]string{"bike.front_tire": "front", "bike.rear_tire": "rear"}

// legacySide is the side a legacy part records for itself: its position
// attribute, or else a type that names the side.
func legacySide(d AssemblyDefinition) string {
	for _, key := range []string{"position.front_rear", "position"} {
		if v := d.Options[key]; v == "front" || v == "rear" {
			return v
		}
	}
	for _, key := range d.TypePath {
		if side := legacySides[key]; side != "" {
			return side
		}
	}
	return ""
}

// PlaceLegacyChildren gives each child of an entry with an inferred layout
// the position the evidence decides: the only position of the layout for
// its type, or, of a front and a rear position, the side the part records.
// A position the takeover or a rotation already set stays. Positions that
// two parts would hold at the same time stay open, as do children the
// evidence cannot place; the gear then lists them for review. Names never
// decide a position. Call after PlaceRotations.
func (r *LegacyReport) PlaceLegacyChildren(registry catalog.Registry, definitions map[Target]AssemblyDefinition) error {
	inferred := map[Target]bool{}
	for _, t := range r.Templates {
		inferred[t.Target] = true
	}
	if len(inferred) == 0 {
		return nil
	}
	timeline, err := BuildTimeline(r.Baseline)
	if err != nil {
		return err
	}
	type edge struct {
		parent Target
		part   string
	}
	chosen := map[edge]catalog.WorkshopSlot{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if s.Slot != "" || !inferred[e.parent] {
			continue
		}
		if _, seen := chosen[e]; seen {
			continue
		}
		parent, child := definitions[e.parent], definitions[Target{PartTarget, s.PartID}]
		_, candidates := parent.fittingSlots(registry, child)
		if len(candidates) > 1 {
			side := legacySide(child)
			candidates = slices.DeleteFunc(candidates, func(slot catalog.WorkshopSlot) bool {
				return side == "" || !strings.HasSuffix(slot.Key, "_"+side)
			})
		}
		if len(candidates) == 1 {
			chosen[e] = candidates[0]
		} else {
			chosen[e] = catalog.WorkshopSlot{}
		}
	}
	// A position, or a group of alternatives, holds one part at a time.
	// Leave every placement open that would share one with another part.
	exclusive := func(slot catalog.WorkshopSlot) string {
		switch {
		case slot.Alternative != "":
			return "alternative:" + slot.Alternative
		case !slot.Multiple && slot.Key != "":
			return "slot:" + slot.Key
		}
		return ""
	}
	type held struct {
		span DirectSpan
		edge edge
		new  bool
	}
	groups := map[string][]held{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if !inferred[e.parent] {
			continue
		}
		slot, isNew := chosen[e]
		if s.Slot != "" {
			slot, _ = definitions[e.parent].Template.Slot(s.Slot)
			slot.Key, isNew = s.Slot, false
		}
		if key := exclusive(slot); key != "" {
			k := e.parent.Kind + "/" + e.parent.ID + "/" + key
			groups[k] = append(groups[k], held{s, e, isNew})
		}
	}
	rejected := map[edge]bool{}
	for _, list := range groups {
		for i, a := range list {
			for _, b := range list[i+1:] {
				if a.edge.part == b.edge.part || !a.span.Window().Overlaps(b.span.Window()) {
					continue
				}
				for _, h := range []held{a, b} {
					if h.new {
						rejected[h.edge] = true
					}
				}
			}
		}
	}
	for i := range r.Baseline {
		for j, m := range r.Baseline[i].Moves {
			if m.Slot != "" || m.PartID == "" || m.GearID == "" && m.ParentID == "" {
				continue
			}
			e := edge{directParent(m.ParentID, m.GearID), m.PartID}
			if slot := chosen[e]; slot.Key != "" && !rejected[e] {
				r.Baseline[i].Moves[j].Slot, r.Baseline[i].Moves[j].Exclusive = slot.Key, !slot.Multiple
			}
		}
	}
	r.Positions, r.placed = LegacyPositions{}, map[string]bool{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if s.Slot != "" || !s.End.IsZero() || !inferred[e.parent] {
			continue
		}
		if chosen[e].Key != "" && !rejected[e] {
			r.Positions.Placed++
			r.placed[s.PartID] = true
		} else if OffersPosition(registry, definitions[e.parent], definitions[Target{PartTarget, s.PartID}]) {
			// A part the layout has no position for stays where it is; it
			// is not open for review.
			r.Positions.Open++
		}
	}
	return nil
}

// openSharedPositions leaves the position of a part open for review when an
// assembly brings another part to the same one, such as a tyre recorded on
// the bike and another in its front wheel. The older records never compared
// the two. The part stays on the gear all the same.
func (r *LegacyReport) openSharedPositions(registry catalog.Registry, definitions map[Target]AssemblyDefinition) error {
	if len(r.Templates) == 0 {
		return nil // Without a layout an assembly brings no part to a position.
	}
	reported := map[string]bool{}
	for {
		at, moves, err := r.sharedPosition(registry, definitions)
		if err != nil || moves == nil {
			return err
		}
		m := moves[0]
		if m.GearID == "" {
			m = moves[1]
		}
		open := true
		for i, v := range slices.Backward(r.Baseline) {
			j := slices.IndexFunc(v.Moves, func(b Move) bool { return b.PartID == m.PartID })
			if j < 0 {
				continue
			}
			if i > at {
				open = false
				continue
			}
			v.Moves[j].Slot, v.Moves[j].Exclusive = "", false
			break
		}
		if open {
			r.Positions.Open++
			if r.placed[m.PartID] {
				r.Positions.Placed--
			}
		}
		if !reported[m.PartID] {
			reported[m.PartID] = true
			r.conflict(Target{PartTarget, m.PartID}, LegacyReference{legacyComponent, m.PartID}, "slot_conflict")
		}
	}
}

// sharedPosition replays the baseline like the commit and returns the first
// change that brings two parts to one position, with their mounts. The replay
// lets one of them leave where the change does not name it. Here that is a
// position both were recorded at, which only the user can settle.
func (r *LegacyReport) sharedPosition(registry catalog.Registry, definitions map[Target]AssemblyDefinition) (int, []Move, error) {
	replay := newAssemblyReplay(catalog.Registry{}, registry, maps.Clone(definitions))
	graph := mountGraph{parts: map[string]*mount{}, slots: map[mountSlot]*mount{}}
	var timeline Timeline
	for i, c := range r.Baseline {
		c.Moves = slices.Clone(c.Moves)
		if err := replay.resolveMounts(&c, nil, true); err != nil {
			return 0, nil, err
		}
		err := graph.apply(c, &timeline)
		if displaced := replay.history.displaced; err == nil && len(displaced) > 0 {
			err = displaced[0].conflict
		}
		if conflict, ok := errors.AsType[*slotConflictError](err); ok {
			return i, conflict.moves[:], nil
		}
		if err != nil {
			return 0, nil, err
		}
	}
	return 0, nil, nil
}

// LegacyPositions counts the parts mounted at takeover in an inferred
// layout: Placed received the only fitting position, Open is left for
// review.
type LegacyPositions struct {
	Placed int `json:"placed"`
	Open   int `json:"open"`
}
