package graph

import "testing"

func TestApplyDetails(t *testing.T) {
	t.Parallel()
	oneway := func(reverse, bicycle bool) RawTags {
		return RawTags{Highway: "residential", Oneway: !reverse, OnewayReverse: reverse, OnewayBicycle: bicycle}
	}
	for _, tc := range []struct {
		name    string
		tags    RawTags
		details wayDetails
		want    RawTags
	}{
		{"nothing", RawTags{Highway: "path", Foot: "yes"}, nil, RawTags{Highway: "path", Foot: "yes"}},

		{"motorroad", RawTags{Highway: "primary", Bicycle: "yes", Foot: "designated"}, wayDetails{"motorroad": "yes"},
			RawTags{Highway: "primary", Bicycle: "no", Foot: "no"}},
		{"no motorroad", RawTags{Highway: "primary"}, wayDetails{"motorroad": "no"}, RawTags{Highway: "primary"}},

		{"vehicle", RawTags{Highway: "track", Access: "yes"}, wayDetails{"vehicle": "private"},
			RawTags{Highway: "track", Access: "yes", Vehicle: "private"}},

		{"trail marked for mountain bikes", RawTags{Highway: "path"}, wayDetails{"mtb": "designated"}, RawTags{Highway: "path", MtbRoute: true}},
		{"trail built for mountain bikes", RawTags{Highway: "path"}, wayDetails{"mtb:scale:imba": "2"}, RawTags{Highway: "path", MtbRoute: true}},
		{"trail open to mountain bikes", RawTags{Highway: "path"}, wayDetails{"mtb": "yes"}, RawTags{Highway: "path"}},

		{"one-way against the line", oneway(true, true), nil,
			RawTags{Highway: "residential", Oneway: true, OnewayBicycle: true, OnewayReverse: true}},
		{"one-way for bikes only", RawTags{Highway: "cycleway"}, wayDetails{"oneway:bicycle": "yes"},
			RawTags{Highway: "cycleway", Oneway: true, OnewayBicycle: true}},
		{"one-way for bikes only, against the line", RawTags{Highway: "cycleway"}, wayDetails{"oneway:bicycle": "-1"},
			RawTags{Highway: "cycleway", Oneway: true, OnewayBicycle: true, OnewayReverse: true}},
		{"bikes only against the cars", oneway(false, true), wayDetails{"oneway:bicycle": "-1"},
			RawTags{Highway: "residential", Oneway: true, OnewayBicycle: true, OnewayReverse: true}},
		{"contraflow released", oneway(false, true), wayDetails{"oneway:bicycle": "no"}, RawTags{Highway: "residential", Oneway: true}},
		{"trail one-way for mountain bikes", RawTags{Highway: "path"}, wayDetails{"oneway:mtb": "-1"},
			RawTags{Highway: "path", Oneway: true, OnewayBicycle: true, OnewayReverse: true}},
		{"a tag for all bikes goes first", RawTags{Highway: "path"}, wayDetails{"oneway:bicycle": "no", "oneway:mtb": "yes"},
			RawTags{Highway: "path"}},
		{"a tag for all bikes that says nothing", RawTags{Highway: "path"}, wayDetails{"oneway:bicycle": "sometimes", "oneway:mtb": "yes"},
			RawTags{Highway: "path", Oneway: true, OnewayBicycle: true}},
		{"mountain bikes open no one-way street", oneway(false, true), wayDetails{"oneway:mtb": "no"}, oneway(false, true)},
		{"mountain bikes turn no one-way street", oneway(false, true), wayDetails{"oneway:mtb": "-1"}, oneway(false, true)},
		{"mountain bikes close no released contraflow", oneway(false, false), wayDetails{"oneway:mtb": "yes"}, oneway(false, false)},

		{"trunk road", RawTags{Highway: "trunk", Oneway: true, OnewayBicycle: true}, wayDetails{"oneway:bicycle": "-1"},
			RawTags{Highway: "trunk", Oneway: true, OnewayBicycle: true, SingleDirection: true}},
		{"ferry", RawTags{Highway: "ferry", Oneway: true, OnewayBicycle: true, OnewayReverse: true}, wayDetails{"vehicle": "no"},
			RawTags{Highway: "ferry", Vehicle: "no", Oneway: true, OnewayBicycle: true, OnewayReverse: true, SingleDirection: true}},
		{"steps one-way for bikes only", RawTags{Highway: "steps"}, wayDetails{"oneway:bicycle": "yes"},
			RawTags{Highway: "steps", Oneway: true, OnewayBicycle: true}},
		{"one-way for walkers", RawTags{Highway: "path"}, wayDetails{"oneway:foot": "yes"},
			RawTags{Highway: "path", Oneway: true, OnewayBicycle: true, SingleDirection: true}},
		{"one-way for walkers and bikes", RawTags{Highway: "path", Bicycle: "designated"}, wayDetails{"oneway:foot": "-1", "oneway:bicycle": "-1"},
			RawTags{Highway: "path", Bicycle: "designated", Oneway: true, OnewayBicycle: true, OnewayReverse: true, SingleDirection: true}},
		{"one-way for walkers, no one-way for bikes", RawTags{Highway: "path"}, wayDetails{"oneway:foot": "-1", "oneway:bicycle": "no"},
			RawTags{Highway: "path", Foot: "no"}},
		{"one-way for walkers, released for bikes", RawTags{Highway: "path", Bicycle: "yes"}, wayDetails{"oneway:foot": "yes"},
			RawTags{Highway: "path", Bicycle: "yes", Foot: "no"}},
		{"one-way for walkers, closed to bikes", RawTags{Highway: "path", Bicycle: "no"}, wayDetails{"oneway:foot": "yes", "oneway:bicycle": "-1"},
			RawTags{Highway: "path", Bicycle: "no", Oneway: true, OnewayBicycle: true, SingleDirection: true}},
		{"one-way for walkers, bikes against them", RawTags{Highway: "path", Foot: "yes"}, wayDetails{"oneway:foot": "yes", "oneway:bicycle": "-1"},
			RawTags{Highway: "path", Foot: "no", Oneway: true, OnewayBicycle: true, OnewayReverse: true}},
	} {
		got := tc.tags
		got.applyDetails(tc.details)
		if got != tc.want {
			t.Errorf("%s: tags = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
