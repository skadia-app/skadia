package handler

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestCommuteBranchBuildersPreserveOrderedRoutes(t *testing.T) {
	const direct = `[
		{"type":%q,"condition_groups":[{"logic":"and","conditions":[
			{"field":"geofence","op":"eq","value":{"check":"start","mode":"inside","shape":"circle","lat":0,"lon":-12.5,"radius_m":75.5}},
			{"field":"geofence","op":"eq","value":{"check":"end","mode":"inside","shape":"circle","lat":-13.25,"lon":0,"radius_m":75.5}}
		]}],"actions":[{"action":"add_tag","params":{"tag_id":"00000000-0000-4000-8000-000000000001"}}]},
		{"type":"else_if","condition_groups":[{"logic":"and","conditions":[
			{"field":"geofence","op":"eq","value":{"check":"start","mode":"inside","shape":"circle","lat":-13.25,"lon":0,"radius_m":75.5}},
			{"field":"geofence","op":"eq","value":{"check":"end","mode":"inside","shape":"circle","lat":0,"lon":-12.5,"radius_m":75.5}}
		]}],"actions":[{"action":"add_tag","params":{"tag_id":"00000000-0000-4000-8000-000000000001"}}]}`
	const stop = `,
		{"type":"else_if","condition_groups":[{"logic":"and","conditions":[
			{"field":"geofence","op":"eq","value":{"check":"start","mode":"inside","shape":"circle","lat":0,"lon":-12.5,"radius_m":75.5}},
			{"field":"geofence","op":"eq","value":{"check":"end","mode":"inside","shape":"circle","lat":0,"lon":-12.5,"radius_m":75.5}},
			{"field":"geofence","op":"eq","value":{"check":"dwell","mode":"inside","shape":"circle","lat":-13.25,"lon":0,"radius_m":75.5,"min_dwell_s":1800}}
		]}],"actions":[{"action":"add_tag","params":{"tag_id":"00000000-0000-4000-8000-000000000001"}}]}`
	for _, branchType := range []string{"if", "else_if"} {
		for _, roundtrip := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/roundtrip=%t", branchType, roundtrip), func(t *testing.T) {
				builder, fixture := makeCommuteBranches, direct
				if roundtrip {
					builder, fixture = makeCommuteRoundtripBranches, direct+stop
				}
				raw := builder(branchType, 0, -12.5, -13.25, 0, 75.5, "00000000-0000-4000-8000-000000000001")
				var got, want any
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(fmt.Sprintf(fixture+"]", branchType)), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("branches = %s, want %s", raw, fmt.Sprintf(fixture+"]", branchType))
				}
			})
		}
	}
}
