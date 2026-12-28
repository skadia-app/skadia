package workshop

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

const (
	BikeLeft    = catalog.BikeLeft
	BikeRight   = catalog.BikeRight
	BikeCrank   = catalog.BikeCrank
	BikeBracket = catalog.BikeBracket
	BikeShifter = catalog.BikeShifter
)

var bikeFamilies = catalog.BikeFamilies()

// Supplemental positions do not become part of the recorded template.
// In particular they never make an old, unlabelled attachment invalid.
var bikeSlots = []catalog.WorkshopSlot{
	{Key: BikeCrank, ComponentType: "bike.crank_arms", Labels: catalog.Labels{"de": "Kurbelgarnitur", "en": "Crankset", "fr": "Pédalier", "it": "Guarnitura", "es": "Juego de bielas"}},
	{Key: BikeBracket, ComponentType: "bike.bottom_bracket", Labels: catalog.Labels{"de": "Tretlager", "en": "Bottom bracket", "fr": "Boîtier de pédalier", "it": "Movimento centrale", "es": "Pedalier"}},
	{Key: BikeLeft, ComponentType: "bike.shift_lever", Labels: catalog.Labels{"de": "Schaltung links", "en": "Left shifter", "fr": "Commande gauche", "it": "Comando sinistro", "es": "Mando izquierdo"}},
	{Key: BikeRight, ComponentType: "bike.shift_lever", Labels: catalog.Labels{"de": "Schaltung rechts", "en": "Right shifter", "fr": "Commande droite", "it": "Comando destro", "es": "Mando derecho"}},
}

func BikeSide(position string) string {
	switch position {
	case BikeLeft:
		return "left"
	case BikeRight:
		return "right"
	}
	return ""
}

func IsBikeShifter(r catalog.Registry, part AssemblyDefinition) bool {
	return BikePart(r, part) == BikeShifter
}

// BikePart returns the shared position family, independent of the local name.
func BikePart(r catalog.Registry, part AssemblyDefinition) string {
	if part.Target.Kind != PartTarget {
		return ""
	}
	if family := bikeFamilies[part.TypeKey]; family != "" {
		return family
	}
	path := part.TypePath
	if path == nil {
		path = catalog.Lineage(r.ComponentTypes, part.TypeKey)
	}
	for _, key := range path {
		if family := bikeFamilies[key]; family != "" {
			return family
		}
	}
	return ""
}

func BikeCarrier(r catalog.Registry, d AssemblyDefinition) string {
	if d.Target.Kind == PartTarget {
		if d.matches(r, "bike.handlebar") {
			return "handlebar"
		}
		if d.matches(r, "bike.frame") {
			return "frame"
		}
	}
	return ""
}

func BikeSlots(r catalog.Registry, parent AssemblyDefinition) []catalog.WorkshopSlot {
	if parent.Template != nil && catalog.IsPersonal(parent.Template.Key) {
		return nil
	}
	if parent.Target.Kind == GearTarget && parent.matches(r, "bike") && !parent.holdsNoParts() && parent.resolve(r).Scope == "bike" {
		return bikeSlots
	}
	switch BikeCarrier(r, parent) {
	case "frame":
		return bikeSlots[:2:2]
	case "handlebar":
		return bikeSlots[2:]
	}
	return nil
}

// BikePlace checks a new attachment. A custom slot does not imply a side,
// even if its key happens to be the same as a standard position.
func BikePlace(r catalog.Registry, parent, part AssemblyDefinition, slot, position string) (string, bool) {
	parent, part = parent.resolve(r), part.resolve(r)
	family := BikePart(r, part)
	if family == "" || parentIssue(r, parent, part) != "" || part.isFill() {
		return "", false
	}
	if parent.Template != nil && catalog.IsPersonal(parent.Template.Key) {
		if _, ok := parent.slot(slot); !ok || slices.ContainsFunc(CheckCompatibility(r, parent, part, slot), func(i AssemblyIssue) bool { return i.Blocking }) {
			return "", false
		}
		if family != BikeShifter && position == "" {
			position = family
		}
	} else {
		if !slices.ContainsFunc(BikeSlots(r, parent), func(s catalog.WorkshopSlot) bool { return s.Key == slot }) || position != "" && position != slot {
			return "", false
		}
		position = slot
	}
	return position, family == BikeShifter && BikeSide(position) != "" || family != BikeShifter && position == family
}

// Replay has only the frozen definition. A standard extension is known
// independently of the catalog, including on an older recorded layout.
func supplementalBikeSlot(parent, part AssemblyDefinition, slot string) bool {
	if parent.Template != nil && catalog.IsPersonal(parent.Template.Key) {
		return false
	}
	_, ok := BikePlace(catalog.Registry{}, parent, part, slot, "")
	return ok
}

// PreviewAttachments resolves the request before rotation approvals and
// before adding any movements selected in the mounting preview.
func PreviewAttachments(history []Operation) (Projection, error) {
	return replayInventoryAndCare(history)
}

// RecordedMoves returns the already decoded moves of an active operation.
// Callers only inspect the immutable journal.
func (p Projection) RecordedMoves(id string) []Move {
	return p.journal.effects[id].Moves
}

func (m Move) validBikePosition() bool {
	side := BikeSide(m.BikePosition) != ""
	if m.CorrectSide && !side {
		return false
	}
	switch m.PositionReason {
	case "storage":
		return m.GearID == "" && m.ParentID == "" && m.BikePosition == ""
	case "precision", "pair":
		return side
	case "mount", "transfer", "":
		return side || m.BikePosition == BikeBracket || m.BikePosition == BikeCrank || m.BikePosition == "" && m.PositionReason == ""
	}
	return false
}
