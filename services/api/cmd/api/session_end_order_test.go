package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// pauseRows makes the next change of rows of the account wait until resume is
// called. The trigger is DDL on a shared table; it is limited to the rows of
// the account, and the packages run one after another.
func pauseRows(t *testing.T, fixture *pgxpool.Pool, event, table, id string) (waiting, resume func()) {
	t.Helper()
	ctx := t.Context()
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(event + table + id))
	key := int64(sum.Sum32())
	name := fmt.Sprintf("test_pause_%d", key)
	row := map[string]string{"INSERT": "NEW", "UPDATE": "OLD"}[event]
	if _, err := fixture.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN PERFORM pg_advisory_xact_lock(%d); RETURN NEW; END $$`, name, key)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(ctx, fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s FOR EACH ROW WHEN (%s.user_id = '%s') EXECUTE FUNCTION %s()`,
		name, event, table, row, id, name)); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, key); err != nil {
		t.Fatal(err)
	}
	resume = func() { _ = tx.Rollback(ctx) }
	t.Cleanup(func() {
		// The context of the test has ended by now.
		ctx := context.WithoutCancel(ctx)
		if _, err := fixture.Exec(ctx, fmt.Sprintf(`DROP TRIGGER %s ON %s`, name, table)); err != nil {
			t.Error(err)
		}
		if _, err := fixture.Exec(ctx, fmt.Sprintf(`DROP FUNCTION %s()`, name)); err != nil {
			t.Error(err)
		}
	})
	return func() { testdb.WaitAdvisoryLockWaiter(t, fixture, key) }, resume
}

type sessionAnswer struct {
	code   int
	body   map[string]any
	cookie *http.Cookie
}

func (s *sessionServer) start(t *testing.T, method, path, bearer, body string, cookie *http.Cookie) <-chan sessionAnswer {
	done := make(chan sessionAnswer, 1)
	go func() {
		code, answer, c := s.call(t, method, path, bearer, body, cookie)
		done <- sessionAnswer{code, answer, c}
	}()
	return done
}

func awaitSessionAnswer(t *testing.T, what string, done <-chan sessionAnswer) sessionAnswer {
	t.Helper()
	select {
	case answer := <-done:
		return answer
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: no answer", what)
		return sessionAnswer{}
	}
}

// TestEndedSessionsAndIssuedCredentials: issuing and ending credentials keep
// one order, whichever comes first.
func TestEndedSessionsAndIssuedCredentials(t *testing.T) {
	transport := http.DefaultTransport
	http.DefaultTransport = passwordCheckTransport{}
	t.Cleanup(func() { http.DefaultTransport = transport })
	hash, err := argon2id.CreateHash(sessionPassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	fixture := testdb.Open(t)
	const keys, sessions = "user_api_keys", "refresh_tokens"
	for _, bound := range []bool{false, true} {
		s, other := newSessionServer(t, fixture, bound), newSessionServer(t, fixture, bound)
		_, adminEmail := newSessionAccount(t, fixture, hash, true)
		admin, _, _ := s.signInSession(t, adminEmail, sessionPassword)
		for _, end := range []struct {
			name, action, body string
			// The table whose change pauses the end.
			table string
			admin bool
			scope string
			// What the end stops.
			keys, sessions bool
		}{
			{name: "new password", action: "reset-password", body: `{"password":"` + sessionNewPassword + `"}`, table: keys, keys: true, sessions: true},
			{name: "reset by email", action: "reset-password", body: `{"send_email":true}`, table: keys, keys: true, sessions: true},
			{name: "demoted", action: "set-admin", body: `{"is_admin":false}`, table: keys, admin: true, scope: "admin:ops", keys: true, sessions: true},
			{name: "keys revoked", action: "revoke-api-keys", table: keys, keys: true},
			{name: "sessions ended", action: "revoke-sessions", table: sessions, sessions: true},
			{name: "deactivated", action: "deactivate", table: sessions, sessions: true},
		} {
			for _, issue := range []string{"key", "agent access", "key of an agent access", "refresh", "sign-in"} {
				issuesKey := issue != "refresh" && issue != "sign-in"
				if issuesKey && !end.keys || !issuesKey && !end.sessions {
					continue
				}
				// Losing the administration ends the keys for it, which the key
				// of an agent access never is.
				if end.admin && issuesKey && issue != "key" {
					continue
				}
				for _, issueFirst := range []bool{true, false} {
					t.Run(fmt.Sprintf("bound=%t/%s/%s/issue first=%t", bound, end.name, issue, issueFirst), func(t *testing.T) {
						id, email := newSessionAccount(t, fixture, hash, end.admin)
						token, web, _ := s.signInSession(t, email, sessionPassword)
						keyBody := sessionKeyBody
						if end.scope != "" {
							keyBody = strings.Replace(keyBody, "routes:read", end.scope, 1)
						}
						// The revocation needs a key to pause at.
						s.must(t, "POST", "auth/api-keys", token, keyBody)
						var accessPath string
						if issue == "key of an agent access" {
							access := s.must(t, "POST", "agent/accesses", token, `{"name":"Agent","read_scopes":[],"expires_in_days":1}`)
							accessPath = "agent/accesses/" + access["access"].(map[string]any)["id"].(string) + "/key"
						}

						startEnd := func() <-chan sessionAnswer {
							return s.start(t, "POST", "admin/users/"+id+"/"+end.action, admin, end.body, nil)
						}
						startIssue := func() <-chan sessionAnswer {
							switch issue {
							case "key":
								return other.start(t, "POST", "auth/api-keys", token, keyBody, nil)
							case "agent access":
								return other.start(t, "POST", "agent/accesses", token, `{"name":"Agent","read_scopes":[],"expires_in_days":1}`, nil)
							case "key of an agent access":
								return other.start(t, "POST", accessPath, token, `{"expires_in_days":1}`, nil)
							case "refresh":
								return other.start(t, "POST", "auth/refresh", "", "", web)
							default:
								return other.start(t, "POST", "auth/login", "", `{"email":"`+email+`","password":"`+sessionPassword+`"}`, nil)
							}
						}
						first, second, event, table := startEnd, startIssue, "UPDATE", end.table
						if issueFirst {
							first, second, event, table = startIssue, startEnd, "INSERT", map[bool]string{true: keys, false: sessions}[issuesKey]
						}

						waiting, resume := pauseRows(t, fixture, event, table, id)
						defer resume()
						one := first()
						waiting()
						two := second()
						// The second one either waits for the first one or has finished.
						var answer sessionAnswer
						finished := false
						for deadline := time.Now().Add(10 * time.Second); !finished; {
							select {
							case answer = <-two:
								finished = true
								continue
							case <-time.After(10 * time.Millisecond):
							}
							var blocked bool
							if err := fixture.QueryRow(t.Context(), `SELECT EXISTS (
								SELECT FROM pg_stat_activity a JOIN pg_stat_activity b ON b.pid = ANY(pg_blocking_pids(a.pid))
								WHERE a.datname = current_database() AND b.wait_event_type = 'Lock')`).Scan(&blocked); err != nil {
								t.Fatal(err)
							}
							if blocked {
								break
							}
							if time.Now().After(deadline) {
								t.Fatal("the second request neither waits nor ends")
							}
						}
						resume()
						ended := awaitSessionAnswer(t, "first request", one)
						if !finished {
							answer = awaitSessionAnswer(t, "second request", two)
						}
						issued := answer
						if issueFirst {
							ended, issued = answer, ended
						}

						if ended.code != http.StatusOK {
							t.Fatalf("end: %d %v", ended.code, ended.body)
						}
						if issuesKey {
							if end.sessions && !issueFirst && issued.code != http.StatusUnauthorized {
								t.Errorf("key for an ended session: %d %v, want 401", issued.code, issued.body)
							}
							if (issueFirst || !end.sessions) && issued.code != http.StatusCreated {
								t.Fatalf("key: %d %v, want 201", issued.code, issued.body)
							}
							if issued.code == http.StatusCreated {
								var live bool
								if err := fixture.QueryRow(t.Context(), `SELECT revoked_at IS NULL FROM user_api_keys WHERE key_hash = $1`,
									auth.HashToken(issued.body["key"].(string))).Scan(&live); err != nil {
									t.Fatal(err)
								}
								if want := !issueFirst && !end.sessions; live != want {
									t.Errorf("key is live: %t, want %t", live, want)
								}
							}
							return
						}
						if !issueFirst && issued.code != http.StatusUnauthorized {
							t.Errorf("%s during the end: %d %v, want 401", issue, issued.code, issued.body)
						}
						if issued.code == http.StatusOK {
							if code, _, _ := s.call(t, "GET", "auth/sessions", issued.body["token"].(string), "", nil); code != http.StatusUnauthorized {
								t.Errorf("access token: %d, want 401", code)
							}
							if code, _, _ := s.call(t, "POST", "auth/refresh", "", "", issued.cookie); code != http.StatusUnauthorized {
								t.Errorf("refresh token: %d, want 401", code)
							}
						}
					})
				}
			}
		}
	}
}
