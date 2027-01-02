package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func newAccessKey(userID string) NewAPIKey {
	random := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	return NewAPIKey{UserID: userID, Prefix: "ska_" + random[:8], Hash: random}
}

// inAccountModes runs a test on program connections of both account modes.
// owner is the direct connection for the setup and the checks.
func inAccountModes(t *testing.T, test func(t *testing.T, ctx context.Context, db, owner *DB, userID string)) {
	for _, mode := range []string{"off", "strict"} {
		t.Run(mode, func(t *testing.T) {
			owner, userID := userTestDB(t)
			db := &DB{Pool: owner.Pool}
			if mode == "strict" {
				db.Pool, db.Accounts = strict.Open(t)
			}
			ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), userID), time.Minute)
			defer cancel()
			test(t, ctx, db, owner, userID)
		})
	}
}

// together starts all functions at the same moment and returns their errors.
func together(calls ...func() error) []error {
	errs := make([]error, len(calls))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			<-start
			errs[i] = call()
		})
	}
	close(start)
	wg.Wait()
	return errs
}

func activeAccessKeys(t *testing.T, db *DB, userID string) (n int) {
	t.Helper()
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM user_api_keys WHERE user_id = $1 AND revoked_at IS NULL`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The round ends with an access that is gone, so no order may leave a key. A
// change that takes its locks in another order blocks with the others.
func TestExternalAccessKeyAndEndAtTheSameTime(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, owner *DB, userID string) {
		for range 15 {
			access, err := db.CreateExternalAccess(ctx, "Agent", nil, newAccessKey(userID))
			if err != nil {
				t.Fatal(err)
			}
			replace := func() error {
				_, err := db.ReplaceExternalAccessKey(ctx, access.ID, newAccessKey(userID))
				return err
			}
			for i, err := range together(replace, replace) {
				if err != nil {
					t.Fatalf("new key %d: %v", i, err)
				}
			}
			if n := activeAccessKeys(t, owner, userID); n != 1 {
				t.Fatalf("two new keys left %d valid ones", n)
			}
			errs := together(replace, func() error {
				_, err := db.EndExternalAccess(ctx, userID, access.ID)
				return err
			}, func() error {
				_, err := db.UpdateExternalAccess(ctx, userID, access.ID, ExternalAccessChange{Name: "Later"})
				return err
			}, func() error {
				_, err := db.RevokeAllUserAPIKeys(ctx, userID, userID)
				return err
			}, func() error {
				return db.EndSessions(ctx, userID)
			})
			for i, err := range errs {
				// Only the new key and the change can come after the end.
				if err != nil && (i != 0 && i != 2 || !errors.Is(err, ErrAccessNotFound)) {
					t.Fatalf("new key, end, change, revocation and end of the sessions: %v", errs)
				}
			}
			if n := activeAccessKeys(t, owner, userID); n != 0 {
				t.Fatalf("the ended access left %d valid keys", n)
			}
		}
	})
}

func TestExternalAccessesCreatedAtTheSameTime(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, owner *DB, userID string) {
		calls := []func() error{}
		for range MaxExternalAccesses + 6 {
			calls = append(calls, func() error {
				_, err := db.CreateExternalAccess(ctx, "Agent", []string{"gear"}, newAccessKey(userID))
				return err
			}, func() error {
				_, err := db.RevokeAllUserAPIKeys(ctx, userID, userID)
				return err
			})
		}
		refused := 0
		for i, err := range together(calls...) {
			if errors.Is(err, ErrMaxAccessesReached) {
				refused++
			} else if err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		}
		accesses, err := db.ExternalAccesses(ctx, userID)
		if err != nil || len(accesses) != MaxExternalAccesses || refused != 6 {
			t.Fatalf("%d accesses, %d refused, %v", len(accesses), refused, err)
		}
		if _, err := db.RevokeAllUserAPIKeys(ctx, userID, userID); err != nil {
			t.Fatal(err)
		}
		if n := activeAccessKeys(t, owner, userID); n != 0 {
			t.Errorf("%d keys outlived the revocation of all keys", n)
		}
	})
}

// An access and its key are stored together or not at all.
func TestExternalAccessWithoutKeyIsNotStored(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, _ *DB, userID string) {
		access, err := db.CreateExternalAccess(ctx, "Agent", nil, newAccessKey(userID))
		if err != nil {
			t.Fatal(err)
		}
		broken := newAccessKey(userID)
		broken.Hash = "short"
		if _, err := db.CreateExternalAccess(ctx, "Second", nil, broken); err == nil {
			t.Fatal("a broken key was stored")
		}
		if _, err := db.ReplaceExternalAccessKey(ctx, access.ID, broken); err == nil {
			t.Fatal("a broken key replaced a working one")
		}
		got, err := db.ExternalAccesses(ctx, userID)
		if err != nil || len(got) != 1 || got[0].Status != "active" || got[0].KeyPrefix != access.KeyPrefix {
			t.Fatalf("accesses = %+v, %v", got, err)
		}
	})
}

// A key needs an account and a session that are still valid. What was there
// before stays as it is.
func TestExternalAccessKeyNeedsALivingSession(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, owner *DB, userID string) {
		var session int
		if err := owner.Pool.QueryRow(ctx, `SELECT session_generation FROM users WHERE id = $1`, userID).Scan(&session); err != nil {
			t.Fatal(err)
		}
		inSession := func() NewAPIKey {
			key := newAccessKey(userID)
			key.Session = &session
			return key
		}
		access, err := db.CreateExternalAccess(ctx, "Agent", nil, inSession())
		if err != nil {
			t.Fatal(err)
		}
		refused := func(want error) {
			t.Helper()
			if _, err := db.CreateExternalAccess(ctx, "Second", nil, inSession()); !errors.Is(err, want) {
				t.Errorf("new access: %v, want %v", err, want)
			}
			if _, err := db.ReplaceExternalAccessKey(ctx, access.ID, inSession()); !errors.Is(err, want) {
				t.Errorf("new key: %v, want %v", err, want)
			}
			got, err := db.ExternalAccesses(ctx, userID)
			if err != nil || len(got) != 1 || got[0].Status != "active" || got[0].KeyPrefix != access.KeyPrefix {
				t.Errorf("accesses = %+v, %v", got, err)
			}
		}
		if err := owner.EndSessions(ctx, userID); err != nil {
			t.Fatal(err)
		}
		refused(ErrSessionsEnded)
		session++
		if _, err := owner.Pool.Exec(ctx, `UPDATE users SET is_active = false WHERE id = $1`, userID); err != nil {
			t.Fatal(err)
		}
		refused(ErrAccountInactive)
	})
}

// Ordinary keys and the keys of accesses have limits of their own.
func TestAccessKeysDoNotCountAsAPIKeys(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, _ *DB, userID string) {
		if _, err := db.CreateExternalAccess(ctx, "Agent", nil, newAccessKey(userID)); err != nil {
			t.Fatal(err)
		}
		ordinary := func() error {
			key := newAccessKey(userID)
			key.Name, key.Scopes, key.MaxActive = "Key", []string{"gear:read"}, 1
			_, err := db.CreateAPIKey(ctx, key)
			return err
		}
		if err := ordinary(); err != nil {
			t.Errorf("the key of an access took the place of an API key: %v", err)
		}
		if err := ordinary(); !errors.Is(err, ErrMaxAPIKeysReached) {
			t.Errorf("second API key at a limit of one: %v", err)
		}
		if _, err := db.CreateExternalAccess(ctx, "Second", nil, newAccessKey(userID)); err != nil {
			t.Errorf("an API key took the place of an access: %v", err)
		}
	})
}

// The rules hold in the database itself, without any account binding.
func TestAccessKeyRulesOfTheDatabase(t *testing.T) {
	db, owner := userTestDB(t)
	_, other := userTestDB(t)
	access, err := db.CreateExternalAccess(t.Context(), "Agent", nil, newAccessKey(owner))
	if err != nil {
		t.Fatal(err)
	}
	const (
		insertKey    = `INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, access_id, revoked_at) VALUES ($1, 'Key', $2, $3, $4, $5, now())`
		insertAccess = `INSERT INTO agent_accesses (user_id, kind, name, read_scopes) VALUES ($1, $2, $3, '[]')`
	)
	key := func(user string, accessID any, scopes ...string) []any {
		k := newAccessKey(user)
		return []any{user, k.Prefix, k.Hash, scopes, accessID}
	}
	for _, test := range []struct {
		name, rule, sql string
		args            []any
	}{
		{"valid key", "", insertKey, key(owner, access.ID, AgentAccessKeyScope)},
		{"ordinary key", "", insertKey, key(owner, nil, "gear:read")},
		{"access of another account", "user_api_keys_access_fkey", insertKey, key(other, access.ID, AgentAccessKeyScope)},
		{"access with an ordinary scope", "user_api_keys_access_scope", insertKey, key(owner, access.ID, "gear:read")},
		{"access with one scope more", "user_api_keys_access_scope", insertKey, key(owner, access.ID, AgentAccessKeyScope, "gear:read")},
		{"scope without an access", "user_api_keys_access_scope", insertKey, key(owner, nil, AgentAccessKeyScope)},
		{"scope among others without an access", "user_api_keys_access_scope", insertKey, key(owner, nil, "gear:read", AgentAccessKeyScope)},
		{"second valid key", "user_api_keys_one_per_access", strings.Replace(insertKey, "now()", "NULL", 1), key(owner, access.ID, AgentAccessKeyScope)},
		{"external access", "", insertAccess, []any{other, "external", "Agent"}},
		{"external access without a name", "agent_accesses_name_by_kind", insertAccess, []any{other, "external", nil}},
		{"external access with a blank name", "agent_accesses_name_by_kind", insertAccess, []any{other, "external", " Agent"}},
		{"external access with a long name", "agent_accesses_name_by_kind", insertAccess, []any{other, "external", strings.Repeat("a", 101)}},
		{"assistant with a name", "agent_accesses_name_by_kind", insertAccess, []any{other, "assistant", "Agent"}},
		{"unknown kind", "agent_accesses_kind_known", insertAccess, []any{other, "later", nil}},
	} {
		t.Run(test.name, func(t *testing.T) {
			try := func(before string) error {
				tx, err := db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context()) //nolint:errcheck
				if _, err := tx.Exec(t.Context(), before); err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(t.Context(), test.sql, test.args...)
				return err
			}
			err := try("SELECT 1")
			if test.rule == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.rule) {
				t.Fatalf("error = %v, want a violation of %s", err, test.rule)
			}
			// Negative control: nothing else refuses the row.
			table := "user_api_keys"
			if test.sql == insertAccess {
				table = "agent_accesses"
			}
			drop := "ALTER TABLE " + table + " DROP CONSTRAINT " + test.rule
			if strings.HasSuffix(test.rule, "_one_per_access") {
				drop = "DROP INDEX " + test.rule
			}
			if err := try(drop); err != nil {
				t.Errorf("without %s the row is still refused: %v", test.rule, err)
			}
		})
	}
}

// The ID of the assistant is no external access, for reading and for changes.
func TestAssistantIsNoExternalAccess(t *testing.T) {
	inAccountModes(t, func(t *testing.T, ctx context.Context, db, owner *DB, userID string) {
		if err := db.SaveAssistantAccess(ctx, userID, AgentAccess{ReadScopes: []string{"gear"}}); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := owner.Pool.QueryRow(ctx, `SELECT id::text FROM agent_accesses WHERE user_id = $1`, userID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		_, get := db.GetExternalAccess(ctx, userID, id)
		_, update := db.UpdateExternalAccess(ctx, userID, id, ExternalAccessChange{Name: "Agent"})
		_, replace := db.ReplaceExternalAccessKey(ctx, id, newAccessKey(userID))
		_, end := db.EndExternalAccess(ctx, userID, id)
		for name, err := range map[string]error{"read": get, "update": update, "new key": replace, "end": end} {
			if !errors.Is(err, ErrAccessNotFound) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if stored, err := db.GetAssistantAccess(ctx, userID); err != nil || stored == nil || len(stored.ReadScopes) != 1 {
			t.Errorf("assistant = %+v, %v", stored, err)
		}
		if n := activeAccessKeys(t, owner, userID); n != 0 {
			t.Errorf("the assistant has %d keys", n)
		}
	})
}
