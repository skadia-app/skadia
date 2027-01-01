package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/komoot"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeKomoot answers the calls of the Komoot client. Other hosts pass through.
type fakeKomoot struct {
	next        http.RoundTripper
	tours       []komoot.Tour
	toursStatus int
	// held receives a value when the tours are asked for; the answer then
	// waits until the request is given up.
	held chan struct{}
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
	case f.held != nil:
		f.held <- struct{}{}
		<-r.Context().Done()
		return nil, r.Context().Err()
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

// failFirst lets the first statement containing text fail.
func failFirst(text string) queryHook {
	var failed atomic.Bool
	return queryHook{text: text, fail: func(string) bool { return failed.CompareAndSwap(false, true) }}
}

func TestKomootLoginAndScanCountTheSameNewTours(t *testing.T) {
	useFakeKomoot(t,
		komoot.Tour{ID: 101, Type: "tour_recorded"},
		komoot.Tour{ID: 102, Type: "tour_recorded"},
		komoot.Tour{ID: 103, Type: "tour_planned"},
		komoot.Tour{ID: 104, Type: "tour_recorded"},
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
	// What this account deleted is not new. The next import leaves it out.
	deleted := insertMinimalActivity(t, &database.DB{Pool: a.owner}, a.userID)
	if _, err := a.owner.Exec(t.Context(), `UPDATE activities SET komoot_tour_id = 104 WHERE id = $1`, deleted); err != nil {
		t.Fatal(err)
	}
	if err := a.h.DB.DeleteActivity(a.ctx, a.userID, deleted); err != nil {
		t.Fatal(err)
	}
	want := KomootScanResult{TourCount: 4, RecordedCount: 3, PlannedCount: 1, NewCount: 1, HasCredentials: true}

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

// One failed write must not leave the run "running": that blocks every further
// Komoot import of the account.
func TestKomootImportRecordsItsEndAfterAFailedWrite(t *testing.T) {
	loginFails := func(context.Context, string, string) (*komoot.Client, error) {
		return nil, errors.New("komoot login: invalid credentials")
	}
	loginPanics := func(context.Context, string, string) (*komoot.Client, error) { panic("login") }
	for _, tt := range []struct {
		name, statement, status string
		login                   func(context.Context, string, string) (*komoot.Client, error)
	}{
		{name: "result", statement: "SET status = $4", status: "completed", login: komoot.Login},
		{name: "login failure", statement: "SET status = 'failed'", status: "failed", login: loginFails},
		{name: "panic", statement: "SET status = 'failed'", status: "failed", login: loginPanics},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useFakeKomoot(t)
			a := newKomootAccount(t, failFirst(tt.statement))
			rec := a.serve(func(w http.ResponseWriter, r *http.Request) { a.h.startKomootImport(w, r, tt.login) }, "{}")
			if status := waitForJobEnd(t, a.owner, directJobID(t, rec)); status != tt.status {
				t.Fatalf("status = %s, want %s", status, tt.status)
			}
		})
	}
}

func TestKomootImportGivesUpOnAnUnwritableResult(t *testing.T) {
	useFakeKomoot(t)
	var attempts atomic.Int32
	a := newKomootAccount(t, queryHook{text: "SET status = $4", fail: func(string) bool { attempts.Add(1); return true }})
	jobID := directJobID(t, a.serve(a.h.KomootStartImport, "{}"))
	for deadline := time.Now().Add(10 * time.Second); attempts.Load() < completeJobAttempts && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	// Longer than the pause before a further attempt.
	time.Sleep(2 * completeJobPause)
	var status string
	if err := a.owner.QueryRow(t.Context(), `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != completeJobAttempts || status != "running" {
		t.Fatalf("attempts = %d, status = %s, want %d and running", got, status, completeJobAttempts)
	}
}

func TestKomootImportKeepsAJobThatHasEnded(t *testing.T) {
	useFakeKomoot(t)
	var attempts atomic.Int32
	var a komootAccount
	// Something else ends the job just before the run writes its result.
	a = newKomootAccount(t, queryHook{text: "SET status = $4", fail: func(string) bool {
		attempts.Add(1)
		_, err := a.owner.Exec(context.Background(),
			`UPDATE background_jobs SET status = 'failed', error = 'interrupted' WHERE user_id = $1 AND status = 'running'`, a.userID)
		if err != nil {
			t.Error(err)
		}
		return false
	}})
	jobID := directJobID(t, a.serve(a.h.KomootStartImport, "{}"))
	for deadline := time.Now().Add(10 * time.Second); attempts.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2 * completeJobPause)
	var status, reason string
	if err := a.owner.QueryRow(t.Context(), `SELECT status, error FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 1 || status != "failed" || reason != "interrupted" {
		t.Fatalf("attempts = %d, job = %s %q, want one attempt and the job as it was", got, status, reason)
	}
}

func TestKomootImportRemovesTemporaryCredentialsBeforeEndingAPanickedJob(t *testing.T) {
	var a komootAccount
	stored := -1
	a = newKomootAccount(t, queryHook{text: "SET status = 'failed'", fail: func(string) bool {
		if err := a.owner.QueryRow(context.Background(), `SELECT count(*) FROM komoot_credentials WHERE user_id = $1`, a.userID).Scan(&stored); err != nil {
			t.Error(err)
		}
		return false
	}})
	rec := a.serve(func(w http.ResponseWriter, r *http.Request) {
		a.h.startKomootImport(w, r, func(context.Context, string, string) (*komoot.Client, error) { panic("login") })
	}, `{"delete_credentials_after":true}`)
	if status := waitForJobEnd(t, a.owner, directJobID(t, rec)); status != "failed" {
		t.Fatalf("status = %s, want failed", status)
	}
	if stored != 0 {
		t.Fatalf("stored credentials when the job ended = %d, want 0", stored)
	}
}

// A sign-in that fails is an end of the run like any other.
func TestKomootImportRemovesTemporaryCredentialsAfterAFailedSignIn(t *testing.T) {
	a := newKomootAccount(t)
	rec := a.serve(func(w http.ResponseWriter, r *http.Request) {
		a.h.startKomootImport(w, r, func(context.Context, string, string) (*komoot.Client, error) {
			return nil, errors.New("komoot login: invalid credentials")
		})
	}, `{"delete_credentials_after":true}`)
	jobID := directJobID(t, rec)
	if status := waitForJobEnd(t, a.owner, jobID); status != "failed" {
		t.Fatalf("status = %s, want failed", status)
	}
	var reason string
	var stored int
	if err := a.owner.QueryRow(t.Context(), `SELECT COALESCE(error, ''), (SELECT count(*) FROM komoot_credentials WHERE user_id = $2)
		FROM background_jobs WHERE id = $1`, jobID, a.userID).Scan(&reason, &stored); err != nil {
		t.Fatal(err)
	}
	if reason != "" || stored != 0 {
		t.Fatalf("error = %q, stored credentials = %d, want none", reason, stored)
	}
}

func TestKomootImportStopsWhenCancelled(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		temporary, duringSignIn bool
	}{
		{name: "stored credentials"},
		{name: "temporary credentials", temporary: true},
		{name: "during sign-in", temporary: true, duringSignIn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := useFakeKomoot(t)
			held := make(chan struct{})
			login := komoot.Login
			if tt.duringSignIn {
				login = func(ctx context.Context, _, _ string) (*komoot.Client, error) {
					held <- struct{}{}
					<-ctx.Done()
					return nil, ctx.Err()
				}
			} else {
				fake.held = held
			}
			a := newKomootAccount(t)
			engine, err := tasks.New(a.owner, tasks.Config{}, tasks.Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			previous := tasks.Default()
			tasks.SetDefault(engine)
			t.Cleanup(func() { tasks.SetDefault(previous) })

			body := fmt.Sprintf(`{"import_recorded":true,"delete_credentials_after":%t}`, tt.temporary)
			jobID := directJobID(t, a.serve(func(w http.ResponseWriter, r *http.Request) { a.h.startKomootImport(w, r, login) }, body))
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("the run did not reach the service")
			}
			// The heartbeat ends a cancellable row of its own that no run holds,
			// unless the job can be resumed.
			var cancellable bool
			if err := a.owner.QueryRow(t.Context(), `SELECT cancellable FROM background_jobs WHERE id = $1`, jobID).Scan(&cancellable); err != nil || !cancellable {
				t.Fatalf("cancellable = %t, %v", cancellable, err)
			}
			if a.h.IsResumableJob(tasks.LegacyJob{ID: jobID, UserID: a.userID, JobType: "komoot_import", StartedAt: time.Now()}) {
				t.Fatal("a Komoot import cannot be resumed")
			}

			shutdown.Cancel(jobID)
			if status := waitForJobEnd(t, a.owner, jobID); status != "failed" {
				t.Fatalf("status = %s, want failed", status)
			}
			var reason string
			var stored, synced int
			if err := a.owner.QueryRow(t.Context(), `SELECT COALESCE(error, '') FROM background_jobs WHERE id = $1`, jobID).Scan(&reason); err != nil || reason != tasks.CodeCancelled {
				t.Fatalf("error = %q, %v, want %q", reason, err, tasks.CodeCancelled)
			}
			if err := a.owner.QueryRow(t.Context(),
				`SELECT count(*), count(last_sync_at) FROM komoot_credentials WHERE user_id = $1`, a.userID).Scan(&stored, &synced); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tt.temporary {
				want = 0
			}
			if stored != want || synced != 0 {
				t.Fatalf("stored credentials = %d, synced = %d, want %d and 0", stored, synced, want)
			}
		})
	}
}

func TestKomootLastSyncMovesOnlyAfterACompleteRun(t *testing.T) {
	for _, tt := range []struct {
		name, status string
		toursStatus  int
	}{
		{name: "complete", status: "completed", toursStatus: http.StatusOK},
		{name: "failed", status: "failed", toursStatus: http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useFakeKomoot(t).toursStatus = tt.toursStatus
			a := newKomootAccount(t)
			rec := a.serve(a.h.KomootStartImport, `{"import_recorded":true}`)
			if status := waitForJobEnd(t, a.owner, directJobID(t, rec)); status != tt.status {
				t.Fatalf("status = %s, want %s", status, tt.status)
			}
			var synced bool
			if err := a.owner.QueryRow(t.Context(),
				`SELECT last_sync_at IS NOT NULL FROM komoot_credentials WHERE user_id = $1`, a.userID).Scan(&synced); err != nil {
				t.Fatal(err)
			}
			if synced != (tt.status == "completed") {
				t.Fatalf("last sync set = %t after a %s run", synced, tt.status)
			}
		})
	}
}
