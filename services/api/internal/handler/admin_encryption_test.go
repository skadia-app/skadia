package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/reencrypt"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

func TestGetAdminEncryption(t *testing.T) {
	h, userID := komootImportTestHandler(t)
	current, earlier := strings.Repeat("0a", 32), strings.Repeat("0b", 32)
	secrets, err := secretstore.NewRing(secretstore.Keys{Current: current, Previous: []string{earlier}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := secretstore.NewRing(secretstore.Keys{Current: earlier})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := before.Seal(secretstore.KomootPassword(userID), "unique-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO komoot_credentials (user_id, email, encrypted_password) VALUES ($1, 'someone@example.com', $2)
		ON CONFLICT (user_id) DO UPDATE SET encrypted_password = EXCLUDED.encrypted_password`, userID, stored); err != nil {
		t.Fatal(err)
	}
	h.Reencrypt = reencrypt.New(h.DB.Pool, secrets)
	rec := httptest.NewRecorder()
	h.GetAdminEncryption(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/encryption", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `{"variables":[{"name":"ENCRYPTION_KEY_PREVIOUS","position":1}],"current":false,"values":1}`) ||
		!strings.Contains(body, `"can_store":true`) || !strings.Contains(body, `"settled":false`) {
		t.Errorf("got %d %s", rec.Code, body)
	}
	for _, secret := range []string{current, earlier, stored, "unique-password", strings.Split(secrets.CurrentPrefix(), ":")[1]} {
		if strings.Contains(body, secret) {
			t.Errorf("the answer contains %q", secret)
		}
	}
}
