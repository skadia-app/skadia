package gear

import (
	"strings"
	"testing"
)

func TestResolveComponentType(t *testing.T) {
	r := Schema.ComponentTypeResolver()
	for text, want := range map[string]string{
		"bike.chain":              "bike.chain",
		" chain ":                 "bike.chain",
		"brake_pads":              "bike.brake_pads",
		"Kette":                   "bike.chain",
		"Kettenführung":           "bike.chain_guide",
		"Kettenfuehrung":          "bike.chain_guide",
		"Kettenfu\u0308hrung":     "bike.chain_guide",
		"KETTENSCHUTZ":            "bike.chain_guard",
		"Kettenblatt":             "bike.chainring",
		"Bremsscheibe":            "bike.brake_rotor",
		"Bremsleitung":            "bike.brake_hose",
		"Lenkerband":              "bike.handlebar_tape",
		"Dropper-Hebel":           "bike.handlebar_remote",
		"Lockout-Hebel":           "bike.handlebar_remote",
		"Bedieneinheit":           "bike.remote",
		"Felgenband":              "bike.rim_tape",
		"Sattelklemme":            "bike.seat_clamp",
		"Chain guide":             "bike.chain_guide",
		"Chaine":                  "bike.chain",
		"Shift / brake lever":     "bike.shift_brake_lever",
		"Tyre":                    "bike.tire",
		"Zahnkranzpaket":          "bike.cassette",
		"Hintere Kettenschaltung": "bike.rear_derailleur",
		"Hintere Stoßdämpfer":     "bike.shock",
		"Vordere Bremsbeläge":     "bike.front_brake_pads",
		"Hinterradbremse":         "bike.brake",
		"Schnürsenkel":            "shoes.laces",
		// A full name is unambiguous where the short key is not.
		"Display": "bike.display", "Speed sensor": "bike.speed_sensor", "Geschwindigkeitssensor": "bike.speed_sensor",
		// The duplicate that is no longer offered does not make a name ambiguous.
		"display": "bike.display", "speed_sensor": "bike.speed_sensor", "ebike.display": "ebike.display",
		// The general type wins within one branch of the catalog.
		"hub": "bike.hub",
		// Several unrelated types, or none.
		"seat": "", "Derailleur": "", "Schaltung": "", "Stoßdämpfer": "", "Kettenöl": "",
		"other": "", "bike.unknown": "", "": "", " - ": "",
	} {
		got, ok := r.Resolve(text)
		if got != want || ok != (want != "") {
			t.Errorf("%q resolved to %q %v, want %q", text, got, ok, want)
		}
	}
	if got := r.ResolveOrKeep(" Kettenöl "); got != "Kettenöl" {
		t.Errorf("kept %q", got)
	}
	if got, ok := r.ResolveFor("bike", "Sitz"); ok {
		t.Errorf("bike part resolved to %q", got)
	}
	if got, _ := r.ResolveFor("water", "Sitz"); got != "watercraft.seat" {
		t.Errorf("water seat resolved to %q", got)
	}
	if !r.Related("bike.tire", "bike.front_tire") || !r.Related("bike.front_tire", "bike.tire") || r.Related("bike.front_tire", "bike.rear_tire") || r.Related("other", "bike.tire") {
		t.Error("related types")
	}
}

// Exports name parts in the singular or plural, by their side, and in German or
// English.
func TestExportedComponentTypesResolve(t *testing.T) {
	r := Schema.ComponentTypeResolver()
	for want, texts := range map[string][]string{
		"rear_derailleur":  {"Schaltwerk", "Hintere Kettenschaltung", "Rear Derailleur"},
		"front_derailleur": {"Umwerfer", "Vordere Kettenschaltung", "Front Derailleur"},
		"crank_arms":       {"Kurbel", "Kurbeln", "Kurbelgarnitur", "Kettenradgarnitur", "Crankset", "Cranks", "Manivelle", "Pedivella", "Biela"},
		"crank_arm":        {"Kurbelarm", "Crank arm", "Manivelle individuelle", "Pedivella singola", "Biela individual"},
		"chainring":        {"Kettenblatt", "Kettenblätter", "Kettenring", "Kettenringe", "Chainrings"},
		"chain_guide":      {"Kettenführung"},
		"chain":            {"Kette", "Ketten", "Chain"},
		"bottom_bracket":   {"Tretlager", "Innenlager", "Bottom Bracket"},
		"cassette":         {"Kassette", "Zahnkranz", "Zahnkranzpaket", "Cassette"},
		"belt":             {"Riemen", "Belt"},
		"frame":            {"Rahmen", "Frame"},
		"headset":          {"Steuersatz", "Headset"},
		"fork":             {"Gabel", "Federgabel", "Vordere Stoßdämpfer", "Vorderer Stoßdämpfer", "Front Suspension", "Fork"},
		"shock":            {"Dämpfer", "Hintere Stoßdämpfer", "Hinterer Stoßdämpfer", "Rear Suspension", "Rear Shock"},
		"wheel":            {"Laufrad", "Laufräder", "Laufradsatz", "Vorderrad", "Hinterrad", "Front Wheel", "Rear Wheel", "Wheels", "Wheelset"},
		"rim":              {"Felge", "Felgen", "Rims"},
		"hub":              {"Nabe", "Naben", "Front Hub", "Rear Hub"},
		"front_tire":       {"Vorderreifen", "Front Tire"},
		"rear_tire":        {"Hinterreifen", "Rear Tire"},
		"tire":             {"Reifen", "Tires", "Tyres"},
		"tube":             {"Schlauch", "Schläuche", "Tubes"},
		"brake":            {"Bremse", "Bremsen", "Brakes"},
		"brake_lever":      {"Bremshebel", "Bremsgriff", "Bremsgriffe", "Brake Levers"},
		"brake_hose":       {"Bremsleitung", "Bremsleitungen", "Brake Hose"},
		"brake_rotor":      {"Bremsscheibe", "Bremsscheiben", "Vordere Bremsscheibe", "Hintere Bremsscheiben", "Brake Rotors"},
		"brake_pads":       {"Bremsbeläge", "Brake Pads"},
		"front_brake_pads": {"Vordere Bremsbeläge", "Front Brake Pads"},
		"rear_brake_pads":  {"Hintere Bremsbeläge", "Rear Brake Pads"},
		"shift_lever":      {"Schalthebel", "Shifters"},
		"bowden_cable":     {"Bowdenzug", "Bowdenzüge", "Schaltzug", "Schaltzüge", "Bremszug", "Bremszüge", "Züge", "Cables", "Shift Cable", "Brake Cables"},
		"pedals":           {"Pedale", "Pedals"},
		"seatpost":         {"Sattelstütze", "Seat Post"},
		"seat_clamp":       {"Sattelklemme", "Seatpost Clamp"},
		"saddle":           {"Sattel", "Saddle"},
		"handlebar_tape":   {"Lenkerband", "Handlebar Tape", "Bar Tape"},
		"grips":            {"Griffe", "Griff", "Grips"},
		"handlebar":        {"Lenker", "Handlebars"},
		"stem":             {"Vorbau", "Stem"},
		"battery":          {"Akku", "Battery"},
		"motor":            {"Motor"},
	} {
		for _, text := range texts {
			if got, _ := r.ResolveFor("bike", text); got != "bike."+want {
				t.Errorf("%q resolved to %q, want bike.%s", text, got, want)
			}
		}
	}
}

// Every name in the catalog leads to its own type. A synonym must not repeat a
// name of another type, which would hide it or make it ambiguous.
func TestComponentTypeNamesResolve(t *testing.T) {
	r := Schema.ComponentTypeResolver()
	for _, ct := range Schema.ComponentTypes {
		for language, label := range ct.Labels {
			if got, _ := r.Resolve(label); got != ct.Key {
				t.Errorf("%s label %s %q resolved to %q", ct.Key, language, label, got)
			}
		}
		if ct.Workshop == nil {
			continue
		}
		for _, synonym := range ct.Workshop.Synonyms {
			for language, label := range synonym {
				if got, _ := r.Resolve(label); got != ct.Key {
					t.Errorf("%s synonym %s %q resolved to %q", ct.Key, language, label, got)
				}
			}
		}
	}
}

// The types of the catalog are whole gear or parts, never both, and the own
// types of an account follow the kind they were added as.
func TestEntryKind(t *testing.T) {
	c, err := MergePersonalCatalog(Schema, PersonalCatalog{
		GearTypes:      []GearType{{Key: "personal.kayak", ParentKey: "watercraft.kayak", Labels: LocalizedString{"en": "Custom kayak"}}},
		ComponentTypes: []ComponentType{{Key: "personal.seat", ParentKey: "watercraft.seat", Labels: LocalizedString{"en": "Custom seat"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := c.ComponentTypeResolver()
	want := map[string]EntryKind{
		"personal.kayak": EntryGear, "personal.seat": EntryPart, "personal.deleted": EntryUnknown,
		"e_bike": EntryGear, " chain ": EntryPart, "Kette": EntryPart, "seat": EntryUnknown, "other": EntryUnknown, "": EntryUnknown,
	}
	for _, g := range Schema.GearTypes {
		want[g.Key] = EntryGear
		if strings.HasPrefix(g.Key, "bike.consumable.") {
			want[g.Key] = EntryPart
		}
	}
	for _, p := range Schema.ComponentTypes {
		if want[p.Key] != "" {
			t.Errorf("%s is gear and a part", p.Key)
		}
		want[p.Key] = EntryPart
	}
	for text, kind := range want {
		if got := r.EntryKind(text); got != kind {
			t.Errorf("%q is %s, want %s", text, got, kind)
		}
	}
}
