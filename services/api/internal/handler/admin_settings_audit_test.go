package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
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

// changesCompression reports the statements of a compression run. The tests
// below let them fail before they are sent: a run that a test starts must
// leave the compression of the test database as it was.
func changesCompression(sql string) bool {
	return strings.Contains(sql, "activity_streams")
}

func TestCompressionJobFailureAuditsOnlyCommittedSettings(t *testing.T) {
	pool := fusionTestPool(t)
	adminID := insertTestUser(t, pool, WithIsAdmin(true))
	// The request stays open; the statement that registers the job fails.
	var failInsert atomic.Bool
	h := newTestHandler(t, hookedTestPool(t, queryHook{fail: func(sql string) bool {
		return changesCompression(sql) || failInsert.Load() && strings.Contains(sql, "'compression_toggle'")
	}}))
	t.Setenv("HOTFOLDER_MODE", "disabled")
	t.Setenv("MAX_UPLOAD_SIZE", "")
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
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
	put := func(extra string, wantCode int) string {
		t.Helper()
		w := httptest.NewRecorder()
		body := `{"timescale.compression":"` + want + `"` + extra + `}`
		h.AdminPutSettings(w, httptest.NewRequestWithContext(ctx, "PUT", "/api/v1/admin/settings", strings.NewReader(body)))
		if w.Code != wantCode || strings.Contains(w.Body.String(), "timescale.compression") {
			t.Fatalf("status %d body %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	failInsert.Store(true)
	// Only the answer to a failed registration lists the settings it kept.
	if body := put("", http.StatusInternalServerError); !strings.Contains(body, `"changed":[]`) {
		t.Fatalf("failed registration answered %s", body)
	}
	if body := put(`,"limits.max_upload_bytes":"25600000"`, http.StatusInternalServerError); !strings.Contains(body, `"changed":["limits.max_upload_bytes"]`) {
		t.Fatalf("failed registration answered %s", body)
	}
	failInsert.Store(false)
	var jobs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE user_id=$1`, adminID).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("failed registration left %d jobs: %v", jobs, err)
	}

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
	put("", http.StatusConflict)
	put(`,"limits.max_upload_bytes":"51200000"`, http.StatusConflict)
	if h.Settings.Get("limits.max_upload_bytes").Value != "51200000" {
		t.Fatal("other setting not committed")
	}
	// One entry for each request that kept the other setting, none of them
	// with the compression that did not start.
	var total, failed, running int
	err = pool.QueryRow(ctx, `SELECT count(*),
	    count(*) FILTER (WHERE details->>'after_limits.max_upload_bytes'='25600000'),
	    count(*) FILTER (WHERE details->>'after_limits.max_upload_bytes'='51200000')
	    FROM auth_audit_log WHERE user_id=$1 AND event_type='admin_settings_update'
	    AND details->>'changed_keys'='limits.max_upload_bytes' AND NOT details ? 'after_timescale.compression'`, adminID).Scan(&total, &failed, &running)
	if err != nil || total != 2 || failed != 1 || running != 1 {
		t.Fatalf("audit total=%d after a failed registration=%d with a running job=%d error=%v", total, failed, running, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_audit_log WHERE user_id=$1 AND event_type='admin_settings_update'`, adminID).Scan(&total); err != nil || total != 2 {
		t.Fatalf("audit entries of the administrator = %d, want 2: %v", total, err)
	}
}

// A client that leaves does not take its compression change with it: the job
// is registered, runs and ends.
func TestCompressionJobStartsForAClosedRequest(t *testing.T) {
	pool := fusionTestPool(t)
	adminID := insertTestUser(t, pool, WithIsAdmin(true))
	h := newTestHandler(t, hookedTestPool(t, queryHook{fail: changesCompression}))
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	before := h.Settings.Get("timescale.compression").Value
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id=$1", adminID); err != nil {
			t.Errorf("clean up compression job: %v", err)
		}
	})
	closed, closeRequest := context.WithCancel(context.WithValue(t.Context(), middleware.UserIDKey, adminID))
	closeRequest()
	w := httptest.NewRecorder()
	body := `{"timescale.compression":"` + strconv.FormatBool(before != "true") + `"}`
	h.AdminPutSettings(w, httptest.NewRequestWithContext(closed, "PUT", "/api/v1/admin/settings", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	// The run ends as failed at its first statement on the table.
	var status string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var jobs int
		err := pool.QueryRow(t.Context(), `SELECT count(*), COALESCE(min(status), '') FROM background_jobs
		    WHERE user_id=$1 AND job_type='compression_toggle'`, adminID).Scan(&jobs, &status)
		if err != nil || jobs != 1 {
			t.Fatalf("compression jobs of the administrator = %d, want 1: %v", jobs, err)
		}
		if status != "running" || time.Now().After(deadline) {
			break
		}
	}
	if status != "failed" {
		t.Fatalf("compression job is %q, want it ended as failed", status)
	}
	if err := h.Settings.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := h.Settings.Get("timescale.compression").Value; got != before {
		t.Fatalf("compression setting changed from %q to %q", before, got)
	}
}
