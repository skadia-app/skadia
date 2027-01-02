package graph

import "testing"

func TestBicycleAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tags RawTags
		want uint8
	}{
		{RawTags{Bicycle: "dismount"}, AccessNo},
		{RawTags{Bicycle: "dismount", Access: "yes"}, AccessNo},
		{RawTags{Bicycle: "dismount", Access: "private"}, AccessPrivate},
		{RawTags{Highway: "ferry", Bicycle: "dismount"}, AccessYes},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "yes", Access: "no"}, AccessYes},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "yes", Vehicle: "no"}, AccessYes},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Access: "destination"}, AccessDestination},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "no"}, AccessNo},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "private"}, AccessPrivate},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "yes", Access: "private"}, AccessPrivate},
		{RawTags{Highway: "ferry", Bicycle: "dismount", Foot: "yes", Vehicle: "private"}, AccessPrivate},
		{RawTags{Highway: "ferry", Bicycle: "no", Foot: "yes"}, AccessNo},
		{RawTags{Bicycle: "use_sidepath"}, AccessDestination},
		{RawTags{Bicycle: "use_sidepath", Access: "permissive"}, AccessDestination},
		{RawTags{Bicycle: "use_sidepath", Access: "no"}, AccessUnknown},
		{RawTags{Bicycle: "use_sidepath", Access: "private"}, AccessUnknown},
		{RawTags{Highway: "path", Bicycle: "use_sidepath"}, AccessDestination},
		{RawTags{Highway: "footway", Bicycle: "use_sidepath"}, AccessUnknown},
		{RawTags{Highway: "pedestrian", Bicycle: "use_sidepath"}, AccessUnknown},
		{RawTags{Highway: "bridleway", Bicycle: "use_sidepath"}, AccessUnknown},
		{RawTags{Bicycle: "designated", Access: "no"}, AccessDesignated},
		{RawTags{Bicycle: "something_else"}, AccessUnknown},
		{RawTags{Access: "no"}, AccessUnknown},
	} {
		if got := DecodeBicycle(EncodeOSMTags(&tc.tags)); got != tc.want {
			t.Errorf("bicycle access of %q on %q with access %q = %d, want %d", tc.tags.Bicycle, tc.tags.Highway, tc.tags.Access, got, tc.want)
		}
	}
}

// Older imports cannot tell whether a vehicle restriction was lost. Even a
// new tile made from those rows must keep the spare bit clear.
func TestPlainBan(t *testing.T) {
	for _, tc := range []struct {
		raw     RawTags
		details wayDetails
		want    bool
	}{
		{RawTags{Bicycle: "no"}, nil, false},
		{RawTags{Access: "no"}, wayDetails{"vehicle": "no"}, false},
		{RawTags{Bicycle: "no"}, wayDetails{"ban_candidate": "1"}, true},
		{RawTags{Access: "no"}, wayDetails{"ban_candidate": "1"}, true},
		{RawTags{}, wayDetails{"ban_candidate": "1", "vehicle": "no"}, true},
		{RawTags{Access: "no", Bicycle: "yes"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "no"}, wayDetails{"ban_candidate": "1", "vehicle": "private"}, false},
		{RawTags{Access: "private", Bicycle: "no"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "private", Access: "no"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "dismount", Access: "no"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "no"}, wayDetails{"ban_candidate": "1", "motorroad": "yes"}, false},
		{RawTags{Bicycle: "unspecified", Access: "no"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "no", Access: "unspecified"}, wayDetails{"ban_candidate": "1"}, false},
		{RawTags{Bicycle: "no"}, wayDetails{"ban_candidate": "1", "vehicle": "unspecified"}, false},
		{RawTags{Bicycle: "no", ViaFerrataScale: "unknown"}, wayDetails{"ban_candidate": "1"}, false},
	} {
		raw := tc.raw
		raw.Highway = "path"
		raw.applyDetails(tc.details)
		word := EncodeOSMTags(&raw)
		for _, v := range []uint64{word, OppositeDirection(word), WithoutDirection(word)} {
			if DecodeBool(v, 63) != tc.want {
				t.Errorf("%+v %v: bit 63 = %t", tc.raw, tc.details, !tc.want)
			}
		}
	}
}
