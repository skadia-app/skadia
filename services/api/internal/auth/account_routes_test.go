package auth

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func routeDB(t *testing.T) *database.DB {
	t.Helper()
	pool, sw := strict.Open(t)
	return &database.DB{Pool: pool, Accounts: sw}
}

func TestAdministrativeCreationIdentity(t *testing.T) {
	db := routeDB(t)
	fixture := testdb.Open(t)
	ctx := dbaccount.System(dbaccount.AsGuest(t.Context()), dbaccount.Admin)
	seed := func(c context.Context, tx pgx.Tx, id string) error {
		var got string
		if err := tx.QueryRow(c, "SELECT current_setting('app.current_user_id')").Scan(&got); err != nil {
			return err
		}
		if got != id {
			t.Fatal("seed account", got, id)
		}
		return nil
	}
	name := "created_" + uuid.NewString()[:8]
	u, err := db.CreateAdminPasswordUserSeeded(ctx, name+"@example.invalid", name, "unused", nil, seed)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(context.Background(), "DELETE FROM users WHERE id=$1", u.ID)
	if !u.MustChangePassword || !u.EmailVerified {
		t.Fatal("temporary password flags")
	}
	name = "invited_" + uuid.NewString()[:8]
	token := uuid.NewString()
	invited, err := db.CreateInvitedUserSeeded(ctx, name+"@example.invalid", name, "admin_invite", nil, true, token, time.Now().Add(time.Hour), seed)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(context.Background(), "DELETE FROM users WHERE id=$1", invited.ID)
	id, err := db.ConsumeEmailToken(dbaccount.AsGuest(t.Context()), token, "reset")
	if err != nil || id.String() != invited.ID {
		t.Fatal(id, err)
	}
}

func TestSignInRoutes(t *testing.T) {
	stubHIBP(t)
	db := routeDB(t)
	fixture := testdb.Open(t)
	h := newDBBackedAuthHandler(t, db, nil)
	guest := dbaccount.AsGuest(t.Context())
	post := func(handler http.HandlerFunc, body string, status int) map[string]string {
		t.Helper()
		req := httptest.NewRequestWithContext(guest, http.MethodPost, "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != status {
			t.Fatalf("status %d, want %d", w.Code, status)
		}
		var result map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		return result
	}
	name := "signup_" + uuid.NewString()[:8]
	email := name + "@example.invalid"
	const password = "valid long sample password"
	hash, err := argon2id.CreateHash(password, argon2id.DefaultParams)
	if err != nil {
		t.Fatal(err)
	}
	token := uuid.NewString()
	u, err := db.CreateUserWithPasswordAndEmailTokenSeeded(guest, email, name, hash, "email", nil, true, false, HashToken(token), "verification", time.Now().Add(time.Hour), automation.EnsureSystemArtifactsTx)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(guest, "DELETE FROM users WHERE id=$1", u.ID)
	ctx := dbaccount.As(guest, u.ID)
	login := `{"email":"` + email + `","password":"` + password + `"}`
	post(h.Login, login, 403)
	post(h.VerifyEmail, `{"token":"`+token+`"}`, 200)
	post(h.Login, strings.Replace(login, password, "wrong password", 1), 401)
	if got, err := db.GetUserByID(ctx, u.ID); err != nil || got.FailedLoginCount != 1 {
		t.Fatal("failed attempt", err)
	}
	post(h.Login, login, 200)
	mobile := post(h.MobileLogin, login, 200)
	body := func(response map[string]string) string {
		return `{"refresh_token":"` + response[refreshTokenBodyKey] + `"}`
	}
	rotated := post(h.MobileRefresh, body(mobile), 200)
	post(h.MobileRefresh, body(mobile), 401)
	post(h.MobileRefresh, body(rotated), 401)
	code := uuid.NewString()
	if err := db.CreateAuthCode(ctx, uuid.MustParse(u.ID), HashToken(code), computeS256Challenge("verifier"), "", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	exchange := post(h.MobileExchange, `{"code":"`+code+`","code_verifier":"verifier"}`, 200)
	post(h.MobileLogout, body(exchange), 200)
	post(h.MobileRefresh, body(exchange), 401)
	change := uuid.NewString()
	if err := db.CreateEmailToken(ctx, uuid.MustParse(u.ID), HashToken(change), "email_change", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, "UPDATE users SET pending_email=$2 WHERE id=$1", u.ID, "next-"+email); err != nil {
		t.Fatal(err)
	}
	if got := post(h.ConfirmEmailChange, `{"token":"`+change+`"}`, 200); got["status"] != "email_changed" {
		t.Fatal("email change")
	}
	post(h.ConfirmEmailChange, `{"token":"`+change+`"}`, 400)
	reset := uuid.NewString()
	if err := db.CreateEmailToken(ctx, uuid.MustParse(u.ID), HashToken(reset), "reset", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	post(h.ResetPassword, `{"token":"`+reset+`","new_password":"`+password+`"}`, 200)
	guest = context.WithValue(ctx, middleware.UserIDKey, u.ID)
	post(h.DeleteAccount, `{"password":"`+password+`"}`, 200)
	var deleted bool
	if err := fixture.QueryRow(ctx, "SELECT deleted_at IS NOT NULL AND NOT is_active FROM users WHERE id=$1", u.ID).Scan(&deleted); err != nil || !deleted {
		t.Fatal("deletion", err)
	}
}

func TestRegistrationRoutes(t *testing.T) {
	stubHIBP(t)
	pool, sw := strict.OpenFresh(t, func(ctx context.Context, setup *pgxpool.Pool) error {
		if err := migrate.Run(ctx, setup); err != nil {
			return err
		}
		// The initial schema supplies a development account.
		_, err := setup.Exec(ctx, "UPDATE users SET deleted_at=now(), is_active=false")
		return err
	})
	db := &database.DB{Pool: pool, Accounts: sw}
	h := newDBBackedAuthHandler(t, db, map[string]string{"smtp.host": "smtp.invalid", "smtp.from": "test@example.invalid"})
	guest := dbaccount.AsGuest(t.Context())
	for i, name := range []string{"first_admin", "registered"} {
		email := name + "@example.invalid"
		req := httptest.NewRequestWithContext(guest, http.MethodPost, "/register", strings.NewReader(`{"username":"`+name+`","email":"`+email+`","password":"correct horse battery staple"}`))
		rec := httptest.NewRecorder()
		h.Register(rec, req)
		if rec.Code != 201 {
			t.Fatal(rec.Code)
		}
		u, err := db.GetSignInUserByEmail(guest, email)
		if err != nil || u.IsAdmin != (i == 0) {
			t.Fatal(name, err)
		}
		ctx := dbaccount.As(guest, u.ID)
		var version int
		if err := pool.QueryRow(ctx, "SELECT system_artifacts_version FROM users WHERE id=$1", u.ID).Scan(&version); err != nil || version != automation.SystemArtifactsVersion {
			t.Fatal(version, err)
		}
		if i == 0 {
			req = httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, u.ID), http.MethodDelete, "/", strings.NewReader(`{"password":"correct horse battery staple"}`))
			rec = httptest.NewRecorder()
			h.DeleteAccount(rec, req)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), "last_admin") {
				t.Fatal(rec.Code)
			}
			continue
		}
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var ready bool
			if err := pool.QueryRow(dbaccount.System(guest, dbaccount.Admin), "SELECT EXISTS(SELECT FROM email_outbox WHERE user_id=$1)", u.ID).Scan(&ready); err != nil {
				t.Fatal(err)
			}
			if ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("missing verification mail")
			}
		}
	}
}

func TestExternalAccountRoutes(t *testing.T) {
	db := routeDB(t)
	fixture := testdb.Open(t)
	guest := dbaccount.AsGuest(t.Context())
	key := uuid.NewString()
	username := "user_" + key[:8]
	lookup := func(seed database.UserCreateSeeder) (string, bool, error) {
		u, created, err := db.GetOrCreateUserByOAuthSeeded(guest, "test_provider", key, username+"@example.invalid", true, username, true, false, seed)
		if err != nil {
			return "", false, err
		}
		return u.ID, created, nil
	}
	id, created, err := lookup(automation.EnsureSystemArtifactsTx)
	if err != nil || !created {
		t.Fatal(err)
	}
	defer fixture.Exec(guest, "DELETE FROM users WHERE id=$1", id)
	if got, fresh, err := lookup(nil); got != id || fresh || err != nil {
		t.Fatal(got, fresh, err)
	}
	if _, err := fixture.Exec(guest, "UPDATE users SET deleted_at=now() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	username += "_new"
	failed := errors.New("seed failed")
	if _, _, err := lookup(func(context.Context, pgx.Tx, string) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	var old string
	if err := fixture.QueryRow(guest, "SELECT user_id FROM oauth_connections WHERE provider_id=$1", key).Scan(&old); err != nil || old != id {
		t.Fatal(old, err)
	}
}
