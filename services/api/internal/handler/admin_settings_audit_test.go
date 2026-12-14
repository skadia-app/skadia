package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestAdminSettingsAuditCommittedBeforeReturn(t *testing.T) {
	pool := fusionTestPool(t)
	adminID := insertTestUser(t, pool, WithIsAdmin(true))
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	if err := h.DB.UpdateUserHotfolderEnabled(t.Context(), userID, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAX_UPLOAD_SIZE", "")
	t.Setenv("HOTFOLDER_PATH", t.TempDir())
	t.Setenv("HOTFOLDER_MODE", "admin-only")
	h.Settings = settings.NewSettingsStore(h.DB, "", "local")
	previous := h.Settings.Get("limits.max_upload_bytes")
	t.Cleanup(func() {
		var value *string
		if previous.Source == "db" {
			value = &previous.Value
		}
		if _, err := h.Settings.Put(context.Background(), map[string]*string{"limits.max_upload_bytes": value}, ""); err != nil {
			t.Errorf("restore upload limit: %v", err)
		}
	})
	h.WatcherManager = shadowfs.NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, h.Settings)
	defer h.WatcherManager.StopAll()
	h.Mailer = auth.NewMailer(localizedEmailTemplateSettings())
	for _, tc := range []struct {
		event, method, body, details string
		run                          http.HandlerFunc
	}{
		{"admin_settings_update", "PUT", `{"limits.max_upload_bytes":"25600000"}`, `{"changed_keys":"limits.max_upload_bytes","after_limits.max_upload_bytes":"25600000"}`, h.AdminPutSettings},
		{"admin_toggle_hotfolder", "POST", `{"enabled":true}`, `{"target_user_id":"` + userID + `","enabled":"true"}`, h.AdminToggleUserHotfolder},
		{"admin_test_email", "POST", "", `{}`, h.AdminTestEmail},
	} {
		t.Run(tc.event, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h.Mailer.SetDeliverRawForTest(func(_, _, _, _, _ string) error {
				// A disconnect after delivery must not cancel the audit write.
				cancel()
				return nil
			})
			route := chi.NewRouteContext()
			route.URLParams.Add("id", userID)
			ctx = context.WithValue(ctx, chi.RouteCtxKey, route)
			ctx = context.WithValue(ctx, middleware.UserIDKey, adminID)
			req := httptest.NewRequestWithContext(ctx, tc.method, "/api/v1/admin/settings", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			tc.run(w, req)
			cancel()
			if w.Code != http.StatusOK {
				t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
			}
			var n int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM auth_audit_log WHERE user_id = $1 AND event_type = $2 AND COALESCE(details,'{}') @> $3::jsonb`, adminID, tc.event, tc.details).Scan(&n); err != nil || n != 1 {
				t.Fatalf("audit row count %d, want 1: %v", n, err)
			}
		})
	}
}

func TestCompressionOnlySettingsAudit(t *testing.T) {
	store := settings.NewStoreForTest(map[string]string{"timescale.compression": "false"})
	// Compression is handled separately, so the synchronous write has no keys.
	changed, err := store.Put(t.Context(), map[string]*string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	requested := "true"
	keys, meta := settingsAuditChanges(changed, map[string]string{"timescale.compression": "false"}, &requested)
	if len(keys) != 1 || keys[0] != "timescale.compression" || meta["changed_keys"] != "timescale.compression" ||
		meta["before_timescale.compression"] != "false" || meta["after_timescale.compression"] != "true" {
		t.Fatalf("compression-only audit: %v %v", keys, meta)
	}
}

func TestCompressionJobFailureAuditsOnlyCommittedSettings(t *testing.T) {
	pool := fusionTestPool(t)
	adminID := insertTestUser(t, pool, WithIsAdmin(true))
	h := newTestHandler(t, pool)
	t.Setenv("HOTFOLDER_MODE", "disabled")
	t.Setenv("MAX_UPLOAD_SIZE", "")
	h.Settings = settings.NewSettingsStore(h.DB, "", "local")
	previous := h.Settings.Get("limits.max_upload_bytes")
	t.Cleanup(func() {
		var value *string
		if previous.Source == "db" {
			value = &previous.Value
		}
		if _, err := h.Settings.Put(context.Background(), map[string]*string{"limits.max_upload_bytes": value}, ""); err != nil {
			t.Error(err)
		}
	})
	want := strconv.FormatBool(h.Settings.Get("timescale.compression").Value != "true")
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, adminID)
	put := func(ctx context.Context, extra string, wantCode int) {
		t.Helper()
		w := httptest.NewRecorder()
		body := `{"timescale.compression":"` + want + `"` + extra + `}`
		h.AdminPutSettings(w, httptest.NewRequestWithContext(ctx, "PUT", "/api/v1/admin/settings", strings.NewReader(body)))
		if w.Code != wantCode || strings.Contains(w.Body.String(), "timescale.compression") {
			t.Fatalf("status %d body %s", w.Code, w.Body.String())
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	put(cancelled, "", http.StatusInternalServerError)

	otherAdmin := insertTestUser(t, pool, WithIsAdmin(true))
	jobID, created, err := h.DB.InsertCompressionJob(ctx, otherAdmin)
	if err != nil || !created {
		t.Fatalf("start compression for second administrator: created=%v err=%v", created, err)
	}
	defer func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id=$1", jobID); err != nil {
			t.Errorf("clean up compression job: %v", err)
		}
	}()
	put(ctx, "", http.StatusConflict)
	put(ctx, `,"limits.max_upload_bytes":"25600000"`, http.StatusConflict)
	if h.Settings.Get("limits.max_upload_bytes").Value != "25600000" {
		t.Fatal("other setting not committed")
	}
	var total, matched int
	err = pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE details->>'changed_keys'='limits.max_upload_bytes'
	    AND details->>'after_limits.max_upload_bytes'='25600000' AND NOT details ? 'after_timescale.compression')
	    FROM auth_audit_log WHERE user_id=$1 AND event_type='admin_settings_update'`, adminID).Scan(&total, &matched)
	if err != nil || total != 1 || matched != 1 {
		t.Fatalf("audit total=%d matched=%d error=%v", total, matched, err)
	}
}
