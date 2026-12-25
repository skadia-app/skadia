package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

func setAccountProfileFields(t *testing.T, db *DB, account, zone string, heightCm *int) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `UPDATE users SET timezone = $2, height_cm = $3 WHERE id = $1`,
		account, zone, heightCm); err != nil {
		t.Fatal(err)
	}
}

func TestReadRequestAccountProfileReadsOnlyTheBoundAccount(t *testing.T) {
	db := &DB{Pool: newRequestTxTestPool(t, 2)}
	ctx := t.Context()
	accountA, accountB := insertTestUser(t, db), insertTestUser(t, db)
	height := 171
	setAccountProfileFields(t, db, accountA, "Pacific/Kiritimati", &height)
	// A zone that neither this process nor the database knows, and no height.
	setAccountProfileFields(t, db, accountB, "Mars/Olympus_Mons", nil)

	read := func(account string) requestAccountProfile {
		t.Helper()
		var profile requestAccountProfile
		err := db.withRequestTx(ctx, account, func(tx pgx.Tx, _ string) (err error) {
			profile, err = readRequestAccountProfile(ctx, tx)
			return err
		})
		if err != nil {
			t.Fatalf("profile of %s: %v", account, err)
		}
		return profile
	}
	wantA := func(got requestAccountProfile) {
		t.Helper()
		if got.TimeZone != "Pacific/Kiritimati" || got.Location == nil || got.Location.String() != "Pacific/Kiritimati" ||
			got.StoredTimeZone == nil || *got.StoredTimeZone != "Pacific/Kiritimati" ||
			got.HeightCm == nil || *got.HeightCm != 171 {
			t.Fatalf("profile of account A = %+v, want Pacific/Kiritimati and 171 cm", got)
		}
	}
	wantUTCWithoutHeight := func(name string, got requestAccountProfile) {
		t.Helper()
		if got.TimeZone != "UTC" || got.Location != time.UTC || got.HeightCm != nil {
			t.Fatalf("profile of %s = %+v, want UTC and no height", name, got)
		}
	}
	wantA(read(accountA))
	// The stored name stays what the account has, for rules of the database.
	unknownZone := read(accountB)
	wantUTCWithoutHeight("account B with an unknown zone", unknownZone)
	if unknownZone.StoredTimeZone == nil || *unknownZone.StoredTimeZone != "Mars/Olympus_Mons" {
		t.Fatalf("stored zone of account B = %v, want the name as stored", unknownZone.StoredTimeZone)
	}
	wantA(read(accountA))
	// The existing rule for the account zone: no account row means UTC. Only
	// the missing stored name tells such an account from one in UTC.
	withoutRow := read(uuid.NewString())
	wantUTCWithoutHeight("an account without a row", withoutRow)
	if withoutRow.StoredTimeZone != nil {
		t.Fatalf("stored zone of an account without a row = %q, want none", *withoutRow.StoredTimeZone)
	}

	// The pool reader of the account zone follows the same rule.
	for account, want := range map[string]string{accountA: "Pacific/Kiritimati", accountB: "UTC", uuid.NewString(): "UTC"} {
		if zone, err := ReadAccountTimeZone(ctx, db.Pool, account); err != nil || zone != want {
			t.Fatalf("ReadAccountTimeZone(%s) = %q, %v; want %q", account, zone, err, want)
		}
	}
	setAccountProfileFields(t, db, accountB, "UTC", nil)
	if inUTC := read(accountB); inUTC.StoredTimeZone == nil || *inUTC.StoredTimeZone != "UTC" {
		t.Fatalf("stored zone of an account in UTC = %v, want UTC", inUTC.StoredTimeZone)
	}
}

// Within a read snapshot the profile belongs to the same state of the database
// as everything else read there. The plain request transaction is the control.
func TestReadRequestAccountProfileFollowsTheSnapshot(t *testing.T) {
	db := &DB{Pool: newRequestTxTestPool(t, 2)}
	ctx := t.Context()
	account := insertTestUser(t, db)
	first, second := 171, 180
	readTwice := func(begin func(func(pgx.Tx, string) error) error) (before, after requestAccountProfile) {
		t.Helper()
		setAccountProfileFields(t, db, account, "Pacific/Kiritimati", &first)
		err := begin(func(tx pgx.Tx, _ string) (err error) {
			if before, err = readRequestAccountProfile(ctx, tx); err != nil {
				return err
			}
			setAccountProfileFields(t, db, account, "Etc/GMT+12", &second)
			after, err = readRequestAccountProfile(ctx, tx)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return before, after
	}

	before, after := readTwice(func(fn func(pgx.Tx, string) error) error {
		return db.withRequestReadSnapshot(ctx, account, fn)
	})
	if before.TimeZone != "Pacific/Kiritimati" || after.TimeZone != before.TimeZone ||
		after.HeightCm == nil || *after.HeightCm != first {
		t.Fatalf("snapshot read %+v, then %+v; want the first state twice", before, after)
	}
	before, after = readTwice(func(fn func(pgx.Tx, string) error) error {
		return db.withRequestTx(ctx, account, fn)
	})
	if before.TimeZone != "Pacific/Kiritimati" || after.TimeZone != "Etc/GMT+12" ||
		after.HeightCm == nil || *after.HeightCm != second {
		t.Fatalf("control read %+v, then %+v; want the change to be visible", before, after)
	}
}

// A refusal by the database is an error. UTC and a missing height stand only
// for an account that really has neither.
func TestReadRequestAccountProfileReturnsRefusals(t *testing.T) {
	db := &DB{Pool: newRequestTxTestPool(t, 1)}
	ctx := t.Context()
	account := insertTestUser(t, db)
	height := 171
	setAccountProfileFields(t, db, account, "Pacific/Kiritimati", &height)
	role := pgx.Identifier{dbrole.ForDatabase(dbrole.Request, db.Pool.Config().ConnConfig.Database)}.Sanitize()

	for _, tc := range []struct{ name, prepare, code string }{
		// The login of the pool owns the schema and is not the request role.
		{"outside the request role", `SELECT set_config('app.current_user_id', $1, true)`, "42501"},
		{"request role without an account", `SET LOCAL ROLE ` + role, "42501"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var args []any
			if strings.Contains(tc.prepare, "$1") {
				args = append(args, account)
			}
			if _, err := tx.Exec(ctx, tc.prepare, args...); err != nil {
				t.Fatal(err)
			}
			wantProfileRefusal(t, ctx, tx, tc.code)
		})
	}
	t.Run("row security on users after the installation", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `ALTER TABLE users ENABLE ROW LEVEL SECURITY`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, account); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+role); err != nil {
			t.Fatal(err)
		}
		wantProfileRefusal(t, ctx, tx, "0A000")
	})
}

func wantProfileRefusal(t *testing.T, ctx context.Context, tx pgx.Tx, code string) {
	t.Helper()
	profile, err := readRequestAccountProfile(ctx, tx)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != code {
		t.Fatalf("error = %v, want SQLSTATE %s", err, code)
	}
	if profile != (requestAccountProfile{}) {
		t.Fatalf("refused read returned %+v, want no profile", profile)
	}
}
