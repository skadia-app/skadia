package brouterenrich

import "testing"

func TestBuildSegments_OnlyAFerryIsAFerry(t *testing.T) {
	for tags, want := range map[string]string{
		"route=ferry":                 "ferry",
		"route=ferry highway=service": "ferry",
		"highway=service":             "service",
		"highway=construction":        "",
		"surface=asphalt":             "",
	} {
		segments, _ := buildSegmentsFromMessages(
			[]any{[]any{"Longitude", "Latitude", "Distance", "WayTags"}, []any{"2", "3", "100", tags}},
			[]Coord{{Lon: 1, Lat: 3}, {Lon: 2, Lat: 3}})
		if len(segments) != 1 || segments[0]["highway"] != want {
			t.Errorf("%s: %v, want the kind %q", tags, segments, want)
		}
	}
}
