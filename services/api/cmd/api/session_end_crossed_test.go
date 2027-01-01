package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestAdministratorsChangeEachOther: administrators reset, revoke, demote and
// delete each other at the same time. The changes name both accounts, so they
// must take them in one order: no request ends in an error of the server. A
// new email address needs the full lock of the row, so it joins in.
func TestAdministratorsChangeEachOther(t *testing.T) {
	fixture := testdb.Open(t)
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			s, other := newSessionServer(t, fixture, bound), newSessionServer(t, fixture, bound)
			var ids [3]string
			for i := range ids {
				ids[i], _ = newSessionAccount(t, fixture, "unused", true)
			}
			for round := range 25 {
				var tokens [3]string
				for i, id := range ids {
					var generation int
					if err := fixture.QueryRow(t.Context(), `UPDATE users SET is_admin = true, is_active = true, deleted_at = NULL, must_change_password = false,
							pending_email = $2 WHERE id = $1 RETURNING session_generation`, id,
						fmt.Sprintf("session-%s-%d@example.invalid", id[:8], round)).Scan(&generation); err != nil {
						t.Fatal(err)
					}
					tokens[i] = s.signToken(t, id, generation)
					if _, err := fixture.Exec(t.Context(), `INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes)
						VALUES ($1::uuid, 'synthetic', 'ska_testtest', encode(sha256(($1::uuid::text || $2::int)::bytea), 'hex'), '{admin:ops}')`, id, round); err != nil {
						t.Fatal(err)
					}
				}
				var requests sync.WaitGroup
				for i, id := range ids {
					confirm := s.mailToken(t, id, "email_change")
					next, last := ids[(i+1)%3], ids[(i+2)%3]
					for n, request := range [][3]string{
						{"POST", "admin/users/" + next + "/reset-password", `{"send_email":true}`},
						{"POST", "admin/users/" + last + "/set-admin", `{"is_admin":false}`},
						{"POST", "admin/users/" + last + "/revoke-api-keys"},
						{"DELETE", "admin/users/" + next, `{"confirm":"session_` + next[:8] + `"}`},
						{"POST", "admin/users/" + last + "/deactivate"},
						{"POST", "auth/api-keys", sessionKeyBody},
						{"POST", "auth/confirm-email-change", `{"token":"` + confirm + `"}`},
					} {
						// Not every pair of requests meets in one round.
						if (round+i+n)%2 == 0 {
							continue
						}
						server := []*sessionServer{s, other}[n%2]
						requests.Go(func() {
							if code, answer, _ := server.call(t, request[0], request[1], tokens[i], request[2], nil); code >= http.StatusInternalServerError {
								t.Errorf("round %d: %s %s by %s: %d %v", round, request[0], request[1], id, code, answer)
							}
						})
					}
				}
				requests.Wait()
			}
		})
	}
}
