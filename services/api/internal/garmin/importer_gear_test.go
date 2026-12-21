package garmin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importer"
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
	got, complete := loadGearActivityAssignments(NewDirSource(dir))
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
	got, complete := loadGearActivityAssignments(src)
	if !complete || len(got) != 6 {
		t.Errorf("assignments = %v, complete=%v", got, complete)
	}
	for id, want := range map[int64]string{1: "a", 2: "b", 3: "pk:7", 4: "pk:8", 5: "pk:9", 6: "pk:9"} {
		if len(got[id]) != 1 || !slices.Equal(got[id][0], []string{want}) {
			t.Errorf("activity %d: %v, want %s", id, got[id], want)
		}
	}
	if _, complete := loadGearActivityAssignments(writeGarminGearFixture(t, `[{"gearActivityDTOs":[{"activityId":1,"gearPk":null,"gearUuid":null}]}]`)); complete {
		t.Error("assignment without any identifier counts as complete")
	}
}

func TestGearAssignmentInvalidIdentities(t *testing.T) {
	src := writeGarminGearFixture(t, `[{"gearDTOS":[{"gearPk":2,"uuid":"a"},{"gearPk":2,"uuid":"b"}],
	"gearActivityDTOs":{"2":[{"activityId":1}],"3":[{"activityId":2,"gearPk":4}],"9223372036854775808":[{"activityId":3}],
	"5":[{"activityId":4.5}],"6":[{"activityId":5,"gearPk":6.2}],"7":[{"activityId":6}],"8":"invalid"}},
	{"gearActivityDTOs":[{"activityId":7,"gearPk":-1},{"activityId":8,"gearPk":0},{"activityId":9,"gearPk":3,"gearId":4}]}]`)
	got, complete := loadGearActivityAssignments(src)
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
	if err != nil || db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1`, user).Scan(&count) != nil || count != 0 || len(r.Errors) != 1 || r.Imported != 0 {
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
	loadGearActivityAssignments(src)
	if _, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: src}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "synthetic-private") {
		t.Error("gear diagnostics include an export path")
	}
}
