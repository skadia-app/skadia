package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestGDPRRestoreRefusesClaimedUser(t *testing.T) {
	h, db := apiKeyTestHandler(t, nil)
	adminID, _ := insertAPIKeyTestUser(t, db, true)
	userID, _ := insertAPIKeyTestUser(t, db, false)
	// A claim is irreversible before any destructive phase is run.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE users SET deleted_at=NOW(), is_active=false, purge_started_at=NOW() WHERE id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	token := "synthetic-cancel-token"
	if err := db.CreateEmailToken(t.Context(), uuid.MustParse(userID), HashToken(token), "cancel_deletion", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	adminRequest := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/", nil), adminID, true), "id", userID)
	cancelRequest := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"token":"`+token+`"}`))
	for _, tt := range []struct {
		name    string
		handler http.HandlerFunc
		request *http.Request
	}{
		{"admin restore", h.AdminRestoreUser, adminRequest}, {"cancel deletion", h.CancelDeletion, cancelRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tt.handler(response, tt.request)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"account_deletion_started"`) {
				t.Fatalf("restore = %d %s, want conflict", response.Code, response.Body.String())
			}
		})
	}
	var inactive, deleted bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT NOT is_active, deleted_at IS NOT NULL FROM users WHERE id=$1`, userID).Scan(&inactive, &deleted); err != nil {
		t.Fatal(err)
	}
	if !inactive || !deleted {
		t.Fatal("claimed account became active or restorable")
	}
}
