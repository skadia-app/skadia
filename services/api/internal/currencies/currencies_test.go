package currencies

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

func TestKnown(t *testing.T) {
	for _, code := range []string{"EUR", "CHF", "DEM", "SLE", "VES"} {
		if !Known(code) {
			t.Errorf("%s refused", code)
		}
	}
	for _, code := range []string{"", "XXX", "XAU", "ABC", "eur", "EURO"} {
		if Known(code) {
			t.Errorf("%q accepted", code)
		}
	}
}

func TestParse(t *testing.T) {
	for text, want := range map[string]string{"EUR": "EUR", " chf\t": "CHF", "Dem": "DEM", "": "", " ": "", "abc": "", "E UR": "", "xau": ""} {
		if code, ok := Parse(text); code != want || ok != (want != "") {
			t.Errorf("%q: %q, %t, want %q", text, code, ok, want)
		}
	}
}

// The selection in the browser offers exactly what the API accepts.
func TestFrontendOffersTheSameCodes(t *testing.T) {
	const path = "../../../../frontend/src/lib/currencyCodes.ts"
	source, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skip("frontend sources not available")
	}
	if err != nil {
		t.Fatal(err)
	}
	if offered := regexp.MustCompile(`\b[A-Z]{3}\b`).FindAllString(string(source), -1); !slices.Equal(offered, codes()) {
		t.Errorf("%s is out of date, want these codes:\n%v", path, codes())
	}
}
