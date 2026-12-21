package garmin

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func TestGarminGearDecodeAppliesActivityTypeDefaults(t *testing.T) {
	src := []byte(`[
		{
			"gearDTOS": [
				{
					"gearPk": 123,
					"uuid": "gear-123",
					"customMakeModel": "Road Bike",
					"gearTypeName": "BIKE",
					"gearStatusName": "ACTIVE"
				}
			],
				"gearActivityTypeDTOS": [
					{"gearPk": 123, "activityType": {"typeKey": "cycling"}},
					{"gearPk": 123, "activityType": {"typeKey": "mountain_biking"}},
					{"gearPk": 123, "activityType": {"typeKey": "running"}},
					{"gearPk": 123, "activityType": {"typeKey": "definitely_unknown"}}
				]
		}
	]`)

	var wrapper []garminGearFile
	if err := json.Unmarshal(src, &wrapper); err != nil {
		t.Fatalf("Unmarshal garmin gear fixture: %v", err)
	}
	if len(wrapper) != 1 || len(wrapper[0].GearDTOS) != 1 {
		t.Fatalf("decoded gearDTOS = %#v", wrapper)
	}
	if len(wrapper[0].GearActivityTypeDTOS) != 4 {
		t.Fatalf("GearActivityTypeDTOS = %#v, want four raw messages", wrapper[0].GearActivityTypeDTOS)
	}
	if got := string(wrapper[0].GearActivityTypeDTOS[0]); got == "" {
		t.Fatal("GearActivityTypeDTOS raw message is empty")
	}

	defaults := garminDefaultSportsByGear(wrapper[0])
	create := gearCreateFromGarminDTO(wrapper[0].GearDTOS[0], defaults)
	if create.ApplicableSportPredicates == nil {
		t.Fatal("ApplicableSportPredicates is nil, want three predicates")
	}
	preds := *create.ApplicableSportPredicates
	if len(preds) != 3 {
		t.Fatalf("ApplicableSportPredicates = %#v, want three predicates", preds)
	}
	if preds[1].SportType != "cycling" ||
		preds[1].SubType == nil ||
		*preds[1].SubType != "mountain" {
		t.Fatalf("mountain predicate = %#v", preds[1])
	}
}

func TestParseGearActivityAssignmentUsesActivityAndGearIdentifiers(t *testing.T) {
	activityID, gearIDs := parseGearActivityAssignment(json.RawMessage(`{
		"activityId": 987654321,
		"gearPk": 123,
		"gearUuid": "gear-uuid-123"
	}`))
	if activityID != 987654321 {
		t.Fatalf("activityID = %d, want 987654321", activityID)
	}
	if len(gearIDs) != 2 || gearIDs[0] != "gear-uuid-123" || gearIDs[1] != "pk:123" {
		t.Fatalf("gearIDs = %#v, want uuid and pk fallback", gearIDs)
	}
}

func TestMapGearTypeReturnsSchemaGearTypes(t *testing.T) {
	cases := map[string]string{
		"SHOES":               "shoes",
		"RUNNING_SHOES":       "shoes.running",
		"running_shoes":       "shoes.running",
		"TRAIL_RUNNING_SHOES": "shoes.running.trail",
		"BIKE":                "bike",
		"ROAD_BIKE":           "bike.road",
		"MOUNTAIN_BIKE":       "bike.mtb",
		"GRAVEL_BIKE":         "bike.gravel",
		"E_BIKE":              "bike",
		"WETSUIT":             "wetsuit",
		"SKIS":                "ski",
		"SKI":                 "ski",
		"SNOWBOARD":           "snowboard",
		"RACKET":              "other",
		"SOMETHING_NEW":       "other",
		"":                    "other",
	}
	for garminType, want := range cases {
		got := mapGearType(garminType)
		if got != want {
			t.Errorf("mapGearType(%q) = %q, want %q", garminType, got, want)
		}
		if _, ok := gear.LookupGearType(got); !ok {
			t.Errorf("mapGearType(%q) = %q, which is not a gear type in the schema", garminType, got)
		}
	}
}

func TestMapGearTypeNormalisesSpacesAndHyphens(t *testing.T) {
	cases := []struct {
		name         string
		garminType   string
		wantType     string
		wantElectric bool
	}{
		{name: "Bike", garminType: "Bike", wantType: "bike"},
		{name: "Road Bike", garminType: "Road Bike", wantType: "bike.road"},
		{name: "Mountain-Bike", garminType: "Mountain-Bike", wantType: "bike.mtb"},
		{name: "Gravel Bike", garminType: "Gravel Bike", wantType: "bike.gravel"},
		{name: "Running Shoes", garminType: "Running Shoes", wantType: "shoes.running"},
		{name: "trail-running shoes", garminType: "trail-running shoes", wantType: "shoes.running.trail"},
		{name: "E-Bike", garminType: "E-Bike", wantType: "bike", wantElectric: true},
		{name: "e bike", garminType: "e bike", wantType: "bike", wantElectric: true},
		{name: "Skis", garminType: "Skis", wantType: "ski"},
		{name: "Racket", garminType: "Racket", wantType: "other"},
		{name: "padded mixed separators", garminType: "  Trail - Running  Shoes ", wantType: "shoes.running.trail"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotType := mapGearType(tc.garminType)
			if gotType != tc.wantType {
				t.Errorf("mapGearType(%q) = %q, want %q", tc.garminType, gotType, tc.wantType)
			}
			if _, ok := gear.LookupGearType(gotType); !ok {
				t.Errorf("mapGearType(%q) = %q, which is not a gear type in the schema", tc.garminType, gotType)
			}
			mods := garminGearModifiers(tc.garminType)
			gotElectric, _ := mods["is_electric"].(bool)
			if gotElectric != tc.wantElectric {
				t.Errorf("garminGearModifiers(%q) is_electric = %v, want %v (mods=%#v)", tc.garminType, gotElectric, tc.wantElectric, mods)
			}
		})
	}
}

func TestGarminGearWithoutExportDefaultsStoresNoSports(t *testing.T) {
	// Without export defaults the item is stored without sports, so automatic
	// assignment does not pick it; its gear type still carries the right
	// default sports.
	create := gearCreateFromGarminDTO(garminGearDTO{GearPk: 7, UUID: "gear-7", CustomMakeModel: "Test Item", GearTypeName: "RUNNING_SHOES"}, nil)
	if create.ApplicableSportPredicates != nil {
		t.Fatalf("ApplicableSportPredicates = %#v, want none without export defaults", *create.ApplicableSportPredicates)
	}
	typeDefaults, err := gear.ComputeApplicableSportPredicates(create.Type, create.Modifiers)
	if err != nil {
		t.Fatalf("ComputeApplicableSportPredicates: %v", err)
	}
	if len(typeDefaults) != 1 || typeDefaults[0].SportType != "running" {
		t.Fatalf("type defaults = %#v, want running from the gear type", typeDefaults)
	}
}

func TestGarminEBikeGetsElectricModifier(t *testing.T) {
	ebike := gearCreateFromGarminDTO(garminGearDTO{GearPk: 8, UUID: "gear-8", CustomMakeModel: "Test E-Bike", GearTypeName: "E_BIKE"}, nil)
	if ebike.Type != "bike" || ebike.Modifiers["is_electric"] != true {
		t.Fatalf("e-bike = type %q modifiers %#v, want bike with is_electric", ebike.Type, ebike.Modifiers)
	}
	typeDefaults, err := gear.ComputeApplicableSportPredicates(ebike.Type, ebike.Modifiers)
	if err != nil {
		t.Fatalf("ComputeApplicableSportPredicates: %v", err)
	}
	if len(typeDefaults) != 1 || typeDefaults[0].SportType != "cycling" || typeDefaults[0].Modifiers == nil ||
		typeDefaults[0].Modifiers.IsElectric == nil || !*typeDefaults[0].Modifiers.IsElectric {
		t.Fatalf("e-bike type defaults = %#v, want electric cycling", typeDefaults)
	}

	bike := gearCreateFromGarminDTO(garminGearDTO{GearPk: 9, UUID: "gear-9", CustomMakeModel: "Test Bike", GearTypeName: "ROAD_BIKE"}, nil)
	if len(bike.Modifiers) != 0 {
		t.Fatalf("road bike modifiers = %#v, want none", bike.Modifiers)
	}
}
