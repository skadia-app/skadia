package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/komoot"
)

// fakeKomoot answers the calls of the Komoot client. Other hosts pass through.
type fakeKomoot struct {
	next        http.RoundTripper
	tours       []komoot.Tour
	toursStatus int
}

func useFakeKomoot(t *testing.T, tours ...komoot.Tour) *fakeKomoot {
	t.Helper()
	f := &fakeKomoot{next: http.DefaultTransport, tours: tours, toursStatus: http.StatusOK}
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = f.next })
	return f
}

func (f *fakeKomoot) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.komoot.de" {
		return f.next.RoundTrip(r)
	}
	rec := httptest.NewRecorder()
	switch {
	case strings.HasPrefix(r.URL.Path, "/v006/account/email/"):
		_ = json.NewEncoder(rec).Encode(komoot.LoginResponse{Username: "4711", Password: "session-token"})
	case f.toursStatus != http.StatusOK:
		rec.WriteHeader(f.toursStatus)
	default:
		var tours komoot.ToursResponse
		tours.Embedded.Tours = f.tours
		tours.Page.TotalPages = 1
		_ = json.NewEncoder(rec).Encode(tours)
	}
	return rec.Result(), nil
}

type komootAccount struct {
	h      *Handler
	owner  *pgxpool.Pool
	ctx    context.Context
	userID string
}

// newKomootAccount is an account with stored credentials. The hooks see the
// statements of the handler, not those of the test.
func newKomootAccount(t *testing.T, hooks ...pgx.QueryTracer) komootAccount {
	t.Helper()
	owner := testdb.Open(t)
	userID := insertTestUser(t, owner)
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = owner.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, userID)
	})
	pool, sw := strict.Open(t, hooks...)
	a := komootAccount{
		h:      &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: &HandlerConfig{Secrets: testSecrets}},
		owner:  owner,
		ctx:    withUserAndAdmin(dbaccount.As(t.Context(), userID), userID, false),
		userID: userID,
	}
	sealed, err := a.h.sealKomootPassword(userID, "synthetic-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.h.DB.SaveKomootCredentials(a.ctx, userID, database.KomootCredentials{
		Email: "rider@example.invalid", EncryptedPassword: sealed, SyncEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a komootAccount) serve(handle http.HandlerFunc, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handle(rec, httptest.NewRequestWithContext(a.ctx, http.MethodPost, "/api/v1/import/komoot", strings.NewReader(body)))
	return rec
}

func TestKomootLoginAndScanCountTheSameNewTours(t *testing.T) {
	useFakeKomoot(t,
		komoot.Tour{ID: 101, Type: "tour_recorded"},
		komoot.Tour{ID: 102, Type: "tour_recorded"},
		komoot.Tour{ID: 103, Type: "tour_planned"},
	)
	a := newKomootAccount(t)
	id := insertMinimalActivity(t, &database.DB{Pool: a.owner}, a.userID)
	if _, err := a.owner.Exec(t.Context(), `UPDATE activities SET komoot_tour_id = 101 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	// Another account's tour must not count as imported.
	other := insertTestUser(t, a.owner)
	otherID := insertMinimalActivity(t, &database.DB{Pool: a.owner}, other)
	if _, err := a.owner.Exec(t.Context(), `UPDATE activities SET komoot_tour_id = 102 WHERE id = $1`, otherID); err != nil {
		t.Fatal(err)
	}
	want := KomootScanResult{TourCount: 3, RecordedCount: 2, PlannedCount: 1, NewCount: 1, HasCredentials: true}

	rec := a.serve(a.h.KomootLogin, `{"email":"rider@example.invalid","password":"synthetic-password","save_credentials":true}`)
	var login struct {
		Scan KomootScanResult `json:"scan"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &login) != nil || login.Scan != want {
		t.Fatalf("login: %d %s, want scan %+v", rec.Code, rec.Body, want)
	}
	rec = a.serve(a.h.KomootScan, "{}")
	var scan KomootScanResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &scan) != nil || scan != want {
		t.Fatalf("scan: %d %s, want %+v", rec.Code, rec.Body, want)
	}
}

func TestKomootTourCountReportsAFailure(t *testing.T) {
	for _, tt := range []struct {
		name        string
		toursStatus int
		hooks       []pgx.QueryTracer
	}{
		{name: "count query", toursStatus: http.StatusOK,
			hooks: []pgx.QueryTracer{queryHook{text: "unnest", fail: func(string) bool { return true }}}},
		{name: "tour list", toursStatus: http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useFakeKomoot(t, komoot.Tour{ID: 101, Type: "tour_recorded"}).toursStatus = tt.toursStatus
			a := newKomootAccount(t, tt.hooks...)
			// The sign-in holds and stores the credentials, without counts.
			rec := a.serve(a.h.KomootLogin, `{"email":"new@example.invalid","password":"synthetic-password"}`)
			var login map[string]any
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &login) != nil || login["status"] != "ok" || login["scan"] != nil {
				t.Fatalf("login: %d %s, want ok without a scan", rec.Code, rec.Body)
			}
			var email string
			if err := a.owner.QueryRow(t.Context(), `SELECT email FROM komoot_credentials WHERE user_id = $1`, a.userID).Scan(&email); err != nil || email != "new@example.invalid" {
				t.Fatalf("stored email = %q, %v", email, err)
			}
			if rec := a.serve(a.h.KomootScan, "{}"); rec.Code != http.StatusInternalServerError {
				t.Fatalf("scan: %d %s, want an error instead of a count", rec.Code, rec.Body)
			}
		})
	}
}
