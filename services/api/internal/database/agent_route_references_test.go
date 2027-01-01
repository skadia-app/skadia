package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// referenceFixture is the store as one instance uses it, next to the owner of
// the tables, who only prepares and inspects.
type referenceFixture struct {
	*DB
	t     *testing.T
	owner *pgxpool.Pool
}

// withRouteReferences runs a test without and with account binding on an empty
// store. denied is how many statements the binding refuses.
func withRouteReferences(t *testing.T, denied uint64, run func(t *testing.T, f referenceFixture, bound bool)) {
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			var expected map[string]uint64
			if mode == dbaccount.Strict && denied > 0 {
				expected = map[string]uint64{"permission denied": denied}
			}
			f := referenceFixture{t: t, owner: testdb.Open(t)}
			f.exec(`DELETE FROM agent_route_references`)
			pool, sw := strict.OpenProbe(t, mode, expected)
			f.DB = &DB{Pool: pool, Accounts: sw}
			run(t, f, mode == dbaccount.Strict)
		})
	}
}

func (f referenceFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f referenceFixture) account() string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO users (id, username, registration_source) VALUES ($1, $2, 'test')`, id, "reference-"+id)
	f.t.Cleanup(func() {
		_, _ = f.owner.Exec(context.WithoutCancel(f.t.Context()), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func (f referenceFixture) as(user string) context.Context { return dbaccount.As(f.t.Context(), user) }

func (f referenceFixture) issue(user string, limits RouteReferenceLimits, payloads ...string) ([]string, error) {
	raw := make([][]byte, len(payloads))
	for i, payload := range payloads {
		raw[i] = []byte(payload)
	}
	refs, err := f.issueRouteReferences(f.as(user), user, RouteReferencePlace, 1, raw, limits)
	var ids []string
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids, err
}

func (f referenceFixture) mustIssue(user string, limits RouteReferenceLimits, payloads ...string) []string {
	f.t.Helper()
	ids, err := f.issue(user, limits, payloads...)
	if err != nil {
		f.t.Fatal(err)
	}
	return ids
}

// stored returns the payloads in the store, the oldest first.
func (f referenceFixture) stored() string {
	f.t.Helper()
	var got string
	if err := f.owner.QueryRow(f.t.Context(), `SELECT COALESCE(string_agg(convert_from(payload,'UTF8'), ' ' ORDER BY issued_at, convert_from(payload,'UTF8')), '') FROM agent_route_references`).Scan(&got); err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f referenceFixture) want(step, payloads string) {
	f.t.Helper()
	if got := f.stored(); got != payloads {
		f.t.Errorf("%s: stored %q, want %q", step, got, payloads)
	}
}

func (f referenceFixture) take(user, id string) (payload []byte, err error) {
	ctx := f.as(user)
	err = pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
		payload, err = f.TakeRouteReferenceTx(ctx, tx, user, RouteReferencePlace, 1, id)
		return err
	})
	return payload, err
}

var roomy = RouteReferenceLimits{PerAccount: 100, Total: 100}

func TestRouteReferencesBelongToTheAccount(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		ids := f.mustIssue(own, roomy, "a", "b", "c")
		for i, want := range []string{"a", "b", "c"} {
			got, err := f.RouteReference(f.as(own), own, RouteReferencePlace, 1, ids[i])
			if err != nil || string(got.Payload) != want || got.Label != "" {
				t.Errorf("reference %d = %q, %v", i, got, err)
			}
		}
		for name, read := range map[string]func() (RouteReference, error){
			"foreign": func() (RouteReference, error) {
				return f.RouteReference(f.as(other), other, RouteReferencePlace, 1, ids[0])
			},
			"other kind": func() (RouteReference, error) {
				return f.RouteReference(f.as(own), own, RouteReferencePreview, 1, ids[0])
			},
			"other format": func() (RouteReference, error) {
				return f.RouteReference(f.as(own), own, RouteReferencePlace, 2, ids[0])
			},
			"unknown": func() (RouteReference, error) {
				return f.RouteReference(f.as(own), own, RouteReferencePlace, 1, uuid.NewString())
			},
			"no id": func() (RouteReference, error) {
				return f.RouteReference(f.as(own), own, RouteReferencePlace, 1, "gone")
			},
		} {
			if got, err := read(); !errors.Is(err, ErrRouteReferenceGone) || got.Payload != nil {
				t.Errorf("%s: %q, %v", name, got.Payload, err)
			}
		}
		if got, err := f.take(other, ids[0]); !errors.Is(err, ErrRouteReferenceGone) || got != nil {
			t.Errorf("foreign take: %q, %v", got, err)
		}
		f.want("after foreign access", "a b c")
	})
}

// A reference lives for exactly 30 minutes by the clock of the database, and
// reading does not extend it.
func TestRouteReferencesExpire(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own := f.account()
		id := f.mustIssue(own, roomy, "a")[0]
		var life time.Duration
		if err := f.owner.QueryRow(t.Context(), `SELECT expires_at - issued_at FROM agent_route_references WHERE id = $1`, id).Scan(&life); err != nil || life != 30*time.Minute {
			t.Fatalf("life = %v, %v", life, err)
		}
		f.exec(`UPDATE agent_route_references SET issued_at = now() - interval '1 hour', expires_at = now() WHERE id = $1`, id)
		if _, err := f.RouteReference(f.as(own), own, RouteReferencePlace, 1, id); !errors.Is(err, ErrRouteReferenceGone) {
			t.Errorf("expired reference: %v", err)
		}
		if _, err := f.take(own, id); !errors.Is(err, ErrRouteReferenceGone) {
			t.Errorf("expired take: %v", err)
		}
		// It goes first, before a valid one that is older.
		tight := RouteReferenceLimits{PerAccount: 2, Total: 2}
		f.exec(`DELETE FROM agent_route_references`)
		f.mustIssue(own, tight, "older")
		late := f.mustIssue(own, tight, "late")[0]
		f.exec(`UPDATE agent_route_references SET expires_at = issued_at + interval '1 microsecond' WHERE id = $1`, late)
		f.mustIssue(own, tight, "new")
		f.want("expired first", "older new")
	})
}

// Every valid preview of an account has a label of its own, which another
// account can have as well.
func TestRoutePreviewLabels(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		seen := map[string]bool{}
		for range 40 {
			refs, err := f.IssueRouteReferences(f.as(own), own, RouteReferencePreview, 2, [][]byte{[]byte("a")})
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.RouteReference(f.as(own), own, RouteReferencePreview, 2, refs[0].ID)
			if err != nil || got.Label != refs[0].Label || !got.ExpiresAt.Equal(refs[0].ExpiresAt) || len(got.Label) != 3 {
				t.Fatalf("read %+v, issued %+v, %v", got, refs[0], err)
			}
			seen[got.Label] = true
		}
		var rows, labels int
		if err := f.owner.QueryRow(t.Context(), `SELECT count(*), count(DISTINCT label) FROM agent_route_references WHERE user_id = $1`, own).Scan(&rows, &labels); err != nil || rows != 32 || labels != rows {
			t.Errorf("%d previews, %d labels, %v", rows, labels, err)
		}
		if len(seen) < 33 {
			t.Errorf("a label returned at once: %d different ones", len(seen))
		}
		// All labels but one are taken.
		f.exec(`DELETE FROM agent_route_references`)
		f.exec(`INSERT INTO agent_route_references (id, user_id, kind, format_version, issued_at, expires_at, payload, payload_bytes, label)
			SELECT gen_random_uuid(), u::uuid, 'preview', 2, now(), now() + interval '1 minute', 'a', 1, substr($3, n / 100 + 1, 1) || lpad((n % 100)::text, 2, '0')
			FROM generate_series(1, $4::int - 1) n, unnest(ARRAY[$1, $2]) u`, own, other, routeLabelLetters, routeLabelCount)
		var refs []RouteReference
		err := pgx.BeginFunc(f.as(own), f.Pool, func(tx pgx.Tx) error {
			refs = make([]RouteReference, 1)
			return labelPreviewsTx(f.as(own), tx, own, refs)
		})
		if err != nil || refs[0].Label != "A00" {
			t.Errorf("last free label = %q, %v", refs[0].Label, err)
		}
	})
}

func TestRouteReferenceLimits(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		limits := RouteReferenceLimits{PerAccount: 3, Total: 5}
		for _, payload := range []string{"a1", "a2", "a3"} {
			f.mustIssue(own, limits, payload)
		}
		f.want("at the account's limit", "a1 a2 a3")
		if _, err := f.issue(own, limits, "x1", "x2", "x3", "x4"); !errors.Is(err, ErrRouteReferencesFull) {
			t.Errorf("group over the limit: %v", err)
		}
		f.want("a group that never fits displaces nothing", "a1 a2 a3")
		f.mustIssue(other, limits, "b1", "b2")
		f.want("at the limit of all", "a1 a2 a3 b1 b2")
		f.mustIssue(own, limits, "a4", "a5")
		f.want("the account's oldest go", "a3 b1 b2 a4 a5")
		f.mustIssue(other, limits, "b3")
		f.want("then the oldest of all", "b1 b2 a4 a5 b3")

		f.exec(`DELETE FROM agent_route_references`)
		bytes := RouteReferenceLimits{PerAccount: 10, Total: 10, MaxBytes: 2 * (routeReferenceOverhead + 10)}
		ten := func(name string) string { return name + strings.Repeat("-", 10-len(name)) }
		f.mustIssue(own, bytes, ten("a"))
		f.mustIssue(other, bytes, ten("b"))
		f.want("exactly the budget", ten("a")+" "+ten("b"))
		f.mustIssue(own, bytes, "c")
		f.want("over the budget", ten("b")+" c")
		if _, err := f.issue(own, bytes, strings.Repeat("x", 2*routeReferenceOverhead)); !errors.Is(err, ErrRouteReferencesFull) {
			t.Errorf("payload over the budget: %v", err)
		}
		f.want("a payload that never fits displaces nothing", ten("b")+" c")
	})
}

// The limits in use, filled by one account.
func TestRouteReferenceLimitsInUse(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own := f.account()
		for kind, want := range map[RouteReferenceKind]RouteReferenceLimits{
			RouteReferencePlace:   {PerAccount: 256, Total: 16_384},
			RouteReferencePreview: {PerAccount: 32, Total: 2_048, MaxBytes: 128 << 20},
		} {
			if got := routeReferenceKinds[kind].limits; got != want {
				t.Errorf("%s: limits %+v, want %+v", kind, got, want)
			}
			payloads := make([][]byte, want.PerAccount)
			for i := range payloads {
				payloads[i] = []byte("old")
			}
			for _, group := range [][][]byte{payloads, {[]byte("new")}} {
				if _, err := f.IssueRouteReferences(f.as(own), own, kind, 1, group); err != nil {
					t.Fatal(err)
				}
			}
			var all, fresh int
			if err := f.owner.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE payload = 'new') FROM agent_route_references WHERE user_id = $1 AND kind = $2`, own, kind).Scan(&all, &fresh); err != nil {
				t.Fatal(err)
			}
			if all != want.PerAccount || fresh != 1 {
				t.Errorf("%s: %d stored, %d of them new", kind, all, fresh)
			}
		}
	})
}

// Accounts that issue at the same time keep the limit of all together.
func TestRouteReferencesIssuedAtTheSameTime(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		limits := RouteReferenceLimits{PerAccount: 3, Total: 3}
		users := []string{f.account(), f.account(), f.account(), f.account()}
		for range 10 {
			var wg sync.WaitGroup
			for _, user := range users {
				wg.Go(func() {
					if _, err := f.issue(user, limits, "x", "y"); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			if n := len(strings.Fields(f.stored())); n > limits.Total {
				t.Fatalf("%d stored, at most %d allowed", n, limits.Total)
			}
		}
	})
}

// Another process that is stuck while issuing holds nobody up for long.
func TestRouteReferencesWaitBriefly(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own := f.account()
		stuck, err := f.owner.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stuck.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := stuck.Exec(t.Context(), `SELECT pg_advisory_xact_lock($1)`, LockRoutePlaceReferences); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(f.as(own), 20*time.Second)
		defer cancel()
		_, err = f.issueRouteReferences(ctx, own, RouteReferencePlace, 1, [][]byte{[]byte("a")}, roomy)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
			t.Fatalf("waited for the other process: %v", err)
		}
		f.want("nothing issued", "")
	})
}

// A candidate that somebody holds is neither waited for nor replaced by a
// younger one.
func TestRouteReferencesDoNotWaitForHeldRows(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		limits := RouteReferenceLimits{PerAccount: 2, Total: 3}
		f.mustIssue(own, limits, "a1")
		f.mustIssue(own, limits, "a2")
		f.mustIssue(other, limits, "b1")

		hold := func(sql string, args ...any) func() {
			t.Helper()
			tx, err := f.owner.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
				t.Fatal(err)
			}
			return func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }
		}
		refused := func(step, user, payload string) {
			t.Helper()
			ctx, cancel := context.WithTimeout(f.as(user), 5*time.Second)
			defer cancel()
			if _, err := f.issueRouteReferences(ctx, user, RouteReferencePlace, 1, [][]byte{[]byte(payload)}, limits); !errors.Is(err, ErrRouteReferencesFull) {
				t.Errorf("%s: %v", step, err)
			}
		}
		release := hold(`SELECT 1 FROM agent_route_references WHERE payload = 'a1' FOR UPDATE`)
		refused("own oldest held", own, "a3")
		refused("oldest of all held", other, "b2")
		release()
		// The deletion of an account holds its rows until it is done.
		release = hold(`DELETE FROM users WHERE id = $1`, own)
		refused("account being deleted", other, "b2")
		release()
		f.want("refused calls change nothing", "a1 a2 b1")
		f.mustIssue(other, limits, "b2")
		f.want("free again", "a2 b1 b2")
	})
}

func TestRouteReferencesEndWithTheAccount(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		id := f.mustIssue(own, roomy, "a")[0]
		f.mustIssue(other, roomy, "b")
		for _, state := range []string{"is_active = false", "is_active = true, deleted_at = now()", "is_active = false, purge_started_at = now()"} {
			f.exec(`UPDATE users SET `+state+` WHERE id = $1`, own)
			if _, err := f.issue(own, roomy, "late"); err == nil {
				t.Errorf("issued with %s", state)
			}
			if _, err := f.take(own, id); err == nil || errors.Is(err, ErrRouteReferenceGone) {
				t.Errorf("taken with %s: %v", state, err)
			}
		}
		f.want("account on its way out", "a b")
		f.exec(`DELETE FROM users WHERE id = $1`, own)
		f.want("account deleted", "b")
		if _, err := f.issue(own, roomy, "late"); err == nil {
			t.Error("issued for a deleted account")
		}
	})
}

func TestSweepRouteReferences(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own, other := f.account(), f.account()
		f.mustIssue(own, roomy, "valid")
		for _, user := range []string{own, other} {
			f.exec(`INSERT INTO agent_route_references (id, user_id, kind, format_version, issued_at, expires_at, payload, payload_bytes)
				SELECT gen_random_uuid(), $1, CASE WHEN n % 2 = 0 THEN 'place' ELSE 'preview' END, 1, now() - interval '1 hour', now(), 'x', 1
				FROM generate_series(1, $2::int) n`, user, routeReferenceSweepRows+3)
		}
		// Whoever issues has the kind; the sweep leaves it alone and does not wait.
		tx, err := f.owner.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock($1)`, LockRoutePlaceReferences); err != nil {
			t.Fatal(err)
		}
		left := func() (places, previews int) {
			t.Helper()
			if err := f.owner.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE kind = 'place'), count(*) FILTER (WHERE kind = 'preview') FROM agent_route_references`).Scan(&places, &previews); err != nil {
				t.Fatal(err)
			}
			return places, previews
		}
		if err := SweepRouteReferences(t.Context(), f.Pool); err != nil {
			t.Fatal(err)
		}
		if places, previews := left(); places != routeReferenceSweepRows+3 || previews != 0 {
			t.Errorf("while places are issued: %d places, %d previews left", places, previews)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := SweepRouteReferences(t.Context(), f.Pool); err != nil {
			t.Fatal(err)
		}
		f.want("after the sweep", "valid")
	})
}

func TestTakeRouteReference(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own := f.account()
		id := f.mustIssue(own, roomy, "a")[0]
		failed := errors.New("not saved")
		ctx := f.as(own)
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			if _, err := f.TakeRouteReferenceTx(ctx, tx, own, RouteReferencePlace, 1, id); err != nil {
				t.Error(err)
			}
			return failed
		}); !errors.Is(err, failed) {
			t.Error(err)
		}
		f.want("rolled back", "a")

		var wg sync.WaitGroup
		results := make([]error, 6)
		for i := range results {
			wg.Go(func() {
				payload, err := f.take(own, id)
				if err == nil && string(payload) != "a" {
					err = fmt.Errorf("payload %q", payload)
				}
				results[i] = err
			})
		}
		wg.Wait()
		taken := len(slices.DeleteFunc(slices.Clone(results), func(err error) bool { return errors.Is(err, ErrRouteReferenceGone) }))
		if taken != 1 || !slices.Contains(results, nil) {
			t.Errorf("takers = %v, want one", results)
		}
		f.want("taken", "")
	})
}

// The time a taker waits for the row counts.
func TestTakeRouteReferenceExpiresWhileWaiting(t *testing.T) {
	withRouteReferences(t, 0, func(t *testing.T, f referenceFixture, _ bool) {
		own := f.account()
		id := f.mustIssue(own, roomy, "a")[0]
		f.exec(`UPDATE agent_route_references SET expires_at = clock_timestamp() + interval '1500 milliseconds' WHERE id = $1`, id)
		holder, err := f.owner.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		if _, err := holder.Exec(t.Context(), `SELECT 1 FROM agent_route_references WHERE id = $1 FOR UPDATE`, id); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := f.take(own, id)
			done <- err
		}()
		var waited, expired bool
		for !expired {
			if err := f.owner.QueryRow(t.Context(), `
				SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%agent_route_references%'),
				       (SELECT expires_at <= clock_timestamp() FROM agent_route_references WHERE id = $1)`, id).Scan(&waited, &expired); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrRouteReferenceGone) {
			t.Errorf("take after the wait: %v (waited %t)", err, waited)
		}
		if !waited {
			t.Error("the taker did not wait, the test shows nothing")
		}
	})
}

// Tools and free queries have no way to the store, and making room for others
// shows neither whose references they are nor what they contain.
func TestRouteReferencesAreClosedToTools(t *testing.T) {
	refused := func(err error) bool {
		pg, ok := errors.AsType[*pgconn.PgError](err)
		return ok && pg.Code == "42501"
	}
	withRouteReferences(t, 5, func(t *testing.T, f referenceFixture, bound bool) {
		own := f.account()
		id := f.mustIssue(own, roomy, "a")[0]
		if _, err := testdb.OpenReadonly(t).Exec(t.Context(), `SELECT 1 FROM agent_route_references`); !refused(err) {
			t.Errorf("reader: %v", err)
		}
		if !bound {
			return
		}
		for name, ctx := range map[string]context.Context{"read tool": dbaccount.AsReadOnly(f.as(own)), "write tool": dbaccount.AsAgent(f.as(own))} {
			if _, err := f.RouteReference(ctx, own, RouteReferencePlace, 1, id); !refused(err) {
				t.Errorf("%s: %v", name, err)
			}
		}
		cleanup := dbaccount.System(t.Context(), dbaccount.Cleanup)
		for _, column := range []string{"payload", "user_id"} {
			if _, err := f.Pool.Exec(cleanup, `SELECT `+column+` FROM agent_route_references`); !refused(err) {
				t.Errorf("cleanup reads %s: %v", column, err)
			}
		}
		if _, err := f.Pool.Exec(cleanup, `UPDATE agent_route_references SET expires_at = expires_at + interval '1 day'`); !refused(err) {
			t.Errorf("cleanup extends: %v", err)
		}
	})
}
