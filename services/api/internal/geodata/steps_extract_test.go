package geodata

import (
	"slices"
	"testing"
)

func TestSourcesInvalid(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		id      string
		sources []string
		ok      bool
	}{
		{"catalogue area, itself", AreaKindCatalog, "luxembourg", []string{"luxembourg"}, true},
		{"catalogue area, two sources", AreaKindCatalog, "luxembourg", []string{"luxembourg", "germany"}, false},
		{"catalogue area, another source", AreaKindCatalog, "luxembourg", []string{"germany"}, false},
		{"catalogue area, none", AreaKindCatalog, "luxembourg", nil, false},
		{"rectangle, country and subdivision", AreaKindBBox, "area-0000aaaa", []string{"luxembourg", "bayern"}, true},
		{"rectangle, territory", AreaKindBBox, "area-0000aaaa", []string{"isle-of-man"}, true},
		{"rectangle, none", AreaKindBBox, "area-0000aaaa", nil, false},
		{"rectangle, collection", AreaKindBBox, "area-0000aaaa", []string{"alps"}, false},
		{"rectangle, continent", AreaKindBBox, "area-0000aaaa", []string{"europe"}, false},
		{"rectangle, unknown", AreaKindBBox, "area-0000aaaa", []string{"no-such-region"}, false},
		{"rectangle, twice", AreaKindBBox, "area-0000aaaa", []string{"bayern", "bayern"}, false},
		{"unknown kind", "other", "x", []string{"x"}, false},
	}
	for _, c := range cases {
		err := sourcesInvalid(Area{ID: c.id, Kind: c.kind, SourceIDs: c.sources})
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
			continue
		}
		if err != nil && stepCode(err) != CodeSourcesInvalid {
			t.Errorf("%s: code %q", c.name, stepCode(err))
		}
	}
	if !NeedsDecision(CodeSourcesInvalid) {
		t.Error("sources_invalid must wait for a decision")
	}
}

func TestCountryShapeID(t *testing.T) {
	for iso, want := range map[string]int64{
		"AA": 9_000_000_000_000_001, "AB": 9_000_000_000_000_002, "BA": 9_000_000_000_000_027,
		"DE": 9_000_000_000_000_000 + 3*26 + 4 + 1, "ZZ": 9_000_000_000_000_676,
	} {
		if got, ok := countryShapeID(iso); !ok || got != want {
			t.Errorf("%s = %d %v, want %d", iso, got, ok, want)
		}
	}
	for _, iso := range []string{"", "D", "de", "DEU", "D1"} {
		if _, ok := countryShapeID(iso); ok {
			t.Errorf("%q accepted", iso)
		}
	}
}

func TestCountryShapes(t *testing.T) {
	codes := func(srcs ...string) []string {
		var out []string
		for _, c := range countryShapes(srcs) {
			if len(c.polygon) == 0 || c.name == "" {
				t.Errorf("%v: shape %s without polygon or name", srcs, c.iso)
			}
			out = append(out, c.iso)
		}
		return out
	}
	cases := []struct {
		sources []string
		want    []string
	}{
		// A country file holds its own boundary.
		{[]string{"luxembourg"}, nil},
		// A subdivision does not: its country gets a shape, once.
		{[]string{"bayern"}, []string{"DE"}},
		{[]string{"bayern", "berlin"}, []string{"DE"}},
		{[]string{"luxembourg", "bayern"}, []string{"DE"}},
		// Below a subdivision: the nearest country ancestor.
		{[]string{"mittelfranken"}, []string{"DE"}},
		// The country file is a source too.
		{[]string{"germany", "bayern"}, nil},
		// No ISO code: no shape.
		{[]string{"isle-of-man"}, nil},
	}
	for _, c := range cases {
		if got := codes(c.sources...); !slices.Equal(got, c.want) {
			t.Errorf("%v: shapes %v, want %v", c.sources, got, c.want)
		}
	}
	if s := countryShapes([]string{"bayern"}); s[0].id != 9_000_000_000_000_083 || s[0].name != "Germany" {
		t.Errorf("shape %+v", s[0])
	}
}

// bboxWork is a rectangle area with osm_data from two sources that was
// imported once and has nothing pending.
func bboxWork() WorkState {
	s := hwImported()
	s.Area.ID, s.Area.Kind = "area-0000aaaa", AreaKindBBox
	s.Area.Features = []Feature{FeatureOSMData}
	s.Area.SourceIDs = []string{"luxembourg", "bayern"}
	s.Area.OSMImportedSources = map[string]ImportedSource{
		"luxembourg": {Sequence: hwInt(100), SourceTimestamp: new(hwT0)},
		"bayern":     {Sequence: hwInt(200), SourceTimestamp: new(hwT0)},
	}
	s.Sources = []Source{
		{ID: "luxembourg", State: SourcePresent, Sequence: hwInt(100), SourceTimestamp: new(hwT0)},
		{ID: "bayern", State: SourcePresent, Sequence: hwInt(200), SourceTimestamp: new(hwT0)},
	}
	return s
}

func TestHasWork_Extract(t *testing.T) {
	cases := []struct {
		name string
		edit func(s *WorkState)
		want []StepID
	}{
		{"nothing pending", func(*WorkState) {}, nil},
		{"new rectangle", func(s *WorkState) {
			s.Area.DesiredRev, s.Area.AppliedRev, s.Work.Rev = 1, 0, 1
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 0, 0
			s.Area.OSMImportedSources = nil
			s.Sources[1].State = SourceKnown
			s.ImportedCategories = nil
		}, []StepID{StepSourceFetch, StepOSMExtract, StepOSMImport}},
		{"one source patched", func(s *WorkState) {
			s.Sources[1].Sequence = hwInt(201)
		}, []StepID{StepOSMExtract, StepOSMImport}},
		{"reimport", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Work.Ops = []Op{OpReimport}
		}, []StepID{StepOSMExtract, StepOSMImport}},
		{"category change: the extract holds every category", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Area.Categories = []string{"summits"}
		}, []StepID{StepOSMImport}},
		{"extract done in this attempt", func(s *WorkState) {
			s.Work.Ops = []Op{OpReimport}
			s.Attempt.Done = []string{string(StepOSMExtract)}
		}, []StepID{StepOSMImport}},
		{"without osm_data", func(s *WorkState) {
			s.Area.Features = []Feature{FeatureElevation}
			s.Area.OSMGeneration = 0
		}, nil},
	}
	for _, c := range cases {
		s := bboxWork()
		c.edit(&s)
		var got []StepID
		for _, st := range hwSteps(s) {
			if st == StepSourceFetch || st == StepOSMExtract || st == StepOSMImport {
				got = append(got, st)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A catalogue area never cuts an extract.
	s := hwImported()
	s.Area.OSMGeneration = 0
	if HasWork(StepOSMExtract, s) {
		t.Error("catalogue area has extract work")
	}
}

func TestExtractIsAPrerequisiteOfTheImportAndAfter(t *testing.T) {
	for _, st := range []StepID{StepOSMImport, StepOSMEnrich, StepCoverageBuild, StepRoutingTiles} {
		if !slices.Contains(st.Prerequisites(), StepOSMExtract) {
			t.Errorf("%s does not depend on %s", st, StepOSMExtract)
		}
	}
	i, j := slices.Index(ApplySteps, StepSourceFetch), slices.Index(ApplySteps, StepOSMExtract)
	if j != i+1 || ApplySteps[j+1] != StepOSMImport {
		t.Errorf("order %v", ApplySteps)
	}
	if !slices.Contains(freshnessSteps, StepOSMExtract) {
		t.Error("extract is not part of an update's duration")
	}
}
