package enrichment

import "testing"

// makePoint is a convenience helper that creates a matchedPoint already
// carrying pre-computed SurfaceClass and HighwayClass values (as the SQL
// enrichment loop would set them before calling modeFilter).
func makePoint(idx int, osmID *int64, surface, highway string) matchedPoint {
	p := matchedPoint{
		Idx:          idx,
		OsmID:        osmID,
		SurfaceClass: surface,
		HighwayClass: highway,
	}
	if surface != "offroad" {
		p.DistM = new(5.0) // within tolerance
	}
	if surface != "offroad" && surface != "unknown" {
		p.Surface = &surface
	}
	if highway != "offroad" && highway != "unknown" {
		p.Highway = &highway
	}
	return p
}

// --- modeFilter tests ---

func TestModeFilter_NoChange(t *testing.T) {
	id := int64(42)
	points := make([]matchedPoint, 10)
	for i := range 10 {
		points[i] = makePoint(i, &id, "asphalt", "residential")
	}

	result := modeFilter(points)

	if len(result) != len(points) {
		t.Fatalf("length changed: got %d want %d", len(result), len(points))
	}
	for i, p := range result {
		if p.SurfaceClass != "asphalt" {
			t.Errorf("point %d: SurfaceClass = %q, want \"asphalt\"", i, p.SurfaceClass)
		}
		if p.HighwayClass != "residential" {
			t.Errorf("point %d: HighwayClass = %q, want \"residential\"", i, p.HighwayClass)
		}
	}
}

func TestModeFilter_FixesDrift(t *testing.T) {
	// 9 points on way 1 (asphalt/residential), point index 4 drifts to way 2 (gravel/track).
	id1 := int64(1)
	id2 := int64(2)
	points := make([]matchedPoint, 9)
	for i := range 9 {
		points[i] = makePoint(i, &id1, "asphalt", "residential")
	}
	// Inject drifting point at index 4.
	points[4] = makePoint(4, &id2, "gravel", "track")

	result := modeFilter(points)

	if result[4].SurfaceClass != "asphalt" {
		t.Errorf("drifting point not corrected: SurfaceClass = %q, want \"asphalt\"", result[4].SurfaceClass)
	}
	if result[4].HighwayClass != "residential" {
		t.Errorf("drifting point not corrected: HighwayClass = %q, want \"residential\"", result[4].HighwayClass)
	}
}

func TestModeFilter_KeepsOffroad(t *testing.T) {
	// 3 points: Way 1 (asphalt), nil OsmID (offroad), Way 1 (asphalt).
	id1 := int64(1)
	points := []matchedPoint{
		makePoint(0, &id1, "asphalt", "residential"),
		{Idx: 1, OsmID: nil, SurfaceClass: "offroad", HighwayClass: "offroad"},
		makePoint(2, &id1, "asphalt", "residential"),
	}

	result := modeFilter(points)

	if result[1].SurfaceClass != "offroad" {
		t.Errorf("offroad point was modified: SurfaceClass = %q, want \"offroad\"", result[1].SurfaceClass)
	}
	if result[1].OsmID != nil {
		t.Errorf("offroad point OsmID was set, want nil")
	}
}

func TestModeFilter_ShortInput(t *testing.T) {
	// Fewer than surfaceModeWindowSize (5) points — must not panic.
	id := int64(7)
	points := []matchedPoint{
		makePoint(0, &id, "asphalt", "primary"),
		makePoint(1, &id, "asphalt", "primary"),
	}

	result := modeFilter(points)

	if len(result) != 2 {
		t.Fatalf("length changed: got %d want 2", len(result))
	}
	for i, p := range result {
		if p.SurfaceClass != "asphalt" {
			t.Errorf("point %d: unexpected SurfaceClass %q", i, p.SurfaceClass)
		}
	}
}

// --- aggregateByField tests ---

func TestAggregateByField_Percentages(t *testing.T) {
	// 100 points: 70× asphalt, 20× gravel, 10× offroad.
	points := make([]matchedPoint, 100)
	id := int64(1)
	for i := range 70 {
		points[i] = makePoint(i, &id, "asphalt", "primary")
	}
	for i := 70; i < 90; i++ {
		points[i] = makePoint(i, &id, "gravel", "track")
	}
	for i := 90; i < 100; i++ {
		points[i] = makePoint(i, nil, "offroad", "offroad")
	}

	result := aggregateByField(points, func(p matchedPoint) string { return p.SurfaceClass }, false)

	// Collect into a map for easy lookup.
	pctByType := make(map[string]float64)
	for _, bd := range result {
		pctByType[bd.Type] = bd.Percentage
	}

	// Sum of all percentages must equal 100.
	var sum float64
	for _, bd := range result {
		sum += bd.Percentage
	}
	if sum < 99.99 || sum > 100.01 {
		t.Errorf("percentage sum = %.4f, want 100.0", sum)
	}

	if pctByType["asphalt"] != 70.0 {
		t.Errorf("asphalt percentage = %.1f, want 70.0", pctByType["asphalt"])
	}
	if pctByType["gravel"] != 20.0 {
		t.Errorf("gravel percentage = %.1f, want 20.0", pctByType["gravel"])
	}
	if pctByType["offroad"] != 10.0 {
		t.Errorf("offroad percentage = %.1f, want 10.0", pctByType["offroad"])
	}
}

func TestAggregateByField_SortedDescending(t *testing.T) {
	// 4 points: 1× gravel, 3× asphalt.  First element must be asphalt (75%).
	id := int64(5)
	points := []matchedPoint{
		makePoint(0, &id, "gravel", "track"),
		makePoint(1, &id, "asphalt", "primary"),
		makePoint(2, &id, "asphalt", "primary"),
		makePoint(3, &id, "asphalt", "primary"),
	}

	result := aggregateByField(points, func(p matchedPoint) string { return p.SurfaceClass }, false)

	if len(result) == 0 {
		t.Fatal("empty result")
	}
	if result[0].Type != "asphalt" {
		t.Errorf("first element type = %q, want \"asphalt\"", result[0].Type)
	}
	if result[0].Percentage != 75.0 {
		t.Errorf("asphalt percentage = %.1f, want 75.0", result[0].Percentage)
	}
}

// --- Classification logic tests ---

// A point takes its classes from the way within the tolerance: the tags of
// the way, "unknown" for a tag the way lacks, and "offroad" without such a way.
func TestMatchedPointClassify(t *testing.T) {
	for name, tc := range map[string]struct {
		distM            *float64
		surface, highway *string
		wantSurface      string
		wantHighway      string
	}{
		"no way found":                 {nil, new("gravel"), new("track"), "offroad", "offroad"},
		"way beyond the tolerance":     {new(surfaceMatchToleranceM + 0.1), new("gravel"), new("track"), "offroad", "offroad"},
		"way at the tolerance":         {new(surfaceMatchToleranceM), new("gravel"), new("track"), "gravel", "track"},
		"way without surface":          {new(10.0), nil, new("track"), "unknown", "track"},
		"way without way type":         {new(10.0), new("gravel"), nil, "gravel", "unknown"},
		"way without surface and type": {new(10.0), nil, nil, "unknown", "unknown"},
	} {
		p := matchedPoint{DistM: tc.distM, Surface: tc.surface, Highway: tc.highway}
		p.classify()
		if p.SurfaceClass != tc.wantSurface || p.HighwayClass != tc.wantHighway {
			t.Errorf("%s: classes = %q and %q, want %q and %q", name, p.SurfaceClass, p.HighwayClass, tc.wantSurface, tc.wantHighway)
		}
	}
}
