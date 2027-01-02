package graph

import "testing"

func TestApplyDetails(t *testing.T) {
	t.Parallel()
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
	} {
		got := tc.tags
		got.applyDetails(tc.details)
		if got != tc.want {
			t.Errorf("%s: tags = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
