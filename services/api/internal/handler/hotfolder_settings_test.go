package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestHotfolderCompatRejectsSelfEnableBeforePersistence(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	if err := h.DB.UpdateUserHotfolderEnabled(t.Context(), userID, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOTFOLDER_MODE", "admin-only")
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	h.WatcherManager = shadowfs.NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, h.Settings)
	defer h.WatcherManager.StopAll()
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, userID)
	req := httptest.NewRequestWithContext(ctx, "PUT", "/api/v1/settings/shadow-fs", strings.NewReader(`{"hotfolder_enabled":true}`))
	w := httptest.NewRecorder()
	h.UpdateShadowFSSettingsCompat(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("status: %d, want 403", w.Code)
	}
	if enabled, err := h.DB.GetUserHotfolderEnabled(ctx, userID); err != nil || enabled {
		t.Errorf("preference: %v, %v", enabled, err)
	}
}

func TestHotfolderSettingsIsolatePreferencesAndSchema(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	for _, id := range []string{userID, otherID} {
		if err := h.DB.UpdateUserHotfolderEnabled(t.Context(), id, false); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOTFOLDER_MODE", "self-service")
	t.Setenv("LIBRARY_USER_CAN_EDIT_SCHEMAS", "false")
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	h.WatcherManager = shadowfs.NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, h.Settings)
	defer h.WatcherManager.StopAll()
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, userID)
	run := func(method, body string, want int) hotfolderSettings {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1/settings/hotfolder", strings.NewReader(body))
		w := httptest.NewRecorder()
		if method == "GET" {
			h.GetHotfolderSettings(w, req)
		} else {
			h.UpdateHotfolderSettings(w, req)
		}
		if w.Code != want {
			t.Fatalf("%s status %d, want %d, body %s", method, w.Code, want, w.Body.String())
		}
		var state hotfolderSettings
		if want == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(w.Body.String(), `"schema"`) {
				t.Fatal("hotfolder response unexpectedly contains schema")
			}
		}
		return state
	}
	run("PUT", `{}`, http.StatusBadRequest)
	updated := run("PUT", `{"hotfolder_enabled":true,"schema":"ignored"}`, http.StatusOK)
	wantPath, err := h.WatcherManager.UserPath(userID)
	if err != nil || !updated.CanEdit || !updated.HotfolderActive || !updated.HotfolderEnabled || updated.HotfolderPath != wantPath {
		t.Fatalf("updated state: %+v", updated)
	}
	if got := run("GET", "", http.StatusOK); got != updated {
		t.Fatalf("read-back: %+v", got)
	}
	if enabled, err := h.DB.GetUserHotfolderEnabled(t.Context(), otherID); err != nil || enabled {
		t.Fatalf("other account: enabled=%v err=%v", enabled, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_file_schemas WHERE user_id=$1 AND schema_template='ignored'`, userID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("schema writes: %d %v", n, err)
	}
	if err := h.DB.SetUserActive(ctx, userID, false); err != nil {
		t.Fatal(err)
	}
	if err := h.UploadFromFile(ctx, userID, "not-opened.fit"); err == nil || err.Error() != "hotfolder inactive" {
		t.Fatalf("inactive import reached filesystem: %v", err)
	}
	if err := h.DB.SetUserActive(ctx, userID, true); err != nil {
		t.Fatal(err)
	}
	// Simulate an upgrade with a saved self-service preference and a file
	// left while offline. Admin-only controls writes to the same preference.
	h.WatcherManager.StopAll()
	source := filepath.Join(wantPath, "pending.fit")
	if err := os.WriteFile(source, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOTFOLDER_MODE", "admin-only")
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	imported := make(chan string, 1)
	h.WatcherManager = shadowfs.NewWatcherManager(filepath.Dir(wantPath), func(id, path string) error {
		if err := os.Remove(path); err != nil {
			return err
		}
		imported <- id
		return nil
	}, h.Settings)
	defer h.WatcherManager.StopAll()
	worker := &database.DB{}
	worker.Pool, worker.Accounts = strict.Open(t)
	h.WatcherManager.SyncUsers(ctx, worker)
	select {
	case id := <-imported:
		if id != userID || h.WatcherManager.IsWatching(otherID) {
			t.Fatalf("unexpected watcher after upgrade: %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("startup did not process pending file")
	}
	run("PUT", `{"hotfolder_enabled":false}`, http.StatusForbidden)
	run("PUT", `{"hotfolder_enabled":true}`, http.StatusForbidden)
	if got := run("GET", "", http.StatusOK); got.CanEdit || !got.HotfolderEnabled || !got.HotfolderActive {
		t.Fatalf("admin-managed preference changed: %+v", got)
	}
}

func TestHotfolderDisableAcrossInstances(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	t.Setenv("HOTFOLDER_MODE", "")
	t.Setenv("HOTFOLDER_MODE_FILE", "")
	t.Setenv("HOTFOLDER_PATH", t.TempDir())
	t.Setenv("LIBRARY_SETTINGS_TTL_SECONDS", "3600")
	writer := settings.NewSettingsStore(h.DB, nil, "local")
	previous := writer.Get("hotfolder.mode")
	t.Cleanup(func() {
		var value *string
		if previous.Source == "db" {
			value = &previous.Value
		}
		if _, err := writer.Put(context.Background(), map[string]*string{"hotfolder.mode": value}, ""); err != nil {
			t.Errorf("restore mode: %v", err)
		}
	})
	setMode := func(value string) {
		t.Helper()
		if _, err := writer.Put(t.Context(), map[string]*string{"hotfolder.mode": &value}, ""); err != nil {
			t.Fatal(err)
		}
	}
	setMode("self-service")
	h.DB = &database.DB{}
	h.DB.Pool, h.DB.Accounts = strict.Open(t)
	ctx := dbaccount.As(t.Context(), userID)
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	wm := shadowfs.NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, h.Settings)
	defer wm.StopAll()
	h.WatcherManager = wm
	if err := h.writeUserFileSettings(ctx, userID, new(true), ""); err != nil {
		t.Fatal(err)
	}
	upload := shadowfs.GuardHotfolderImports(t.Context(), h.DB, h.UploadFromFile)
	path := t.TempDir()
	if err := upload(userID, path); err == nil || err.Error() != "hotfolder input must be a regular file" {
		t.Fatalf("enabled hotfolder did not reach input validation: %v", err)
	}
	wm.SyncUser(h.DB, userID)
	if !wm.IsWatching(userID) {
		t.Fatal("watcher not active before disable")
	}
	setMode("disabled")
	if h.Settings.Get("hotfolder.mode").Value != "self-service" {
		t.Fatal("test requires a stale settings cache")
	}
	if err := h.writeUserFileSettings(ctx, userID, new(false), ""); err != errHotfolderManaged {
		t.Fatalf("disabled hotfolder accepted preference: %v", err)
	}
	if err := upload(userID, path); err == nil || err.Error() != "hotfolder inactive" {
		t.Fatalf("disabled hotfolder reached filesystem: %v", err)
	}
	if state, err := h.hotfolderSettings(ctx, userID); err != nil || state.CanEdit || state.HotfolderActive {
		t.Fatalf("stale settings: %+v %v", state, err)
	}
	wm.SyncUsers(t.Context(), h.DB)
	if wm.IsWatching(userID) {
		t.Fatal("full sync retained a disabled watcher")
	}
	wm.SyncUser(h.DB, userID)
	if wm.IsWatching(userID) {
		t.Fatal("account sync restarted a disabled watcher")
	}
	t.Setenv("HOTFOLDER_MODE", "admin-only")
	wm.SyncUser(h.DB, userID)
	if !wm.IsWatching(userID) {
		t.Fatal("env override must take precedence")
	}
	t.Setenv("HOTFOLDER_MODE", "")
	wm.SyncUser(h.DB, userID)
	if wm.IsWatching(userID) {
		t.Fatal("account sync retained a disabled watcher")
	}
}
