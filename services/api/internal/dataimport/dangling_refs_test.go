package dataimport

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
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

func TestImportExportedRecordersUseModelNames(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	var existing string
	if err := pool.QueryRow(ctx, `
		INSERT INTO devices (user_id, type, manufacturer_id, product_id, product_name, custom_name)
		VALUES ($1, 'recorder', 255, 65535, 'Example A', 'My device') RETURNING id`, userID).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	source := uuid.NewString()
	var devices, activities []map[string]any
	for i, name := range []string{"Example A", "Example B"} {
		deviceID := uuid.NewString()
		devices = append(devices, map[string]any{
			"id": deviceID, "user_id": source, "type": "recorder", "manufacturer_id": 255,
			"product_id": 65535, "serial_number": 12345, "product_name": name,
		})
		activities = append(activities, map[string]any{
			"id": uuid.NewString(), "user_id": source, "sport_type": "cycling", "title": name,
			"started_at": time.Date(2024, 1, i+1, 0, 0, 0, 0, time.UTC), "recording_device_id": deviceID,
		})
	}
	path := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		activities: activities, extraFiles: map[string][]byte{"data/devices.json": mustMarshalJSON(t, devices)},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, path), TargetUserID: userID})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("import failed: %v, %+v", err, result)
	}
	var matched int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM activities a JOIN devices d ON d.id = a.recording_device_id
		WHERE a.user_id = $1 AND d.user_id = $1 AND d.product_name = a.title AND d.serial_number IS NULL
		  AND (a.title = 'Example B' OR (d.id = $2 AND d.custom_name = 'My device'))`, userID, existing).Scan(&matched); err != nil || matched != 2 {
		t.Fatalf("correct recorder links = %d, want 2: %v", matched, err)
	}
}

func TestImportKeepsConfiguredLegacyRecordersSeparate(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	user := createTestUser(t, pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO devices (user_id, type, manufacturer_id, product_id, product_name)
		VALUES ($1, 'recorder', 255, 65535, 'Example')`, user); err != nil {
		t.Fatal(err)
	}
	source := uuid.NewString()
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	var devices, activities []map[string]any
	for i, id := range ids {
		devices = append(devices, map[string]any{
			"id": id, "user_id": source, "type": "recorder", "manufacturer_id": 255,
			"product_id": 65535, "serial_number": 100 + i, "product_name": "Example", "custom_name": nil,
		})
		activities = append(activities, map[string]any{
			"id": uuid.NewString(), "user_id": source, "sport_type": "cycling", "recording_device_id": id,
			"started_at": time.Date(2024, 1, i+1, 0, 0, 0, 0, time.UTC),
		})
	}
	devices[0]["custom_name"] = "My recorder"
	path := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), activities: activities,
		extraFiles: map[string][]byte{
			"data/devices.json": mustMarshalJSON(t, devices),
			"data/device_value_rules.json": mustMarshalJSON(t, []map[string]any{{
				"user_id": source, "device_id": ids[1], "metric": "distance", "policy": "trust",
			}}),
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{{
				"id": uuid.NewString(), "user_id": source, "name": "Example gear", "conditions": []any{}, "actions": []any{},
				"condition_groups": []any{map[string]any{"logic": "and", "conditions": []map[string]any{{
					"field": "recording_device_id", "op": "in", "value": []string{ids[2]},
				}}}},
			}}),
		},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, path), TargetUserID: user})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("import failed: %v, %+v", err, result)
	}
	var matched int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM devices d
		LEFT JOIN activities a ON a.recording_device_id = d.id AND a.user_id = d.user_id
		LEFT JOIN device_value_rules v ON v.device_id = d.id AND v.user_id = d.user_id
		JOIN automation_rules r ON r.user_id = d.user_id AND r.name = 'Example gear'
		WHERE d.user_id = $1 AND d.product_name = 'Example' AND (
		    (d.serial_number IS NULL AND d.custom_name IS NULL AND a.id IS NULL AND v.metric IS NULL)
		    OR (a.id IS NOT NULL AND (
		        (d.serial_number = 100 AND d.custom_name = 'My recorder')
		     OR (d.serial_number = 101 AND v.metric = 'distance' AND v.policy = 'trust')
		     OR (d.serial_number = 102 AND r.condition_groups #>> '{0,conditions,0,value,0}' = d.id::text)
		    ))
		)`, user).Scan(&matched); err != nil || matched != 4 {
		t.Fatalf("matched %d devices, want untouched target and three separate configured recorders: %v", matched, err)
	}
	// A serial already occupied in the target cannot identify the model either.
	other := createTestUser(t, pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO devices (user_id, type, manufacturer_id, product_id, serial_number, product_name)
		VALUES ($1, 'recorder', 255, 65535, 101, 'Another model')`, other); err != nil {
		t.Fatal(err)
	}
	_, err = newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, path), TargetUserID: other})
	if err == nil || !strings.Contains(err.Error(), "cannot keep configured legacy recorder separate") {
		t.Fatalf("expected a visible conflict on occupied legacy serial, got %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1`, other).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("device import should have rolled back after a serial conflict: %d devices, %v", matched, err)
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
	// This UUID exists in the destination, but belongs to another account
	// and has no corresponding component in the archive.
	otherUser := createTestUser(t, pool)
	var missingParent string
	if err := pool.QueryRow(ctx, `
		WITH other_gear AS (
			INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Other Bike', 'bike', 'bike') RETURNING id
		)
		INSERT INTO gear_components (gear_id, name, type)
		SELECT id, 'Other Drive', 'assembly' FROM other_gear RETURNING id
	`, otherUser).Scan(&missingParent); err != nil {
		t.Fatal(err)
	}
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
				"parent_component_id": missingParent,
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
		`SELECT count(*), count(*) FILTER (WHERE e.interval_id IS NULL AND c.parent_component_id IS NULL)
		   FROM gear_service_events e
		   JOIN gear_components c ON c.id = e.component_id
		   JOIN gear g ON g.id = c.gear_id
		  WHERE g.user_id = $1`,
		userID).Scan(&eventRows, &eventNull); err != nil {
		t.Fatal(err)
	}
	if eventRows != 1 || eventNull != 1 {
		t.Errorf("service event rows=%d with NULL interval and parent=%d, want 1/1", eventRows, eventNull)
	}

	for _, want := range []string{
		"table activities column recording_device_id: 1 rows",
		"table activities column workout_id: 1 rows",
		"table activity_photos column source_activity_id: 1 rows",
		"table activity_developer_apps column device_id: 1 rows",
		"table gear_service_events column interval_id: 1 rows",
		"table gear_components column parent_component_id: 1 rows",
	} {
		if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
			t.Errorf("missing warning %q in %q", want, result.Warnings)
		}
	}
}

// TestImportMergesDevicesIntoExistingDevices imports devices that the target
// account already holds (for example after an earlier upload whose activities
// were deleted). Each exported device must merge into the existing row on the
// key of its unique index, and references must point to that row.
func TestImportMergesDevicesIntoExistingDevices(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	srcUser := uuid.New().String()
	now := time.Now().UTC().Format(time.RFC3339)

	var serialDev, antDev, nameDev string
	if err := pool.QueryRow(ctx,
		`INSERT INTO devices (user_id, type, manufacturer_id, product_name, serial_number)
		 VALUES ($1, 'recorder', 1, 'Synthetic Serial Recorder', 515151) RETURNING id::text`,
		userID).Scan(&serialDev); err != nil {
		t.Fatalf("seed serial device: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO devices (user_id, type, manufacturer_id, product_name, ant_device_number)
		 VALUES ($1, 'sensor', 9001, 'Synthetic ANT Sensor', 4321) RETURNING id::text`,
		userID).Scan(&antDev); err != nil {
		t.Fatalf("seed ant device: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO devices (user_id, type, product_name)
		 VALUES ($1, 'recorder', 'Synthetic Named Recorder') RETURNING id::text`,
		userID).Scan(&nameDev); err != nil {
		t.Fatalf("seed named device: %v", err)
	}

	oldSerial, oldAnt, oldName := uuid.New().String(), uuid.New().String(), uuid.New().String()
	actSerial := uuid.New().String()
	activity := func(id, title, deviceID string) map[string]any {
		return map[string]any{
			"id": id, "user_id": srcUser, "title": title, "sport_type": "cycling",
			"started_at": now, "recording_device_id": deviceID,
		}
	}
	device := func(id, typ string, manufacturerID, serial, ant any, product string) map[string]any {
		return map[string]any{
			"id": id, "user_id": srcUser, "type": typ, "manufacturer_id": manufacturerID,
			"product_name": product, "serial_number": serial, "ant_device_number": ant,
		}
	}

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		activities: []map[string]any{
			activity(actSerial, "Merged Serial", oldSerial),
			activity(uuid.New().String(), "Merged Ant", oldAnt),
			activity(uuid.New().String(), "Merged Name", oldName),
		},
		extraFiles: map[string][]byte{
			"data/devices.json": mustMarshalJSON(t, []map[string]any{
				// 65535 ("invalid") is in the same manufacturer family as 1.
				device(oldSerial, "recorder", 65535, 515151, nil, "Synthetic Serial Recorder"),
				device(oldAnt, "sensor", 9001, nil, 4321, "Synthetic ANT Sensor"),
				device(oldName, "recorder", nil, nil, nil, "Synthetic Named Recorder"),
			}),
			"data/activity_developer_apps.json": mustMarshalJSON(t, []map[string]any{{
				"activity_id":    actSerial,
				"application_id": "AQID",
				"device_id":      oldSerial,
			}}),
		},
	})

	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
	}
	for _, w := range result.Warnings {
		if strings.Contains(w, "reference cleared") {
			t.Errorf("unexpected cleared reference: %s", w)
		}
	}

	var devices int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1`, userID).Scan(&devices); err != nil {
		t.Fatal(err)
	}
	if devices != 3 {
		t.Errorf("devices = %d, want 3 (exported devices merged, none inserted)", devices)
	}

	for title, want := range map[string]string{
		"Merged Serial": serialDev,
		"Merged Ant":    antDev,
		"Merged Name":   nameDev,
	} {
		var got *string
		if err := pool.QueryRow(ctx,
			`SELECT recording_device_id::text FROM activities WHERE user_id = $1 AND title = $2`,
			userID, title).Scan(&got); err != nil {
			t.Fatalf("activity %q not imported: %v", title, err)
		}
		if got == nil || *got != want {
			t.Errorf("activity %q recording_device_id = %v, want %s", title, got, want)
		}
	}

	var appDevice *string
	if err := pool.QueryRow(ctx,
		`SELECT d.device_id::text FROM activity_developer_apps d
		   JOIN activities a ON a.id = d.activity_id
		  WHERE a.user_id = $1 AND a.title = 'Merged Serial'`,
		userID).Scan(&appDevice); err != nil {
		t.Fatalf("developer app row not imported: %v", err)
	}
	if appDevice == nil || *appDevice != serialDev {
		t.Errorf("developer app device_id = %v, want %s", appDevice, serialDev)
	}
}

// TestImportMergedDeviceFillsEmptyFields checks that a merged device takes
// user-facing values from the export only where the existing device has none.
func TestImportMergedDeviceFillsEmptyFields(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	old := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mid := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	late := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var emptyDev, setDev string
	if err := pool.QueryRow(ctx,
		`INSERT INTO devices (user_id, type, manufacturer_id, serial_number, custom_name, device_types, first_seen_at, last_seen_at)
		 VALUES ($1, 'recorder', 1, 616161, '', '{}', $2, $2) RETURNING id::text`,
		userID, mid).Scan(&emptyDev); err != nil {
		t.Fatalf("seed empty device: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO devices (user_id, type, manufacturer_id, serial_number, custom_name, device_types, first_seen_at, last_seen_at)
		 VALUES ($1, 'sensor', 1, 626262, 'Mine', '{power}', $2, $3) RETURNING id::text`,
		userID, old, late).Scan(&setDev); err != nil {
		t.Fatalf("seed named device: %v", err)
	}

	exported := func(typ string, serial int, firstSeen, lastSeen time.Time) map[string]any {
		return map[string]any{
			"id": uuid.New().String(), "user_id": srcUser, "type": typ,
			"manufacturer_id": 1, "serial_number": serial,
			"custom_name": "Exported", "device_types": []string{"heart_rate"},
			"first_seen_at": firstSeen.Format(time.RFC3339),
			"last_seen_at":  lastSeen.Format(time.RFC3339),
		}
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		extraFiles: map[string][]byte{
			"data/devices.json": mustMarshalJSON(t, []map[string]any{
				exported("recorder", 616161, old, late),
				exported("sensor", 626262, mid, mid),
			}),
		},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
	}

	check := func(id, wantName string, wantTypes []string, wantFirst, wantLast time.Time) {
		t.Helper()
		var name string
		var types []string
		var first, last time.Time
		if err := pool.QueryRow(ctx,
			`SELECT custom_name, device_types, first_seen_at, last_seen_at FROM devices WHERE id = $1`,
			id).Scan(&name, &types, &first, &last); err != nil {
			t.Fatal(err)
		}
		if name != wantName || !slices.Equal(types, wantTypes) || !first.Equal(wantFirst) || !last.Equal(wantLast) {
			t.Errorf("device %s = (%q, %v, %s, %s), want (%q, %v, %s, %s)",
				id, name, types, first, last, wantName, wantTypes, wantFirst, wantLast)
		}
	}
	check(emptyDev, "Exported", []string{"heart_rate"}, old, late)
	check(setDev, "Mine", []string{"power"}, old, late)

	var devices int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1`, userID).Scan(&devices); err != nil {
		t.Fatal(err)
	}
	if devices != 2 {
		t.Errorf("devices = %d, want 2", devices)
	}
}

// TestImportMergesWorkoutsBySourceHash imports a renamed workout whose source
// hash the account already holds, and one without hash that matches by name.
func TestImportMergesWorkoutsBySourceHash(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	now := time.Now().UTC().Format(time.RFC3339)

	var hashedWorkout, namedWorkout string
	if err := pool.QueryRow(ctx,
		`INSERT INTO workouts (user_id, name, source_hash) VALUES ($1, 'Original Name', 'synthetic-hash-a') RETURNING id::text`,
		userID).Scan(&hashedWorkout); err != nil {
		t.Fatalf("seed hashed workout: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO workout_steps (workout_id, message_index, step_name) VALUES ($1, 0, 'Warm-up')`,
		hashedWorkout); err != nil {
		t.Fatalf("seed workout step: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO workouts (user_id, name) VALUES ($1, 'Plain Workout') RETURNING id::text`,
		userID).Scan(&namedWorkout); err != nil {
		t.Fatalf("seed named workout: %v", err)
	}

	oldHashed, oldNamed := uuid.New().String(), uuid.New().String()
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		activities: []map[string]any{
			{"id": uuid.New().String(), "user_id": srcUser, "title": "Hashed Workout Ride",
				"sport_type": "cycling", "started_at": now, "workout_id": oldHashed},
			{"id": uuid.New().String(), "user_id": srcUser, "title": "Named Workout Ride",
				"sport_type": "cycling", "started_at": now, "workout_id": oldNamed},
		},
		extraFiles: map[string][]byte{
			"data/workouts.json": mustMarshalJSON(t, []map[string]any{
				{"id": oldHashed, "user_id": srcUser, "name": "Renamed Workout", "source_hash": "synthetic-hash-a"},
				{"id": oldNamed, "user_id": srcUser, "name": "Plain Workout", "source_hash": nil},
			}),
			"data/workout_steps.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.New().String(), "workout_id": oldHashed, "message_index": 0, "step_name": "Warm-up"},
			}),
		},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
	}
	for _, w := range result.Warnings {
		if strings.Contains(w, "reference cleared") {
			t.Errorf("unexpected cleared reference: %s", w)
		}
	}

	var workouts, steps int
	if err := pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM workouts WHERE user_id = $1),
		        (SELECT count(*) FROM workout_steps WHERE workout_id = $2)`,
		userID, hashedWorkout).Scan(&workouts, &steps); err != nil {
		t.Fatal(err)
	}
	if workouts != 2 || steps != 1 {
		t.Errorf("workouts = %d, steps on merged workout = %d, want 2 and 1", workouts, steps)
	}

	// Restored templates without a source hash remain readable through both
	// public projections; absence is represented by the existing empty string.
	reader := &database.DB{Pool: pool}
	listed, err := reader.ListWorkouts(ctx, userID, 20, 0)
	if err != nil || len(listed) != 2 {
		t.Fatalf("list restored workouts: %v (%v)", listed, err)
	}
	foundPlain, foundHashed := false, false
	for _, w := range listed {
		if w.ID == hashedWorkout {
			foundHashed = true
			if w.SourceHash != "synthetic-hash-a" {
				t.Fatalf("restored source hash changed: %q", w.SourceHash)
			}
		}
		if w.ID == namedWorkout {
			foundPlain = true
			if w.SourceHash != "" {
				t.Fatalf("restored source hash = %q", w.SourceHash)
			}
		}
	}
	if !foundPlain || !foundHashed {
		t.Fatal("restored hashed or plain workout missing from list")
	}
	hashed, _, _, err := reader.GetWorkout(ctx, hashedWorkout, userID)
	if err != nil || hashed == nil || hashed.SourceHash != "synthetic-hash-a" {
		t.Fatalf("read restored hashed workout: %+v (%v)", hashed, err)
	}
	plain, plainSteps, plainActivities, err := reader.GetWorkout(ctx, namedWorkout, userID)
	if err != nil || plain == nil || plain.SourceHash != "" || plainSteps == nil || len(plainSteps) != 0 || len(plainActivities) != 1 {
		t.Fatalf("read restored plain workout: %+v, steps=%v, activities=%v (%v)", plain, plainSteps, plainActivities, err)
	}

	for title, want := range map[string]string{
		"Hashed Workout Ride": hashedWorkout,
		"Named Workout Ride":  namedWorkout,
	} {
		var got *string
		if err := pool.QueryRow(ctx,
			`SELECT workout_id::text FROM activities WHERE user_id = $1 AND title = $2`,
			userID, title).Scan(&got); err != nil {
			t.Fatalf("activity %q not imported: %v", title, err)
		}
		if got == nil || *got != want {
			t.Errorf("activity %q workout_id = %v, want %s", title, got, want)
		}
	}
}

func TestPrepareRowDropsChatSessionWriteTrust(t *testing.T) {
	srcUser := uuid.New().String()
	dstUser := uuid.New().String()
	idMap := NewIDMap(srcUser, dstUser)
	seen := "2026-01-02T03:04:05Z"
	row := map[string]any{
		"id":                      uuid.New().String(),
		"user_id":                 srcUser,
		"auto_confirm_identity":   strings.Repeat("a", 64),
		"foreign_content_seen_at": seen,
	}
	out := (&Engine{}).prepareRow(findSpecByName("chat_sessions"), row, idMap, dstUser, nil, &[]deferredFK{}, nil)
	if out["auto_confirm_identity"] != nil {
		t.Fatalf("auto_confirm_identity = %v, want nil after import", out["auto_confirm_identity"])
	}
	if out["foreign_content_seen_at"] != seen {
		t.Fatalf("foreign_content_seen_at = %v, want it kept", out["foreign_content_seen_at"])
	}
	if out["user_id"] != dstUser {
		t.Fatalf("user_id = %v, want importing user", out["user_id"])
	}
}
