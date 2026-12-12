package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestHotfolderAccountLifecycle(t *testing.T) {
	h, db := apiKeyTestHandler(t, map[string]string{"hotfolder.mode": "admin-only"})
	adminID, _ := insertAPIKeyTestUser(t, db, true)
	userID, name := insertAPIKeyTestUser(t, db, false)
	wm := shadowfs.NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, h.Settings)
	defer wm.StopAll()
	h.WatcherManager = wm
	if err := db.UpdateUserHotfolderEnabled(t.Context(), userID, true); err != nil {
		t.Fatal(err)
	}
	check := func(step string, want bool) {
		t.Helper()
		if wm.IsWatching(userID) != want {
			t.Fatalf("%s: expected watcher active=%v", step, want)
		}
		if enabled, err := db.GetUserHotfolderEnabled(t.Context(), userID); err != nil || !enabled {
			t.Fatalf("%s: preference lost (%v)", step, err)
		}
		wm.SyncUsers(t.Context(), db)
		if wm.IsWatching(userID) != want {
			t.Fatalf("%s: restart changed watcher state", step)
		}
	}
	run := func(step string, action http.HandlerFunc, actor, body string, want bool) {
		t.Helper()
		req := withSessionUser(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), actor, actor == adminID)
		req = withChiParams(req, "id", userID)
		w := httptest.NewRecorder()
		action(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d, body=%s", step, w.Code, w.Body.String())
		}
		check(step, want)
	}
	wm.SyncUsers(t.Context(), db)
	check("startup", true)
	run("deactivate", h.AdminDeactivateUser, adminID, "", false)
	run("activate", h.AdminActivateUser, adminID, "", true)
	run("delete", h.AdminDeleteUser, adminID, `{"confirm":"`+name+`"}`, false)
	// A soft-deleted account stays ineligible even if its active flag is true.
	run("activate deleted", h.AdminActivateUser, adminID, "", false)
	run("restore", h.AdminRestoreUser, adminID, "", true)
	run("self-delete", h.DeleteAccount, userID, `{"confirmation":"ACCOUNT LÖSCHEN"}`, false)
	token, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateEmailToken(t.Context(), uuid.MustParse(userID), HashToken(token), "cancel_deletion", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	run("cancel deletion", h.CancelDeletion, "", `{"token":"`+token+`"}`, true)
	if err := db.SetUserActive(t.Context(), userID, false); err != nil {
		t.Fatal(err)
	}
	wm.SyncUsers(t.Context(), db)
	check("deactivation on another instance", false)
}
