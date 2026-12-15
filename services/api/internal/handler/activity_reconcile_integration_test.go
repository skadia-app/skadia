package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestUpdateActivityEmptyPUTRefreshesSidecarAndFilePath(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	basePath := t.TempDir()
	userID := insertTestUser(t, pool)
	actID := uuid.NewString()
	fileID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
	})

	oldRel := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", "stale_name.fit")
	oldFull := filepath.Join(basePath, oldRel)
	if err := os.MkdirAll(filepath.Dir(oldFull), 0o755); err != nil {
		t.Fatalf("mkdir old: %v", err)
	}
	if err := os.WriteFile(oldFull, []byte("fit-data"), 0o644); err != nil {
		t.Fatalf("write old fit: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, is_electric, is_indoor, is_virtual, is_commute,
			started_at, title, title_is_manual, start_city, distance_m, elapsed_time_s,
			elevation_gain_m, original_file_format, source, file_hash
		)
		VALUES ($1, $2, 'running', false, false, false, false,
		        '2024-06-01 07:30:00+00', 'Morning Loop', true, 'SampleCity', 10000, 3000,
		        140, 'fit', 'upload', $3)
	`, actID, userID, uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_files (
			id, user_id, file_type, file_name, content_type, storage_backend,
			storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
		)
		VALUES ($1, $2, 'activity', 'stale_name.fit', 'application/octet-stream', 'local',
		        $3, 8, $4, 'activity', $5, false, 'active')
	`, fileID, userID, oldRel, uuid.NewString(), actID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, actID); err != nil {
		t.Fatalf("link file_id: %v", err)
	}

	settingsStore := settings.NewStoreForTest(map[string]string{
		"library.user_can_edit_schemas":   "false",
		"library.default_schema.activity": "{year}/{city}_{sport}_{modifiers}",
	})
	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, shadowfs.NewSchemaRenderer(), settingsStore, 0, 0, "", "", "",
	)
	h := &Handler{
		DB:          db,
		ShadowFS:    localFS,
		Settings:    settingsStore,
		BestEfforts: &bestefforts.Service{Store: db},
		Config:      &HandlerConfig{LibraryBasePath: basePath},
	}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/activities/"+actID, bytes.NewReader([]byte(`{}`)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", actID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.UpdateActivity(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("empty PUT status = %d, body = %s", w.Code, w.Body.String())
	}

	var storagePath string
	var hasSidecar bool
	if err := pool.QueryRow(ctx, `SELECT storage_path, has_sidecar FROM user_files WHERE id = $1`, fileID).Scan(&storagePath, &hasSidecar); err != nil {
		t.Fatalf("query user_files: %v", err)
	}
	if storagePath == oldRel {
		t.Fatalf("empty PUT did not refresh file path: still %q", storagePath)
	}
	if !hasSidecar {
		t.Fatalf("empty PUT did not mark has_sidecar=true")
	}

	newFull := filepath.Join(basePath, storagePath)
	if _, err := os.Stat(oldFull); !os.IsNotExist(err) {
		t.Fatalf("old activity file still exists at %q", oldFull)
	}
	if _, err := os.Stat(newFull); err != nil {
		t.Fatalf("refreshed activity file missing at %q: %v", newFull, err)
	}
	metaBytes, err := os.ReadFile(newFull + ".meta")
	if err != nil {
		t.Fatalf("read refreshed .meta sidecar: %v", err)
	}
	meta, err := sidecar.ReadMeta(metaBytes)
	if err != nil {
		t.Fatalf("parse refreshed .meta sidecar: %v", err)
	}
	if meta.SportType != "running" || meta.Title != "Morning Loop" || meta.DistanceM != 10000 {
		t.Fatalf("unexpected .meta content: sport=%q title=%q dist=%v", meta.SportType, meta.Title, meta.DistanceM)
	}
}

func TestUpdateActivitySurfacesPostCommitReconcileErrorWithoutRollback(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)

	h := &Handler{
		DB: db,
		ActivitySync: &activitysync.Reconciler{
			DB: db,
			RefreshFilePath: func(context.Context, string, string) error {
				return errors.New("simulated shadowfs rename failure")
			},
		},
	}

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/activities/"+actID, bytes.NewReader([]byte(`{"title":"Committed Title"}`)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", actID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.UpdateActivity(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PATCH status on post-commit reconcile error = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}

	// Primary mutation remains committed (not rolled back).
	act, err := db.GetActivity(ctx, actID)
	if err != nil || act == nil {
		t.Fatalf("reload activity: %v", err)
	}
	if act.Title == nil || *act.Title != "Committed Title" {
		t.Fatalf("primary update was not preserved: title = %v, want Committed Title", act.Title)
	}
}

func TestAssignActivitiesToTagSurfacesPostCommitReconcileError(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()
	runID := insertHandlerSyncActivity(t, db, userID, "running")
	indoorTagID := mustHandlerSystemTagID(t, db, userID, "Indoor")

	h.ActivitySync = &activitysync.Reconciler{
		DB: db,
		RefreshFilePath: func(context.Context, string, string) error {
			return errors.New("simulated file path failure")
		},
	}

	body, _ := json.Marshal(map[string]any{"activity_ids": []string{runID}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tags/"+indoorTagID+"/assign-activities", bytes.NewReader(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", indoorTagID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.AssignActivitiesToTag(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("AssignActivitiesToTag status on reconcile failure = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}

	var isIndoor bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_indoor FROM activities WHERE id = $1`, runID).Scan(&isIndoor); err != nil {
		t.Fatalf("query is_indoor: %v", err)
	}
	if !isIndoor {
		t.Fatalf("primary tag mutation was not preserved: is_indoor = false, want true")
	}
}
