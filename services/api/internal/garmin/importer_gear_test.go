package garmin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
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

func TestParseGearActivityAssignmentResolvesPKToUUIDAndFallback(t *testing.T) {
	pkToUUID := map[int64]string{
		123: "11111111-1111-1111-1111-111111111111",
	}

	activityID, gearIDs := parseGearActivityAssignment(json.RawMessage(`{
		"activityId": 987654321,
		"gearPk": 123
	}`), 0, pkToUUID)
	if activityID != 987654321 {
		t.Fatalf("activityID = %d, want 987654321", activityID)
	}
	if len(gearIDs) != 2 || gearIDs[0] != "11111111-1111-1111-1111-111111111111" || gearIDs[1] != "pk:123" {
		t.Fatalf("gearIDs = %#v, want resolved uuid and pk fallback", gearIDs)
	}

	// Entry without gearPk falls back to the grouping key.
	activityID, gearIDs = parseGearActivityAssignment(json.RawMessage(`{
		"activityId": 987654322
	}`), 123, pkToUUID)
	if activityID != 987654322 {
		t.Fatalf("activityID = %d, want 987654322", activityID)
	}
	if len(gearIDs) != 2 || gearIDs[0] != "11111111-1111-1111-1111-111111111111" || gearIDs[1] != "pk:123" {
		t.Fatalf("gearIDs with key fallback = %#v, want resolved uuid and pk fallback", gearIDs)
	}

	// Gear without UUID in gearDTOS emits only pk:<n>.
	activityID, gearIDs = parseGearActivityAssignment(json.RawMessage(`{
		"activityId": 987654323,
		"gearPk": 456
	}`), 456, pkToUUID)
	if activityID != 987654323 {
		t.Fatalf("activityID = %d, want 987654323", activityID)
	}
	if len(gearIDs) != 1 || gearIDs[0] != "pk:456" {
		t.Fatalf("gearIDs without uuid = %#v, want pk:456 only", gearIDs)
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
		got, _ := mapGearType(garminType)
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
			gotType, _ := mapGearType(tc.garminType)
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
	if create.ApplicableSportPredicates == nil || *create.ApplicableSportPredicates == nil || len(*create.ApplicableSportPredicates) != 0 {
		t.Fatalf("ApplicableSportPredicates = %#v, want an explicit empty list without export defaults", create.ApplicableSportPredicates)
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

func TestGarminGearReimportPlan(t *testing.T) {
	cases := []struct {
		raw        string
		wantLegacy string
		wantNew    string
		wantScope  string
		wantElec   bool
	}{
		{raw: "Bike", wantLegacy: "bike", wantNew: "bike", wantScope: "bike"},
		{raw: "Shoes", wantLegacy: "shoes", wantNew: "shoes", wantScope: "shoes"},
		{raw: "RUNNING_SHOES", wantLegacy: "shoes", wantNew: "shoes.running", wantScope: "shoes"},
		{raw: "Running Shoes", wantLegacy: "other", wantNew: "shoes.running", wantScope: "shoes"},
		{raw: "trail-running shoes", wantLegacy: "other", wantNew: "shoes.running.trail", wantScope: "shoes"},
		{raw: "ROAD_BIKE", wantLegacy: "bike", wantNew: "bike.road", wantScope: "bike"},
		{raw: "Road Bike", wantLegacy: "other", wantNew: "bike.road", wantScope: "bike"},
		{raw: "MOUNTAIN_BIKE", wantLegacy: "bike", wantNew: "bike.mtb", wantScope: "bike"},
		{raw: "GRAVEL_BIKE", wantLegacy: "bike", wantNew: "bike.gravel", wantScope: "bike"},
		{raw: "E_BIKE", wantLegacy: "bike", wantNew: "bike", wantScope: "bike", wantElec: true},
		{raw: "E-Bike", wantLegacy: "other", wantNew: "bike", wantScope: "bike", wantElec: true},
		{raw: "Skis", wantLegacy: "skis", wantNew: "ski", wantScope: "winter"},
		{raw: "Racket", wantLegacy: "racket", wantNew: "other", wantScope: "other"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			plan := garminGearReimportPlan(tc.raw)
			if !slices.Contains(plan.legacyTypes, tc.wantLegacy) || !slices.Contains(plan.legacyTypes, "other") || plan.newType != tc.wantNew || plan.newScope != tc.wantScope || plan.addElectric != tc.wantElec {
				t.Fatalf("garminGearReimportPlan(%q) = %+v, want legacy=%q new=%q scope=%q electric=%v",
					tc.raw, plan, tc.wantLegacy, tc.wantNew, tc.wantScope, tc.wantElec)
			}
		})
	}
}

// Exports spell types differently and can list an item more than once. The
// correction must not depend on the spelling at the time of the first import,
// and an entry without a detailed type must not end it.
func TestGarminCorrectionWaitsForDetailedType(t *testing.T) {
	db, userID := garminGearTestDB(t)
	params := ImportParams{DB: db, UserID: userID}
	for _, tc := range []struct {
		name, stored string
		entries      []string
		want         string
		settled      bool
	}{
		{"other spelling", "bike", []string{"Road Bike"}, "bike.road", true},
		{"broad type first", "bike", []string{"", "Bike", "ROAD_BIKE"}, "bike.road", true},
		{"unknown then broad then detailed", "other", []string{"Gadget", "Shoes", "Running Shoes"}, "shoes.running", true},
		{"broad type only", "bike", []string{"BIKE"}, "bike", false},
		{"type set by the user", "bike.mtb", []string{"ROAD_BIKE"}, "bike.mtb", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, err := db.CreateGear(t.Context(), userID, &model.GearCreate{Name: tc.name, Type: tc.stored})
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range tc.entries {
				if _, err := correctExistingGarminGear(t.Context(), params, item.ID, garminGearReimportPlan(entry)); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			var settled bool
			if err := db.Pool.QueryRow(t.Context(), `SELECT type, garmin_type_settled FROM gear WHERE id=$1`, item.ID).Scan(&got, &settled); err != nil {
				t.Fatal(err)
			}
			if got != tc.want || settled != tc.settled {
				t.Errorf("type %q settled %v, want %q %v", got, settled, tc.want, tc.settled)
			}
		})
	}
}

func TestGarminGearImportUsesDetailedTypeAcrossFiles(t *testing.T) {
	for _, tc := range []struct {
		name, want, legacy string
		entries            []string
		settled, electric  bool
	}{
		{"broad before detailed", "bike.road", "", []string{"BIKE", "ROAD_BIKE"}, true, false},
		{"detailed before broad", "bike.road", "", []string{"ROAD_BIKE", "BIKE"}, true, false},
		{"unknown before broad and detailed", "shoes.running", "", []string{"GADGET", "SHOES", "RUNNING_SHOES"}, true, false},
		{"broad only", "bike", "", []string{"BIKE"}, false, false},
		{"running before trail", "shoes.running.trail", "", []string{"RUNNING_SHOES", "TRAIL_RUNNING_SHOES"}, true, false},
		{"trail before running", "shoes.running.trail", "", []string{"TRAIL_RUNNING_SHOES", "RUNNING_SHOES"}, true, false},
		{"electric before road", "bike.road", "", []string{"E_BIKE", "ROAD_BIKE"}, true, true},
		{"road before electric", "bike.road", "", []string{"ROAD_BIKE", "E_BIKE"}, true, true},
		{"legacy shoes refined to trail", "shoes.running.trail", "shoes", []string{"RUNNING_SHOES", "TRAIL_RUNNING_SHOES"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, user := garminGearTestDB(t)
			ctx := t.Context()
			name, imported, updated := "Synthetic item 0", 1, 0
			if tc.legacy != "" {
				name, imported, updated = "Legacy synthetic item", 0, 1
				item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: tc.legacy})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.SetGearGarminID(ctx, item.ID, "item-1"); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			for i, entry := range tc.entries {
				id := "item-1"
				if i == 0 && len(tc.entries) > 1 {
					id = "" // The following entry supplies its UUID.
				}
				writeGarminFitnessFile(t, dir, fmt.Sprintf("%d_gear.json", i),
					fmt.Sprintf(`[{"gearDTOS":[{"gearPk":1,"uuid":%q,"customMakeModel":"Synthetic item %d","gearTypeName":%q}]}]`, id, i, entry))
			}
			params := ImportParams{DB: db, UserID: user, Source: NewDirSource(dir)}
			if res, err := (&GearImporter{}).Import(ctx, params); err != nil || len(res.Errors) != 0 || res.Imported != imported || res.Updated != updated {
				t.Fatalf("import = %+v, %v", res, err)
			}
			id, err := db.FindGearIDByGarminID(ctx, user, "item-1")
			if err != nil {
				t.Fatal(err)
			}
			var gotName, typ string
			var settled, electric bool
			if err := db.Pool.QueryRow(ctx, `SELECT name, type, garmin_type_settled, COALESCE((modifiers->>'is_electric')::bool, false) FROM gear WHERE id=$1`, id).
				Scan(&gotName, &typ, &settled, &electric); err != nil {
				t.Fatal(err)
			}
			if gotName != name || typ != tc.want || settled != tc.settled || electric != tc.electric {
				t.Errorf("name %q type %q settled %v electric %v, want %q %q %v %v", gotName, typ, settled, electric, name, tc.want, tc.settled, tc.electric)
			}
		})
	}
}

func TestGarminGearClassificationLeavesIncompatibleTypesUnranked(t *testing.T) {
	for _, tc := range []struct {
		first, second, want string
	}{
		{"ROAD_BIKE", "MOUNTAIN_BIKE", "bike.road"},
		{"MOUNTAIN_BIKE", "ROAD_BIKE", "bike.mtb"},
		{"RUNNING_SHOES", "E_BIKE", "shoes.running"},
	} {
		plan := garminGearReimportPlan(tc.first).refine(garminGearReimportPlan(tc.second))
		if plan.newType != tc.want || plan.addElectric {
			t.Errorf("%s then %s: type %q electric %v, want %q false", tc.first, tc.second, plan.newType, plan.addElectric, tc.want)
		}
	}
}

func TestGarminGearReimportCorrectsLegacyTypes(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	// Create a second user to verify user_id isolation during re-import.
	otherUserID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		otherUserID, "garmin-other-"+otherUserID[:8], "garmin-other-"+otherUserID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert other user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, otherUserID)
	})

	seedGear := func(ownerID, name, gearType, garminID string, mods map[string]any) *model.Gear {
		t.Helper()
		g, err := db.CreateGear(ctx, ownerID, &model.GearCreate{
			Name:      name,
			Type:      gearType,
			Modifiers: mods,
		})
		if err != nil {
			t.Fatalf("CreateGear(%s): %v", name, err)
		}
		if err := db.SetGearGarminID(ctx, g.ID, garminID); err != nil {
			t.Fatalf("SetGearGarminID(%s): %v", name, err)
		}
		return g
	}

	// Seed every legacy item with the exact type produced by the pre-fix mapper
	// (plain strings.ToUpper only: space/hyphen names previously landed in "other").
	runShoesUnderscore := seedGear(userID, "Legacy Underscore Run Shoes", legacyMapGearType("RUNNING_SHOES"), "uuid-run-1", nil)
	runShoesSpace := seedGear(userID, "Legacy Space Run Shoes", legacyMapGearType("Running Shoes"), "uuid-run-2", nil)
	trailShoesHyphen := seedGear(userID, "Legacy Hyphen Trail Shoes", legacyMapGearType("trail-running shoes"), "uuid-trail-1", nil)
	roadBike := seedGear(userID, "Legacy Road Bike", legacyMapGearType("ROAD_BIKE"), "uuid-road-1", nil)
	mtbBike := seedGear(userID, "Legacy MTB", legacyMapGearType("MOUNTAIN_BIKE"), "uuid-mtb-1", nil)
	gravelBike := seedGear(userID, "Legacy Gravel Bike", legacyMapGearType("GRAVEL_BIKE"), "uuid-gravel-1", nil)
	skis := seedGear(userID, "Legacy Skis", legacyMapGearType("Skis"), "uuid-skis-1", nil)
	racket := seedGear(userID, "Legacy Racket", legacyMapGearType("Racket"), "uuid-racket-1", nil)
	ebikeUnderscore := seedGear(userID, "Legacy Underscore E-Bike", legacyMapGearType("E_BIKE"), "uuid-ebike-1", map[string]any{"is_indoor": true})
	ebikeHyphen := seedGear(userID, "Legacy Hyphen E-Bike", legacyMapGearType("E-Bike"), "uuid-ebike-2", map[string]any{"is_indoor": true})

	// Items that must NOT be modified on re-import:
	ebikeManualOff := seedGear(userID, "Manual Non-Electric", "bike", "uuid-ebike-manual", map[string]any{"is_electric": false})
	userChangedShoes := seedGear(userID, "User Retyped Shoes", "shoes.cycling", "uuid-user-changed-shoes", nil)
	userChangedBike := seedGear(userID, "User Retyped Bike", "bike.mtb", "uuid-user-changed-bike", nil)
	alreadyCorrect := seedGear(userID, "Already Running Shoes", "shoes.running", "uuid-already-ok", nil)
	plainBike := seedGear(userID, "Plain Bike", "bike", "uuid-plain-bike", nil)
	otherUserSkis := seedGear(otherUserID, "Other User Skis", legacyMapGearType("Skis"), "uuid-skis-1", nil)

	// Sanity-check realistic legacy seeds for space/hyphen names.
	if runShoesSpace.Type != "other" || trailShoesHyphen.Type != "other" || ebikeHyphen.Type != "other" {
		t.Fatalf("unexpected legacy seed types: runShoesSpace=%q trailShoesHyphen=%q ebikeHyphen=%q",
			runShoesSpace.Type, trailShoesHyphen.Type, ebikeHyphen.Type)
	}

	src := writeGarminGearFixture(t, `[{
		"gearDTOS": [
			{"gearPk": 101, "uuid": "uuid-run-1", "customMakeModel": "Legacy Underscore Run Shoes", "gearTypeName": "RUNNING_SHOES", "gearStatusName": "active"},
			{"gearPk": 102, "uuid": "uuid-run-2", "customMakeModel": "Legacy Space Run Shoes", "gearTypeName": "Running Shoes", "gearStatusName": "active"},
			{"gearPk": 103, "uuid": "uuid-trail-1", "customMakeModel": "Legacy Hyphen Trail Shoes", "gearTypeName": "trail-running shoes", "gearStatusName": "active"},
			{"gearPk": 104, "uuid": "uuid-road-1", "customMakeModel": "Legacy Road Bike", "gearTypeName": "ROAD_BIKE", "gearStatusName": "active"},
			{"gearPk": 105, "uuid": "uuid-mtb-1", "customMakeModel": "Legacy MTB", "gearTypeName": "MOUNTAIN_BIKE", "gearStatusName": "active"},
			{"gearPk": 106, "uuid": "uuid-gravel-1", "customMakeModel": "Legacy Gravel Bike", "gearTypeName": "GRAVEL_BIKE", "gearStatusName": "active"},
			{"gearPk": 107, "uuid": "uuid-skis-1", "customMakeModel": "Legacy Skis", "gearTypeName": "Skis", "gearStatusName": "active"},
			{"gearPk": 108, "uuid": "uuid-racket-1", "customMakeModel": "Legacy Racket", "gearTypeName": "Racket", "gearStatusName": "active"},
			{"gearPk": 109, "uuid": "uuid-ebike-1", "customMakeModel": "Legacy Underscore E-Bike", "gearTypeName": "E_BIKE", "gearStatusName": "active"},
			{"gearPk": 110, "uuid": "uuid-ebike-2", "customMakeModel": "Legacy Hyphen E-Bike", "gearTypeName": "E-Bike", "gearStatusName": "active"},
			{"gearPk": 111, "uuid": "uuid-ebike-manual", "customMakeModel": "Manual Non-Electric", "gearTypeName": "E_BIKE", "gearStatusName": "active"},
			{"gearPk": 112, "uuid": "uuid-user-changed-shoes", "customMakeModel": "User Retyped Shoes", "gearTypeName": "RUNNING_SHOES", "gearStatusName": "active"},
			{"gearPk": 113, "uuid": "uuid-user-changed-bike", "customMakeModel": "User Retyped Bike", "gearTypeName": "ROAD_BIKE", "gearStatusName": "active"},
			{"gearPk": 114, "uuid": "uuid-already-ok", "customMakeModel": "Already Running Shoes", "gearTypeName": "RUNNING_SHOES", "gearStatusName": "active"},
			{"gearPk": 115, "uuid": "uuid-plain-bike", "customMakeModel": "Plain Bike", "gearTypeName": "Bike", "gearStatusName": "active"}
		]
	}]`)

	res, err := (&GearImporter{}).Import(ctx, ImportParams{
		DB:     db,
		UserID: userID,
		Source: src,
	})
	if err != nil {
		t.Fatalf("GearImporter.Import re-import: %v", err)
	}
	if res.Imported != 0 || res.Updated != 10 || res.Skipped != 5 || len(res.Errors) != 0 {
		t.Fatalf("re-import result = %+v, want imported=0 updated=10 skipped=5 errors=0", res)
	}

	// Verify import_log reports corrected items distinctly from unchanged duplicates.
	var correctedLogs, plainDupLogs int
	if err := db.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE skip_reason = 'duplicate_corrected'),
			COUNT(*) FILTER (WHERE skip_reason = 'duplicate')
		  FROM import_log
		 WHERE user_id = $1 AND import_type = 'gear'`, userID,
	).Scan(&correctedLogs, &plainDupLogs); err != nil {
		t.Fatalf("query import_log skip_reason counts: %v", err)
	}
	if correctedLogs != 10 || plainDupLogs != 5 {
		t.Errorf("import_log counts: duplicate_corrected=%d duplicate=%d, want 10 and 5", correctedLogs, plainDupLogs)
	}

	mustGet := func(id string) *model.Gear {
		t.Helper()
		g, err := db.GetGear(ctx, id)
		if err != nil || g == nil {
			t.Fatalf("GetGear(%s) = %v, err=%v", id, g, err)
		}
		return g
	}

	if got := mustGet(runShoesUnderscore.ID); got.Type != "shoes.running" || got.Scope != "shoes" {
		t.Errorf("runShoesUnderscore = type %q scope %q, want shoes.running / shoes", got.Type, got.Scope)
	}
	if got := mustGet(runShoesSpace.ID); got.Type != "shoes.running" || got.Scope != "shoes" {
		t.Errorf("runShoesSpace = type %q scope %q, want shoes.running / shoes", got.Type, got.Scope)
	}
	if got := mustGet(trailShoesHyphen.ID); got.Type != "shoes.running.trail" || got.Scope != "shoes" {
		t.Errorf("trailShoesHyphen = type %q scope %q, want shoes.running.trail / shoes", got.Type, got.Scope)
	}
	if got := mustGet(roadBike.ID); got.Type != "bike.road" || got.Scope != "bike" {
		t.Errorf("roadBike = type %q scope %q, want bike.road / bike", got.Type, got.Scope)
	}
	if got := mustGet(mtbBike.ID); got.Type != "bike.mtb" || got.Scope != "bike" {
		t.Errorf("mtbBike = type %q scope %q, want bike.mtb / bike", got.Type, got.Scope)
	}
	if got := mustGet(gravelBike.ID); got.Type != "bike.gravel" || got.Scope != "bike" {
		t.Errorf("gravelBike = type %q scope %q, want bike.gravel / bike", got.Type, got.Scope)
	}
	if got := mustGet(skis.ID); got.Type != "ski" || got.Scope != "winter" {
		t.Errorf("skis = type %q scope %q, want ski / winter", got.Type, got.Scope)
	}
	if got := mustGet(racket.ID); got.Type != "other" || got.Scope != "other" {
		t.Errorf("racket = type %q scope %q, want other / other", got.Type, got.Scope)
	}
	if got := mustGet(ebikeUnderscore.ID); got.Type != "bike" || got.Scope != "bike" || got.Modifiers["is_electric"] != true || got.Modifiers["is_indoor"] != true {
		t.Errorf("ebikeUnderscore = type %q scope %q modifiers %#v, want bike / bike with is_electric=true and is_indoor=true", got.Type, got.Scope, got.Modifiers)
	}
	if got := mustGet(ebikeHyphen.ID); got.Type != "bike" || got.Scope != "bike" || got.Modifiers["is_electric"] != true || got.Modifiers["is_indoor"] != true {
		t.Errorf("ebikeHyphen = type %q scope %q modifiers %#v, want bike / bike with is_electric=true and is_indoor=true", got.Type, got.Scope, got.Modifiers)
	}
	if got := mustGet(ebikeManualOff.ID); got.Type != "bike" || got.Modifiers["is_electric"] != false {
		t.Errorf("ebikeManualOff = type %q modifiers %#v, want bike with is_electric=false preserved", got.Type, got.Modifiers)
	}
	if got := mustGet(userChangedShoes.ID); got.Type != "shoes.cycling" {
		t.Errorf("userChangedShoes = type %q, want shoes.cycling untouched", got.Type)
	}
	if got := mustGet(userChangedBike.ID); got.Type != "bike.mtb" {
		t.Errorf("userChangedBike = type %q, want bike.mtb untouched", got.Type)
	}
	if got := mustGet(alreadyCorrect.ID); got.Type != "shoes.running" {
		t.Errorf("alreadyCorrect = type %q, want shoes.running untouched", got.Type)
	}
	if got := mustGet(plainBike.ID); got.Type != "bike" {
		t.Errorf("plainBike = type %q, want bike untouched", got.Type)
	}
	if got := mustGet(otherUserSkis.ID); got.Type != "skis" || got.Scope != "other" {
		t.Errorf("otherUserSkis = type %q scope %q, want untouched skis / other", got.Type, got.Scope)
	}
}

// The user may choose exactly the type an older import would have written, on
// gear created by this importer as well as on gear it already corrected.
func TestGarminReimportKeepsLaterUserType(t *testing.T) {
	for _, tc := range []struct {
		name, firstType, laterType, imported, chosen string
		legacy                                       bool
	}{
		{"new road bike", "ROAD_BIKE", "ROAD_BIKE", "bike.road", "bike", false},
		{"new running shoes", "RUNNING_SHOES", "RUNNING_SHOES", "shoes.running", "shoes", false},
		{"corrected road bike", "ROAD_BIKE", "ROAD_BIKE", "bike.road", "bike", true},
		{"broad bike later edited", "BIKE", "ROAD_BIKE", "bike", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, user := garminGearTestDB(t)
			ctx := t.Context()
			if tc.legacy {
				item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic item", Type: tc.chosen})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.SetGearGarminID(ctx, item.ID, "item-1"); err != nil {
					t.Fatal(err)
				}
			}
			sourceFor := func(garminType string) ExportSource {
				return writeGarminGearFixture(t, fmt.Sprintf(
					`[{"gearDTOS":[{"gearPk":1,"uuid":"item-1","customMakeModel":"Synthetic item","gearTypeName":%q}]}]`, garminType))
			}
			params := ImportParams{DB: db, UserID: user, Source: sourceFor(tc.firstType)}
			importAndCheck := func(want string) string {
				t.Helper()
				if res, err := (&GearImporter{}).Import(ctx, params); err != nil || len(res.Errors) != 0 {
					t.Fatalf("import = %+v, %v", res, err)
				}
				id, err := db.FindGearIDByGarminID(ctx, user, "item-1")
				if err != nil {
					t.Fatal(err)
				}
				if item, err := db.GetGear(ctx, id); err != nil || item.Type != want {
					t.Fatalf("type = %q, want %q: %v", item.Type, want, err)
				}
				return id
			}
			id := importAndCheck(tc.imported)
			scope := "other"
			if gt, ok := gear.LookupGearType(tc.chosen); ok {
				scope = gt.Scope
			}
			if _, err := db.UpdateGear(ctx, id, &model.GearUpdate{Type: &tc.chosen, Scope: &scope}); err != nil {
				t.Fatal(err)
			}
			params.Source = sourceFor(tc.laterType)
			importAndCheck(tc.chosen)
			importAndCheck(tc.chosen)
		})
	}
}

func TestGearAssignmentIdentityAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	writeGarminFitnessFile(t, dir, "a_gear.json", `[{"gearActivityDTOs":[
		{"activityId":9007199254740993,"gearPk":9007199254740995},
		{"activityId":11,"gearUuid":" inline "},{"activityId":12,"gearPk":42,"gearUUID":"explicit"},
		{"activityId":13,"gearPk":77},{"activityId":14,"gearPk":88}
	]}]`)
	writeGarminFitnessFile(t, dir, "b_gear.json", `[{"gearDTOS":[{"gearPk":9007199254740995,"uuid":" large "},{"gearPk":77,"uuid":"split"}]}]`)
	writeGarminFitnessFile(t, dir, "c_gear.json", `[{"gearDTOS":[{"gearPk":88,"uuid":"minimal","maximumMeters":{},"dateBegin":123}],
	"gearActivityDTOs":[{"activityId":15,"uuid":"inline-only"}]}]`)
	got, complete := loadGearActivityAssignments(NewDirSource(dir), &ImportResult{})
	if !complete {
		t.Error("identity decoding depends on unrelated fields")
	}
	for id, want := range map[int64][]string{9007199254740993: {"large", "pk:9007199254740995"}, 11: {"inline"}, 12: {"explicit", "pk:42"}, 13: {"split", "pk:77"}, 14: {"minimal", "pk:88"}, 15: {"inline-only"}} {
		if len(got[id]) != 1 || !slices.Equal(got[id][0], want) {
			t.Errorf("activity %d: %v, want %v", id, got[id], want)
		}
	}
}

// A null or zero identifier is absent, so the other one still counts.
func TestGearAssignmentEmptyIdentifiers(t *testing.T) {
	src := writeGarminGearFixture(t, `[{"gearActivityDTOs":[
		{"activityId":1,"gearPk":null,"gearUuid":"a"},{"activityId":2,"gearPk":0,"uuid":"b"},
		{"activityId":3,"gearPk":7,"gearUuid":null},{"activityId":4,"gearPk":null,"gearId":8}]},
		{"gearActivityDTOs":{"9":[{"activityId":5,"gearPk":null},{"activityId":6,"gearPk":0}]}}]`)
	got, complete := loadGearActivityAssignments(src, &ImportResult{})
	if !complete || len(got) != 6 {
		t.Errorf("assignments = %v, complete=%v", got, complete)
	}
	for id, want := range map[int64]string{1: "a", 2: "b", 3: "pk:7", 4: "pk:8", 5: "pk:9", 6: "pk:9"} {
		if len(got[id]) != 1 || !slices.Equal(got[id][0], []string{want}) {
			t.Errorf("activity %d: %v, want %s", id, got[id], want)
		}
	}
	if _, complete := loadGearActivityAssignments(writeGarminGearFixture(t, `[{"gearActivityDTOs":[{"activityId":1,"gearPk":null,"gearUuid":null}]}]`), &ImportResult{}); complete {
		t.Error("assignment without any identifier counts as complete")
	}
}

func TestGearAssignmentInvalidIdentities(t *testing.T) {
	src := writeGarminGearFixture(t, `[{"gearDTOS":[{"gearPk":2,"uuid":"a"},{"gearPk":2,"uuid":"b"}],
	"gearActivityDTOs":{"2":[{"activityId":1}],"3":[{"activityId":2,"gearPk":4}],"9223372036854775808":[{"activityId":3}],
	"5":[{"activityId":4.5}],"6":[{"activityId":5,"gearPk":6.2}],"7":[{"activityId":6}],"8":"invalid"}},
	{"gearActivityDTOs":[{"activityId":7,"gearPk":-1},{"activityId":8,"gearPk":0},{"activityId":9,"gearPk":3,"gearId":4}]}]`)
	got, complete := loadGearActivityAssignments(src, &ImportResult{})
	if complete || len(got) != 1 || len(got[6]) != 1 || !slices.Equal(got[6][0], []string{"pk:7"}) {
		t.Errorf("ambiguous or invalid associations: %v, complete=%v", got, complete)
	}
	keys, _ := parseGarminGearActivityTypeDefault(json.RawMessage(`{"gearPk":9007199254740993,"typeKey":"cycling"}`))
	if !slices.Equal(keys, []string{"pk:9007199254740993"}) {
		t.Errorf("default gear keys %v", keys)
	}
}

func TestGearImportReusesPKWhenUUIDAppears(t *testing.T) {
	db, user := garminGearTestDB(t)
	ctx := t.Context()
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	start := time.Date(2031, 1, 1, 1, 0, 0, 0, time.UTC)
	p := ImportParams{DB: db, UserID: user, ImportService: svc}
	var original string
	for i, raw := range []string{
		`[{"gearDTOS":[{"gearPk":41,"gearTypeName":"Bike"}],"gearActivityDTOs":{"41":[{"activityId":51}]}}]`,
		`[{"gearDTOS":[{"gearPk":41,"uuid":" new-id ","gearTypeName":"Bike"}],"gearActivityDTOs":{"41":[{"activityId":51}]}}]`,
	} {
		p.Source = writeGarminGearFixture(t, raw)
		r, err := (&GearImporter{}).Import(ctx, p)
		if err != nil || len(r.Errors) != 0 || r.Imported != 1-i || r.Skipped != i {
			t.Fatalf("pass %d: %+v %v", i, r, err)
		}
		var id string
		var count int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*),min(id::text) FROM gear WHERE user_id=$1`, user).Scan(&count, &id); err != nil || count != 1 || (i == 1 && original != id) {
			t.Fatalf("pass %d count=%d id=%s: %v", i, count, id, err)
		}
		dir := p.Source.BaseDir()
		writeGarminActivitiesZip(t, dir, map[string][]byte{"sample_100_ride.tcx": syntheticTCX("Biking", start)})
		writeGarminFitnessFile(t, dir, "sample_summarizedActivities.json", fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":51,"startTimeGmt":%d}]}]`, start.UnixMilli()))
		result, err := (&ActivitiesImporter{}).Import(ctx, p)
		if err != nil || len(result.Errors) != 0 || result.Imported != 1-i {
			t.Fatalf("activities pass %d: %+v %v", i, result, err)
		}
		activity, err := db.GetActivityIDByGarminID(ctx, user, 51)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.ListActivityGearAssignments(ctx, user, activity)
		if err != nil || len(rows) != 1 || rows[0].GearID != id {
			t.Fatalf("assignments pass %d: %+v %v", i, rows, err)
		}
		original = id
	}
}

func TestGearImportRollsBackIdentityFailure(t *testing.T) {
	db, user := garminGearTestDB(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `ALTER TABLE gear ADD CONSTRAINT test_gear_import_identity CHECK (garmin_gear_id <> 'reject-test-key') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Pool.Exec(ctx, `ALTER TABLE gear DROP CONSTRAINT test_gear_import_identity`); err != nil {
			t.Error(err)
		}
	}()
	p := ImportParams{DB: db, UserID: user, Source: writeGarminGearFixture(t, `[{"gearDTOS":[{"gearPk":42,"uuid":"reject-test-key","gearTypeName":"Bike"}]}]`)}
	r, err := (&GearImporter{}).Import(ctx, p)
	var count int
	if err != nil || db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1`, user).Scan(&count) != nil || count != 0 || len(r.Errors) != 1 || r.Errors[0] != "gear row 1: database error" || r.Imported != 0 {
		t.Fatalf("rows=%d result=%+v err=%v", count, r, err)
	}
}

func TestGearFileDiagnosticsOmitPath(t *testing.T) {
	dir := t.TempDir()
	writeGarminFitnessFile(t, dir, "synthetic-private_gear.json", "[")
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	src := NewDirSource(dir)
	loadGearActivityAssignments(src, &ImportResult{})
	if _, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: src}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "synthetic-private") {
		t.Error("gear diagnostics include an export path")
	}
}

func TestGarminGearTypesAreInTheCatalog(t *testing.T) {
	for name, key := range garminGearTypes {
		if _, ok := gear.LookupGearType(key); !ok {
			t.Errorf("%s maps to %q, which the catalog does not have", name, key)
		}
	}
	for name, want := range map[string]string{"Skis": "ski", "Bike": "bike", "Racket": "other", "": "other"} {
		if key, known := mapGearType(name); key != want || known != (want != "other") {
			t.Errorf("%q = %q, known %v", name, key, known)
		}
	}
}

func TestGarminDay(t *testing.T) {
	for text, want := range map[string]string{"2023-03-01": "2023-03-01", "2023-03-01T00:00:00.0": "2023-03-01", "2023-03-01 00:00:00": "2023-03-01",
		"2023-03-011": "", "2023-02-30": "", "0000-01-01": "", "soon": "", "": ""} {
		if day, ok := garminDay(text); day != want || ok != (want != "") {
			t.Errorf("%q = %q, %v", text, day, ok)
		}
	}
}
