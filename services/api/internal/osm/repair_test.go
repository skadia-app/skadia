package osm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

const repairTestLockKey int64 = 0x6669747069705f7f

// repairTestSchema creates a scratch schema the role skadia_readonly can
// use and runs stmts in it (%s stands for the schema).
func repairTestSchema(t *testing.T, stmts ...string) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	var hasRole bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly')`).Scan(&hasRole); err != nil {
		t.Fatal(err)
	}
	if !hasRole {
		t.Skip("role skadia_readonly missing")
	}
	schema := fmt.Sprintf("osm_repair_test_%d", time.Now().UnixNano())
	all := append([]string{"CREATE SCHEMA %s", "GRANT USAGE ON SCHEMA %s TO skadia_readonly"}, stmts...)
	for _, stmt := range all {
		stmt = strings.ReplaceAll(stmt, "%s", schema)
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	})
	return ctx, pool, schema
}

// repairTestThings is a table with what the repair must keep: a serial
// column, an identity column, a generated column, NOT NULL, CHECK, a
// unique index, a plain index, storage options, a comment, row security,
// and grants (one grantable, one to PUBLIC).
var repairTestThings = []string{
	`CREATE TABLE %s.osm_things (
		way_id bigserial,
		id integer GENERATED ALWAYS AS IDENTITY,
		osm_id bigint NOT NULL,
		kind text CHECK (kind IN ('a', 'b')),
		name text,
		name_len integer GENERATED ALWAYS AS (length(name)) STORED) WITH (fillfactor = 90)`,
	"INSERT INTO %s.osm_things (osm_id, kind, name) VALUES (10, 'a', 'one'), (20, 'b', 'three'), (30, 'a', NULL)",
	"CREATE UNIQUE INDEX osm_things_osm_id_key ON %s.osm_things (osm_id)",
	"CREATE INDEX osm_things_kind_idx ON %s.osm_things (kind) WHERE name IS NOT NULL",
	"COMMENT ON TABLE %s.osm_things IS 'things'",
	"ALTER TABLE %s.osm_things ENABLE ROW LEVEL SECURITY",
	"GRANT SELECT ON %s.osm_things TO skadia_readonly WITH GRANT OPTION",
	"GRANT SELECT ON %s.osm_things TO PUBLIC",
}

var repairTestIndexes = []RequiredIndex{
	{Name: "osm_things_osm_id_key", Table: "osm_things", Unique: true, Body: "USING btree (osm_id)"},
}

func repairTestOptions(schema string, indexes []RequiredIndex) repairOptions {
	opts := defaultRepairOptions()
	opts.schema = schema
	opts.indexes = indexes
	opts.lockKey = repairTestLockKey
	opts.lockWait = 2 * time.Second
	opts.lockTimeout = 2 * time.Second
	opts.lockAttempts = 2
	return opts
}

func relOID(t *testing.T, ctx context.Context, pool *pgxpool.Pool, rel string) uint32 {
	t.Helper()
	var oid uint32
	if err := pool.QueryRow(ctx, "SELECT $1::regclass::oid", rel).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func relExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool, rel string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", rel).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func wantSQLState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, stmt, code string) {
	t.Helper()
	_, err := pool.Exec(ctx, stmt)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("%s: err = %v, want SQLSTATE %s", stmt, err, code)
	}
}

func TestRepairCorruptedTable_DropRenameKeepsTableProperties(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t, repairTestThings...)
	qualified := schema + ".osm_things"
	oldOID := relOID(t, ctx, pool, qualified)
	opts := repairTestOptions(schema, repairTestIndexes)
	opts.forceDropRename = true

	before, after, err := repairCorruptedTableWith(ctx, pool, "osm_things", opts)
	if err != nil {
		t.Fatal(err)
	}
	if before != 3 || after != 3 {
		t.Fatalf("rows before/after = %d/%d, want 3/3", before, after)
	}
	if relOID(t, ctx, pool, qualified) == oldOID {
		t.Fatal("the table was not replaced; the DROP + RENAME path did not run")
	}
	if relExists(t, ctx, pool, qualified+"_repair") {
		t.Error("repair table left behind")
	}

	// Serial default and owned sequence, identity, generated column.
	var wayID int64
	var id, nameLen int
	if err := pool.QueryRow(ctx, "INSERT INTO "+qualified+" (osm_id, kind, name) VALUES (40, 'b', 'four') RETURNING way_id, id, name_len").Scan(&wayID, &id, &nameLen); err != nil {
		t.Fatalf("insert without way_id/id after repair: %v", err)
	}
	if wayID != 4 || id != 4 || nameLen != 4 {
		t.Errorf("new row way_id/id/name_len = %d/%d/%d, want 4/4/4", wayID, id, nameLen)
	}
	var seq *string
	if err := pool.QueryRow(ctx, "SELECT pg_get_serial_sequence($1, 'way_id')", qualified).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if seq == nil {
		t.Error("way_id sequence is not owned by the repaired table")
	}

	wantSQLState(t, ctx, pool, "INSERT INTO "+qualified+" (osm_id, kind) VALUES (NULL, 'a')", "23502")
	wantSQLState(t, ctx, pool, "INSERT INTO "+qualified+" (osm_id, kind) VALUES (50, 'z')", "23514")
	wantSQLState(t, ctx, pool, "INSERT INTO "+qualified+" (osm_id, kind) VALUES (10, 'a')", "23505")

	var (
		kindIdx, rls, publicSelect, grantable bool
		owner, comment                        string
		reloptions                            []string
	)
	if err := pool.QueryRow(ctx, `
		SELECT to_regclass($2 || '.osm_things_kind_idx') IS NOT NULL,
		       c.relrowsecurity, pg_get_userbyid(c.relowner), obj_description(c.oid, 'pg_class'),
		       COALESCE(c.reloptions, '{}'),
		       has_table_privilege('public', c.oid, 'SELECT'),
		       has_table_privilege('skadia_readonly', c.oid, 'SELECT WITH GRANT OPTION')
		FROM pg_class c WHERE c.oid = $1::regclass`, qualified, schema).Scan(
		&kindIdx, &rls, &owner, &comment, &reloptions, &publicSelect, &grantable); err != nil {
		t.Fatal(err)
	}
	var wantOwner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&wantOwner); err != nil {
		t.Fatal(err)
	}
	if !kindIdx || !rls || owner != wantOwner || comment != "things" || len(reloptions) != 1 || reloptions[0] != "fillfactor=90" ||
		!publicSelect || !grantable {
		t.Errorf("properties after repair: kind index %t, row security %t, owner %q, comment %q, reloptions %v, PUBLIC select %t, grantable %t",
			kindIdx, rls, owner, comment, reloptions, publicSelect, grantable)
	}
}

func TestRepairCorruptedTable_DropRenameRestoresPrimaryKey(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t,
		"CREATE TABLE %s.osm_links (osm_id bigint, region_id text, PRIMARY KEY (osm_id, region_id))",
		"INSERT INTO %s.osm_links VALUES (1, 'x'), (2, 'x')",
	)
	qualified := schema + ".osm_links"
	opts := repairTestOptions(schema, nil)
	opts.forceDropRename = true
	if _, _, err := repairCorruptedTableWith(ctx, pool, "osm_links", opts); err != nil {
		t.Fatal(err)
	}
	var def string
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid = $1::regclass AND contype = 'p'`, qualified).Scan(&def); err != nil {
		t.Fatalf("primary key missing after repair: %v", err)
	}
	if def != "PRIMARY KEY (osm_id, region_id)" {
		t.Errorf("primary key = %q", def)
	}
	wantSQLState(t, ctx, pool, "INSERT INTO "+qualified+" VALUES (1, 'x')", "23505")
}

func TestRepairCorruptedTable_IdentityNeverCalled(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t,
		"CREATE TABLE %s.osm_ids (id bigint GENERATED BY DEFAULT AS IDENTITY, v text)",
		// Explicit ids: the identity sequence is never called (is_called = false).
		"INSERT INTO %s.osm_ids (id, v) VALUES (5, 'a'), (7, 'b')",
	)
	opts := repairTestOptions(schema, nil)
	opts.forceDropRename = true
	if _, _, err := repairCorruptedTableWith(ctx, pool, "osm_ids", opts); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, "INSERT INTO "+schema+".osm_ids (v) VALUES ('c') RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != 8 {
		t.Errorf("new identity value = %d, want 8 (after the largest copied id)", id)
	}

	// An empty table with an unused sequence: nothing to carry over.
	ctx, pool, schema = repairTestSchema(t, "CREATE TABLE %s.osm_ids (id bigint GENERATED ALWAYS AS IDENTITY, v text)")
	opts = repairTestOptions(schema, nil)
	opts.forceDropRename = true
	if _, _, err := repairCorruptedTableWith(ctx, pool, "osm_ids", opts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO "+schema+".osm_ids (v) VALUES ('c') RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != 1 {
		t.Errorf("new identity value on the empty table = %d, want 1", id)
	}
}

func TestRepairCorruptedTable_DependentViewKeepsOriginal(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t, append(repairTestThings,
		"CREATE VIEW %s.osm_things_view AS SELECT osm_id FROM %s.osm_things")...)
	qualified := schema + ".osm_things"
	oldOID := relOID(t, ctx, pool, qualified)
	opts := repairTestOptions(schema, repairTestIndexes)
	opts.forceDropRename = true

	_, _, err := repairCorruptedTableWith(ctx, pool, "osm_things", opts)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "2BP01" {
		t.Fatalf("repair err = %v, want dependent_objects_still_exist", err)
	}
	if relOID(t, ctx, pool, qualified) != oldOID {
		t.Error("the original table was replaced")
	}
	if relExists(t, ctx, pool, qualified+"_repair") {
		t.Error("repair table left behind")
	}
	var seq *string
	if err := pool.QueryRow(ctx, "SELECT pg_get_serial_sequence($1, 'way_id')", qualified).Scan(&seq); err != nil || seq == nil {
		t.Errorf("way_id sequence not owned by the original any more: %v", err)
	}
}

func TestRepairCorruptedTable_TruncatePathKeepsRows(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t, repairTestThings...)
	qualified := schema + ".osm_things"
	oldOID := relOID(t, ctx, pool, qualified)
	before, after, err := repairCorruptedTableWith(ctx, pool, "osm_things", repairTestOptions(schema, repairTestIndexes))
	if err != nil {
		t.Fatal(err)
	}
	if before != 3 || after != 3 {
		t.Fatalf("rows before/after = %d/%d, want 3/3", before, after)
	}
	if relOID(t, ctx, pool, qualified) != oldOID {
		t.Error("the TRUNCATE path replaced the table")
	}
	var n, maxID int
	if err := pool.QueryRow(ctx, "SELECT count(*), max(id) FROM "+qualified).Scan(&n, &maxID); err != nil {
		t.Fatal(err)
	}
	if n != 3 || maxID != 3 {
		t.Errorf("rows/max id after repair = %d/%d, want 3/3", n, maxID)
	}
	if relExists(t, ctx, pool, qualified+"_repair") {
		t.Error("repair table left behind")
	}
}

// The repair takes the maintenance lock when it is free or gets free during
// the wait, also when the wait itself got no connection from the pool.
func TestMaintenanceLockForRepair(t *testing.T) {
	ctx := t.Context()
	// Only the lock settings of the options matter here.
	lockOptions := func(wait time.Duration) repairOptions {
		opts := repairTestOptions("unused", nil)
		opts.lockWait = wait
		return opts
	}
	// held requires that the repair got the lock and releases it when the
	// test ends, also a failed one: a pool does not close while a
	// connection is out.
	held := func(t *testing.T, lock *dbutil.SessionLock) {
		t.Helper()
		if lock == nil {
			t.Fatal("repair goes on without the lock")
		}
		t.Cleanup(func() { lock.Unlock() })
		if ok, err := lock.Held(ctx); err != nil || !ok {
			t.Fatalf("lock held by the repair session = %v, %v; want true", ok, err)
		}
	}

	t.Run("free", func(t *testing.T) {
		pool := testdb.Open(t)
		opts := lockOptions(0)
		lock, err := maintenanceLockForRepair(ctx, pool, opts)
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("released during the wait", func(t *testing.T) {
		pool := testdb.Open(t)
		opts := lockOptions(30 * time.Second)
		holder, err := dbutil.TrySessionLock(ctx, pool, opts.lockKey, "holder")
		if err != nil || holder == nil {
			t.Fatalf("holder: %v, %v", holder, err)
		}
		time.AfterFunc(200*time.Millisecond, func() { holder.Unlock() })
		lock, err := maintenanceLockForRepair(ctx, pool, opts)
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("pool without a free connection during the wait", func(t *testing.T) {
		cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		only, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		opts := lockOptions(100 * time.Millisecond)
		// The connection comes back only after the wait has ended.
		time.AfterFunc(400*time.Millisecond, only.Release)
		lock, err := maintenanceLockForRepair(ctx, pool, opts)
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("kept by another session", func(t *testing.T) {
		pool := testdb.Open(t)
		opts := lockOptions(100 * time.Millisecond)
		holder, err := dbutil.TrySessionLock(ctx, pool, opts.lockKey, "holder")
		if err != nil || holder == nil {
			t.Fatalf("holder: %v, %v", holder, err)
		}
		defer holder.Unlock()
		lock, err := maintenanceLockForRepair(ctx, pool, opts)
		if lock != nil {
			defer lock.Unlock()
		}
		if err != nil || lock != nil {
			t.Fatalf("lock while another session keeps it = %v, %v; want nil without an error", lock, err)
		}
	})
}

func TestRepairCorruptedTable_BoundedWaitForMaintenanceLock(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t, repairTestThings...)
	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", repairTestLockKey); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", repairTestLockKey); err != nil {
			t.Errorf("release advisory lock: %v", err)
		}
	}()

	opts := repairTestOptions(schema, repairTestIndexes)
	opts.lockWait = 500 * time.Millisecond
	opts.forceDropRename = true
	start := time.Now()
	if _, _, err := repairCorruptedTableWith(ctx, pool, "osm_things", opts); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Errorf("repair took %v, want a wait of about 500ms for the lock", waited)
	}
	if !relExists(t, ctx, pool, schema+".osm_things_osm_id_key") {
		t.Error("unique index not rebuilt without the lock")
	}
}

func TestRepairCorruptedTable_MissingRequiredUniqueIndexFails(t *testing.T) {
	ctx, pool, schema := repairTestSchema(t,
		"CREATE TABLE %s.osm_dups (osm_id bigint, name text)",
		"INSERT INTO %s.osm_dups VALUES (1, 'a'), (1, 'b')",
	)
	required := []RequiredIndex{{Name: "osm_dups_osm_id_key", Table: "osm_dups", Unique: true, Body: "USING btree (osm_id)"}}
	opts := repairTestOptions(schema, required)
	opts.forceDropRename = true
	_, _, err := repairCorruptedTableWith(ctx, pool, "osm_dups", opts)
	if err == nil || !strings.Contains(err.Error(), "osm_dups_osm_id_key") {
		t.Fatalf("repair err = %v, want an error naming osm_dups_osm_id_key", err)
	}
}
