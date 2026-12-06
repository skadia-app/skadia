package dataimport

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPrepareRowClearsOptionalRefsMissingFromExport(t *testing.T) {
	srcUser := uuid.New().String()
	dstUser := uuid.New().String()
	idMap := NewIDMap(srcUser, dstUser)
	presentDevice := uuid.New().String()
	idMap.Set(presentDevice, uuid.New().String())

	spec := tableSpec{
		Name:     "activities",
		PKField:  "id",
		FKFields: []string{"recording_device_id", "workout_id"},
	}
	row := map[string]any{
		"id":                  uuid.New().String(),
		"user_id":             srcUser,
		"recording_device_id": uuid.New().String(),
		"workout_id":          uuid.New().String(),
	}
	e := &Engine{}
	var cleared []string
	out := e.prepareRow(spec, row, idMap, dstUser, nil, &[]deferredFK{}, &cleared)
	if out["recording_device_id"] != nil || out["workout_id"] != nil {
		t.Fatalf("missing refs not cleared: %v %v", out["recording_device_id"], out["workout_id"])
	}
	sort.Strings(cleared)
	if want := []string{"recording_device_id", "workout_id"}; !slices.Equal(cleared, want) {
		t.Fatalf("cleared columns = %v, want %v", cleared, want)
	}

	row["recording_device_id"] = presentDevice
	cleared = nil
	out = e.prepareRow(spec, row, idMap, dstUser, nil, &[]deferredFK{}, &cleared)
	if out["recording_device_id"] == nil || out["recording_device_id"] == presentDevice {
		t.Fatalf("present ref must be remapped, got %v", out["recording_device_id"])
	}
	if !slices.Equal(cleared, []string{"workout_id"}) {
		t.Fatalf("cleared columns = %v, want [workout_id]", cleared)
	}
}

func TestImportResultFlushClearedRefWarnings(t *testing.T) {
	var r ImportResult
	r.recordClearedRefs("activities", []string{"workout_id", "recording_device_id"})
	r.recordClearedRefs("activities", []string{"recording_device_id"})
	r.recordClearedRefs("activities", nil)
	r.flushClearedRefWarnings()
	if len(r.Warnings) != 2 {
		t.Fatalf("warnings = %q, want one per column", r.Warnings)
	}
	if !strings.Contains(r.Warnings[0], "activities column recording_device_id: 2 rows") ||
		!strings.Contains(r.Warnings[1], "activities column workout_id: 1 rows") {
		t.Fatalf("unexpected warnings: %q", r.Warnings)
	}
	r.flushClearedRefWarnings()
	if len(r.Warnings) != 2 {
		t.Fatalf("second flush must not repeat warnings: %q", r.Warnings)
	}
}

func TestPrepareRowKeepsRequiredRefRemapping(t *testing.T) {
	srcUser := uuid.New().String()
	idMap := NewIDMap(srcUser, uuid.New().String())
	spec := tableSpec{Name: "activity_tags", FKFields: []string{"activity_id"}}
	missing := uuid.New().String()
	out := (&Engine{}).prepareRow(spec, map[string]any{"activity_id": missing}, idMap, "", nil, &[]deferredFK{}, nil)
	if got, _ := out["activity_id"].(string); got == "" || got == missing {
		t.Fatalf("required ref must still be remapped via Get, got %v", out["activity_id"])
	}
}

func TestImportDanglingOptionalReferencesKeepsRows(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	srcUser := uuid.New().String()
	actID := uuid.New().String()
	deviceID := uuid.New().String()
	gearID := uuid.New().String()
	componentID := uuid.New().String()
	now := time.Now().UTC().Format(time.RFC3339)

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		activities: []map[string]any{{
			"id":                  actID,
			"user_id":             srcUser,
			"title":               "Dangling Refs",
			"sport_type":          "cycling",
			"started_at":          now,
			"recording_device_id": uuid.New().String(),
			"workout_id":          uuid.New().String(),
		}, {
			"id":                  uuid.New().String(),
			"user_id":             srcUser,
			"title":               "Linked Device",
			"sport_type":          "cycling",
			"started_at":          now,
			"recording_device_id": deviceID,
			"workout_id":          nil,
		}},
		gear: []map[string]any{{
			"id": gearID, "user_id": srcUser, "name": "Dangling Interval Bike",
			"type": "bike", "status": "active",
		}},
		extraFiles: map[string][]byte{
			"data/devices.json": mustMarshalJSON(t, []map[string]any{{
				"id":              deviceID,
				"user_id":         srcUser,
				"type":            "recorder",
				"manufacturer":    "synthetic",
				"manufacturer_id": 9001,
				"product_name":    "Synthetic Recorder",
				"serial_number":   424242,
			}}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{{
				"id": componentID, "gear_id": gearID, "name": "Chain", "type": "chain",
			}}),
			"data/gear_service_events.json": mustMarshalJSON(t, []map[string]any{{
				"id":           uuid.New().String(),
				"component_id": componentID,
				"interval_id":  uuid.New().String(),
				"performed_at": now,
			}}),
			"data/activity_photos.json": mustMarshalJSON(t, []map[string]any{{
				"id":                 uuid.New().String(),
				"activity_id":        actID,
				"user_id":            srcUser,
				"source_activity_id": uuid.New().String(),
				"s3_bucket":          "b",
				"s3_key":             "k",
				"s3_key_thumb":       "kt",
				"original_filename":  "p.jpg",
				"content_type":       "image/jpeg",
				"file_size_bytes":    1,
			}}),
			"data/activity_developer_apps.json": mustMarshalJSON(t, []map[string]any{{
				"activity_id":    actID,
				"application_id": "AQID",
				"device_id":      uuid.New().String(),
			}}),
		},
	})

	eng := newEngine(pool)
	result, err := eng.RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
	}

	var device, workout *string
	if err := pool.QueryRow(ctx,
		`SELECT recording_device_id::text, workout_id::text FROM activities WHERE user_id = $1 AND title = 'Dangling Refs'`,
		userID).Scan(&device, &workout); err != nil {
		t.Fatalf("activity not imported: %v", err)
	}
	if device != nil || workout != nil {
		t.Errorf("activity refs should be NULL, got device=%v workout=%v", device, workout)
	}

	var photoRows, photoNull int
	if err := pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE p.source_activity_id IS NULL)
		   FROM activity_photos p JOIN activities a ON a.id = p.activity_id WHERE a.user_id = $1`,
		userID).Scan(&photoRows, &photoNull); err != nil {
		t.Fatal(err)
	}
	if photoRows != 1 || photoNull != 1 {
		t.Errorf("photo rows=%d with NULL source=%d, want 1/1", photoRows, photoNull)
	}

	var appRows, appNull int
	if err := pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE d.device_id IS NULL)
		   FROM activity_developer_apps d JOIN activities a ON a.id = d.activity_id WHERE a.user_id = $1`,
		userID).Scan(&appRows, &appNull); err != nil {
		t.Fatal(err)
	}
	if appRows != 1 || appNull != 1 {
		t.Errorf("developer app rows=%d with NULL device=%d, want 1/1", appRows, appNull)
	}

	// An exported target keeps the link, remapped to the newly imported row.
	var linked bool
	if err := pool.QueryRow(ctx,
		`SELECT a.recording_device_id = d.id
		   FROM activities a JOIN devices d ON d.user_id = a.user_id AND d.serial_number = 424242
		  WHERE a.user_id = $1 AND a.title = 'Linked Device'`,
		userID).Scan(&linked); err != nil {
		t.Fatalf("linked activity/device not imported: %v", err)
	}
	if !linked {
		t.Error("activity must reference the imported device")
	}

	var eventRows, eventNull int
	if err := pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE e.interval_id IS NULL)
		   FROM gear_service_events e
		   JOIN gear_components c ON c.id = e.component_id
		   JOIN gear g ON g.id = c.gear_id
		  WHERE g.user_id = $1`,
		userID).Scan(&eventRows, &eventNull); err != nil {
		t.Fatal(err)
	}
	if eventRows != 1 || eventNull != 1 {
		t.Errorf("service event rows=%d with NULL interval=%d, want 1/1", eventRows, eventNull)
	}

	for _, want := range []string{
		"table activities column recording_device_id: 1 rows",
		"table activities column workout_id: 1 rows",
		"table activity_photos column source_activity_id: 1 rows",
		"table activity_developer_apps column device_id: 1 rows",
		"table gear_service_events column interval_id: 1 rows",
	} {
		if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
			t.Errorf("missing warning %q in %q", want, result.Warnings)
		}
	}
}
