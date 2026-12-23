package gear

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"
)

// Names used unchanged in all five languages: proper names, sizes, standards and
// established trade terms.
const internationalTerms = `
	Aero AM/Trail American·(BMX) Argon Backpacker Bashguard BBRight BBRight·Direct·Fit Bluetooth BMX·Dirt
	BMX·Flatland BMX·Freestyle BMX·Race Chainglider Chalkbag Climb-Switch Cockpit Crashpad Cruiser Cyclocross
	Direct·Mount Display Downhill Dropperpost Dual·Crown Dunlop Dynamo E-Bike EC·(External·Cup) Endurance Enduro
	Euro·(BMX) Fatbike Fat·Bike Flat·Mount Fullface/DH Gas Handbike Hardtail Heliox High·Direct·Mount Horstlink
	Kiteboard Lefty Lock-On Lockout Longtail Long·John Lowrider Low·Direct·Mount Micro·Spline Mid·(BMX)
	Motocross/Enduro Nitrox Presta/Sclaverand Raft S-Pedelec Schrader Shim-Stack Single·Crown Slip-On Snowboard
	Carving Flex Freeride Freestyle Splitboard Telemark
	Spacer Spanish·(BMX) Spinning SUP-Board Tandem Trekking Trial Trigger Trimix Trunnion TT/Aero Tubeless
	Tubeless-Presta Tubeless·Ready Twin-Tube Wakeboard XDR·Driver XD·Driver ZS·(Zero·Stack)`

// A German text copied into the other languages shows up as the same wording in most of them.
func TestSchemaTextsAreTranslated(t *testing.T) {
	known := map[string]bool{}
	for term := range strings.FieldsSeq(internationalTerms) {
		known[strings.ReplaceAll(term, "·", " ")] = true
	}
	raw, err := json.Marshal(Schema)
	if err != nil {
		t.Fatal(err)
	}
	var schema any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	// Abbreviations, sizes and standards need no translation.
	needsTranslation := func(text string) bool {
		return !strings.ContainsFunc(text, unicode.IsDigit) && strings.ContainsFunc(text, unicode.IsLower)
	}
	checked := 0
	check := func(labels map[string]any) {
		german, _ := labels["de"].(string)
		if german == "" || labels["en"] == nil {
			return
		}
		checked++
		same := 0
		for _, language := range []string{"en", "fr", "it", "es"} {
			text, _ := labels[language].(string)
			if text == "" {
				t.Errorf("%q has no text for %s", german, language)
			}
			if text == german {
				same++
			}
			if language != "es" && strings.ContainsAny(text, "äöß") {
				t.Errorf("%q keeps German letters in %s: %q", german, language, text)
			}
		}
		if same >= 3 && needsTranslation(german) && !known[german] {
			t.Errorf("%q is not translated", german)
		}
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			check(value)
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(schema)
	if checked < 500 {
		t.Fatalf("only %d texts checked", checked)
	}
}
