package workshop

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// AssemblyDefinition replaces a target's complete technical snapshot at a
// boundary. The caller supplies trusted applied templates and, for mutable
// types, resolved defaults and ancestor keys from the same catalog version.
// Options and Numbers use attribute keys, never display labels or free text.
type AssemblyDefinition struct {
	Role              string                    `json:"role,omitempty"`
	PresetGearTypeKey string                    `json:"presetGearTypeKey,omitempty"`
	Target            Target                    `json:"target"`
	TypeKey           string                    `json:"typeKey"`
	TypePath          []string                  `json:"typePath,omitempty"`
	Scope             string                    `json:"scope,omitempty"`
	Defaults          *catalog.PartDefaults     `json:"defaults,omitempty"`
	Template          *catalog.WorkshopTemplate `json:"template,omitempty"`
	Options           map[string]string         `json:"options,omitempty"`
	Numbers           map[string]float64        `json:"numbers,omitempty"`
}

type AssemblyIssue struct {
	ChangeID string `json:"changeId,omitempty"`
	PartID   string `json:"partId"`
	Parent   Target `json:"parent,omitzero"`
	Slot     string `json:"slot,omitempty"`
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
}

// FrozenDefaults is the part of a type's defaults an identity records in the
// journal. Replay depends on behavior, quantity and source gear type
// (consumption), scopes and speed attribute (fit checks) and the rotation
// measurement (rotation eligibility); they keep the meaning they had when
// the entry was written. Display and suggestion defaults (icon, synonyms,
// metrics, ages, removal default, measurements, tasks) are read live from the
// catalog, so catalog updates reach existing parts. A personal type keeps its
// complete defaults, since the account may delete the type later.
func FrozenDefaults(typeKey string, d catalog.PartDefaults) catalog.PartDefaults {
	if catalog.IsPersonal(typeKey) {
		return d
	}
	return catalog.PartDefaults{
		Behavior: d.Behavior, Scopes: d.Scopes, QuantityAttribute: d.QuantityAttribute, SourceGearType: d.SourceGearType,
		SpeedAttribute: d.SpeedAttribute, RotationMeasurement: d.RotationMeasurement,
	}
}

// LiveDefaults completes the recorded defaults of a part with the display and
// suggestion defaults of the current catalog. The recorded replay fields win;
// a type the catalog no longer knows keeps everything it recorded. Identities
// written before only replay fields were recorded carry a complete block; its
// replay fields keep their recorded values the same way.
func (d AssemblyDefinition) LiveDefaults(r catalog.Registry) AssemblyDefinition {
	if d.Target.Kind != PartTarget {
		return d
	}
	live, ok := r.Part(d.TypeKey)
	if !ok {
		return d
	}
	if f := d.Defaults; f != nil {
		live.Behavior, live.Scopes, live.QuantityAttribute, live.SourceGearType = f.Behavior, f.Scopes, f.QuantityAttribute, f.SourceGearType
		live.SpeedAttribute, live.RotationMeasurement = f.SpeedAttribute, f.RotationMeasurement
	}
	d.Defaults = &live
	return d
}

func (d AssemblyDefinition) resolve(r catalog.Registry) AssemblyDefinition {
	if d.Target.Kind == PartTarget && d.Defaults == nil {
		if p, ok := r.Part(d.TypeKey); ok {
			d.Defaults = &p
		}
	}
	if d.Target.Kind == GearTarget && d.Role == "" {
		d.Role = r.GearTypes[d.TypeKey].Role
	}
	if d.Target.Kind == GearTarget && d.Scope == "" {
		d.Scope = r.GearTypes[d.TypeKey].Scope
	}
	return d
}

func (d AssemblyDefinition) matches(r catalog.Registry, key string) bool {
	if key == "" {
		return false
	}
	if d.TypeKey == key {
		return true
	}
	if d.TypePath != nil {
		return slices.Contains(d.TypePath, key)
	}
	types := r.GearTypes
	if d.Target.Kind == PartTarget {
		types = r.ComponentTypes
	}
	return catalog.IsA(types, d.TypeKey, key)
}

func (d AssemblyDefinition) isFill() bool {
	return d.Defaults != nil && d.Defaults.Behavior == catalog.BehaviorFill
}

// IsFill reports whether a part is material inside an assembly, like sealant.
func IsFill(r catalog.Registry, d AssemblyDefinition) bool { return d.resolve(r).isFill() }

func (d AssemblyDefinition) slot(key string) (catalog.WorkshopSlot, bool) {
	if d.Template == nil {
		return catalog.WorkshopSlot{}, false
	}
	return d.Template.Slot(key)
}

// projects returns the position on the gear that a slot inside an assembly
// takes while the assembly sits at the given slot of this layout. It is empty
// for a slot the layout does not name.
func (d AssemblyDefinition) projects(assembly, slot string) string {
	s, _ := d.slot(assembly)
	return s.Projects[slot]
}

func (d AssemblyDefinition) holdsOne(part AssemblyDefinition, slot string) bool {
	return slot != "" && !TakesSeveral(d, part, slot)
}

func (d AssemblyDefinition) allowsScope(scope string) bool {
	return d.Defaults == nil || len(d.Defaults.Scopes) == 0 || scope == "" || slices.Contains(d.Defaults.Scopes, scope)
}

// fitsByCatalog reports whether a part may sit in a parent part outside a
// slot. A part type that no catalog template places anywhere fits; one that
// has a place fits only where a template for the parent's type offers it,
// or where the catalog names that type as one it sits on. So a tyre fits a
// wheel and a chainring fits crank arms, but a tyre does not fit a pedal.
func fitsByCatalog(r catalog.Registry, parent, part AssemblyDefinition) bool {
	// Read live, like the layouts: neither is recorded with the part.
	if d, ok := r.Part(part.TypeKey); ok && slices.ContainsFunc(d.MountsOn, func(key string) bool { return parent.matches(r, key) }) {
		return true
	}
	placed := false
	for _, t := range r.Templates {
		for _, s := range t.Slots {
			if !part.matches(r, s.ComponentType) {
				continue
			}
			if t.ComponentType != "" && parent.matches(r, t.ComponentType) {
				return true
			}
			placed = true
		}
	}
	return !placed
}

// fittingSlots lists the positions of the layout that take the part's type,
// and those among them that the configuration does not exclude.
func (d AssemblyDefinition) fittingSlots(r catalog.Registry, part AssemblyDefinition) (fitting, open []catalog.WorkshopSlot) {
	if d.Template == nil {
		return nil, nil
	}
	for _, s := range d.Template.Slots {
		if !part.matches(r, s.ComponentType) {
			continue
		}
		fitting = append(fitting, s)
		if s.Availability(d.Options) != "excluded" {
			open = append(open, s)
		}
	}
	return fitting, open
}

// OffersPosition reports whether the parent's layout has a position the
// part's type fits and the parent's configuration does not exclude. Only
// then can a part mounted there without a position still receive one.
func OffersPosition(r catalog.Registry, parent, part AssemblyDefinition) bool {
	_, open := parent.fittingSlots(r, part)
	return len(open) > 0
}

// AcceptsPosition also counts the catalog layout of gear that has no layout of
// its own. A position is optional there, but the user can add one.
func AcceptsPosition(r catalog.Registry, parent, part AssemblyDefinition) bool {
	if parent.Target.Kind == GearTarget {
		parent = parent.withCatalogLayout(r)
	}
	return OffersPosition(r, parent, part)
}

// SettlePosition returns the position of a part on a parent for a request that
// names one freely or none. Only a layout recorded for the parent decides:
// its one open position that takes the part. Everywhere else the stated name
// stands and the plan checks it.
func SettlePosition(r catalog.Registry, parent, part AssemblyDefinition, stated string) string {
	parent, part = parent.resolve(r), part.resolve(r)
	if _, known := parent.slot(stated); known {
		return stated
	}
	if _, open := parent.fittingSlots(r, part); len(open) == 1 {
		return open[0].Key
	}
	return stated
}

// TakesSeveral uses the recorded local capacity first. Supplemental slots
// apply only to matching parts, so a free name in an old journal keeps its
// original exclusivity even if it happens to spell a remote position.
func TakesSeveral(parent, part AssemblyDefinition, slot string) bool {
	if s, ok := parent.slot(slot); ok {
		return s.Multiple
	}
	return IsBikeRemotePosition(slot) && supplementalBikeSlot(parent, part, slot)
}

// KnowsPosition reports whether the parent's layout, or the catalog's for a
// gear without one, has a position of this name.
func KnowsPosition(r catalog.Registry, parent AssemblyDefinition, slot string) bool {
	if parent.Target.Kind == GearTarget {
		parent = parent.withCatalogLayout(r)
	}
	_, known := parent.slot(slot)
	return known
}

func positiveInteger(v float64) bool {
	return v > 0 && v <= 1<<53-1 && math.Trunc(v) == v
}

// CheckCompatibility checks a candidate before occupancy and availability.
// Unknown measurements and optional choices are visible to the caller, so
// automatic suggestions can be stricter than manual installation.
func CheckCompatibility(r catalog.Registry, parent, part AssemblyDefinition, slot string) []AssemblyIssue {
	parent, part = parent.resolve(r), part.resolve(r)
	var issues []AssemblyIssue
	add := func(code string, blocking bool) {
		issues = append(issues, AssemblyIssue{PartID: part.Target.ID, Parent: parent.Target, Slot: slot, Code: code, Blocking: blocking})
	}
	if part.Target.Kind != PartTarget || part.Defaults == nil {
		add("unknownPartType", true)
		return issues
	}
	if code := parentIssue(r, parent, part); code != "" {
		add(code, true)
	}
	s, known := parent.slot(slot)
	if !known {
		if part.isFill() {
			add("fillRequiresAssembly", true)
		} else if parent.Template != nil {
			if slot != "" {
				add("unknownSlot", true)
			} else if fitting, open := parent.fittingSlots(r, part); len(open) > 0 {
				add("chooseSlot", true)
			} else if len(fitting) > 0 {
				add("excludedSlot", true)
			} else if parent.Target.Kind == PartTarget && !fitsByCatalog(r, parent, part) {
				add("incompatibleType", true)
			}
		} else if parent.Target.Kind == PartTarget && parent.Defaults != nil && !fitsByCatalog(r, parent, part) {
			// Without an applied layout the slot cannot be checked, so this
			// stays a warning: the catalog places the part elsewhere.
			add("incompatibleType", false)
		}
		return issues
	}
	if !part.matches(r, s.ComponentType) {
		add("incompatibleType", true)
		return issues
	}
	if part.isFill() != (len(s.RequiresClosed) > 0) {
		add("incompatibleBehavior", true)
	}
	if s.Template != "" && part.Template != nil && part.Template.Key != s.Template {
		add("incompatibleTemplate", true)
	}
	switch s.Availability(parent.Options) {
	case "excluded":
		add("excludedSlot", true)
	case "optional":
		add("optionalSlot", false)
	}
	switch code := checkSpeed(s, parent, part); code {
	case "":
	case "unknownSpeed":
		add(code, false)
	default:
		add(code, true)
	}
	return issues
}

// parentIssue names why a part cannot sit directly on a parent at all, whatever
// the position, or returns an empty code.
func parentIssue(r catalog.Registry, parent, part AssemblyDefinition) string {
	switch parent.Target.Kind {
	case GearTarget:
		switch {
		case parent.holdsNoParts():
			return "invalidParent"
		case part.PresetGearTypeKey != "" && !parent.matches(r, part.PresetGearTypeKey):
			return "incompatiblePreset"
		case parent.Scope == "":
			return "unknownGearType"
		case !part.allowsScope(parent.Scope):
			return "incompatibleScope"
		}
		return ""
	case PartTarget:
		switch {
		case parent.Defaults == nil:
			return "unknownParentType"
		case parent.isFill():
			return "invalidParent"
		case len(parent.Defaults.Scopes) != 0 && !slices.ContainsFunc(parent.Defaults.Scopes, part.allowsScope):
			return "incompatibleScope"
		}
		return ""
	}
	return "invalidParent"
}

// outerGearIssue names why a part cannot sit on a gear inside an assembly, or
// returns an empty code.
func outerGearIssue(r catalog.Registry, gear, part AssemblyDefinition) string {
	switch {
	case gear.holdsNoParts():
		return "invalidParent"
	case part.PresetGearTypeKey != "" && !gear.matches(r, part.PresetGearTypeKey):
		return "incompatiblePreset"
	case !part.allowsScope(gear.Scope):
		return "incompatibleScope"
	}
	return ""
}

// holdsNoParts reports gear that is itself a single item.
func (d AssemblyDefinition) holdsNoParts() bool {
	return d.Role == "sensor" || d.Role == "consumable"
}

// checkSpeed compares the speeds a drive position needs with those of the
// part, or returns an empty code when they agree or do not matter there.
func checkSpeed(s catalog.WorkshopSlot, parent, part AssemblyDefinition) string {
	if s.SpeedAttribute == "" {
		return ""
	}
	expected, configured := parent.Numbers[s.SpeedAttribute]
	actual, measured := part.Numbers[part.Defaults.SpeedAttribute]
	switch {
	case configured && !positiveInteger(expected) || measured && !positiveInteger(actual):
		return "invalidSpeed"
	case !configured || !measured:
		return "unknownSpeed"
	case expected != actual:
		return "incompatibleSpeed"
	}
	return ""
}

// CatalogMountIssues checks the mounts that the entries added bring about, or
// whose items they give other details, against the live catalog. Nothing
// records what the catalog says and an update can change it, so replay never
// asks. A mount recorded with the same finding before keeps standing, as does
// what a takeover found.
func CatalogMountIssues(r catalog.Registry, before, after Projection, added []Operation) []AssemblyIssue {
	var issues []AssemblyIssue
	seen := map[AssemblyIssue]bool{}
	check := func(op Operation, d DirectSpan, at time.Time, again bool) {
		part, parent := Target{PartTarget, d.PartID}, directParent(d.ParentID, d.GearID)
		for _, issue := range checkCatalogPlace(r, after.DefinitionAt(parent, at), after.DefinitionAt(part, at), d.Slot) {
			if seen[issue] && !again || before.hasCatalogIssue(r, d, at, issue) {
				continue
			}
			seen[issue] = true
			issue.ChangeID = op.ID
			issues = append(issues, issue)
		}
	}
	for _, op := range added {
		for _, d := range after.Timeline.Direct {
			if op.Kind != "takeover" && compareBoundary(d.Start, d.StartOrder, op.At, op.Order) == 0 {
				check(op, d, d.Start, true)
			}
		}
	}
	for _, op := range added {
		if op.Kind != "create" && op.Kind != "approve" && op.Kind != "edit" {
			continue
		}
		for _, d := range after.Timeline.Direct {
			if (op.Target == Target{PartTarget, d.PartID} || op.Target == directParent(d.ParentID, d.GearID)) && (d.End.IsZero() || d.End.After(op.At)) {
				at := d.Start
				if op.At.After(at) {
					at = op.At
				}
				check(op, d, at, false)
			}
		}
	}
	return issues
}

// hasCatalogIssue reports whether the part already was at the same place from
// the given time on, with the same finding.
func (p Projection) hasCatalogIssue(r catalog.Registry, d DirectSpan, at time.Time, issue AssemblyIssue) bool {
	for _, old := range p.Timeline.Direct {
		if old.PartID != d.PartID || old.ParentID != d.ParentID || old.GearID != d.GearID || old.Slot != d.Slot ||
			!old.End.IsZero() && !old.End.After(at) || !d.End.IsZero() && !d.End.After(old.Start) {
			continue
		}
		if old.Start.After(at) {
			at = old.Start
		}
		return slices.Contains(checkCatalogPlace(r, p.DefinitionAt(issue.Parent, at), p.DefinitionAt(Target{PartTarget, d.PartID}, at), d.Slot), issue)
	}
	return false
}

// checkCatalogPlace checks a mount for what only the live catalog can tell.
// On a part that is whether the catalog places the type elsewhere. Gear without
// a layout of its own is checked against the layout its type has: the position
// stays optional and may have a free name there; a position the catalog knows,
// or the only one that takes the part, is checked like a recorded one. What is
// merely unknown is no finding.
func checkCatalogPlace(r catalog.Registry, gear, part AssemblyDefinition, slot string) []AssemblyIssue {
	if gear.Target.Kind == PartTarget {
		// Replay checks the positions of a recorded layout itself.
		if _, known := gear.slot(slot); known {
			return nil
		}
		return slices.DeleteFunc(CheckCompatibility(r, gear, part, slot), func(i AssemblyIssue) bool { return i.Code != "incompatibleType" })
	}
	if gear.Target.Kind != GearTarget || gear.Template != nil {
		return nil
	}
	gear, part = gear.resolve(r).withCatalogLayout(r), part.resolve(r)
	if gear.Template == nil || part.Defaults == nil {
		return nil
	}
	issue := func(code string) []AssemblyIssue {
		return []AssemblyIssue{{PartID: part.Target.ID, Parent: gear.Target, Slot: slot, Code: code, Blocking: true}}
	}
	fitting, open := gear.fittingSlots(r, part)
	if slot != "" {
		if _, known := gear.slot(slot); !known {
			return nil
		}
		other := func(s catalog.WorkshopSlot) bool { return s.Key != slot }
		fitting, open = slices.DeleteFunc(fitting, other), slices.DeleteFunc(open, other)
		if len(fitting) == 0 {
			return issue("incompatibleType")
		}
	}
	if len(fitting) > 0 && len(open) == 0 {
		return issue("excludedSlot")
	}
	if len(open) == 1 {
		if code := checkSpeed(open[0], gear, part); code != "" && code != "unknownSpeed" {
			return issue(code)
		}
	}
	return nil
}
