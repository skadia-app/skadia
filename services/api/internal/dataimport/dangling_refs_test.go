package dataimport

import (
	"context"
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
		FKFields: []string{"recording_device_id", "workout_id", "file_id"},
	}
	row := map[string]any{
		"id":                  uuid.New().String(),
		"user_id":             srcUser,
		"recording_device_id": uuid.New().String(),
		"workout_id":          uuid.New().String(),
		"file_id":             uuid.New().String(),
	}
	e := &Engine{}
	out := e.prepareRow(spec, row, idMap, dstUser, nil, &[]deferredFK{})
	if out["recording_device_id"] != nil || out["workout_id"] != nil || out["file_id"] != nil {
		t.Fatalf("missing refs not cleared: %v %v %v", out["recording_device_id"], out["workout_id"], out["file_id"])
	}

	row["recording_device_id"] = presentDevice
	out = e.prepareRow(spec, row, idMap, dstUser, nil, &[]deferredFK{})
	if out["recording_device_id"] == nil || out["recording_device_id"] == presentDevice {
		t.Fatalf("present ref must be remapped, got %v", out["recording_device_id"])
	}
}

func TestPrepareRowKeepsRequiredRefRemapping(t *testing.T) {
	srcUser := uuid.New().String()
	idMap := NewIDMap(srcUser, uuid.New().String())
	spec := tableSpec{Name: "activity_tags", FKFields: []string{"activity_id"}}
	missing := uuid.New().String()
	out := (&Engine{}).prepareRow(spec, map[string]any{"activity_id": missing}, idMap, "", nil, &[]deferredFK{})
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
		}},
		extraFiles: map[string][]byte{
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
}
