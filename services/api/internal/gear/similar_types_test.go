package gear

import (
	"slices"
	"testing"
)

func TestSimilarTypes(t *testing.T) {
	for text, want := range map[string]string{"Kette 12-fach": "bike.chain", "gravel tyre 40c": "bike.tire", "Bremsbelege": "bike.brake_pads"} {
		if got := Schema.SimilarComponentTypes(text); len(got) > maxSimilarTypes || !slices.Contains(got, want) {
			t.Errorf("%q: %q, want %q among them", text, got, want)
		}
	}
	if got := Schema.SimilarGearTypes("gravelbikes"); !slices.Contains(got, "bike.gravel") {
		t.Errorf("gear: %q", got)
	}
	for _, text := range []string{"", "xq", "§§§"} {
		if got := slices.Concat(Schema.SimilarComponentTypes(text), Schema.SimilarGearTypes(text)); len(got) != 0 {
			t.Errorf("%q: %q", text, got)
		}
	}
}
