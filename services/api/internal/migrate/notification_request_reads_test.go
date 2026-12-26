package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Use the real embedded topic and dispatcher, not a stand-in SQL statement or
// the atomic helper alone. Other pending topics do not belong to this fixture.
func TestNotificationRequestReadsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target, notificationSchema embeddedMigration
	var previous int64
	var targets, schemas int
	for i, m := range all {
		if strings.HasSuffix(m.name, "_notification_request_reads.up.sql") {
			target = m
			targets++
			if i > 0 {
				previous = all[i-1].version
			}
		}
		if strings.HasSuffix(m.name, "_notifications.up.sql") {
			notificationSchema = m
			schemas++
		}
	}
	if targets != 1 || previous == 0 || schemas != 1 {
		t.Fatal("notification read topic, predecessor or original schema is missing/ambiguous")
	}
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize notification migration numbering before running database tests")
	}
	notificationSQL, err := migrationFS.ReadFile("migrations/" + notificationSchema.name)
	if err != nil {
		t.Fatal(err)
	}

	admin := testdb.OpenOwn(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+ident); err != nil {
			t.Errorf("drop synthetic migration database: %v", err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after DROP cleanup, so this closes first. The stock
	// administrative pool remains open until both callbacks have completed.
	t.Cleanup(pool.Close)
	var actual, requestRole string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != name {
		t.Fatalf("unexpected synthetic database %q: %v", actual, err)
	}
	// As in the existing lift runner fixture, reuse only the stock NOLOGIN role.
	// No password, membership, role flag or role ownership is changed here.
	if err := admin.QueryRow(ctx, "SELECT public.skadia_db_role('skadia_request')").Scan(&requestRole); err != nil {
		t.Fatal(err)
	}
	var restricted bool
	if err := admin.QueryRow(ctx, `SELECT NOT (rolcanlogin OR rolsuper OR rolbypassrls)
		FROM pg_roles WHERE rolname=$1`, requestRole).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("stock Request role is not restricted: %v (%v)", restricted, err)
	}
	roleLiteral := "'" + strings.ReplaceAll(requestRole, "'", "''") + "'"
	setup := fmt.Sprintf(`
		CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY,dirty boolean NOT NULL);
		INSERT INTO public.schema_migrations VALUES(%d,false);
		CREATE FUNCTION public.skadia_db_role(text) RETURNS name
			LANGUAGE sql AS $$ SELECT %s::name $$;
		CREATE TABLE public.skadia_previous_request_rls(
			relation_name name PRIMARY KEY,was_enabled boolean NOT NULL);
		CREATE TABLE public.users(id uuid PRIMARY KEY);
		INSERT INTO public.users VALUES
			('00000000-0000-4000-8000-000000000001'),
			('00000000-0000-4000-8000-000000000002');`, previous, roleLiteral)
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	// This is the actual original notifications DDL, not a parallel table shape.
	if _, err := pool.Exec(ctx, string(notificationSQL)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.notifications(id,user_id,category,title,body,data,read,created_at)
		VALUES
			('00000000-0000-4000-8000-000000000101','00000000-0000-4000-8000-000000000001',
			 'job','Synthetic first','synthetic body','{"synthetic":1}',false,'2026-01-02 03:04:00+00'),
			('00000000-0000-4000-8000-000000000102','00000000-0000-4000-8000-000000000002',
			 'job','Synthetic second',NULL,NULL,true,'2026-01-02 03:05:00+00');
		CREATE POLICY synthetic_notification_dormant ON public.notifications
			FOR SELECT TO PUBLIC USING(false);`); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'versions',(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.version) FROM public.schema_migrations s),
			'snapshot',(SELECT COALESCE(jsonb_agg(to_jsonb(s) ORDER BY s.relation_name),'[]'::jsonb)
				FROM public.skadia_previous_request_rls s),
			'owner',c.relowner,'enabled',c.relrowsecurity,'forced',c.relforcerowsecurity,
			'comment',obj_description(c.oid,'pg_class'),'acl',c.relacl,
			'columns',(SELECT jsonb_agg(jsonb_build_array(a.attname,a.attacl) ORDER BY a.attnum)
				FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
			'policies',(SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(p),
				obj_description(p.oid,'pg_policy')) ORDER BY p.polname),'[]'::jsonb)
				FROM pg_policy p WHERE p.polrelid=c.oid),
			'rows',(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM public.notifications n)
			)::text FROM pg_class c WHERE c.oid='public.notifications'::regclass`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	checkVersion := func(want int64) {
		t.Helper()
		var count, version int64
		var dirty bool
		if err := pool.QueryRow(ctx, `SELECT count(*),max(version),bool_or(dirty)
			FROM public.schema_migrations`).Scan(&count, &version, &dirty); err != nil {
			t.Fatal(err)
		}
		if count != 1 || version != want || dirty {
			t.Fatalf("notification runner version rows=%d version=%d dirty=%v; want one clean %d",
				count, version, dirty, want)
		}
	}
	rows := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id)::text
			FROM public.notifications n`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}

	checkVersion(previous)
	before, originalRows := state(), rows()
	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) ||
		pgErr.Code != "P0001" ||
		pgErr.Message != "Cannot scope notification reads: inactive custom row security or non-owner row access" {
		t.Fatalf("expected the actual notification migration preflight refusal, got %v", err)
	}
	checkVersion(previous)
	if after := state(); after != before {
		t.Fatal("refusal changed notification rows, owner, policies, grants, flags, snapshot or schema version")
	}
	// Remove only the synthetic blocker. Retry must install the actual stock
	// notification read surface and commit its clean version together.
	if _, err := pool.Exec(ctx, "DROP POLICY synthetic_notification_dormant ON public.notifications"); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry after removing the synthetic notification blocker: %v", err)
	}
	checkVersion(target.version)
	var installed bool
	if err := pool.QueryRow(ctx, `SELECT c.relrowsecurity AND NOT c.relforcerowsecurity
		AND (SELECT count(*)=1 AND bool_and(NOT was_enabled)
			FROM public.skadia_previous_request_rls WHERE relation_name='notifications')
		AND (SELECT count(*)=2 FROM pg_policy WHERE polrelid=c.oid AND polcmd='r'
			AND polroles=ARRAY[$1::name::regrole::oid])
		AND (SELECT count(*)=8 FROM pg_attribute a CROSS JOIN LATERAL aclexplode(a.attacl) g
			WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
			AND g.grantee=$1::name::regrole::oid AND g.privilege_type='SELECT' AND NOT g.is_grantable)
		FROM pg_class c WHERE c.oid='public.notifications'::regclass`, requestRole).Scan(&installed); err != nil || !installed {
		t.Fatalf("retry did not complete notification policy/column-grant installation: %v (%v)", installed, err)
	}
	if rows() != originalRows {
		t.Fatal("successful notification migration retry changed existing rows")
	}
	installedState := state()
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("already-applied notification topic was not idempotent: %v", err)
	}
	if state() != installedState {
		t.Fatal("already-applied notification topic changed state")
	}
}
