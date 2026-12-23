package dataimport

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// After the restore of an account an activity refers to the edits that belong
// to it, whatever the exported reference says.
func TestRestoredActivityKeepsItsEdits(t *testing.T) {
	pool := testDB(t)
	userID, sourceUser := createTestUser(t, pool), uuid.NewString()
	var activities, files []map[string]any
	activity := func(title string, reference any) string {
		id := uuid.NewString()
		activities = append(activities, map[string]any{
			"id": id, "user_id": sourceUser, "title": title, "sport_type": "running", "has_edits": true, "sidecar_file_id": reference,
			"started_at": time.Date(2026, 6, 15, 9+len(activities), 0, 0, 0, time.UTC).Format(time.RFC3339),
		})
		return id
	}
	edits := func(id, activityID, name string) {
		files = append(files, map[string]any{
			"id": id, "file_type": "edit", "content_type": "application/json", "file_name": name,
			"size_bytes": 12, "parent_type": "activity", "parent_id": activityID, "has_sidecar": false, "status": "active",
		})
	}
	referenced, unreferenced, missing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	edits(referenced, activity("referenced", referenced), "a.json")
	edits(unreferenced, activity("unreferenced", nil), "b.json")
	edits(missing, activity("file missing", missing), "c.json")
	activity("merged", referenced) // names the edits of its source

	src := openZipSource(t, buildExportZip(t, zipBuildOpts{
		sourceUserID:    sourceUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns:         map[string][]string{"activities": {"id", "user_id", "title", "sport_type", "started_at", "has_edits", "sidecar_file_id"}},
		activities:      activities,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, files),
			"files/edit/a.json":    []byte(`{"edits":[]}`),
			"files/edit/b.json":    []byte(`{"edits":[]}`),
		},
	}))
	dir := t.TempDir()
	store := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	result, err := (&Engine{DB: pool, ShadowFS: store}).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatal(err)
	}
	for title, want := range map[string]bool{"referenced": true, "unreferenced": true, "file missing": false, "merged": false} {
		var linked, own bool
		if err := pool.QueryRow(t.Context(), `SELECT a.sidecar_file_id IS NOT NULL, COALESCE(f.parent_id = a.id, false)
			FROM activities a LEFT JOIN user_files f ON f.id = a.sidecar_file_id WHERE a.user_id = $1 AND a.title = $2`, userID, title).Scan(&linked, &own); err != nil {
			t.Fatal(err)
		}
		if linked != want || own != want {
			t.Errorf("%s: refers to edits: %v, to its own: %v, want %v; warnings: %v", title, linked, own, want, result.Warnings)
		}
	}
}
