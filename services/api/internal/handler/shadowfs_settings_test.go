package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestGetLibraryDirResponseShape(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	// Wire settings — inline SettingsStore with the test pool.
	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Upsert the setting so store.Get returns "true".
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_dir_name", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_dir_name'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/library-dir", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetLibraryDir(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	// Must have new fields.
	if _, ok := body["effective_name"]; !ok {
		t.Error("missing effective_name")
	}
	if _, ok := body["editable"]; !ok {
		t.Error("missing editable")
	}
	if _, ok := body["backend"]; !ok {
		t.Error("missing backend")
	}
	if _, ok := body["admin_managed_reason"]; !ok {
		t.Error("missing admin_managed_reason")
	}

	// canEdit=true, backend=local → editable=true.
	if body["editable"] != true {
		t.Errorf("editable: got %v, want true (canEdit=true, local backend)", body["editable"])
	}
	// backend must be "local" (no Config set).
	if body["backend"] != "local" {
		t.Errorf("backend: got %v, want local", body["backend"])
	}
	// effective_name must equal userID (no library_dir_name set).
	if body["effective_name"] != userID {
		t.Errorf("effective_name: got %v, want %q", body["effective_name"], userID)
	}
	// admin_managed_reason must be null (canEdit=true, backend=local).
	if body["admin_managed_reason"] != nil {
		t.Errorf("admin_managed_reason: got %v, want null", body["admin_managed_reason"])
	}
}

func TestGetLibraryDirLockdownReason(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Set user_can_edit_dir_name = "false".
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_dir_name", "false")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_dir_name'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/library-dir", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetLibraryDir(w, req)

	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if body["editable"] != false {
		t.Errorf("editable: got %v, want false (admin_locked)", body["editable"])
	}
	if body["admin_managed_reason"] != "admin_locked" {
		t.Errorf("admin_managed_reason: got %v, want admin_locked", body["admin_managed_reason"])
	}
}

func TestGetLibraryDirS3BackendReason(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "s3")

	// Even with user_can_edit_dir_name = "true", s3 wins in priority.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_dir_name", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_dir_name'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
		Config:   &HandlerConfig{StorageBackend: "s3"},
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/library-dir", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetLibraryDir(w, req)

	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if body["backend"] != "s3" {
		t.Errorf("backend: got %v, want s3", body["backend"])
	}
	if body["editable"] != false {
		t.Errorf("editable: got %v, want false (s3 backend)", body["editable"])
	}
	if body["admin_managed_reason"] != "s3_backend" {
		t.Errorf("admin_managed_reason: got %v, want s3_backend", body["admin_managed_reason"])
	}
}

func TestGetFileSchemasContextBasic(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Set user_can_edit_schemas = "true".
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_schemas'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/file-schemas-context", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetFileSchemasContext(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	for _, field := range []string{"editable", "backend", "admin_managed_reason"} {
		if _, ok := body[field]; !ok {
			t.Errorf("missing field %q", field)
		}
	}
	// canEdit=true, backend=local → editable=true, reason=null.
	if body["editable"] != true {
		t.Errorf("editable: got %v, want true", body["editable"])
	}
	if body["backend"] != "local" {
		t.Errorf("backend: got %v, want local", body["backend"])
	}
	if body["admin_managed_reason"] != nil {
		t.Errorf("admin_managed_reason: got %v, want null", body["admin_managed_reason"])
	}
}

func TestGetFileSchemasContextS3IsNotEditableEvenWhenUserSchemasEnabled(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	store := settings.NewStoreForTest(map[string]string{
		"library.user_can_edit_schemas": "true",
	})
	h := &Handler{
		DB:       db,
		Settings: store,
		Config:   &HandlerConfig{StorageBackend: "s3"},
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/file-schemas-context", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetFileSchemasContext(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var body struct {
		Editable           bool    `json:"editable"`
		Backend            string  `json:"backend"`
		AdminManagedReason *string `json:"admin_managed_reason"`
	}
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Editable {
		t.Fatalf("editable = true, want false for s3 backend")
	}
	if body.Backend != "s3" {
		t.Fatalf("backend = %q, want s3", body.Backend)
	}
	if body.AdminManagedReason == nil || *body.AdminManagedReason != "s3_backend" {
		t.Fatalf("admin_managed_reason = %v, want s3_backend", body.AdminManagedReason)
	}
}

func TestFileSchemaMutationsRejectS3Backend(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	store := settings.NewStoreForTest(map[string]string{
		"library.user_can_edit_schemas": "true",
	})
	h := &Handler{
		DB:       db,
		Settings: store,
		Config:   &HandlerConfig{StorageBackend: "s3"},
	}
	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)

	tests := []struct {
		name    string
		method  string
		path    string
		body    string
		handler http.HandlerFunc
	}{
		{
			name:    "update schema",
			method:  http.MethodPut,
			path:    "/api/v1/settings/file-schemas/activity",
			body:    `{"schema":"{year}/{filename}"}`,
			handler: h.UpdateFileSchema,
		},
		{
			name:    "rename preview",
			method:  http.MethodPost,
			path:    "/api/v1/settings/file-schemas/activity/rename-preview",
			body:    `{"schema":"{year}/{filename}"}`,
			handler: h.PreviewFileRename,
		},
		{
			name:    "rename execute",
			method:  http.MethodPost,
			path:    "/api/v1/settings/file-schemas/activity/rename-execute",
			body:    `{}`,
			handler: h.ExecuteFileRename,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("type", "activity")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			w := httptest.NewRecorder()
			tt.handler(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "s3_backend") {
				t.Fatalf("response does not mention s3_backend: %s", w.Body.String())
			}
		})
	}
}

func TestUpdateLibraryDirLockdown403(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Set user_can_edit_dir_name = "false" → gate must block.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_dir_name", "false")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_dir_name'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	body := `{"library_dir_name":"my-library"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/library-dir",
		strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.UpdateLibraryDir(w, req)

	if w.Code != 403 {
		t.Errorf("expected 403 (admin_locked), got %d: %s", w.Code, w.Body.String())
	}
}

func TestGetFileSchemasResponseIsArrayWithNewFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	req := httptest.NewRequest("GET", "/api/v1/settings/file-schemas", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.GetFileSchemas(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var body []map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	// Top-level shape must remain an array with 5 entries.
	if len(body) != 5 {
		t.Fatalf("expected 5 entries, got %d", len(body))
	}

	for _, entry := range body {
		for _, field := range []string{"file_type", "schema", "effective_schema", "is_user_override"} {
			if _, ok := entry[field]; !ok {
				t.Errorf("entry %v missing field %q", entry["file_type"], field)
			}
		}
		// With no user override, effective_schema must be non-empty (default).
		if entry["effective_schema"] == "" {
			t.Errorf("entry %v: effective_schema must be non-empty", entry["file_type"])
		}
		// With no user override stored, is_user_override must be false.
		if entry["is_user_override"] != false {
			t.Errorf("entry %v: is_user_override: got %v, want false", entry["file_type"], entry["is_user_override"])
		}
	}
}

func TestUpdateFileSchemaPIIRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Enable user_can_edit_schemas so the gate passes, then hit PII check.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_schemas'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	// "notes" is a PII variable.
	reqBody := `{"schema":"{year}/{notes}"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/file-schemas/activity",
		strings.NewReader(reqBody)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Wire chi router so URLParam works.
	chiCtx := chi.NewRouteContext()
	chiCtx.URLParams.Add("type", "activity")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, chiCtx))

	h.UpdateFileSchema(w, req)

	if w.Code != 400 {
		t.Fatalf("expected 400 (PII), got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "notes") {
		t.Errorf("expected 'notes' in error message, got: %s", w.Body.String())
	}
}

func TestUpdateFileSchemaLockdown(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Set user_can_edit_schemas = "false" → gate must block.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "false")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_schemas'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	reqBody := `{"schema":"{year}/{month}/{title}"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/file-schemas/activity",
		strings.NewReader(reqBody)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	chiCtx := chi.NewRouteContext()
	chiCtx.URLParams.Add("type", "activity")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, chiCtx))

	h.UpdateFileSchema(w, req)

	if w.Code != 403 {
		t.Fatalf("expected 403 (admin_locked), got %d: %s", w.Code, w.Body.String())
	}
}

// TestUpdateShadowFSSettingsCompatLockdown verifies that the legacy
// PUT /settings/shadow-fs endpoint honours the library.user_can_edit_schemas
// admin gate (regression guard — closed 2026-04-24).
func TestUpdateShadowFSSettingsCompatLockdown(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "false")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_schemas'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	reqBody := `{"schema":"{year}/{month}/{title}"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/shadow-fs",
		strings.NewReader(reqBody)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	h.UpdateShadowFSSettingsCompat(w, req)

	if w.Code != 403 {
		t.Fatalf("expected 403 (admin_locked), got %d: %s", w.Code, w.Body.String())
	}
}

// TestUpdateShadowFSSettingsCompatPII verifies that the legacy endpoint
// rejects PII variables in schema templates (regression guard).
func TestUpdateShadowFSSettingsCompatPII(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DB")
	}
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "local")

	// Enable schema edits so the lockdown gate passes — PII gate must still fire.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_schemas'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	// "notes" is a PII variable.
	reqBody := `{"schema":"{year}/{notes}"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/shadow-fs",
		strings.NewReader(reqBody)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	h.UpdateShadowFSSettingsCompat(w, req)

	if w.Code != 400 {
		t.Fatalf("expected 400 (PII), got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "notes") {
		t.Errorf("expected 'notes' in error message, got: %s", w.Body.String())
	}
}

func TestUpdateLibraryDirS3Backend403(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)

	db := &database.DB{Pool: pool}
	store := settings.NewSettingsStore(db, nil, "s3")

	// Even with user_can_edit_dir_name = "true", s3 backend wins.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_dir_name", "true")
	if err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := store.Reload(context.Background()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), //nolint:errcheck
			`DELETE FROM server_settings WHERE key = 'library.user_can_edit_dir_name'`)
	})

	h := &Handler{
		DB:       db,
		Settings: store,
		Config:   &HandlerConfig{StorageBackend: "s3"},
	}

	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	body := `{"library_dir_name":"my-library"}`
	req := httptest.NewRequest("PUT", "/api/v1/settings/library-dir",
		strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.UpdateLibraryDir(w, req)

	if w.Code != 403 {
		t.Errorf("expected 403 (s3_backend), got %d: %s", w.Code, w.Body.String())
	}
}

// A client that goes away while a rename starts must not leave a job on
// 'running': only the background run ends a rename job, and a running one
// blocks every later rename of the user.
func TestExecuteFileRenameLeavesNoRunningJobWhenRequestIsCancelled(t *testing.T) {
	tests := []struct {
		name       string
		cancelAt   string
		wantStatus int
	}{
		// Before the job exists, the request fails and registers nothing.
		{"while the schema is resolved", "SELECT schema_template FROM user_file_schemas", http.StatusInternalServerError},
		// Registering the job does not depend on the request: the rename
		// starts, and its background run ends the job. The hook cancels
		// before the statement is sent; a client that goes away after the
		// row is written and before the answer is read takes the same path.
		{"while the job is registered", "INSERT INTO background_jobs", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pool := hookedTestPool(t, queryHook{text: tt.cancelAt, onStart: cancel})
			userID := insertTestUser(t, pool)
			t.Cleanup(func() { cleanupBgJobs(t, pool, userID) })
			h := &Handler{
				DB: &database.DB{Pool: pool},
				Settings: settings.NewStoreForTest(map[string]string{
					"library.user_can_edit_schemas": "true",
				}),
				Config: &HandlerConfig{StorageBackend: "local", LibraryBasePath: t.TempDir()},
			}

			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("type", "activity")
			ctx := context.WithValue(requestCtx, middleware.UserIDKey, userID)
			ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost,
				"/api/v1/settings/file-schemas/activity/rename-execute", strings.NewReader(`{}`))
			w := httptest.NewRecorder()
			h.ExecuteFileRename(w, req)
			if requestCtx.Err() == nil {
				t.Fatal("the request was not cancelled")
			}
			if tt.wantStatus == http.StatusOK {
				requireRenameStartedAndEnded(t, pool, w)
				return
			}
			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tt.wantStatus, w.Body.String())
			}
			var jobs int
			if err := pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM background_jobs WHERE job_type = 'shadowfs_rename' AND user_id = $1`,
				userID,
			).Scan(&jobs); err != nil {
				t.Fatal(err)
			}
			if jobs != 0 {
				t.Fatalf("the failed request registered %d rename job(s)", jobs)
			}
		})
	}
}

// Two requests at the same moment must not end in an error: the one whose
// insert meets the running job of the other reports the rename in progress.
func TestExecuteFileRenameReportsRenameStartedAtTheSameMoment(t *testing.T) {
	other := fusionTestPool(t)
	var userID string
	var once sync.Once
	// The other request registers its job right before this one does.
	pool := hookedTestPool(t, queryHook{text: "INSERT INTO background_jobs", onStart: func() {
		once.Do(func() {
			if _, err := other.Exec(context.Background(),
				`INSERT INTO background_jobs (id, job_type, user_id, status)
				 VALUES (gen_random_uuid(), 'shadowfs_rename', $1, 'running')`, userID); err != nil {
				t.Errorf("register the competing rename job: %v", err)
			}
		})
	}})
	userID = insertTestUser(t, pool)
	t.Cleanup(func() { cleanupBgJobs(t, other, userID) })
	h := &Handler{
		DB: &database.DB{Pool: pool},
		Settings: settings.NewStoreForTest(map[string]string{
			"library.user_can_edit_schemas": "true",
		}),
		Config: &HandlerConfig{StorageBackend: "local", LibraryBasePath: t.TempDir()},
	}

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("type", "activity")
	ctx := context.WithValue(context.Background(), middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost,
		"/api/v1/settings/file-schemas/activity/rename-execute", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	h.ExecuteFileRename(w, req)
	if raw := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(raw, `"status":"rename_in_progress"`) {
		t.Fatalf("status = %d, body = %s; want 200 rename_in_progress", w.Code, raw)
	}
}

// The run ends its job with its own outcome: a run that is stopped before it
// gets to the files has renamed nothing and must not report the job as
// completed.
func TestRenameRunEndsItsJobWithItsOutcome(t *testing.T) {
	stopped, stop := context.WithCancel(context.Background())
	stop()
	for _, tt := range []struct {
		name       string
		ctx        context.Context
		wantStatus string
		wantError  string
	}{
		{"run to the end", context.Background(), "completed", ""},
		{"stopped before the files", stopped, "failed", tasks.CodeCancelled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := fusionTestPool(t)
			h := newAdminRenameHandler(t, pool)
			userID := insertTestUser(t, pool)
			t.Cleanup(func() { cleanupBgJobs(t, pool, userID) })
			jobID, registered, err := h.registerRenameJob(context.Background(), userID)
			if err != nil || !registered {
				t.Fatalf("register rename job: registered=%v err=%v", registered, err)
			}

			h.executeFileRenameBackground(tt.ctx, userID, "activity", h.Config.LibraryBasePath, jobID, "{year}/{month}", "library")

			var status, errText string
			if err := pool.QueryRow(context.Background(),
				`SELECT status, COALESCE(error, '') FROM background_jobs WHERE id = $1`, jobID,
			).Scan(&status, &errText); err != nil {
				t.Fatal(err)
			}
			if status != tt.wantStatus || errText != tt.wantError {
				t.Fatalf("job ended as %q with error %q, want %q with error %q", status, errText, tt.wantStatus, tt.wantError)
			}
		})
	}
}

// A stop ends the job as failed when it keeps a file from being renamed,
// the last one included; a stop after the last file leaves the run completed.
// The new path counts once it is committed. In every case each file is only at
// the place its record names, and the run gives its lock back.
func TestRenameRunStoppedAtAFile(t *testing.T) {
	for _, tt := range []struct {
		name        string
		statement   string // the stop comes with this statement
		stopAt      int    // of the file with this number
		afterwards  bool   // after that statement instead of before it
		wantStatus  string
		wantError   string
		wantRenamed int
	}{
		{"in the first file", "SET storage_path", 1, false, "failed", tasks.CodeCancelled, 0},
		{"in the last file", "SET storage_path", 2, false, "failed", tasks.CodeCancelled, 1},
		{"before the last file is committed", "SET storage_path", 2, true, "failed", tasks.CodeCancelled, 1},
		{"after the last file", "commit", 2, true, "completed", "", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			// The hook runs on the goroutine of the run, so plain counters do.
			var started, ended int
			pool := hookedTestPool(t, queryHook{
				text: tt.statement,
				onStart: func() {
					if started++; !tt.afterwards && started == tt.stopAt {
						stop()
					}
				},
				onEnd: func() {
					if ended++; tt.afterwards && ended == tt.stopAt {
						stop()
					}
				},
			})
			h := newAdminRenameHandler(t, pool)
			userID := insertTestUser(t, pool)
			t.Cleanup(func() {
				cleanupBgJobs(t, pool, userID)
				if _, err := pool.Exec(context.Background(), `DELETE FROM user_files WHERE user_id = $1`, userID); err != nil {
					t.Logf("cleanup user files: %v", err)
				}
			})

			base := h.Config.LibraryBasePath
			oldDir := filepath.Join("library", shadowfs.DirForType("document"), "old")
			if err := os.MkdirAll(filepath.Join(base, oldDir), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"first.txt", "second.txt"} {
				if err := os.WriteFile(filepath.Join(base, oldDir, name), []byte("text"), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(context.Background(), `
					INSERT INTO user_files
						(id, user_id, file_type, storage_backend, storage_path,
						 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
					VALUES (gen_random_uuid(), $1, 'document', 'local', $2,
						'text/plain', $3, 4, false, false, 'active')
				`, userID, filepath.Join(oldDir, name), name); err != nil {
					t.Fatalf("seed file: %v", err)
				}
			}
			jobID, registered, err := h.registerRenameJob(context.Background(), userID)
			if err != nil || !registered {
				t.Fatalf("register rename job: registered=%v err=%v", registered, err)
			}

			started, ended = 0, 0 // Only the statements of the run count.
			h.executeFileRenameBackground(ctx, userID, "document", base, jobID, "{title}", "library")

			var status, errText string
			if err := pool.QueryRow(context.Background(),
				`SELECT status, COALESCE(error, '') FROM background_jobs WHERE id = $1`, jobID,
			).Scan(&status, &errText); err != nil {
				t.Fatal(err)
			}
			if status != tt.wantStatus || errText != tt.wantError {
				t.Errorf("job ended as %q with error %q, want %q with error %q", status, errText, tt.wantStatus, tt.wantError)
			}
			var renamed, renaming int
			if err := pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FILTER (WHERE storage_path NOT LIKE '%/old/%'),
				        COUNT(*) FILTER (WHERE is_renaming)
				 FROM user_files WHERE user_id = $1`, userID,
			).Scan(&renamed, &renaming); err != nil {
				t.Fatal(err)
			}
			if renamed != tt.wantRenamed || renaming != 0 {
				t.Errorf("%d file(s) renamed, %d left marked as renaming; want %d and 0", renamed, renaming, tt.wantRenamed)
			}
			var recorded, stored []string
			if err := pool.QueryRow(context.Background(),
				`SELECT array_agg(storage_path) FROM user_files WHERE user_id = $1`, userID).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if err := filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					stored = append(stored, strings.TrimPrefix(path, base+string(filepath.Separator)))
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			slices.Sort(recorded)
			slices.Sort(stored)
			if !slices.Equal(recorded, stored) {
				t.Errorf("files at %v, the records name %v", stored, recorded)
			}
			// Asked from another pool: the connections of the run are still open.
			other := &database.DB{Pool: fusionTestPool(t)}
			unlock, free, err := other.TryAcquireSessionAdvisoryLock(context.Background(), renameRunLockKey(userID, "document"), "test")
			if err != nil {
				t.Fatal(err)
			}
			if !free {
				t.Fatal("the stopped run left its lock on a pooled connection")
			}
			unlock()
		})
	}
}

// finishRenameJob ends the job of a run that did not get to its regular end
// as failed, with a text that does not carry the cause: that one belongs
// into the log.
func TestFinishRenameJobEndsAnUnfinishedRunAsFailed(t *testing.T) {
	pool := fusionTestPool(t)
	h := newAdminRenameHandler(t, pool)
	userID := insertTestUser(t, pool)
	t.Cleanup(func() { cleanupBgJobs(t, pool, userID) })
	jobID, registered, err := h.registerRenameJob(context.Background(), userID)
	if err != nil || !registered {
		t.Fatalf("register rename job: registered=%v err=%v", registered, err)
	}

	h.finishRenameJob(context.Background(), jobID, errRenameUnfinished)

	var status, errText string
	if err := pool.QueryRow(context.Background(),
		`SELECT status, COALESCE(error, '') FROM background_jobs WHERE id = $1`, jobID,
	).Scan(&status, &errText); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || errText != errRenameUnfinished.Error() {
		t.Fatalf("job ended as %q with error %q, want failed with %q", status, errText, errRenameUnfinished)
	}
}

func TestRenameSkipsClaimedFiles(t *testing.T) {
	for _, state := range []string{"active", "claimed"} {
		t.Run(state, func(t *testing.T) {
			pool := fusionTestPool(t)
			h := newAdminRenameHandler(t, pool)
			id := insertTestUser(t, pool)
			t.Cleanup(func() {
				cleanupBgJobs(t, pool, id)
				if _, err := pool.Exec(context.Background(), "DELETE FROM user_files WHERE user_id=$1", id); err != nil {
					t.Error(err)
				}
			})
			ctx := context.WithValue(t.Context(), middleware.UserIDKey, id)
			route := chi.NewRouteContext()
			route.URLParams.Add("type", "document")
			ctx = context.WithValue(ctx, chi.RouteCtxKey, route)
			old := filepath.Join(id, shadowfs.DirForType("document"), "old", "note.txt")
			path := filepath.Join(h.Config.LibraryBasePath, old)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("note"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO user_files(user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes)
				VALUES($1,'document','local',$2,'text/plain','note.txt',4)`, id, old); err != nil {
				t.Fatal(err)
			}
			job, ok, err := h.registerRenameJob(ctx, id)
			if err != nil || !ok {
				t.Fatalf("register: %t %v", ok, err)
			}
			want := 1
			if state == "claimed" {
				if _, err := pool.Exec(ctx, "UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
				want = 0
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/settings/file-schemas/document/rename-preview", strings.NewReader(`{"schema":"{title}"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.PreviewFileRename(w, req)
			var preview struct {
				Renames []json.RawMessage `json:"renames"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.Renames == nil || len(preview.Renames) != want {
				t.Errorf("preview: %d %s", w.Code, w.Body)
			}
			h.executeFileRenameBackground(ctx, id, "document", h.Config.LibraryBasePath, job, "{title}", id)
			var current, status string
			if err := pool.QueryRow(ctx, `SELECT storage_path,j.status FROM user_files f JOIN background_jobs j ON j.user_id=f.user_id::text WHERE j.id=$1`, job).Scan(&current, &status); err != nil {
				t.Fatal(err)
			}
			if status != "completed" || (current == old) != (state == "claimed") {
				t.Fatalf("job %s, path %s", status, current)
			}
			if _, err := os.Stat(filepath.Join(h.Config.LibraryBasePath, current)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
