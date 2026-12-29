package geosearch

import "testing"

func TestCollapseStreetSegments(t *testing.T) {
	dist := func(m float64) *float64 { return &m }
	seg := func(name, highway string, id int64, length float64, d *float64, near ...int64) streetSegment {
		return streetSegment{
			result:  Result{Name: name, Type: "street", Subtype: highway, Lat: float64(id), Lng: float64(id), DistanceM: d},
			osmID:   id,
			lengthM: length,
			near:    near,
		}
	}
	got := collapseStreetSegments([]streetSegment{
		seg("Example Road", "service", 1, 50, dist(300)),
		seg("Example Road", "residential", 5, 10, dist(900)),   // another town
		seg("Example Road", "secondary", 7, 400, dist(200), 1), // next to 1
		seg("Example Road", "track", 9, 20, dist(100), 7),      // next to 7 only: same street
		seg("Example Lane", "track", 2, 30, nil),
	})
	if len(got) != 3 {
		t.Fatalf("results = %#v, want 3 streets", got)
	}
	// The street keeps the place of its first segment, takes position and
	// road type from its longest segment and the distance of its nearest.
	if r := got[0]; r.Name != "Example Road" || r.Subtype != "secondary" || r.Lat != 7 || r.Lng != 7 || *r.DistanceM != 100 {
		t.Fatalf("first street = %#v, want the merged segments 1, 7 and 9", r)
	}
	if r := got[1]; r.Name != "Example Road" || r.Subtype != "residential" || *r.DistanceM != 900 {
		t.Fatalf("second street = %#v, want the street of the other town", r)
	}
	if r := got[2]; r.Name != "Example Lane" || r.DistanceM != nil {
		t.Fatalf("third street = %#v, want Example Lane", r)
	}
	if got := collapseStreetSegments(nil); len(got) != 0 {
		t.Fatalf("empty input = %#v", got)
	}
}

// Connecting segments join and complete streets but are no result of their
// own.
func TestCollapseStreetSegmentsConnecting(t *testing.T) {
	seg := func(id int64, lng, lengthM float64, connecting bool, near ...int64) streetSegment {
		return streetSegment{
			result: Result{Name: "Example Street", Type: "street", Lng: lng}, osmID: id, lengthM: lengthM,
			box: bbox{lng, 47, lng + 0.001, 47}, near: near, connecting: connecting,
		}
	}
	got := collapseStreetSegments([]streetSegment{
		seg(1, 10.00, 100, false),
		seg(2, 10.02, 100, false),
		seg(3, 10.01, 300, true, 1, 2),
		seg(4, 10.04, 900, true),
	})
	if len(got) != 1 {
		t.Fatalf("got %d streets, want the two parts as one and no street of its own: %+v", len(got), got)
	}
	if got[0].Lng != 10.01 || got[0].osmID != 1 {
		t.Fatalf("street = %+v, want the position of its longest segment", got[0])
	}
}

func TestStreetGaps(t *testing.T) {
	seg := func(id int64, name string, lng float64) streetSegment {
		return streetSegment{result: Result{Name: name, Type: "street"}, osmID: id, box: bbox{lng, 47, lng + 0.001, 47}}
	}
	names := map[string]bool{"Example Street": true}
	if got := streetGaps([]streetSegment{
		seg(1, "Example Street", 10), seg(2, "Other Street", 10.02), seg(3, "Other Street", 10.04), seg(4, "Example Street", 10.2),
	}, names); len(got) != 0 {
		t.Fatalf("gaps = %+v, want none for distant parts and complete names", got)
	}

	got := streetGaps([]streetSegment{seg(1, "Example Street", 10), seg(2, "Example Street", 10.03), seg(3, "Example Street", 10.05)}, names)
	if len(got) != 1 {
		t.Fatalf("gaps = %+v, want one joined area", got)
	}
	if b := got[0].box; b.minLng >= 10 || b.maxLng <= 10.051 || b.minLat >= 47 || b.maxLat <= 47 {
		t.Fatalf("gap = %+v, want the parts with a margin", b)
	}

	var many []streetSegment
	for i := range 3 * maxStreetGaps {
		lng := 10 + float64(i)*0.5
		many = append(many, seg(int64(2*i), "Example Street", lng), seg(int64(2*i+1), "Example Street", lng+0.02))
	}
	if got := streetGaps(many, names); len(got) != maxStreetGaps {
		t.Fatalf("got %d gaps, want at most %d", len(got), maxStreetGaps)
	}
}

func TestCollapseStreetSegmentsKeepsFirstEqualLengthPin(t *testing.T) {
	near, far := 100.0, 320.0
	got := collapseStreetSegments([]streetSegment{
		{
			result: Result{Name: "Example Road", Type: "street", Subtype: "residential", Lng: 0.0005, DistanceM: &near},
			osmID:  30, lengthM: 111.32, near: []int64{5},
			box: bbox{minLng: 0, maxLng: 0.001},
		},
		{
			result: Result{Name: "Example Road", Type: "street", Subtype: "service", Lng: 0.0025, DistanceM: &far},
			osmID:  5, lengthM: 111.32,
			box: bbox{minLng: 0.002, maxLng: 0.003},
		},
	})
	if len(got) != 1 {
		t.Fatalf("results = %#v, want one street", got)
	}
	r := got[0]
	if r.Subtype != "residential" || r.Lat != 0 || r.Lng != 0.0005 {
		t.Errorf("equal-length segments changed the first pin: %#v", r)
	}
	if r.osmID != 5 || r.DistanceM == nil || *r.DistanceM != 100 {
		t.Errorf("street = %#v, want lowest ID and nearest distance", r)
	}
}

func TestCollapseStreetSegmentsKeepsLongChainAsSeparateStreets(t *testing.T) {
	// At the equator adjacent segments are about 780 m apart, while
	// the first six span about 4.6 km and all seven span about 5.5 km.
	segments := make([]streetSegment, 7)
	for i := range segments {
		lng := float64(i*8) / 1000
		segments[i] = streetSegment{
			result: Result{Name: "Example Road", Type: "street", Lng: lng},
			osmID:  int64(i + 1), lengthM: 111.32,
			box: bbox{minLng: lng - 0.0005, maxLng: lng + 0.0005},
		}
		if i > 0 {
			segments[i].near = []int64{int64(i)}
		}
	}
	got := collapseStreetSegments(segments)
	if len(got) != 2 {
		t.Fatalf("results = %#v, want two streets across the long chain", got)
	}
	if got[0].osmID != 1 || got[0].Lng != 0 || got[1].osmID != 7 || got[1].Lng != 0.048 {
		t.Fatalf("results = %#v, want the first six segments together and the last separate", got)
	}
}
