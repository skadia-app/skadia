package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestSpeechModelSetting(t *testing.T) {
	owner := testdb.Open(t)
	pool, accounts := strict.Open(t)
	remove := func() {
		if _, err := owner.Exec(context.Background(), `DELETE FROM server_settings WHERE key = $1`, settings.SpeechModelKey); err != nil {
			t.Error(err)
		}
	}
	remove()
	t.Cleanup(remove)
	db := &database.DB{Pool: pool, Accounts: accounts}
	h, requests := speechHandler(t, "off", "full", 200, `{"state":"loading"}`)
	h.DB, h.Settings = db, settings.NewSettingsStore(db, nil, "local")
	// Another server with its own cache.
	other := &Handler{DB: db, ML: h.ML, Config: h.Config, Settings: settings.NewSettingsStore(db, nil, "local")}
	// The admin routes run under the admin purpose, the others under the account.
	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.AdminPutSettings(rec, req.WithContext(dbaccount.System(req.Context(), dbaccount.Admin)))
		return rec
	}
	prepare := func(w http.ResponseWriter, r *http.Request) {
		other.PrepareSpeech(w, r.WithContext(dbaccount.As(r.Context(), "00000000-0000-4000-8000-000000000001")))
	}
	sent := func(want ...string) {
		t.Helper()
		if !slices.Equal(*requests, want) {
			t.Errorf("requests %v, want %v", *requests, want)
		}
		*requests = nil
	}

	for _, step := range []struct{ body, sent string }{
		{`{"speech.model":"large"}`, "PUT /speech/model?model=large"},
		{`{"speech.model":"off"}`, "PUT /speech/model?model="},
		{`{"speech.model":"nano"}`, "PUT /speech/model?model=nano"},
	} {
		if rec := put(step.body); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.body, rec.Code, rec.Body)
		}
		sent(step.sent)
	}
	if rec := put(`{"speech.model":"other"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown model: %d %s", rec.Code, rec.Body)
	}
	sent()

	// The other server still has the first value in its cache.
	speechRequest(prepare, "/", nil)
	sent("PUT /speech/model?model=nano")

	byDefault := "PUT /speech/model?model="
	if value := settings.KeysByKey[settings.SpeechModelKey].Default; value != settings.SpeechModelOff {
		byDefault += value
	}
	if rec := put(`{"speech.model":null}`); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	sent(byDefault)

	// A model that Skadia no longer offers counts as the default.
	if _, err := owner.Exec(t.Context(), `INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, 'gone', false, now())`, settings.SpeechModelKey); err != nil {
		t.Fatal(err)
	}
	if err := h.Settings.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := h.Settings.Get(settings.SpeechModelKey).Value, settings.KeysByKey[settings.SpeechModelKey].Default; got != want {
		t.Errorf("unknown stored model: %s, want %s", got, want)
	}
}
