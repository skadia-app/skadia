package graph

import "testing"

func TestParseSurface(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"gravel": "gravel", "paved": "asphalt", "unpaved": "gravel",
		"concrete:plates": "concrete", "concrete:lanes": "concrete",
		"cobblestone:flattened": "cobblestone", "paving_stones:30": "paving_stones",
		"ground;grass": "grass", "grass;ground": "grass", "asphalt; gravel": "gravel",
		"asphalt/unpaved": "gravel", "paved,concrete:plates": "concrete",
		"asphalt;something_else": "asphalt", "Asphalt": "asphalt",
		"cobblestone;compacted": "compacted", "sett;tartan": "tartan", "grass_paver;cobblestone": "grass_paver",
		"bare_rock": "rock", "scree": "stone",
		"": "", "something_else": "", ";": "", ":plates": "",
	} {
		if got := SurfaceName(ParseSurface(in)); got != want {
			t.Errorf("ParseSurface(%q) = %q, want %q", in, got, want)
		}
		if got := SurfaceName(DecodeSurface(EncodeOSMTags(&RawTags{Surface: in}))); got != want {
			t.Errorf("tile surface of %q = %q, want %q", in, got, want)
		}
	}
}

// A surface without a rank would lose against every other part of a list.
func TestEverySurfaceHasARank(t *testing.T) {
	t.Parallel()
	for name, v := range surfaceEnum {
		if surfaceBadness[v] == 0 {
			t.Errorf("surface %q is missing in surfacesBestToWorst", name)
		}
	}
	if len(surfacesBestToWorst) != len(surfaceEnum) {
		t.Errorf("surfacesBestToWorst has %d entries, want %d", len(surfacesBestToWorst), len(surfaceEnum))
	}
}
