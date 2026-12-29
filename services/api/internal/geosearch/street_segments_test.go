package geosearch

import "testing"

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
