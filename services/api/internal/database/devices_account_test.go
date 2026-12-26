package database

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// pushDeviceTestPool returns a pool whose idle sessions have no rights on the
// push device table, so every statement must go through the request binding.
// params are added to the session settings of each connection.
func pushDeviceTestPool(t *testing.T, fixture *pgxpool.Pool, conns int32, params map[string]string) *pgxpool.Pool {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = conns
	maps.Copy(cfg.ConnConfig.RuntimeParams, params)
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// pushDeviceTestAccounts creates n accounts that are removed after the test.
func pushDeviceTestAccounts(t *testing.T, fixture *pgxpool.Pool, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = uuid.NewString()
		if _, err := fixture.Exec(t.Context(),
			`INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := fixture.Exec(ctx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, ids); err != nil {
			t.Error(err)
		}
	})
	return ids
}

// pushDeviceRow is the stored registration of a token, read as the owner.
type pushDeviceRow struct {
	ID, Account, Platform, Name string
	Created, Used               time.Time
}

func pushDeviceTestRow(t *testing.T, fixture *pgxpool.Pool, token string) *pushDeviceRow {
	t.Helper()
	rows, err := fixture.Query(t.Context(), `SELECT id::text, user_id::text, platform, device_name, created_at, COALESCE(last_used_at, 'epoch')
		FROM device_tokens WHERE token = $1`, token)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pushDeviceRow, error) {
		var r pushDeviceRow
		return r, row.Scan(&r.ID, &r.Account, &r.Platform, &r.Name, &r.Created, &r.Used)
	})
	if err != nil || len(found) > 1 {
		t.Fatalf("token must have at most one registration: %d (%v)", len(found), err)
	}
	if len(found) == 0 {
		return nil
	}
	return &found[0]
}

func TestPushDevicesAreBoundToTheirAccount(t *testing.T) {
	fixture := testdb.Open(t)
	ids := pushDeviceTestAccounts(t, fixture, 2)
	a, b := ids[0], ids[1]
	// One connection: every call below reuses the session of the one before.
	pool := pushDeviceTestPool(t, fixture, 1, nil)
	db := &DB{Pool: pool}
	ctx := t.Context()
	token, other := "synthetic-"+uuid.NewString(), "synthetic-"+uuid.NewString()
	idle := func() {
		t.Helper()
		var account string
		var direct bool
		if err := pool.QueryRow(ctx, `SELECT COALESCE(current_setting('app.current_user_id', true), ''),
			has_any_column_privilege(current_user, 'public.device_tokens', 'SELECT')`).Scan(&account, &direct); err != nil {
			t.Fatal(err)
		}
		if account != "" || direct {
			t.Fatalf("idle session keeps an account or direct access: account=%t direct=%t", account != "", direct)
		}
	}
	register := func(account, token, platform, name string) {
		t.Helper()
		if err := db.RegisterDevice(ctx, account, token, platform, name); err != nil {
			t.Fatal(err)
		}
		idle()
	}
	tokens := func(account string) []string {
		t.Helper()
		devices, err := db.ListDevices(ctx, account)
		if err != nil {
			t.Fatal(err)
		}
		idle()
		listed := make([]string, len(devices))
		for i, d := range devices {
			if d.UserID != account {
				t.Fatal("device list contains a different account")
			}
			listed[i] = d.Token
		}
		return listed
	}
	wantTokens := func(account string, want ...string) {
		t.Helper()
		got := tokens(account)
		if len(got) != len(want) {
			t.Fatalf("device list has %d entries, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("device list entry %d differs", i)
			}
		}
	}

	// A new token belongs to the registering account.
	register(a, token, "ios", "First phone")
	first := pushDeviceTestRow(t, fixture, token)
	if first == nil || first.Account != a || first.Platform != "ios" || first.Name != "First phone" {
		t.Fatalf("new registration: %+v", first)
	}
	devices, err := db.ListDevices(ctx, a)
	if err != nil || len(devices) != 1 || devices[0].ID != first.ID || devices[0].Token != token ||
		devices[0].Platform != "ios" || devices[0].DeviceName == nil || *devices[0].DeviceName != "First phone" ||
		!devices[0].CreatedAt.Equal(first.Created) || devices[0].LastUsedAt == nil {
		t.Fatalf("listed registration: %+v (%v)", devices, err)
	}
	// Age the row so that kept and fresh times can be told apart.
	if _, err := fixture.Exec(ctx, `UPDATE device_tokens SET created_at = created_at - interval '1 day',
		last_used_at = last_used_at - interval '1 day' WHERE token = $1`, token); err != nil {
		t.Fatal(err)
	}
	aged := pushDeviceTestRow(t, fixture, token)

	// The same account again: the registration stays, name and last use change.
	register(a, token, "android", "Renamed phone")
	renewed := pushDeviceTestRow(t, fixture, token)
	if renewed.ID != first.ID || !renewed.Created.Equal(aged.Created) || renewed.Platform != "ios" ||
		renewed.Name != "Renamed phone" || !renewed.Used.After(aged.Used) || renewed.Account != a {
		t.Fatalf("renewed registration: %+v, before %+v", renewed, aged)
	}

	// Another account: the registration belongs to the account that
	// registered it last.
	register(b, token, "android", "Other phone")
	taken := pushDeviceTestRow(t, fixture, token)
	if taken.Account != b || taken.ID == first.ID || !taken.Created.After(aged.Created) ||
		taken.Platform != "android" || taken.Name != "Other phone" {
		t.Fatalf("registration of the other account: %+v", taken)
	}
	wantTokens(a)
	wantTokens(b, token)
	// The first account cannot remove it, whichever ID it uses.
	for _, id := range []string{first.ID, taken.ID} {
		if err := db.DeleteDevice(ctx, id, a); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("removing a registration of another account: %v", err)
		}
		idle()
	}
	if kept := pushDeviceTestRow(t, fixture, token); kept == nil || kept.ID != taken.ID {
		t.Fatalf("registration of the other account changed: %+v", kept)
	}

	// Back to the first account.
	register(a, token, "ios", "First phone again")
	back := pushDeviceTestRow(t, fixture, token)
	if back.Account != a || back.ID == first.ID || back.ID == taken.ID || back.Platform != "ios" {
		t.Fatalf("registration after the return: %+v", back)
	}

	// Lists hold only own registrations, newest first, call after call on
	// the same connection.
	register(b, other, "android", "Second phone")
	older := "synthetic-" + uuid.NewString()
	register(a, older, "android", "Old tablet")
	if _, err := fixture.Exec(ctx, `UPDATE device_tokens SET created_at = created_at - interval '2 days' WHERE token = $1`, older); err != nil {
		t.Fatal(err)
	}
	wantTokens(a, token, older)
	wantTokens(b, other)
	wantTokens(a, token, older)

	// Invalid input changes nothing and fails as before.
	if err := db.RegisterDevice(ctx, a, "synthetic-"+uuid.NewString(), "desktop", "Unknown"); err == nil {
		t.Fatal("an unknown platform must be refused")
	} else if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
		t.Fatalf("unknown platform: %v", err)
	}
	idle()
	for _, account := range []string{"", "not-an-account", uuid.Nil.String()} {
		if err := db.RegisterDevice(ctx, account, other, "ios", "No account"); err == nil {
			t.Fatal("a registration without a valid account must fail")
		}
		if _, err := db.ListDevices(ctx, account); err == nil {
			t.Fatal("a list without a valid account must fail")
		}
		if err := db.DeleteDevice(ctx, back.ID, account); err == nil || errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("removing without a valid account must fail: %v", err)
		}
	}
	if kept := pushDeviceTestRow(t, fixture, other); kept == nil || kept.Account != b || kept.Name != "Second phone" {
		t.Fatalf("registration changed by a call without account: %+v", kept)
	}

	// An account removes its own registration; a missing one is reported.
	if err := db.DeleteDevice(ctx, back.ID, a); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteDevice(ctx, back.ID, a); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("removing a missing registration: %v", err)
	}
	wantTokens(a, older)
	if devices, err := db.ListDevices(ctx, pushDeviceTestAccounts(t, fixture, 1)[0]); err != nil || devices != nil {
		t.Fatalf("an account without registrations: %v (%v)", devices, err)
	}

	// Deleting an account removes its registrations.
	if _, err := fixture.Exec(ctx, `DELETE FROM users WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if pushDeviceTestRow(t, fixture, other) != nil {
		t.Fatal("registration outlived its account")
	}
}

// Two sessions meet on one token. The first keeps its transaction open until
// the second one waits for it, then commits or rolls back. Whatever the
// order, the token has at most one registration afterwards, and it belongs
// to one account.
func TestPushDeviceRegistrationsWithTwoSessions(t *testing.T) {
	fixture := testdb.Open(t)
	// A server may default to a stricter isolation level than registering
	// and removing need; they must not depend on the default.
	db := &DB{Pool: pushDeviceTestPool(t, fixture, 2, map[string]string{"default_transaction_isolation": "serializable"})}
	type session struct {
		a, b, token string
		held        *pushDeviceRow // registration before the two sessions start
	}
	// Steps of the first session, inside its open transaction.
	registerAs := func(account func(session) string, platform, name string) func(*testing.T, pgx.Tx, session) {
		return func(t *testing.T, tx pgx.Tx, s session) {
			testdb.SetRequestAccount(t, tx, account(s))
			if _, err := tx.Exec(t.Context(), `SELECT public.skadia_register_push_device($1, $2, $3)`, s.token, platform, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeAccount := func(account func(session) string) func(*testing.T, pgx.Tx, session) {
		return func(t *testing.T, tx pgx.Tx, s session) {
			if _, err := tx.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, account(s)); err != nil {
				t.Fatal(err)
			}
		}
	}
	accountA := func(s session) string { return s.a }
	accountB := func(s session) string { return s.b }
	// Steps of the second session, through the calls of the application.
	register := func(account func(session) string) func(context.Context, session) error {
		return func(ctx context.Context, s session) error {
			return db.RegisterDevice(ctx, account(s), s.token, "android", "Second request")
		}
	}
	for _, tc := range []struct {
		name     string
		heldBy   func(session) string // account that holds the token beforehand
		first    func(*testing.T, pgx.Tx, session)
		rollback bool
		second   func(context.Context, session) error
		wantErr  string               // "", "missing", or an SQLSTATE
		owner    func(session) string // account of the registration afterwards, nil for none
		platform string
		name2    string
		// Relation to the earlier IDs: "kept" is the registration from before
		// both sessions, "first" the one the first session wrote, "fresh" neither.
		id string
	}{
		{name: "unknown token, two accounts", first: registerAs(accountA, "ios", "First request"),
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "token of the second account, first account first", heldBy: accountB, first: registerAs(accountA, "ios", "First request"),
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "token of the first account, first account first", heldBy: accountA, first: registerAs(accountA, "android", "First request"),
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "same account twice, unknown token", first: registerAs(accountA, "ios", "First request"),
			second: register(accountA), owner: accountA, platform: "ios", name2: "Second request", id: "first"},
		{name: "same account twice, known token", heldBy: accountA, first: registerAs(accountA, "android", "First request"),
			second: register(accountA), owner: accountA, platform: "ios", name2: "Second request", id: "kept"},
		{name: "first session rolls back, unknown token", first: registerAs(accountA, "ios", "First request"), rollback: true,
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "first session rolls back, token of the second account", heldBy: accountB, first: registerAs(accountA, "android", "First request"), rollback: true,
			second: register(accountB), owner: accountB, platform: "ios", name2: "Second request", id: "kept"},
		{name: "registration by another account while the holder removes its own", heldBy: accountB, first: registerAs(accountA, "android", "First request"),
			second:  func(ctx context.Context, s session) error { return db.DeleteDevice(ctx, s.held.ID, s.b) },
			wantErr: "missing", owner: accountA, platform: "android", name2: "First request", id: "first"},
		{name: "removal while another account registers", heldBy: accountA,
			first: func(t *testing.T, tx pgx.Tx, s session) {
				testdb.SetRequestAccount(t, tx, s.a)
				if tag, err := tx.Exec(t.Context(), `DELETE FROM device_tokens WHERE id = $1`, s.held.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("first session could not remove its registration: %v (%v)", tag, err)
				}
			},
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "holder is deleted, then another account registers", heldBy: accountA, first: removeAccount(accountA),
			second: register(accountB), owner: accountB, platform: "android", name2: "Second request", id: "fresh"},
		{name: "registration by another account, then the earlier holder is deleted", heldBy: accountA, first: registerAs(accountB, "android", "First request"),
			second: func(ctx context.Context, s session) error {
				_, err := fixture.Exec(ctx, `DELETE FROM users WHERE id = $1`, s.a)
				return err
			},
			owner: accountB, platform: "android", name2: "First request", id: "first"},
		{name: "own account is deleted, then the registration", first: removeAccount(accountA),
			second: register(accountA), wantErr: "23503"},
		{name: "registration, then the own account is deleted", first: registerAs(accountA, "ios", "First request"),
			second: func(ctx context.Context, s session) error {
				_, err := fixture.Exec(ctx, `DELETE FROM users WHERE id = $1`, s.a)
				return err
			}},
		{name: "stricter isolation level in the second session", first: registerAs(accountA, "ios", "First request"),
			second: func(ctx context.Context, s session) error {
				return pgx.BeginTxFunc(ctx, fixture, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
					role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
					if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, s.b); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `SELECT public.skadia_register_push_device($1, 'android', 'Second request')`, s.token)
					return err
				})
			},
			wantErr: "40001", owner: accountA, platform: "ios", name2: "First request", id: "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := pushDeviceTestAccounts(t, fixture, 2)
			s := session{a: ids[0], b: ids[1], token: "synthetic-" + uuid.NewString()}
			if tc.heldBy != nil {
				if _, err := fixture.Exec(t.Context(), `INSERT INTO device_tokens (user_id, token, platform, device_name, created_at)
					VALUES ($1, $2, 'ios', 'Earlier request', now() - interval '1 day')`, tc.heldBy(s), s.token); err != nil {
					t.Fatal(err)
				}
				s.held = pushDeviceTestRow(t, fixture, s.token)
			}

			tx, err := fixture.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			pid := tx.Conn().PgConn().PID()
			tc.first(t, tx, s)
			// The ID the first session wrote, as far as it can see one.
			var firstID string
			if err := tx.QueryRow(t.Context(), `SELECT COALESCE((SELECT id::text FROM public.device_tokens WHERE token = $1), '')`, s.token).Scan(&firstID); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tc.second(ctx, s) }()
			// Wait until the second session is blocked by the first one.
			for blocked := false; !blocked; {
				select {
				case err := <-done:
					t.Fatalf("second session did not wait for the first: %v", err)
				case <-ctx.Done():
					t.Fatal("second session never waited for the first")
				case <-time.After(20 * time.Millisecond):
				}
				if err := fixture.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
					WHERE datname = current_database() AND pid <> $1 AND pg_blocking_pids(pid) @> ARRAY[$1::int])`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
			}
			if tc.rollback {
				err = tx.Rollback(t.Context())
			} else {
				err = tx.Commit(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			err = <-done
			switch pgErr, _ := errors.AsType[*pgconn.PgError](err); {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("second session failed: %v", err)
			case tc.wantErr == "missing" && !errors.Is(err, pgx.ErrNoRows):
				t.Fatalf("second session must find no registration to remove: %v", err)
			case tc.wantErr != "" && tc.wantErr != "missing" && (pgErr == nil || pgErr.Code != tc.wantErr):
				t.Fatalf("second session must fail with %s: %v", tc.wantErr, err)
			}

			row := pushDeviceTestRow(t, fixture, s.token)
			if tc.owner == nil {
				if row != nil {
					t.Fatalf("no registration may be left: %+v", row)
				}
				return
			}
			if row == nil || row.Account != tc.owner(s) || row.Platform != tc.platform || row.Name != tc.name2 {
				t.Fatalf("registration afterwards: %+v", row)
			}
			switch tc.id {
			case "kept":
				if row.ID != s.held.ID || !row.Created.Equal(s.held.Created) {
					t.Fatalf("registration must keep its ID and creation time: %+v, before %+v", row, s.held)
				}
			case "first":
				if firstID == "" || row.ID != firstID || (s.held != nil && row.ID == s.held.ID) {
					t.Fatalf("registration must be the one of the first request: %+v, before %+v", row, s.held)
				}
			case "fresh":
				if row.ID == firstID || (s.held != nil && (row.ID == s.held.ID || !row.Created.After(s.held.Created))) {
					t.Fatalf("registration must be a new one: %+v, before %+v", row, s.held)
				}
			}
		})
	}
}
