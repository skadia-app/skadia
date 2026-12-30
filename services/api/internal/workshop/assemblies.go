package workshop

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// AssemblyChange shares the operation boundary with all of its definitions,
// moves and statuses. Legacy is set by the importer only, never by a client.
type AssemblyChange struct {
	Change
	Definitions []AssemblyDefinition `json:"definitions,omitempty"`
	Actions     []AssemblyAction     `json:"actions,omitempty"`
	Statuses    []StatusChange       `json:"statuses,omitempty"`
	Legacy      bool                 `json:"-"`
}

type AssemblyHistory struct {
	Changes   []Change               `json:"changes"`
	Statuses  []StatusChange         `json:"statuses"`
	Timeline  Timeline               `json:"timeline"`
	Lifecycle Lifecycle              `json:"-"`
	Events    []AssemblyEvent        `json:"events"`
	Fills     map[string]FillSummary `json:"fills"`
	Issues    []AssemblyIssue        `json:"issues"`
	displaced []displacement
}

func (h AssemblyHistory) Blocked() bool {
	return slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.Blocking })
}

type assemblyReplay struct {
	registry catalog.Registry
	// layouts only names the positions inside the assemblies of gear without
	// a layout of its own. It never decides whether a mount is valid.
	layouts     catalog.Registry
	history     AssemblyHistory
	work        assemblyWork
	definitions map[Target]AssemblyDefinition
	mounts      map[string]Move
	// stated holds the projections a journal states itself. Those that follow
	// from a layout end with the place they were derived for.
	stated   map[string]map[string]string
	placed   map[string]ContradictingEntry // change that last moved each part
	children map[Target]map[string]bool    // direct mounts by parent
	legacy   map[string]bool
	issues   map[string]map[AssemblyIssue]bool // findings of each mounted part
	// recheck holds the mounted parts to check at every change: those whose
	// findings depend on their siblings or are reported each time.
	recheck map[string]bool
	// unfit names the parts the takeover kept where their type does not go;
	// the review asks about each of them.
	unfit map[string]bool
	// oldFills names the fills from before the takeover. Nobody recorded what
	// was filled in first, or that the assembly was closed.
	oldFills map[string]bool
}

func newAssemblyReplay(registry, layouts catalog.Registry, initial map[Target]AssemblyDefinition) assemblyReplay {
	r := assemblyReplay{
		registry: registry, layouts: layouts, definitions: initial, mounts: map[string]Move{}, stated: map[string]map[string]string{}, placed: map[string]ContradictingEntry{}, children: map[Target]map[string]bool{},
		legacy: map[string]bool{}, issues: map[string]map[AssemblyIssue]bool{}, recheck: map[string]bool{},
	}
	r.history.Fills = map[string]FillSummary{}
	r.work.known = map[localPosition]bool{}
	return r
}

// replayAssemblies takes effective versions for a single account. Structural
// errors invalidate replay. Semantic issues retain the offending operation
// IDs for correction previews. A caller must check both err and Blocked().
// takeover is the account's, or nil without one.
func replayAssemblies(registry, layouts catalog.Registry, changes []AssemblyChange, initial map[Target]AssemblyDefinition, statuses []StatusChange, takeover *Takeover) (AssemblyHistory, error) {
	ordered := slices.Clone(changes)
	slices.SortFunc(ordered, func(a, b AssemblyChange) int { return compareBoundary(a.At, a.Order, b.At, b.Order) })
	r := newAssemblyReplay(registry, layouts, initial)
	r.history.Statuses = slices.Clone(statuses)
	if takeover != nil {
		r.unfit, r.oldFills = takeover.unfitParts(), map[string]bool{}
		for _, id := range takeover.Evidence.Fills {
			r.oldFills[id] = true
		}
	}
	seen := map[string]int{}
	for i, op := range ordered {
		if j, dup := seen[op.ID]; dup {
			if !reflect.DeepEqual(ordered[j], op) {
				return AssemblyHistory{}, fmt.Errorf("conflicting change %q", op.ID)
			}
			continue
		}
		seen[op.ID] = i
		if err := r.apply(op); err != nil {
			return AssemblyHistory{}, fmt.Errorf("change %q: %w", op.ID, contradiction(err, entryAt(op.At, op.Order, Target{})))
		}
	}
	t, err := BuildTimeline(r.history.Changes)
	if err != nil {
		return AssemblyHistory{}, err
	}
	r.history.Timeline = t
	r.history.Lifecycle, err = BuildLifecycle(t, r.history.Statuses)
	if err != nil {
		return AssemblyHistory{}, err
	}
	r.checkWorkAvailability()
	return r.history, nil
}

func (r *assemblyReplay) apply(op AssemblyChange) error {
	c := op.Change
	c.At = c.At.UTC()
	c.Moves = slices.Clone(c.Moves)
	updated := map[Target]bool{}
	for _, d := range op.Definitions {
		if !d.Target.valid() || updated[d.Target] {
			return fmt.Errorf("invalid or duplicate target %+v", d.Target)
		}
		updated[d.Target] = true
		d = d.resolve(r.registry)
		if d.Template != nil {
			key := d.Template.GearType
			if d.Target.Kind == PartTarget {
				key = d.Template.ComponentType
			}
			if !d.matches(r.registry, key) {
				return fmt.Errorf("template %q incompatible with %q", d.Template.Key, d.TypeKey)
			}
		}
		r.checkDefinition(c, d)
		r.definitions[d.Target] = d
	}
	for _, s := range op.Statuses {
		if !s.At.IsZero() && (!s.At.Equal(c.At) || s.Order != c.Order) {
			return fmt.Errorf("status outside operation boundary")
		}
		s.At, s.Order = c.At, c.Order
		r.history.Statuses = append(r.history.Statuses, s)
	}
	if len(c.Moves) != 0 || len(op.Definitions) != 0 {
		if err := r.resolveMounts(&c, op.Definitions, op.Legacy); err != nil {
			return err
		}
	}
	if err := r.applyWork(c, op); err != nil {
		return err
	}
	r.history.Changes = append(r.history.Changes, c)
	return nil
}

// directParent is the part a part sits in, or else its gear.
func directParent(parentID, gearID string) Target {
	if parentID != "" {
		return Target{PartTarget, parentID}
	}
	return Target{GearTarget, gearID}
}

// A changed template or ancestor can change an existing edge's projection,
// even if neither the child nor its own slot moved. Emit those updates in
// the same atomic change. BuildTimeline preserves continuous direct spans.
// Only the changed items and all that sits in them are resolved again.
func (r *assemblyReplay) resolveMounts(c *Change, defined []AssemblyDefinition, legacy bool) error {
	moved, err := r.moveParts(c, legacy)
	if err != nil {
		return err
	}
	if err := r.makeRoom(c); err != nil {
		return err
	}
	changed := make([]Target, 0, len(c.Moves))
	for _, m := range c.Moves {
		changed = append(changed, Target{PartTarget, m.PartID})
	}
	for _, d := range defined {
		changed = append(changed, d.Target)
	}
	affected := r.affected(changed)
	maps.Copy(affected, r.recheck)
	ids := slices.Sorted(maps.Keys(affected))
	locations := map[string]assemblyPosition{}
	for _, id := range ids {
		if err := r.locate(id, locations); err != nil {
			return err
		}
	}
	alternatives := map[alternativeKey]string{}
	for _, id := range ids {
		m := r.mounts[id]
		pos := locations[id]
		parent := r.definition(directParent(m.ParentID, m.GearID))
		part := r.definition(Target{PartTarget, id})
		previous, current := r.issues[id], map[AssemblyIssue]bool{}
		delete(r.recheck, id)
		// A finding is reported at the change that raises it, not again while
		// it lasts.
		report := func(issue AssemblyIssue) {
			if !current[issue] && !previous[issue] {
				first := issue
				first.ChangeID = c.ID
				r.history.Issues = append(r.history.Issues, first)
			}
			current[issue] = true
		}
		unfit := r.legacy[id] && r.unfit[id]
		check := func(d AssemblyDefinition, slot string) {
			issues := CheckCompatibility(r.registry, d, part, slot)
			if s, ok := d.slot(slot); ok && s.Alternative != "" {
				key := alternativeKey{d.Target, s.Alternative}
				if prev := alternatives[key]; prev != "" && prev != slot {
					issues = append(issues, AssemblyIssue{PartID: id, Parent: d.Target, Slot: slot, Code: "exclusiveAlternative", Blocking: true})
				}
				alternatives[key] = slot
				r.recheck[id] = true
			}
			for _, issue := range issues {
				if r.legacy[id] {
					switch issue.Code {
					case "fillRequiresAssembly":
						// Legacy parts carry no layout. A fill inside one sits in a
						// known assembly whose slot, like that of any other legacy
						// child, cannot be checked. Inside an assembly with a
						// layout only its position is open.
						if d.Target.Kind == PartTarget && d.Template == nil {
							continue
						}
						if d.Target.Kind == PartTarget {
							issue.Code = "chooseSlot"
						}
						issue.Blocking = false
					case "unknownPartType", "unknownParentType", "unknownGearType", "unknownSlot", "chooseSlot":
						issue.Blocking = false
					case "incompatibleType", "incompatibleBehavior", "incompatibleTemplate", "excludedSlot", "exclusiveAlternative", "invalidSpeed", "incompatibleSpeed":
						// Legacy layouts were never checked. A layout inferred at
						// the takeover shows the mismatch; the user moves the part.
						issue.Blocking = false
					}
				}
				if unfit {
					issue.Blocking = false
				}
				report(issue)
			}
		}
		if m.BikePosition == "" || !supplementalBikeSlot(parent, part, m.Slot) {
			check(parent, m.Slot)
		}
		if m.ParentID != "" && pos.gear != "" {
			gear := r.definition(Target{GearTarget, pos.gear})
			if _, ok := gear.slot(pos.slot); ok && len(pos.positions) > 0 {
				check(gear, pos.slot)
			} else if code := outerGearIssue(r.registry, gear, part); code != "" {
				issue := AssemblyIssue{PartID: id, Parent: gear.Target, Slot: pos.slot, Code: code, Blocking: !unfit}
				if unfit {
					report(issue)
				} else {
					issue.ChangeID = c.ID
					r.history.Issues = append(r.history.Issues, issue)
					r.recheck[id] = true
				}
			}
		}

		// Exclusivity is never taken from the request.
		normalized := m
		normalized.shifter = IsBikeShifter(r.registry, part)
		// A meter follows the arm for usage only, never for slot occupancy.
		normalized.armPosition = ""
		if side := r.mounts[m.ParentID].BikePosition; IsBikeArmPosition(side) && IsPowerMeter(r.registry, part) {
			normalized.armPosition = side
		}
		normalized.Exclusive = parent.holdsOne(part, m.Slot)
		normalized.Positions, normalized.names = pos.positions, pos.names
		if i, ok := moved[id]; ok {
			c.Moves[i] = normalized
		} else if m.armPosition != normalized.armPosition || m.shifter != normalized.shifter || m.Exclusive != normalized.Exclusive || !maps.Equal(m.Positions, normalized.Positions) || !maps.Equal(m.names, normalized.names) {
			c.Moves = append(c.Moves, normalized)
		}
		r.mounts[id] = normalized
		r.issues[id] = current
	}
	return nil
}

// mount puts a part in its new place, or takes it off.
func (r *assemblyReplay) mount(m Move) {
	if old, ok := r.mounts[m.PartID]; ok {
		delete(r.children[directParent(old.ParentID, old.GearID)], m.PartID)
	}
	if m.ParentID == "" && m.GearID == "" {
		delete(r.mounts, m.PartID)
		delete(r.issues, m.PartID)
		delete(r.recheck, m.PartID)
		return
	}
	r.mounts[m.PartID] = m
	parent := directParent(m.ParentID, m.GearID)
	if r.children[parent] == nil {
		r.children[parent] = map[string]bool{}
	}
	r.children[parent][m.PartID] = true
}

// affected lists the mounted parts whose place can differ after a change of
// the given items: these and all that sits in them.
func (r *assemblyReplay) affected(changed []Target) map[string]bool {
	seen := map[string]bool{}
	var add func(Target)
	add = func(t Target) {
		if t.Kind == PartTarget {
			if _, mounted := r.mounts[t.ID]; mounted {
				seen[t.ID] = true
			}
		}
		for child := range r.children[t] {
			if !seen[child] {
				add(Target{PartTarget, child})
			}
		}
	}
	for _, t := range changed {
		add(t)
	}
	return seen
}

func (r *assemblyReplay) definition(target Target) AssemblyDefinition {
	d := r.definitions[target]
	d.Target = target
	return d
}

type alternativeKey struct {
	target Target
	group  string
}

type assemblyPosition struct {
	gear, slot string
	positions  map[string]string
	names      map[string]string
	resolving  bool
}

func (r *assemblyReplay) locate(id string, cache map[string]assemblyPosition) error {
	if p, ok := cache[id]; ok {
		if p.resolving {
			loop := []ContradictingEntry{r.placed[id]}
			for next := r.mounts[id].ParentID; next != id; next = r.mounts[next].ParentID {
				loop = append(loop, r.placed[next])
			}
			return contradiction(fmt.Errorf("cycle through part %q", id), loop...)
		}
		return nil
	}
	m := r.mounts[id]
	p := assemblyPosition{gear: m.GearID, slot: m.Slot}
	if m.ParentID != "" {
		cache[id] = assemblyPosition{resolving: true}
		if err := r.locate(m.ParentID, cache); err != nil {
			return err
		}
		parent := cache[m.ParentID]
		p.gear = parent.gear
		above := r.mounts[m.ParentID]
		upper := r.definition(directParent(above.ParentID, above.GearID))
		if position := upper.projects(above.Slot, m.Slot); position != "" {
			s, _ := upper.slot(above.Slot)
			p.positions = upper.Template.Positions(s.Template, m.Slot)
			if parent.slot != "" {
				p.positions[parent.slot] = position
			}
		} else if r.definition(directParent(m.ParentID, m.GearID)).Template == nil {
			p.positions = maps.Clone(r.stated[id])
		}
		if len(p.positions) == 0 && upper.Target.Kind == GearTarget && upper.Template == nil {
			if position := upper.withCatalogLayout(r.layouts).projects(above.Slot, m.Slot); position != "" {
				p.names = map[string]string{above.Slot: position}
			}
		}
		if p.gear != "" && len(p.positions) > 0 {
			p.slot = p.positions[parent.slot]
		}
	}
	cache[id] = p
	return nil
}

func (r *assemblyReplay) moveParts(c *Change, legacy bool) (map[string]int, error) {
	moved := map[string]int{}
	for i, m := range c.Moves {
		if err := m.validate(); err != nil {
			return nil, err
		}
		if _, exists := moved[m.PartID]; exists {
			return nil, fmt.Errorf("part %q moved twice", m.PartID)
		}
		moved[m.PartID] = i
		// Clarifying a side changes no physical attachment. In particular,
		// the original takeover may have no matching slot in the layout.
		if !documentsSide(m.PositionReason) {
			r.legacy[m.PartID] = legacy
		}
		r.stated[m.PartID] = m.Positions
		if old := r.mounts[m.PartID]; directParent(old.ParentID, old.GearID) != directParent(m.ParentID, m.GearID) || old.Slot != m.Slot {
			r.placed[m.PartID] = entryAt(c.At, c.Order, Target{PartTarget, m.PartID})
		}
		r.mount(m)
	}
	return moved, nil
}
