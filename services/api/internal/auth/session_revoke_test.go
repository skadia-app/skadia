package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// sessionRevokeFixture inserts a user with a pending email change and two
// live refresh tokens.
func sessionRevokeFixture(t *testing.T) (*pgxpool.Pool, *database.DB, string) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("connect to test DB: %v", err)
	}
	t.Cleanup(pool.Close)
	db := &database.DB{Pool: pool}

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, pending_email, password_hash, email_verified, registration_source)
		 VALUES ($1, $2, $3, $4, 'old-hash', true, 'test')`,
		userID, "revoke_"+userID[:8], "revoke_"+userID[:8]+"@example.test", "revoke_new_"+userID[:8]+"@example.test",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM refresh_tokens WHERE user_id = $1`,
			`DELETE FROM email_tokens WHERE user_id = $1`,
			`DELETE FROM users WHERE id = $1`,
		} {
			if _, err := pool.Exec(context.Background(), q, userID); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	for i := range 2 {
		if err := db.CreateRefreshToken(ctx, userID, 0, uuid.NewString(), HashToken(uuid.NewString()),
			"test", net.ParseIP("192.0.2.1"), time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("create refresh token %d: %v", i, err)
		}
	}
	return pool, db, userID
}

func liveRefreshTokens(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM refresh_tokens WHERE user_id = $1 AND NOT revoked`, userID).Scan(&n); err != nil {
		t.Fatalf("count refresh tokens: %v", err)
	}
	return n
}

// failRefreshTokenRevocation makes every update of the user's refresh
// tokens raise an error, until the test ends. The trigger is DDL on a shared
// table; it is limited to the user's rows, and the packages run with -p 1.
func failRefreshTokenRevocation(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	ctx := context.Background()
	suffix := strings.ReplaceAll(userID, "-", "")
	fn := "test_fail_revoke_" + suffix
	trg := "test_fail_revoke_trg_" + suffix
	if _, err := pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'revocation blocked by test'; END $$`); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TRIGGER `+trg+` BEFORE UPDATE ON refresh_tokens
		FOR EACH ROW WHEN (OLD.user_id = '`+userID+`') EXECUTE FUNCTION `+fn+`()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DROP TRIGGER `+trg+` ON refresh_tokens`); err != nil {
			t.Errorf("drop trigger: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DROP FUNCTION `+fn+`()`); err != nil {
			t.Errorf("drop trigger function: %v", err)
		}
	})
}

func TestPendingAccountSessionResponses(t *testing.T) {
	pool, db, id := sessionRevokeFixture(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, "UPDATE users SET is_active = false, pending_approval = true WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
	h := newDBBackedAuthHandler(t, db, nil)
	for _, tc := range []struct {
		path        string
		handler     http.HandlerFunc
		status      int
		clearCookie bool
	}{
		{"/auth/refresh", h.Refresh, http.StatusUnauthorized, true},
		{"/auth/mobile/refresh", h.MobileRefresh, http.StatusUnauthorized, false},
		{"/auth/exchange-code", h.ExchangeCode, http.StatusForbidden, false},
		{"/auth/mobile/exchange", h.MobileExchange, http.StatusForbidden, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			token := uuid.NewString()
			expires := time.Now().Add(time.Minute)
			var body string
			if strings.HasSuffix(tc.path, "/refresh") {
				if _, err := pool.Exec(ctx, `INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at)
					VALUES ($1, $2, $3, $4)`, id, uuid.NewString(), HashToken(token), expires); err != nil {
					t.Fatal(err)
				}
				body = `{"refresh_token":"` + token + `"}`
			} else {
				challenge := ""
				if tc.path == "/auth/mobile/exchange" {
					challenge = computeS256Challenge("verifier")
				}
				if _, err := pool.Exec(ctx, `INSERT INTO auth_codes (user_id, code_hash, code_challenge, redirect_uri, expires_at)
					VALUES ($1, $2, $3, '', $4)`, id, HashToken(token), challenge, expires); err != nil {
					t.Fatal(err)
				}
				body = `{"code":"` + token + `","code_verifier":"verifier"}`
			}
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
			if tc.clearCookie {
				req.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: token})
			}
			w := httptest.NewRecorder()
			tc.handler(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), "account_pending_approval") {
				t.Fatalf("pending account response: %d %s", w.Code, w.Body.String())
			}
			cookies := w.Result().Cookies()
			if tc.clearCookie {
				if len(cookies) != 1 || cookies[0].Name != RefreshCookieName || cookies[0].MaxAge >= 0 {
					t.Error("refresh cookie was not cleared")
				}
			} else if len(cookies) != 0 {
				t.Error("unexpected cookie")
			}
		})
	}
}

func TestUpdatePasswordRevokesRefreshTokens(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)

	if err := db.UpdatePassword(context.Background(), database.PasswordChange{UserID: userID, Hash: "new-hash"}); err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	if n := liveRefreshTokens(t, pool, userID); n != 0 {
		t.Fatalf("live refresh tokens after password update = %d, want 0", n)
	}
}

func TestUpdatePasswordKeepsOldPasswordWhenRevocationFails(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	failRefreshTokenRevocation(t, pool, userID)

	if err := db.UpdatePassword(context.Background(), database.PasswordChange{UserID: userID, Hash: "new-hash"}); err == nil {
		t.Fatal("UpdatePassword succeeded although the revocation failed")
	}
	var hash string
	if err := pool.QueryRow(context.Background(),
		`SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&hash); err != nil {
		t.Fatalf("read password hash: %v", err)
	}
	if hash != "old-hash" {
		t.Fatalf("password hash = %q, want the old hash kept", hash)
	}
}

func confirmEmailChange(t *testing.T, db *database.DB, userID string) *httptest.ResponseRecorder {
	t.Helper()
	token, err := GenerateToken()
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if err := db.CreateEmailToken(context.Background(), uuid.MustParse(userID),
		HashToken(token), "email_change", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create email token: %v", err)
	}
	h := testHandler(t, &config.Config{})
	h.DB = db
	req := httptest.NewRequest(http.MethodPost, "/auth/confirm-email-change",
		strings.NewReader(`{"token":"`+token+`"}`))
	w := httptest.NewRecorder()
	h.ConfirmEmailChange(w, req)
	return w
}

// Account events are written asynchronously. Each fixture has a unique actor.
func assertAccountAudit(t *testing.T, db *database.DB, actor, event, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var count int
		var matches bool
		err := db.Pool.QueryRow(t.Context(), `
			SELECT count(*), count(*) FILTER (WHERE COALESCE(details, '{}') = $3::jsonb) = 1
			FROM auth_audit_log WHERE user_id = $1 AND event_type = $2`, actor, event, want).Scan(&count, &matches)
		if err != nil {
			t.Fatal(err)
		}
		if count > 0 || time.Now().After(deadline) {
			if count != 1 || !matches {
				t.Fatalf("%s: got %d events, want one with details %s", event, count, want)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdminDeleteUserAudit(t *testing.T) {
	h, db := apiKeyTestHandler(t, nil)
	admin, _ := insertAPIKeyTestUser(t, db, true)
	target, name := insertAPIKeyTestUser(t, db, false)
	req := httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(`{"confirm":"`+name+`"}`))
	w := httptest.NewRecorder()
	h.AdminDeleteUser(w, withChiParams(withSessionUser(req, admin, true), "id", target))
	if w.Code != http.StatusOK {
		t.Fatalf("delete user: %d %s", w.Code, w.Body.String())
	}
	assertAccountAudit(t, db, admin, "admin_delete_user", `{"target_user_id":"`+target+`"}`)
}

func TestConfirmEmailChangeRevokesRefreshTokens(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)

	w := confirmEmailChange(t, db, userID)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "email_changed") {
		t.Fatalf("confirm email change: %d %s", w.Code, w.Body.String())
	}
	assertAccountAudit(t, db, userID, "email_changed", "{}")
	if n := liveRefreshTokens(t, pool, userID); n != 0 {
		t.Fatalf("live refresh tokens after email change = %d, want 0", n)
	}
}

func TestConfirmEmailChangeKeepsOldEmailWhenRevocationFails(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	failRefreshTokenRevocation(t, pool, userID)

	w := confirmEmailChange(t, db, userID)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "internal_error") {
		t.Fatalf("confirm email change with failing revocation: %d %s, want 500 internal_error", w.Code, w.Body.String())
	}
	var email string
	var pending *string
	if err := pool.QueryRow(context.Background(),
		`SELECT email, pending_email FROM users WHERE id = $1`, userID).Scan(&email, &pending); err != nil {
		t.Fatalf("read email: %v", err)
	}
	if email != "revoke_"+userID[:8]+"@example.test" || pending == nil {
		t.Fatalf("email = %q, pending = %v: the change was applied although the revocation failed", email, pending)
	}
}

func TestConfirmEmailChangeWithoutPendingEmailKeepsSessions(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	if _, err := pool.Exec(context.Background(),
		`UPDATE users SET pending_email = NULL WHERE id = $1`, userID); err != nil {
		t.Fatalf("clear pending email: %v", err)
	}

	w := confirmEmailChange(t, db, userID)
	if !strings.Contains(w.Body.String(), "email_change_expired") {
		t.Fatalf("confirm without pending email: %d %s, want email_change_expired", w.Code, w.Body.String())
	}
	if n := liveRefreshTokens(t, pool, userID); n != 2 {
		t.Fatalf("live refresh tokens = %d, want 2 when nothing changed", n)
	}
}

func TestUpdatePasswordLeavesOtherUsersSessions(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	_, _, otherID := sessionRevokeFixture(t)

	if err := db.UpdatePassword(context.Background(), database.PasswordChange{UserID: userID, Hash: "new-hash"}); err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	if n := liveRefreshTokens(t, pool, otherID); n != 2 {
		t.Fatalf("other user's live refresh tokens = %d, want 2", n)
	}
}

func TestUpdatePasswordDropsPendingEmailChange(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	if err := db.CreateEmailToken(context.Background(), uuid.MustParse(userID),
		HashToken(uuid.NewString()), "email_change", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create email token: %v", err)
	}

	if err := db.UpdatePassword(context.Background(), database.PasswordChange{UserID: userID, Hash: "new-hash"}); err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	var pending *string
	var tokens int
	if err := pool.QueryRow(context.Background(),
		`SELECT u.pending_email, (SELECT count(*) FROM email_tokens WHERE user_id = u.id AND type = 'email_change')
		 FROM users u WHERE u.id = $1`, userID).Scan(&pending, &tokens); err != nil {
		t.Fatalf("read pending email change: %v", err)
	}
	if pending != nil || tokens != 0 {
		t.Fatalf("pending email = %v, email_change tokens = %d; want both cleared", pending, tokens)
	}
}

// A password and a new address are set only by a current session.
func TestAccountChangesNeedACurrentSession(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	if err := db.EndSessions(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	account := func() (state string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `SELECT concat_ws(' ', password_hash, pending_email, session_generation) FROM users WHERE id = $1`, userID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before, earlier, current := account(), 0, 1
	if err := db.UpdatePassword(t.Context(), database.PasswordChange{UserID: userID, Hash: "new-hash", Session: &earlier}); !errors.Is(err, database.ErrSessionsEnded) {
		t.Errorf("password: %v, want ErrSessionsEnded", err)
	}
	if err := db.SetPendingEmail(t.Context(), userID, "other@example.test", &earlier); !errors.Is(err, database.ErrSessionsEnded) {
		t.Errorf("address: %v, want ErrSessionsEnded", err)
	}
	code := func(generation int) error {
		return db.CreateAuthCode(t.Context(), uuid.MustParse(userID), generation, HashToken(uuid.NewString()), "", "", time.Now().Add(time.Hour))
	}
	if err := code(earlier); !errors.Is(err, database.ErrSessionsEnded) {
		t.Errorf("sign-in code: %v, want ErrSessionsEnded", err)
	}
	if after := account(); after != before {
		t.Errorf("account = %q, want %q", after, before)
	}
	if err := code(current); err != nil {
		t.Errorf("sign-in code from the current session: %v", err)
	}
	if err := db.SetPendingEmail(t.Context(), userID, "other_"+userID[:8]+"@example.test", &current); err != nil {
		t.Errorf("address from the current session: %v", err)
	}
	if err := db.UpdatePassword(t.Context(), database.PasswordChange{UserID: userID, Hash: "new-hash", Session: &current}); err != nil {
		t.Errorf("password from the current session: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET is_active = false WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := code(current + 1); !errors.Is(err, database.ErrAccountInactive) {
		t.Errorf("sign-in code of an inactive account: %v, want ErrAccountInactive", err)
	}
}

// Whoever holds the account can still drop its mail tokens while a new one is
// being stored.
func TestEmailTokensFollowTheAccount(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	id, expires := uuid.MustParse(userID), time.Now().Add(time.Hour)
	if err := db.CreateEmailToken(t.Context(), id, HashToken(uuid.NewString()), "email_change", expires); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
	var holder int
	if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	stored := make(chan error, 1)
	go func() {
		stored <- db.CreateEmailToken(t.Context(), id, HashToken(uuid.NewString()), "email_change", expires)
	}()
	testdb.WaitForResult(t, t.Context(), pool, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, holder)
	if _, err := tx.Exec(t.Context(), `DELETE FROM email_tokens WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	if n := emailChangeTokens(t, pool, userID); n != 1 {
		t.Errorf("mail tokens = %d, want the new one", n)
	}
}

func emailChangeTokens(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM email_tokens WHERE user_id = $1 AND type = 'email_change'`, userID).Scan(&n); err != nil {
		t.Fatalf("count email tokens: %v", err)
	}
	return n
}

func TestConfirmEmailChangeKeepsTokenWhenRevocationFails(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	failRefreshTokenRevocation(t, pool, userID)

	if w := confirmEmailChange(t, db, userID); w.Code != http.StatusInternalServerError {
		t.Fatalf("confirm email change with failing revocation: %d %s, want 500", w.Code, w.Body.String())
	}
	if n := emailChangeTokens(t, pool, userID); n != 1 {
		t.Fatalf("email_change tokens after a failed confirmation = %d, want 1 so the link can be retried", n)
	}
}

func TestConfirmEmailChangeTakenAddressKeepsSessions(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	_, _, otherID := sessionRevokeFixture(t)
	// The other account takes the pending address after the request.
	if _, err := pool.Exec(context.Background(),
		`UPDATE users SET email = (SELECT pending_email FROM users WHERE id = $1) WHERE id = $2`,
		userID, otherID); err != nil {
		t.Fatalf("take pending address: %v", err)
	}

	w := confirmEmailChange(t, db, userID)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "email_change_expired") {
		t.Fatalf("confirm with a taken address: %d %s, want 200 email_change_expired", w.Code, w.Body.String())
	}
	if n := liveRefreshTokens(t, pool, userID); n != 2 {
		t.Fatalf("live refresh tokens = %d, want 2 when nothing changed", n)
	}
}

func deleteOwnAccount(t *testing.T, pool *pgxpool.Pool, db *database.DB, userID string) *httptest.ResponseRecorder {
	t.Helper()
	// Without a password the handler asks for the confirmation phrase.
	if _, err := pool.Exec(context.Background(),
		`UPDATE users SET password_hash = NULL WHERE id = $1`, userID); err != nil {
		t.Fatalf("clear password: %v", err)
	}
	h := testHandler(t, &config.Config{})
	h.DB = db
	req := httptest.NewRequest(http.MethodDelete, "/auth/account",
		strings.NewReader(`{"confirmation":"ACCOUNT LÖSCHEN"}`))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	w := httptest.NewRecorder()
	h.DeleteAccount(w, req)
	return w
}

func TestDeleteAccountRevokesRefreshTokens(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)

	if w := deleteOwnAccount(t, pool, db, userID); w.Code != http.StatusOK {
		t.Fatalf("delete account: %d %s", w.Code, w.Body.String())
	}
	if n := liveRefreshTokens(t, pool, userID); n != 0 {
		t.Fatalf("live refresh tokens after account deletion = %d, want 0", n)
	}
}

func TestDeleteAccountKeepsAccountWhenRevocationFails(t *testing.T) {
	pool, db, userID := sessionRevokeFixture(t)
	failRefreshTokenRevocation(t, pool, userID)

	if w := deleteOwnAccount(t, pool, db, userID); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete account with failing revocation: %d %s, want 500", w.Code, w.Body.String())
	}
	var deleted bool
	if err := pool.QueryRow(context.Background(),
		`SELECT deleted_at IS NOT NULL FROM users WHERE id = $1`, userID).Scan(&deleted); err != nil {
		t.Fatalf("read deleted_at: %v", err)
	}
	if deleted {
		t.Fatal("account was deleted although the revocation failed")
	}
}
