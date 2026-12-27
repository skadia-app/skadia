package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// doAdminGetLibraryDir issues GET /admin/users/{id}/library-dir.
func doAdminGetLibraryDir(t *testing.T, h *Handler, targetID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/"+targetID+"/library-dir", nil)

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", targetID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	h.GetAdminUserLibraryDir(rr, req)
	return rr
}

// doAdminPutLibraryDir issues PUT /admin/users/{id}/library-dir.
func doAdminPutLibraryDir(t *testing.T, h *Handler, targetID string, bodyJSON string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/"+targetID+"/library-dir",
		bytes.NewBufferString(bodyJSON))
	req.Header.Set("Content-Type", "application/json")

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", targetID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	h.UpdateAdminUserLibraryDir(rr, req)
	return rr
}

// TestAdminSetUserLibraryDir: admin sets a label for a user; GET returns it.
func TestAdminSetUserLibraryDir(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	userID := insertTestUser(t, pool)

	// Set library_dir_name via admin endpoint.
	rr := doAdminPutLibraryDir(t, h, userID, `{"library_dir_name":"my-admin-label"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var put map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&put); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if put["status"] != "ok" {
		t.Fatalf("expected status=ok, got %q", put["status"])
	}

	// GET should return the set label.
	rr = doAdminGetLibraryDir(t, h, userID)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var get map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&get); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if get["library_dir_name"] != "my-admin-label" {
		t.Fatalf("expected library_dir_name=my-admin-label, got %v", get["library_dir_name"])
	}
	if get["effective_name"] != "my-admin-label" {
		t.Fatalf("expected effective_name=my-admin-label, got %v", get["effective_name"])
	}
}

// TestAdminSetUserLibraryDirForeignUUID: setting a label equal to another user's UUID
// returns 200 + status "library_dir_name_clashes_with_user_uuid".
func TestAdminSetUserLibraryDirForeignUUID(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)

	// Try to set userB's label to userA's UUID string.
	body, _ := json.Marshal(map[string]string{"library_dir_name": userA})
	rr := doAdminPutLibraryDir(t, h, userB, string(body))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "library_dir_name_clashes_with_user_uuid" {
		t.Fatalf("expected clashes_with_user_uuid, got %q", resp["status"])
	}
}

// TestAdminSetUserLibraryDirDuplicate: setting the same label for two different users
// returns 200 + status "library_dir_name_taken" for the second.
func TestAdminSetUserLibraryDirDuplicate(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)

	// Set label for userA.
	rr := doAdminPutLibraryDir(t, h, userA, `{"library_dir_name":"shared-label"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("first PUT: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// Set same label for userB — should be taken.
	rr = doAdminPutLibraryDir(t, h, userB, `{"library_dir_name":"shared-label"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("second PUT: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "library_dir_name_taken" {
		t.Fatalf("expected library_dir_name_taken, got %q", resp["status"])
	}
}

// TestAdminResetUserLibraryDir: Body {"library_dir_name": null} sets NULL in DB.
func TestAdminResetUserLibraryDir(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	userID := insertTestUser(t, pool)

	// Set a label first.
	rr := doAdminPutLibraryDir(t, h, userID, `{"library_dir_name":"to-be-cleared"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("set PUT: expected 200, got %d", rr.Code)
	}

	// Reset to null.
	rr = doAdminPutLibraryDir(t, h, userID, `{"library_dir_name":null}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("reset PUT: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "ok" {
		t.Fatalf("expected status=ok, got %q", resp["status"])
	}

	// GET should now return null library_dir_name and effective_name = userID.
	rr = doAdminGetLibraryDir(t, h, userID)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET after reset: expected 200, got %d", rr.Code)
	}
	var get map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&get); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if get["library_dir_name"] != nil {
		t.Fatalf("expected library_dir_name=null, got %v", get["library_dir_name"])
	}
	if get["effective_name"] != userID {
		t.Fatalf("expected effective_name=%s, got %v", userID, get["effective_name"])
	}
}

func TestLibraryDirAssignments(t *testing.T) {
	pool := fusionTestPool(t)
	a, b := insertTestUser(t, pool), insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{StorageBackend: "local", LibraryBasePath: t.TempDir(), LibraryDirs: []string{"transfer/out", "uploads/in", "cells", "overview", ".probe/"}}
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	if _, err := pool.Exec(t.Context(), `INSERT INTO server_settings(key,value,encrypted,updated_at) VALUES ('library.user_can_edit_dir_name','true',false,now()) ON CONFLICT(key) DO UPDATE SET value='true'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key='library.user_can_edit_dir_name'`)
	})
	if err := h.Settings.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	name := "Café_%" + a
	other := "CAFE\u0301_%" + a
	if _, err := pool.Exec(t.Context(), `INSERT INTO user_files(user_id,storage_path,storage_backend,file_type,file_name,content_type,size_bytes,status) VALUES ($1,$2,'local','activity','ride.fit','application/octet-stream',1,'archived')`, a, filepath.Join(h.Config.LibraryBasePath, name, "ride.fit")); err != nil {
		t.Fatal(err)
	}
	check := func(id, name, want string, admin bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"library_dir_name": name})
		var w *httptest.ResponseRecorder
		if admin {
			w = doAdminPutLibraryDir(t, h, id, string(body))
		} else {
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), middleware.UserIDKey, id), http.MethodPut, "/api/v1/settings/library-dir", bytes.NewReader(body))
			w = httptest.NewRecorder()
			h.UpdateLibraryDir(w, req)
		}
		var reply map[string]string
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply["status"] != want {
			t.Fatalf("admin=%v name=%q: %d %s, want %s", admin, name, w.Code, w.Body, want)
		}
	}
	for _, admin := range []bool{false, true} {
		for _, reserved := range []string{"GeAr", "Transfer", "UPLOADS", "cells", "overview", ".probe", ".SKADIA", "_cache", "media-temp", "import-queue", "gear-component", other} {
			check(b, reserved, "library_dir_name_taken", admin)
		}
		check(b, "CaféXX"+a, "ok", admin)
	}
	check(a, name, "ok", true)
	check(b, "New-"+a, "ok", true)
	check(a, "new-"+a, "library_dir_name_taken", false)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET library_dir_name='gear' WHERE id=$1`, b); err != nil {
		t.Fatal(err)
	}
	check(b, "gear", "ok", false)
}

func TestLibraryDirConcurrentAssignments(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	a, b := insertTestUser(t, pool), insertTestUser(t, pool)
	done := make(chan string, 2)
	assign := func(id, name string) {
		r := doAdminPutLibraryDir(t, h, id, `{"library_dir_name":"`+name+`"}`)
		var reply map[string]string
		_ = json.Unmarshal(r.Body.Bytes(), &reply)
		done <- reply["status"]
	}
	go assign(a, "Field-"+b)
	go assign(b, "field-"+b)
	got := []string{<-done, <-done}
	slices.Sort(got)
	if !slices.Equal(got, []string{"library_dir_name_taken", "ok"}) {
		t.Fatal(got)
	}
}

func TestLibraryDirClaimedAccount(t *testing.T) {
	pool := fusionTestPool(t)
	id := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=now(), is_active=false, purge_started_at=now(),library_dir_name='original' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, body string
		status   int
	}{
		{id, `{"library_dir_name":"original"}`, 200},
		{id, `{"library_dir_name":"invalid\u0000name"}`, 400},
		{id, `{"library_dir_name":"renamed"}`, 409},
		{id, `{"library_dir_name":null}`, 409},
		{"00000000-0000-4000-8000-000000000001", `{"library_dir_name":null}`, 404},
	} {
		if w := doAdminPutLibraryDir(t, h, tc.id, tc.body); w.Code != tc.status {
			t.Errorf("status %d, want %d", w.Code, tc.status)
		}
	}
	var got string
	if err := pool.QueryRow(t.Context(), "SELECT library_dir_name FROM users WHERE id=$1", id).Scan(&got); err != nil || got != "original" {
		t.Fatalf("name %q, err %v", got, err)
	}
}
