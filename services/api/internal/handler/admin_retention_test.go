package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestAdminRetentionAcrossServers(t *testing.T) {
	const key = "library.keep_versions"
	t.Setenv("LIBRARY_KEEP_VERSIONS", "")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{StorageBackend: "local"}
	admin := insertTestUser(t, pool, WithIsAdmin(true))
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, admin)
	writer := settings.NewSettingsStore(h.DB, nil, "local")
	old := writer.Get(key)
	t.Cleanup(func() {
		var restore *string
		if old.Source == "db" {
			restore = &old.Value
		}
		if _, err := writer.Put(context.Background(), map[string]*string{key: restore}, ""); err != nil {
			t.Error(err)
		}
	})
	write := func(v *string) {
		t.Helper()
		if _, err := writer.Put(ctx, map[string]*string{key: v}, admin); err != nil {
			t.Fatal(err)
		}
	}
	write(nil)
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	check := func(want settings.CachedSetting) {
		t.Helper()
		read := func(path string, fn http.HandlerFunc, dst any) {
			t.Helper()
			rr := httptest.NewRecorder()
			fn(rr, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			if rr.Code != http.StatusOK {
				t.Fatalf("%s: %d", path, rr.Code)
			}
			if err := json.Unmarshal(rr.Body.Bytes(), dst); err != nil {
				t.Fatal(err)
			}
		}
		var form struct {
			Library map[string]settings.CachedSetting
		}
		read("/api/v1/admin/settings", h.AdminGetSettings, &form)
		if got := form.Library["keep_versions"]; got != want {
			t.Errorf("settings: got %+v, want %+v", got, want)
		}
		var dashboard struct {
			Value   *int                   `json:"keep_versions"`
			Setting settings.CachedSetting `json:"keep_versions_setting"`
		}
		read("/api/v1/admin/storage", h.StorageDashboard, &dashboard)
		got := ""
		if dashboard.Value != nil {
			got = strconv.Itoa(*dashboard.Value)
		}
		if got != want.Value || dashboard.Setting != want {
			t.Errorf("dashboard: value %q, got %+v, want %+v", got, dashboard.Setting, want)
		}
	}
	for _, v := range []string{"-1", "0", "1"} {
		write(&v)
		check(settings.CachedSetting{Value: v, Source: "db"})
	}
	write(nil)
	check(settings.CachedSetting{Value: "1", Source: "default"})
	if _, err := pool.Exec(ctx, `INSERT INTO server_settings(key,value,encrypted) VALUES($1,'bad',false)`, key); err != nil {
		t.Fatal(err)
	}
	check(settings.CachedSetting{Source: "db", Invalid: true})
	write(new("-1"))
	check(settings.CachedSetting{Value: "-1", Source: "db"})

	t.Setenv("LIBRARY_KEEP_VERSIONS", "0")
	check(settings.CachedSetting{Value: "0", Source: "env", Locked: true, EnvVar: "LIBRARY_KEEP_VERSIONS"})
	path := filepath.Join(t.TempDir(), "retention")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", path)
	file := settings.CachedSetting{Source: "env", Locked: true, EnvVar: "LIBRARY_KEEP_VERSIONS_FILE", Invalid: true}
	check(file)
	for _, body := range []string{`{"library.keep_versions":null}`, `{"library.keep_versions":"1"}`} {
		rr := httptest.NewRecorder()
		h.AdminPutSettings(rr, httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/admin/settings", strings.NewReader(body)))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("write locked setting: %d", rr.Code)
		}
	}
	if err := os.WriteFile(path, []byte("-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file.Invalid = false
	file.Value = "-1"
	check(file)
}
