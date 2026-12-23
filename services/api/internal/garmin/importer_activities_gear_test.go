package garmin

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func writeGarminGearFixture(t *testing.T, content string) *DirSource {
	t.Helper()
	dir := t.TempDir()
	rel := filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_gear.json")
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir fixture dir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write gear fixture: %v", err)
	}
	return NewDirSource(dir)
}

func garminGearTestDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "garmin-gear-"+userID[:8], "garmin-gear-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &database.DB{Pool: pool}, userID
}

// TestLoadGearActivityAssignmentsGroupedObject verifies the real Garmin export
// format where gearActivityDTOs is an object keyed by gearPk and entries carry
// no UUID. On the previous array-only decoder this fails with complete=false
// and zero assignments.
func TestLoadGearActivityAssignmentsGroupedObject(t *testing.T) {
	src := writeGarminGearFixture(t, `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "11111111-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Test Road Bike"},
			{"gearPk": 1002, "uuid": "22222222-2222-2222-2222-222222222222", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "Test Shoes"},
			{"gearPk": 1003, "uuid": "", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Test Fallback Bike"}
		],
		"gearActivityDTOs": {
			"1001": [
				{"activityId": 5000001, "gearPk": 1001},
				{"activityId": 5000002}
			],
			"1002": [
				{"activityId": 5000003, "gearPk": 1002}
			],
			"1003": [
				{"activityId": 5000004, "gearPk": 1003}
			]
		}
	}]`)

	assignments, complete := loadGearActivityAssignments(src, &ImportResult{})
	if !complete {
		t.Fatalf("complete = false, want true for well-formed grouped object")
	}

	want := map[int64][][]string{
		5000001: {{"11111111-1111-1111-1111-111111111111", "pk:1001"}},
		5000002: {{"11111111-1111-1111-1111-111111111111", "pk:1001"}},
		5000003: {{"22222222-2222-2222-2222-222222222222", "pk:1002"}},
		5000004: {{"pk:1003"}},
	}
	if len(assignments) != len(want) {
		t.Fatalf("len(assignments) = %d, want %d: %#v", len(assignments), len(want), assignments)
	}
	for activityID, wantGroups := range want {
		gotGroups := assignments[activityID]
		if len(gotGroups) != len(wantGroups) {
			t.Errorf("assignments[%d] = %#v, want %#v", activityID, gotGroups, wantGroups)
			continue
		}
		for i := range wantGroups {
			if !slices.Equal(gotGroups[i], wantGroups[i]) {
				t.Errorf("assignments[%d][%d] = %#v, want %#v", activityID, i, gotGroups[i], wantGroups[i])
			}
		}
	}
}

func TestLoadGearActivityAssignmentsLegacyArray(t *testing.T) {
	src := writeGarminGearFixture(t, `[{
		"gearDTOS": [
			{"gearPk": 2001, "uuid": "33333333-3333-3333-3333-333333333333", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Legacy Bike"},
			{"gearPk": 2002, "uuid": "", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "Legacy Shoes"}
		],
		"gearActivityDTOs": [
			{"activityId": 6000001, "gearPk": 2001},
			{"activityId": 6000002, "gearPk": 2002}
		]
	}]`)

	assignments, complete := loadGearActivityAssignments(src, &ImportResult{})
	if !complete {
		t.Fatalf("complete = false, want true for well-formed legacy array")
	}
	if len(assignments[6000001]) != 1 || !slices.Equal(assignments[6000001][0], []string{"33333333-3333-3333-3333-333333333333", "pk:2001"}) {
		t.Errorf("assignments[6000001] = %#v, want UUID then pk:2001", assignments[6000001])
	}
	if len(assignments[6000002]) != 1 || !slices.Equal(assignments[6000002][0], []string{"pk:2002"}) {
		t.Errorf("assignments[6000002] = %#v, want pk:2002", assignments[6000002])
	}
}

func TestLoadGearActivityAssignmentsMalformedAndEmpty(t *testing.T) {
	t.Run("missing activityId sets complete false", func(t *testing.T) {
		src := writeGarminGearFixture(t, `[{
			"gearDTOS": [{"gearPk": 1001, "uuid": "11111111-1111-1111-1111-111111111111"}],
			"gearActivityDTOs": {
				"1001": [
					{"activityId": 5000001, "gearPk": 1001},
					{"gearPk": 1001}
				]
			}
		}]`)
		assignments, complete := loadGearActivityAssignments(src, &ImportResult{})
		if complete {
			t.Fatal("complete = true, want false when an entry misses activityId")
		}
		if len(assignments[5000001]) != 1 || !slices.Equal(assignments[5000001][0], []string{"11111111-1111-1111-1111-111111111111", "pk:1001"}) {
			t.Errorf("valid sibling assignment = %#v, want preserved", assignments[5000001])
		}
	})

	t.Run("non-numeric key without entry gearPk sets complete false", func(t *testing.T) {
		src := writeGarminGearFixture(t, `[{
			"gearDTOS": [],
			"gearActivityDTOs": {
				"not-a-pk": [{"activityId": 5000002}]
			}
		}]`)
		_, complete := loadGearActivityAssignments(src, &ImportResult{})
		if complete {
			t.Fatal("complete = true, want false when gearPk cannot be determined")
		}
	})

	t.Run("non-array group value sets complete false", func(t *testing.T) {
		src := writeGarminGearFixture(t, `[{
			"gearDTOS": [],
			"gearActivityDTOs": {"1001": "unexpected"}
		}]`)
		_, complete := loadGearActivityAssignments(src, &ImportResult{})
		if complete {
			t.Fatal("complete = true, want false for non-array group value")
		}
	})

	t.Run("scalar gearActivityDTOs sets complete false", func(t *testing.T) {
		src := writeGarminGearFixture(t, `[{
			"gearDTOS": [],
			"gearActivityDTOs": "unexpected"
		}]`)
		_, complete := loadGearActivityAssignments(src, &ImportResult{})
		if complete {
			t.Fatal("complete = true, want false for scalar gearActivityDTOs")
		}
	})

	t.Run("empty object and empty group keep complete true", func(t *testing.T) {
		src := writeGarminGearFixture(t, `[{
			"gearDTOS": [{"gearPk": 1001, "uuid": "11111111-1111-1111-1111-111111111111"}],
			"gearActivityDTOs": {"1001": []}
		}]`)
		assignments, complete := loadGearActivityAssignments(src, &ImportResult{})
		if !complete {
			t.Fatal("complete = false, want true for empty group")
		}
		if len(assignments) != 0 {
			t.Errorf("assignments = %#v, want empty", assignments)
		}
	})
}

func TestResolveGarminActivityGearFromGroupedAssignments(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	importSrc := writeGarminGearFixture(t, `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "aaaa1111-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "UUID Bike"},
			{"gearPk": 1002, "uuid": "", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "PK-Only Shoes"}
		],
		"gearActivityDTOs": {
			"1001": [{"activityId": 5000001, "gearPk": 1001}],
			"1002": [{"activityId": 5000002, "gearPk": 1002}]
		}
	}]`)

	params := ImportParams{
		DB:     db,
		UserID: userID,
		Source: importSrc,
	}
	res, err := (&GearImporter{}).Import(ctx, params)
	if err != nil {
		t.Fatalf("GearImporter.Import: %v", err)
	}
	if res.Imported != 2 || len(res.Errors) != 0 {
		t.Fatalf("GearImporter.Import = %+v, want 2 imported, 0 errors", res)
	}

	// Pre-store gear 1003 under the pk: fallback while the assignment fixture
	// also has a UUID for gear 1003 — verifies UUID-first, then pk: fallback.
	pkFallbackGear, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Legacy PK Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear pk fallback: %v", err)
	}
	if err := db.SetGearGarminID(ctx, pkFallbackGear.ID, "pk:1003"); err != nil {
		t.Fatalf("SetGearGarminID: %v", err)
	}

	uuidGearID, err := db.FindGearIDByGarminID(ctx, userID, "aaaa1111-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatalf("FindGearIDByGarminID uuid: %v", err)
	}
	pkOnlyGearID, err := db.FindGearIDByGarminID(ctx, userID, "pk:1002")
	if err != nil {
		t.Fatalf("FindGearIDByGarminID pk:1002: %v", err)
	}

	assignSrc := writeGarminGearFixture(t, `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "aaaa1111-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "UUID Bike"},
			{"gearPk": 1002, "uuid": "", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "PK-Only Shoes"},
			{"gearPk": 1003, "uuid": "bbbb3333-3333-3333-3333-333333333333", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Legacy PK Bike"}
		],
		"gearActivityDTOs": {
			"1001": [{"activityId": 5000001, "gearPk": 1001}],
			"1002": [{"activityId": 5000002, "gearPk": 1002}],
			"1003": [{"activityId": 5000003, "gearPk": 1003}]
		}
	}]`)

	assignments, complete := loadGearActivityAssignments(assignSrc, &ImportResult{})
	if !complete {
		t.Fatalf("loadGearActivityAssignments complete = false, want true")
	}

	byKey, err := loadGarminActivityGear(ctx, params, assignments)
	if err != nil {
		t.Fatal(err)
	}
	for activityID, want := range map[int64]string{5000001: uuidGearID, 5000002: pkOnlyGearID, 5000003: pkFallbackGear.ID} {
		got := resolveGarminActivityGear(byKey, assignments[activityID])
		if !slices.Equal(got, []string{want}) {
			t.Errorf("activity %d: want gear %s, got %v", activityID, want, got)
		}
	}
}

func TestCompareGarminGearPKKeysIsTransitive(t *testing.T) {
	keys := []string{"9", "10", "1a", "2", "02", "b", "1"}
	// Verify strict weak ordering transitivity over all triples.
	for _, a := range keys {
		for _, b := range keys {
			for _, c := range keys {
				if compareGarminGearPKKeys(a, b) < 0 && compareGarminGearPKKeys(b, c) < 0 {
					if compareGarminGearPKKeys(a, c) >= 0 {
						t.Fatalf("non-transitive order: %q < %q < %q, but compare(%q, %q) = %d",
							a, b, c, a, c, compareGarminGearPKKeys(a, c))
					}
				}
			}
		}
	}
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, compareGarminGearPKKeys)
	want := []string{"1", "02", "2", "9", "10", "1a", "b"}
	if !slices.Equal(sorted, want) {
		t.Fatalf("sorted keys = %#v, want %#v", sorted, want)
	}
}

func TestGarminGearAndAssignmentsReadAllFilesAndTrimUUID(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	dir := t.TempDir()
	fitnessDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(fitnessDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	file1 := `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "  aaaa1111-1111-1111-1111-111111111111  ", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "File 1 Bike"}
		],
		"gearActivityDTOs": {
			"1001": [{"activityId": 5000011, "gearPk": 1001}]
		}
	}]`
	file2 := `[{
		"gearDTOS": [
			{"gearPk": 2002, "uuid": "bbbb2222-2222-2222-2222-222222222222", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "File 2 Shoes"}
		],
		"gearActivityDTOs": {
			"2002": [{"activityId": 5000012, "gearPk": 2002}]
		}
	}]`
	if err := os.WriteFile(filepath.Join(fitnessDir, "part1_gear.json"), []byte(file1), 0o644); err != nil {
		t.Fatalf("write part1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fitnessDir, "part2_gear.json"), []byte(file2), 0o644); err != nil {
		t.Fatalf("write part2: %v", err)
	}

	src := NewDirSource(dir)
	gearImp := &GearImporter{}
	ok, count, err := gearImp.Detect(src)
	if err != nil || !ok || count != 2 {
		t.Fatalf("Detect = (%v, %d, %v), want (true, 2, nil)", ok, count, err)
	}

	params := ImportParams{DB: db, UserID: userID, Source: src}
	res, err := gearImp.Import(ctx, params)
	if err != nil || res.Imported != 2 || len(res.Errors) != 0 {
		t.Fatalf("Import = %+v (err=%v), want 2 imported, 0 errors", res, err)
	}

	bikeID, err := db.FindGearIDByGarminID(ctx, userID, "aaaa1111-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatalf("FindGearIDByGarminID trimmed uuid: %v", err)
	}
	shoesID, err := db.FindGearIDByGarminID(ctx, userID, "bbbb2222-2222-2222-2222-222222222222")
	if err != nil {
		t.Fatalf("FindGearIDByGarminID second file: %v", err)
	}

	assignments, complete := loadGearActivityAssignments(src, &ImportResult{})
	if !complete {
		t.Fatal("complete = false, want true")
	}
	byKey, err := loadGarminActivityGear(ctx, params, assignments)
	if err != nil {
		t.Fatal(err)
	}
	for activityID, want := range map[int64]string{5000011: bikeID, 5000012: shoesID} {
		got := resolveGarminActivityGear(byKey, assignments[activityID])
		if !slices.Equal(got, []string{want}) {
			t.Errorf("activity %d: want gear %s, got %v", activityID, want, got)
		}
	}
}

func syntheticTCX(sport string, start time.Time) []byte {
	t0 := start.UTC().Format(time.RFC3339)
	t1 := start.UTC().Add(time.Minute).Format(time.RFC3339)
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
  <Activities>
    <Activity Sport="%s">
      <Id>%s</Id>
      <Lap StartTime="%s">
        <TotalTimeSeconds>60.0</TotalTimeSeconds>
        <DistanceMeters>150.0</DistanceMeters>
        <Intensity>Active</Intensity>
        <TriggerMethod>Manual</TriggerMethod>
        <Track>
          <Trackpoint>
            <Time>%s</Time>
            <Position><LatitudeDegrees>10.0000</LatitudeDegrees><LongitudeDegrees>20.0000</LongitudeDegrees></Position>
            <DistanceMeters>0.0</DistanceMeters>
          </Trackpoint>
          <Trackpoint>
            <Time>%s</Time>
            <Position><LatitudeDegrees>10.0010</LatitudeDegrees><LongitudeDegrees>20.0010</LongitudeDegrees></Position>
            <DistanceMeters>150.0</DistanceMeters>
          </Trackpoint>
        </Track>
      </Lap>
    </Activity>
  </Activities>
</TrainingCenterDatabase>`, sport, t0, t0, t0, t1))
}

func writeGarminActivitiesZip(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	zipPath := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip")
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		t.Fatalf("mkdir zip dir: %v", err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func writeGarminFitnessFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness", name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir fitness dir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestActivitiesImporterLinksGearAndClearsUnavailableSource(t *testing.T) {
	start := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)

	t.Run("valid assignment survives a malformed sibling", func(t *testing.T) {
		db, userID := garminGearTestDB(t)
		ctx := context.Background()
		svc := importer.NewService(db, nil, nil)
		t.Cleanup(svc.Close)

		dir := t.TempDir()
		writeGarminActivitiesZip(t, dir, map[string][]byte{
			"athlete@example.com_9900001_ride.tcx": syntheticTCX("Biking", start),
		})
		writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(`[{
			"summarizedActivitiesExport": [
				{"activityId": 5000001, "startTimeGmt": %d}
			]
		}]`, start.UnixMilli()))
		writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
			"gearDTOS": [
				{"gearPk": 1001, "uuid": "aaaa1111-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Test Road Bike"}
			],
			"gearActivityDTOs": {
				"1001": [{"activityId": 5000001, "gearPk": 1001}, {"gearPk":1001}]
			}
		}]`)

		params := ImportParams{
			DB:            db,
			UserID:        userID,
			Source:        NewDirSource(dir),
			ImportService: svc,
		}
		if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 1 {
			t.Fatalf("GearImporter.Import = %+v (err=%v), want 1 imported", res, err)
		}
		actRes, err := (&ActivitiesImporter{}).Import(ctx, params)
		if err != nil || actRes.Imported != 1 || len(actRes.Errors) != 0 {
			t.Fatalf("ActivitiesImporter.Import = %+v (err=%v), want 1 imported, 0 errors", actRes, err)
		}

		bikeID, err := db.FindGearIDByGarminID(ctx, userID, "aaaa1111-1111-1111-1111-111111111111")
		if err != nil {
			t.Fatalf("FindGearIDByGarminID: %v", err)
		}
		activityID, err := db.GetActivityIDByGarminID(ctx, userID, 5000001)
		if err != nil {
			t.Fatalf("GetActivityIDByGarminID: %v", err)
		}

		assigned, err := db.ListActivityGearAssignments(ctx, userID, activityID)
		if err != nil {
			t.Fatalf("ListActivityGearAssignments: %v", err)
		}
		if len(assigned) != 1 || assigned[0].GearID != bikeID || assigned[0].RoleKey != "primary" {
			t.Fatalf("assigned = %#v, want single primary bike %s", assigned, bikeID)
		}

		var gearUnavailable bool
		if err := db.Pool.QueryRow(ctx,
			`SELECT 'gear' = ANY(rule_unavailable_sources) FROM activities WHERE id = $1 AND user_id = $2`,
			activityID, userID,
		).Scan(&gearUnavailable); err != nil {
			t.Fatalf("query rule_unavailable_sources: %v", err)
		}
		if gearUnavailable {
			t.Fatal("rule_unavailable_sources contains 'gear', want available")
		}
	})

	t.Run("malformed gear file leaves activity unlinked and marks gear source unavailable", func(t *testing.T) {
		db, userID := garminGearTestDB(t)
		ctx := context.Background()
		svc := importer.NewService(db, nil, nil)
		t.Cleanup(svc.Close)

		dir := t.TempDir()
		writeGarminActivitiesZip(t, dir, map[string][]byte{
			"athlete@example.com_9900002_ride.tcx": syntheticTCX("Biking", start),
		})
		writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(`[{
			"summarizedActivitiesExport": [
				{"activityId": 5000002, "startTimeGmt": %d}
			]
		}]`, start.UnixMilli()))
		writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
			"gearDTOS": [
				{"gearPk": 1001, "uuid": "aaaa1111-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Test Road Bike"}
			],
			"gearActivityDTOs": {
				"1001": [{"gearPk": 1001}]
			}
		}]`)

		params := ImportParams{
			DB:            db,
			UserID:        userID,
			Source:        NewDirSource(dir),
			ImportService: svc,
		}
		if _, err := (&GearImporter{}).Import(ctx, params); err != nil {
			t.Fatalf("GearImporter.Import: %v", err)
		}
		actRes, err := (&ActivitiesImporter{}).Import(ctx, params)
		if err != nil || actRes.Imported != 1 || len(actRes.Errors) != 0 {
			t.Fatalf("ActivitiesImporter.Import = %+v (err=%v), want 1 imported, 0 errors", actRes, err)
		}
		activityID, err := db.GetActivityIDByGarminID(ctx, userID, 5000002)
		if err != nil {
			t.Fatalf("GetActivityIDByGarminID: %v", err)
		}
		assigned, err := db.ListActivityGearAssignments(ctx, userID, activityID)
		if err != nil {
			t.Fatalf("ListActivityGearAssignments: %v", err)
		}
		if len(assigned) != 0 {
			t.Fatalf("assigned = %#v, want none on malformed gear file", assigned)
		}
		var gearUnavailable bool
		if err := db.Pool.QueryRow(ctx,
			`SELECT 'gear' = ANY(rule_unavailable_sources) FROM activities WHERE id = $1 AND user_id = $2`,
			activityID, userID,
		).Scan(&gearUnavailable); err != nil {
			t.Fatalf("query rule_unavailable_sources: %v", err)
		}
		if !gearUnavailable {
			t.Fatal("rule_unavailable_sources missing 'gear', want unavailable on malformed gear file")
		}
	})
}

type gearLookupTrace struct{ queries atomic.Int64 }

func (tr *gearLookupTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "garmin_gear_id") && strings.Contains(d.SQL, "FROM gear") {
		tr.queries.Add(1)
	}
	return ctx
}
func (*gearLookupTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// inBothAccountStates runs an import test for an account before and after its
// switch to the workshop history, where the outcome is the same for recordings
// since the switch. start is a full second to place the recordings at.
func inBothAccountStates(t *testing.T, test func(t *testing.T, db *database.DB, userID string, start time.Time)) {
	for name, switched := range map[string]bool{"before the switch": false, "after the switch": true} {
		t.Run(name, func(t *testing.T) {
			db, userID := garminGearTestDB(t)
			start := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
			if switched {
				if res, err := db.RunWorkshopTakeover(t.Context(), userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
				start = time.Now().UTC().Truncate(time.Second).Add(time.Hour)
			}
			test(t, db, userID, start)
		})
	}
}

func TestActivitiesImporterLinksMultipleGearItemsBySportFit(t *testing.T) {
	inBothAccountStates(t, testLinksMultipleGearItemsBySportFit)
}

func testLinksMultipleGearItemsBySportFit(t *testing.T, db *database.DB, userID string, rideStart time.Time) {
	runStart := rideStart.AddDate(0, 0, 1)
	ctx := context.Background()
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)

	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{
		"athlete@example.com_9910001_ride.tcx": syntheticTCX("Biking", rideStart),
		"athlete@example.com_9910002_run.tcx":  syntheticTCX("Running", runStart),
	})
	writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(`[{
		"summarizedActivitiesExport": [
			{"activityId": 5100001, "startTimeGmt": %d},
			{"activityId": 5100002, "startTimeGmt": %d}
		]
	}]`, rideStart.UnixMilli(), runStart.UnixMilli()))
	// Give shoes a lower gearPk (1001) than the road bike (1002) and generic
	// cycling shoes (1003) so sport fit, not PK order, chooses the primary gear.
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "1111aaaa-1111-1111-1111-111111111111", "gearTypeName": "Running Shoes", "gearStatusName": "active", "customMakeModel": "Test Run Shoes"},
			{"gearPk": 1002, "uuid": "2222bbbb-2222-2222-2222-222222222222", "gearTypeName": "Road Bike", "gearStatusName": "active", "customMakeModel": "Test Road Bike"},
			{"gearPk": 1003, "uuid": "3333cccc-3333-3333-3333-333333333333", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "Test Ride Shoes"}
		],
		"gearActivityDTOs": {
			"1001": [
				{"activityId": 5100001, "gearPk": 1001},
				{"activityId": 5100002, "gearPk": 1001}
			],
			"1002": [
				{"activityId": 5100001, "gearPk": 1002},
				{"activityId": 5100002, "gearPk": 1002}
			],
			"1003": [
				{"activityId": 5100001, "gearPk": 1003}
			]
		}
	}]`)

	params := ImportParams{
		DB:            db,
		UserID:        userID,
		Source:        NewDirSource(dir),
		ImportService: svc,
	}
	if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 3 {
		t.Fatalf("GearImporter.Import = %+v (err=%v), want 3 imported", res, err)
	}
	cfg := db.Pool.Config()
	trace := new(gearLookupTrace)
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	params.DB = &database.DB{Pool: pool}
	actRes, err := (&ActivitiesImporter{}).Import(ctx, params)
	if err != nil || actRes.Imported != 2 || len(actRes.Errors) != 0 {
		t.Fatalf("ActivitiesImporter.Import = %+v (err=%v), want 2 imported, 0 errors", actRes, err)
	}

	if n := trace.queries.Load(); n != 1 {
		t.Errorf("gear identity queries=%d, want one per export", n)
	}
	runShoesID, err := db.FindGearIDByGarminID(ctx, userID, "1111aaaa-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatalf("find run shoes: %v", err)
	}
	bikeID, err := db.FindGearIDByGarminID(ctx, userID, "2222bbbb-2222-2222-2222-222222222222")
	if err != nil {
		t.Fatalf("find bike: %v", err)
	}
	rideShoesID, err := db.FindGearIDByGarminID(ctx, userID, "3333cccc-3333-3333-3333-333333333333")
	if err != nil {
		t.Fatalf("find ride shoes: %v", err)
	}

	// Ride (5100001): bike is primary, both pairs of shoes are worn.
	rideID, err := db.GetActivityIDByGarminID(ctx, userID, 5100001)
	if err != nil {
		t.Fatalf("find ride: %v", err)
	}
	rideAssigned, err := db.ListActivityGearAssignments(ctx, userID, rideID)
	if err != nil {
		t.Fatalf("list ride gear: %v", err)
	}
	rideRoles := map[string]string{}
	for _, a := range rideAssigned {
		rideRoles[a.GearID] = a.RoleKey
	}
	if len(rideAssigned) != 3 ||
		rideRoles[bikeID] != "primary" ||
		rideRoles[runShoesID] != "worn" ||
		rideRoles[rideShoesID] != "worn" {
		t.Fatalf("ride gear roles = %#v (all=%#v), want bike=primary, both shoes=worn", rideRoles, rideAssigned)
	}

	// Run (5100002): running shoes are primary (fit running), bike is additional.
	runID, err := db.GetActivityIDByGarminID(ctx, userID, 5100002)
	if err != nil {
		t.Fatalf("find run: %v", err)
	}
	runAssigned, err := db.ListActivityGearAssignments(ctx, userID, runID)
	if err != nil {
		t.Fatalf("list run gear: %v", err)
	}
	runRoles := map[string]string{}
	for _, a := range runAssigned {
		runRoles[a.GearID] = a.RoleKey
	}
	if len(runAssigned) != 2 ||
		runRoles[runShoesID] != "primary" ||
		runRoles[bikeID] != "additional" {
		t.Fatalf("run gear roles = %#v (all=%#v), want runShoes=primary, bike=additional", runRoles, runAssigned)
	}

	// Verify usage counters were refreshed for every linked gear item.
	for name, tc := range map[string]struct {
		id   string
		want int
	}{
		"runShoes":  {id: runShoesID, want: 2},
		"bike":      {id: bikeID, want: 2},
		"rideShoes": {id: rideShoesID, want: 1},
	} {
		g, err := db.GetGear(ctx, tc.id)
		if err != nil || g == nil {
			t.Fatalf("GetGear(%s): %v", name, err)
		}
		if g.TotalActivities != tc.want {
			t.Errorf("%s TotalActivities = %d, want %d", name, g.TotalActivities, tc.want)
		}
	}
}

// The gear follows the sport the summary names for a recording without one.
func TestActivitiesImporterGearFollowsReportedSport(t *testing.T) {
	inBothAccountStates(t, func(t *testing.T, db *database.DB, userID string, start time.Time) {
		svc := importer.NewService(db, nil, nil)
		t.Cleanup(svc.Close)
		dir := t.TempDir()
		writeGarminActivitiesZip(t, dir, map[string][]byte{"athlete@example.com_9910001.tcx": syntheticTCX("Other", start)})
		writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(
			`[{"summarizedActivitiesExport": [{"activityId": 5100001, "startTimeGmt": %d, "activityType": "running"}]}]`, start.UnixMilli()))
		writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
			"gearDTOS": [
				{"gearPk": 1001, "uuid": "2222bbbb-2222-2222-2222-222222222222", "gearTypeName": "Road Bike", "gearStatusName": "active", "customMakeModel": "Test Road Bike"},
				{"gearPk": 1002, "uuid": "1111aaaa-1111-1111-1111-111111111111", "gearTypeName": "Running Shoes", "gearStatusName": "active", "customMakeModel": "Test Run Shoes"}
			],
			"gearActivityDTOs": {
				"1001": [{"activityId": 5100001, "gearPk": 1001}],
				"1002": [{"activityId": 5100001, "gearPk": 1002}]
			}
		}]`)
		params := ImportParams{DB: db, UserID: userID, Source: NewDirSource(dir), ImportService: svc}
		if res, err := (&GearImporter{}).Import(t.Context(), params); err != nil || res.Imported != 2 {
			t.Fatalf("gear: %+v %v", res, err)
		}
		if res, err := (&ActivitiesImporter{}).Import(t.Context(), params); err != nil || res.Imported != 1 || len(res.Errors) != 0 {
			t.Fatalf("activities: %+v %v", res, err)
		}
		var got string
		if err := db.Pool.QueryRow(t.Context(), `SELECT a.sport_type||': '||string_agg(g.type||'='||s.role_key, ', ' ORDER BY g.type)
			FROM activities a JOIN activity_gear_assignments s ON s.activity_id=a.id JOIN gear g ON g.id=s.gear_id
			WHERE a.user_id=$1 GROUP BY a.id`, userID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "running: bike.road=additional, shoes.running=primary" {
			t.Fatalf("gear of the run: %s", got)
		}
	})
}

func TestActivitiesImporterReimportBackfillsMissingGearOnly(t *testing.T) {
	inBothAccountStates(t, testReimportBackfillsMissingGearOnly)
}

func testReimportBackfillsMissingGearOnly(t *testing.T, db *database.DB, userID string, t1 time.Time) {
	t2, t3 := t1.AddDate(0, 0, 1), t1.AddDate(0, 0, 2)
	ctx := context.Background()
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)

	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{
		"athlete@example.com_9920001_ride1.tcx": syntheticTCX("Biking", t1),
		"athlete@example.com_9920002_ride2.tcx": syntheticTCX("Biking", t2),
		"athlete@example.com_9920003_ride3.tcx": syntheticTCX("Biking", t3),
	})
	writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(`[{
		"summarizedActivitiesExport": [
			{"activityId": 5200001, "startTimeGmt": %d},
			{"activityId": 5200002, "startTimeGmt": %d},
			{"activityId": 5200003, "startTimeGmt": %d}
		]
	}]`, t1.UnixMilli(), t2.UnixMilli(), t3.UnixMilli()))
	// First import uses a malformed gearActivityDTOs file to simulate an
	// earlier import before grouped assignments worked.
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "aaaa9999-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Export Bike"},
			{"gearPk": 1002, "uuid": "bbbb9999-2222-2222-2222-222222222222", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "Export Shoes"}
		],
		"gearActivityDTOs": {
			"1001": [{"gearPk": 1001}]
		}
	}]`)

	params := ImportParams{
		DB:            db,
		UserID:        userID,
		Source:        NewDirSource(dir),
		ImportService: svc,
	}
	if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 2 {
		t.Fatalf("initial GearImporter.Import = %+v (err=%v)", res, err)
	}
	if res, err := (&ActivitiesImporter{}).Import(ctx, params); err != nil || res.Imported != 3 || len(res.Errors) != 0 {
		t.Fatalf("initial ActivitiesImporter.Import = %+v (err=%v)", res, err)
	}

	act1, err := db.GetActivityIDByGarminID(ctx, userID, 5200001)
	if err != nil {
		t.Fatalf("get act1: %v", err)
	}
	act2, err := db.GetActivityIDByGarminID(ctx, userID, 5200002)
	if err != nil {
		t.Fatalf("get act2: %v", err)
	}
	act3, err := db.GetActivityIDByGarminID(ctx, userID, 5200003)
	if err != nil {
		t.Fatalf("get act3: %v", err)
	}

	// Manually assign a different bike to act2 (primary) and a pair of shoes to
	// act3 (worn only, no primary) so both must be left untouched on re-import.
	userBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Manual Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear userBike: %v", err)
	}
	if _, err := db.SetActivityPrimaryGear(ctx, userID, act2, userBike.ID); err != nil {
		t.Fatalf("SetActivityPrimaryGear act2: %v", err)
	}
	userShoes, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Manual Shoes", Type: "shoes"})
	if err != nil {
		t.Fatalf("CreateGear userShoes: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, act3, userShoes.ID, "worn"); err != nil {
		t.Fatalf("AddActivityGearAssignment act3: %v", err)
	}

	// Confirm act1 starts with no gear and a stale 'gear' unavailable marker.
	var act1Unavailable bool
	if err := db.Pool.QueryRow(ctx, `SELECT 'gear'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, act1).Scan(&act1Unavailable); err != nil || !act1Unavailable {
		t.Fatalf("act1 initial gear unavailable = %v (err=%v), want true", act1Unavailable, err)
	}

	// Replace athlete_gear.json with a valid grouped file and re-import.
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
		"gearDTOS": [
			{"gearPk": 1001, "uuid": "aaaa9999-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Export Bike"},
			{"gearPk": 1002, "uuid": "bbbb9999-2222-2222-2222-222222222222", "gearTypeName": "Shoes", "gearStatusName": "active", "customMakeModel": "Export Shoes"}
		],
		"gearActivityDTOs": {
			"1001": [
				{"activityId": 5200001, "gearPk": 1001},
				{"activityId": 5200002, "gearPk": 1001},
				{"activityId": 5200003, "gearPk": 1001}
			],
			"1002": [
				{"activityId": 5200001, "gearPk": 1002}, {"activityId": 5200001, "gearPk": 1002}
			]
		}
	}]`)

	// The stored sport was corrected after the original ride was imported.
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET sport_type='running',sub_type=NULL WHERE id=$1`, act1); err != nil {
		t.Fatal(err)
	}
	reimportRes, err := (&ActivitiesImporter{}).Import(ctx, params)
	if err != nil || reimportRes.Imported != 0 || len(reimportRes.Errors) != 0 {
		t.Fatalf("re-import ActivitiesImporter.Import = %+v (err=%v), want 0 imported, 0 errors", reimportRes, err)
	}

	exportBikeID, err := db.FindGearIDByGarminID(ctx, userID, "aaaa9999-1111-1111-1111-111111111111")
	if err != nil {
		t.Fatalf("find exportBike: %v", err)
	}
	exportShoesID, err := db.FindGearIDByGarminID(ctx, userID, "bbbb9999-2222-2222-2222-222222222222")
	if err != nil {
		t.Fatalf("find exportShoes: %v", err)
	}

	// act1 (no gear before): ranked for the stored run, with shoes primary,
	// stale 'gear' unavailable marker cleared.
	act1Assigned, err := db.ListActivityGearAssignments(ctx, userID, act1)
	if err != nil {
		t.Fatalf("list act1 gear: %v", err)
	}
	act1Roles := map[string]string{}
	for _, a := range act1Assigned {
		act1Roles[a.GearID] = a.RoleKey
	}
	if len(act1Assigned) != 2 || act1Roles[exportBikeID] != "additional" || act1Roles[exportShoesID] != "primary" {
		t.Fatalf("act1 gear = %#v, want exportBike=additional and exportShoes=primary", act1Assigned)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT 'gear'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, act1).Scan(&act1Unavailable); err != nil || act1Unavailable {
		t.Fatalf("act1 gear unavailable after re-import = %v (err=%v), want false", act1Unavailable, err)
	}

	if res, err := (&ActivitiesImporter{}).Import(ctx, params); err != nil || res.Skipped != 3 || len(res.Errors) != 0 {
		t.Fatalf("repeat import: %+v %v", res, err)
	}
	for _, gearID := range []string{exportBikeID, exportShoesID} {
		var ok bool
		err := db.Pool.QueryRow(ctx, `SELECT g.total_activities=1 AND g.total_time_s=a.elapsed_time_s
			AND g.total_moving_time_s=coalesce(a.moving_time_s,0) AND g.total_distance_m=coalesce(a.distance_m,0)
			AND g.total_elevation_gain_m=coalesce(a.elevation_gain_m,0) AND g.total_elevation_loss_m=coalesce(a.elevation_loss_m,0)
			FROM activities a JOIN gear g ON g.user_id=a.user_id WHERE a.id=$1 AND g.id=$2`, act1, gearID).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("repeat usage mismatch: %v", err)
		}
	}

	// act2 (already had userBike): left alone.
	act2Assigned, err := db.ListActivityGearAssignments(ctx, userID, act2)
	if err != nil {
		t.Fatalf("list act2 gear: %v", err)
	}
	if len(act2Assigned) != 1 || act2Assigned[0].GearID != userBike.ID || act2Assigned[0].RoleKey != "primary" {
		t.Fatalf("act2 gear = %#v, want manual bike untouched", act2Assigned)
	}

	// act3 (already had userShoes as worn): left alone.
	act3Assigned, err := db.ListActivityGearAssignments(ctx, userID, act3)
	if err != nil {
		t.Fatalf("list act3 gear: %v", err)
	}
	if len(act3Assigned) != 1 || act3Assigned[0].GearID != userShoes.ID || act3Assigned[0].RoleKey != "worn" {
		t.Fatalf("act3 gear = %#v, want manual shoes untouched", act3Assigned)
	}
}

// Two accounts can hold the same export identifiers, for example after a
// restored backup. Each import resolves only the gear of its own account.
func TestGarminActivityGearStaysWithOwner(t *testing.T) {
	db, user := garminGearTestDB(t)
	_, stranger := garminGearTestDB(t)
	ctx := t.Context()
	want := map[string]string{}
	for _, owner := range []string{user, stranger} {
		id, state, err := db.ImportGarminGear(ctx, owner, []string{"shared-uuid", "pk:1001"}, &model.GearCreate{Name: "Synthetic bike", Type: "bike"}, false, false)
		if err != nil || state != database.GarminGearNew {
			t.Fatalf("import for account: state=%v err=%v", state, err)
		}
		want[owner] = id
	}
	onlyStranger, _, err := db.ImportGarminGear(ctx, stranger, []string{"pk:1002"}, &model.GearCreate{Name: "Synthetic shoes", Type: "shoes"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	assignments := map[int64][][]string{5300001: {{"shared-uuid", "pk:1001"}, {"pk:1002"}}}
	for owner, wantIDs := range map[string][]string{user: {want[user]}, stranger: {want[stranger], onlyStranger}} {
		byKey, err := loadGarminActivityGear(ctx, ImportParams{DB: db, UserID: owner}, assignments)
		if err != nil {
			t.Fatal(err)
		}
		got := resolveGarminActivityGear(byKey, assignments[5300001])
		if !slices.Equal(got, wantIDs) {
			t.Errorf("resolved gear = %v, want %v", got, wantIDs)
		}
	}
}

func TestAssignGarminGear(t *testing.T) {
	ctx := t.Context()
	db, owner := garminGearTestDB(t)
	ids := map[string]string{}
	for _, g := range [][2]string{{"bike", "bike"}, {"spare", "bike"}, {"shoes", "shoes.running"}} {
		id, _, err := db.ImportGarminGear(ctx, owner, []string{g[0]}, &model.GearCreate{Name: g[0], Type: g[1]}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		ids[g[0]] = id
	}
	start := time.Unix(1700000000, 0)
	type list = []string
	for name, tc := range map[string]struct {
		sports      []string
		recording   int64
		sharedStart []int64
		assignments map[int64][][]string // 1 is the recording, 11 and up its legs
		want        [][]string
		candidates  [][]string
		whole       []string
		open        bool
		canAsk      bool
	}{
		"gear of single parts":     {sports: list{"running", "cycling", "running"}, recording: 1, assignments: map[int64][][]string{12: {{"bike"}}, 13: {{"shoes"}}}, want: [][]string{nil, {"bike"}, {"shoes"}}},
		"gear of the recording":    {sports: list{"running", "cycling"}, recording: 1, assignments: map[int64][][]string{1: {{"bike"}, {"shoes"}}}, want: [][]string{{"shoes"}, {"bike"}}},
		"shoes for either run":     {sports: list{"running", "cycling", "running"}, recording: 1, assignments: map[int64][][]string{1: {{"shoes"}}, 12: {{"bike"}}}, want: [][]string{nil, {"bike"}, nil}, candidates: [][]string{{"shoes"}, nil, {"shoes"}}, canAsk: true},
		"shoes for two runs":       {sports: list{"running", "cycling", "running"}, recording: 1, assignments: map[int64][][]string{1: {{"shoes"}, {"bike"}}}, want: [][]string{nil, {"bike"}, nil}, whole: list{"shoes"}},
		"two bikes for one part":   {sports: list{"running", "cycling"}, recording: 1, assignments: map[int64][][]string{12: {{"bike"}, {"spare"}}}, want: [][]string{nil, {"bike", "spare"}}},
		"shoes fit no part":        {sports: list{"swimming", "cycling"}, recording: 1, assignments: map[int64][][]string{1: {{"shoes"}}}, whole: list{"shoes"}},
		"shoes next to a part's":   {sports: list{"swimming", "cycling"}, recording: 1, assignments: map[int64][][]string{1: {{"shoes"}}, 12: {{"bike"}}}, want: [][]string{nil, {"bike"}}, open: true},
		"unknown gear of a part":   {sports: list{"running", "cycling"}, recording: 1, assignments: map[int64][][]string{1: {{"bike"}}, 12: {{"sold"}}}, open: true},
		"single activity":          {sports: list{"cycling"}, recording: 3, assignments: map[int64][][]string{3: {{"shoes"}}}, want: [][]string{{"shoes"}}},
		"single activity, two IDs": {sports: list{"cycling"}, sharedStart: []int64{1, 2}, assignments: map[int64][][]string{1: {{"bike"}}}, candidates: [][]string{{"bike"}}, open: true},
		"two IDs, can ask":         {sports: list{"cycling"}, sharedStart: []int64{1, 2}, assignments: map[int64][][]string{1: {{"bike"}}}, candidates: [][]string{{"bike"}}, canAsk: true},
		"sports not split":         {sports: list{"multisport"}, recording: 3, assignments: map[int64][][]string{3: {{"bike"}}}, open: true},
		"gear the account has not": {sports: list{"cycling"}, recording: 3, assignments: map[int64][][]string{3: {{"sold"}}}, open: true},
		"one item unknown":         {sports: list{"cycling"}, recording: 3, assignments: map[int64][][]string{3: {{"bike"}, {"sold"}}}, want: [][]string{{"bike"}}, open: true},
		"second ID of the gear":    {sports: list{"cycling"}, recording: 3, assignments: map[int64][][]string{3: {{"old", "bike"}, {"bike", "pk:1"}}}, want: [][]string{{"bike"}}},
		"no gear in the export":    {sports: list{"cycling"}, recording: 3},
	} {
		var parts []*model.ActivityData
		var legIDs []int64
		for i, sport := range tc.sports {
			parts = append(parts, &model.ActivityData{SportType: sport, StartedAt: start.Add(time.Duration(i) * time.Minute)})
			legIDs = append(legIDs, int64(11+i))
		}
		byKey, err := loadGarminActivityGear(ctx, ImportParams{DB: db, UserID: owner}, tc.assignments)
		if err != nil {
			t.Fatal(err)
		}
		recorded := &recordedGear{params: ImportParams{DB: db, UserID: owner}, assignments: tc.assignments, byKey: byKey, known: true, canAsk: tc.canAsk,
			sharedStart: map[int64][]int64{start.Unix(): tc.sharedStart}}
		meta := importer.ImportMetadata{GarminActivityID: tc.recording}
		var open bool
		if len(parts) == 1 {
			open = recorded.assignActivity(parts[0], tc.recording)
		} else if open, err = recorded.assignRecording(ctx, &meta, legIDs, parts); err != nil {
			t.Fatal(err)
		}
		if open != tc.open {
			t.Errorf("%s: open = %v", name, open)
		}
		same := func(got []string, wantNames []string) bool {
			var want []string
			for _, g := range wantNames {
				want = append(want, ids[g])
			}
			return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
		}
		if !same(meta.ImportGearIDs, tc.whole) {
			t.Errorf("%s: whole recording %q", name, meta.ImportGearIDs)
		}
		for i, part := range parts {
			var want, candidates []string
			if tc.want != nil {
				want = tc.want[i]
			}
			if tc.candidates != nil {
				candidates = tc.candidates[i]
			}
			if !same(part.ImportGearIDs, want) || !same(part.ImportGearCandidates, candidates) {
				t.Errorf("%s, part %d: assigned %q, candidates %q", name, i+1, part.ImportGearIDs, part.ImportGearCandidates)
			}
		}
	}

	incomplete := &recordedGear{params: ImportParams{DB: db, UserID: owner}}
	part := &model.ActivityData{SportType: "cycling", StartedAt: start}
	if open := incomplete.assignActivity(part, 3); !open || !part.ImportGearUnavailable {
		t.Errorf("incomplete export: open = %v", open)
	}
}

// The day that names an activity in the import notes is that of the activity,
// which can differ from the day in UTC.
func TestGearReviewNamesTheLocalDay(t *testing.T) {
	db, userID := garminGearTestDB(t)
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	start := time.Date(2026, 7, 1, 23, 30, 0, 0, time.UTC)
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"athlete@example.com_9970001.tcx": syntheticTCX("Biking", start)})
	writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(
		`[{"summarizedActivitiesExport":[{"activityId":5600001,"startTimeGmt":%d}]}]`, start.UnixMilli()))
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
  "gearDTOS":[{"gearPk":3001,"uuid":"ef12c001-16a1-4180-b5ef-d9bb4e64c0a1","gearTypeName":"Bike","gearStatusName":"active","customMakeModel":"Test bike"}],
  "gearActivityDTOs":{"3001":[{"activityId":5600001,"gearPk":3001}]}
}]`)
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: userID, Source: NewDirSource(dir), ImportService: svc})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE user_id = $1`, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	day, err := db.ActivityDay(t.Context(), userID, id, start)
	if err != nil {
		t.Fatal(err)
	}
	if day != "2026-07-02" {
		t.Fatalf("the test needs an activity whose day differs from UTC, got %s", day)
	}
	if len(result.Review) != 1 || !slices.Equal(result.Review[0].Names, []string{day}) {
		t.Errorf("review = %+v, want the activity named %s", result.Review, day)
	}
}
