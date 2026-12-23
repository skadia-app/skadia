package migrations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// A new installation applies every migration to an empty database. Without
// DEV_AUTH the startup reconcile must remove the passwordless dev
// placeholder seeded by 000002_users, so the first visitor can create the
// admin account. Rows that later migrations seed for every existing account
// must not keep the placeholder alive, and no background sweep may pick it
// up.
func TestMigration_FreshInstallEntersBootstrapMode(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	if err := migrate.Run(ctx, db.Pool); err != nil {
		t.Fatalf("migrate new database: %v", err)
	}

	res, err := db.ReconcileDevAuthUser(ctx, false)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(false): %v", err)
	}
	if res != database.DevUserReconcileDeleted {
		// Name the tables that still refer to the placeholder.
		t.Fatalf("got result %q, want %q; rows of the dev placeholder: %v",
			res, database.DevUserReconcileDeleted, devPlaceholderReferences(t, db))
	}

	var users, checks int
	if err := db.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM users),
		(SELECT count(*) FROM workshop_takeover_checks)`).Scan(&users, &checks); err != nil {
		t.Fatal(err)
	}
	if users != 0 || checks != 0 {
		t.Fatalf("after reconcile: %d users, %d takeover checks; want none", users, checks)
	}

	// The public auth configuration offers creating the first admin.
	h := auth.NewHandler(db, &config.Config{}, nil, nil, nil, ctx)
	rec := httptest.NewRecorder()
	h.AuthConfig(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	var body struct {
		BootstrapMode bool `json:"bootstrap_mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("auth config: status %d, body %s, err %v", rec.Code, rec.Body, err)
	}
	if !body.BootstrapMode {
		t.Fatal("a new installation must offer creating the first admin")
	}

	// The automatic workshop switch finds no account to start a job for.
	if n, err := db.EnsureWorkshopTakeoverJobs(ctx, 50); err != nil || n != 0 {
		t.Fatalf("takeover jobs started: %d, err %v; want none", n, err)
	}

	// With DEV_AUTH the dev user is created again and, like every new
	// account, is due for the automatic workshop switch.
	if res, err := db.ReconcileDevAuthUser(ctx, true); err != nil || res != database.DevUserReconcileEnsured {
		t.Fatalf("ReconcileDevAuthUser(true) = %q, %v", res, err)
	}
	if n, err := db.EnsureWorkshopTakeoverJobs(ctx, 50); err != nil || n != 1 {
		t.Fatalf("takeover jobs started for the dev user: %d, err %v; want 1", n, err)
	}
}

// devPlaceholderReferences lists table.column for every foreign key to
// users that holds a row of the dev placeholder.
func devPlaceholderReferences(t *testing.T, db *database.DB) []string {
	t.Helper()
	ctx := t.Context()
	rows, err := db.Pool.Query(ctx, `SELECT format('%I.%I', n.nspname, cl.relname), format('%I', a.attname)
		FROM pg_constraint c
		JOIN pg_class cl ON cl.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = cl.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY(c.conkey)
		WHERE c.contype = 'f' AND c.confrelid = 'users'::regclass
		  AND cl.relkind IN ('r', 'p') AND NOT cl.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	type ref struct{ table, column string }
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.table, &r.column); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, r := range refs {
		var has bool
		if err := db.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+r.table+" WHERE "+r.column+" = $1)",
			database.DevAuthUserID).Scan(&has); err != nil {
			t.Fatal(err)
		}
		if has {
			found = append(found, r.table+"."+r.column)
		}
	}
	return found
}
