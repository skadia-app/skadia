package migrations_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

func detailStreamMigrationExec(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func detailStreamMigrationState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	err := tx.QueryRow(t.Context(), `SELECT jsonb_build_object(
 'tables',(SELECT jsonb_agg(jsonb_build_object(
  'name',c.relname,'owner',pg_get_userbyid(c.relowner),'rls',c.relrowsecurity,'force',c.relforcerowsecurity,
  'acl',(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantor,a.grantee,a.privilege_type)
         FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) a
         WHERE NOT (c.oid='public.activity_streams'::regclass
                    AND a.privilege_type='SELECT' AND NOT a.is_grantable
                    AND a.grantee IS NOT DISTINCT FROM
                        (SELECT oid FROM pg_roles WHERE rolname=public.skadia_db_role('skadia_stream')))),
  'columns',(SELECT jsonb_agg(jsonb_build_object('name',att.attname,'acl',(
                  SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantor,a.grantee,a.privilege_type)
                  FROM aclexplode(att.attacl) a
             )) ORDER BY att.attnum) FROM pg_attribute att
             WHERE att.attrelid=c.oid AND att.attnum>0 AND NOT att.attisdropped),
  'policies',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.policyname)
              FROM pg_policies p WHERE p.schemaname='public' AND p.tablename=c.relname)
 ) ORDER BY c.relname) FROM pg_class c WHERE c.oid IN ('public.activities'::regclass,'public.activity_streams'::regclass)),
 'request_snapshot',(SELECT jsonb_agg(to_jsonb(s) ORDER BY relation_name) FROM public.skadia_previous_request_rls s),
 'migration_versions',(SELECT jsonb_agg(to_jsonb(m) ORDER BY version) FROM public.schema_migrations m)
 )::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func detailStreamMigrationOperatorRights(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var rights string
	err := tx.QueryRow(t.Context(), `SELECT jsonb_agg(jsonb_build_object(
 'role',base,'table',c.relname,'column',a.attname,
 'select',has_column_privilege(public.skadia_db_role(base),c.oid,a.attnum,'SELECT'),
 'insert',has_column_privilege(public.skadia_db_role(base),c.oid,a.attnum,'INSERT'),
 'update',has_column_privilege(public.skadia_db_role(base),c.oid,a.attnum,'UPDATE'),
 'delete',has_table_privilege(public.skadia_db_role(base),c.oid,'DELETE'))
 ORDER BY base,c.relname,a.attnum)::text
 FROM unnest(ARRAY['skadia_readonly','skadia_sql_agent','skadia_tiles','skadia_request']) roles(base)
 CROSS JOIN pg_class c JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 WHERE c.oid IN ('public.activities'::regclass,'public.activity_streams'::regclass)`).Scan(&rights)
	if err != nil {
		t.Fatal(err)
	}
	return rights
}

func detailStreamMigrationACL(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var streamACL, parentACL, roleOK bool
	err := tx.QueryRow(t.Context(), `SELECT
  s.relowner = owner.oid AND ARRAY['security_barrier=true'] <@ s.reloptions
  AND has_table_privilege(request.rolname,s.oid,'SELECT')
  AND NOT has_table_privilege(request.rolname,s.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
  AND NOT EXISTS (SELECT FROM unnest(ARRAY['skadia_readonly','skadia_sql_agent','skadia_tiles']) AS roles(base)
                  WHERE has_table_privilege(public.skadia_db_role(base),s.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')),
  ARRAY['security_barrier=true','security_invoker=true'] <@ p.reloptions
  AND has_table_privilege(owner.rolname,p.oid,'SELECT')
  AND NOT has_table_privilege(request.rolname,p.oid,'SELECT')
  AND NOT EXISTS (SELECT FROM unnest(ARRAY['skadia_readonly','skadia_sql_agent','skadia_tiles']) AS roles(base)
                  WHERE has_table_privilege(public.skadia_db_role(base),p.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER'))
  AND NOT EXISTS(SELECT FROM pg_class v
                 CROSS JOIN LATERAL aclexplode(COALESCE(v.relacl,acldefault('r',v.relowner))) a
                 WHERE v.oid IN (s.oid,p.oid) AND a.grantee=0),
  NOT (owner.rolcanlogin OR owner.rolinherit OR owner.rolsuper OR owner.rolcreatedb OR owner.rolcreaterole OR owner.rolreplication OR owner.rolbypassrls)
  AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=owner.oid)
  AND NOT pg_has_role(request.oid,owner.oid,'MEMBER')
  AND NOT has_any_column_privilege(owner.rolname,'public.activities','SELECT,INSERT,UPDATE,REFERENCES')
  AND has_table_privilege(owner.rolname,'public.activity_streams','SELECT')
  AND NOT has_table_privilege(owner.rolname,'public.activity_streams','SELECT WITH GRANT OPTION')
  AND NOT has_table_privilege(owner.rolname,'public.activity_streams','INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN')
  AND NOT has_any_column_privilege(owner.rolname,'public.activity_streams','INSERT,UPDATE,REFERENCES')
  AND NOT EXISTS (SELECT FROM pg_class c WHERE c.relowner=owner.oid AND c.oid<>s.oid)
 FROM pg_class s CROSS JOIN pg_class p CROSS JOIN pg_roles owner CROSS JOIN pg_roles request
 WHERE s.oid='public.skadia_activity_detail_stream'::regclass
   AND p.oid='public.skadia_activity_detail_parent'::regclass
   AND owner.rolname=public.skadia_db_role('skadia_stream')
   AND request.rolname=public.skadia_db_role('skadia_request')`).Scan(&streamACL, &parentACL, &roleOK)
	if err != nil {
		t.Fatal(err)
	}
	if !streamACL || !parentACL || !roleOK {
		t.Fatalf("stream view ACL and options=%v, parent view ACL and options=%v, narrow owner=%v", streamACL, parentACL, roleOK)
	}
}

func detailStreamMigrationColumns(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var matches bool
	err := tx.QueryRow(t.Context(), `WITH base AS (
 SELECT attname, atttypid, atttypmod, attcollation FROM pg_attribute
 WHERE attrelid='public.activity_streams'::regclass AND attnum>0 AND NOT attisdropped
 ), view_output AS (
 SELECT attname, atttypid, atttypmod, attcollation FROM pg_attribute
 WHERE attrelid='public.skadia_activity_detail_stream'::regclass AND attnum>0 AND NOT attisdropped
 ) SELECT NOT EXISTS (SELECT * FROM base EXCEPT SELECT * FROM view_output)
      AND NOT EXISTS (SELECT * FROM view_output EXCEPT SELECT * FROM base)`).Scan(&matches)
	if err != nil || !matches {
		t.Fatalf("activity detail projection must preserve all current stream columns and their types: match=%t err=%v", matches, err)
	}
}

func detailStreamMigrationAbsent(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var absent bool
	if err := tx.QueryRow(t.Context(), `SELECT
 to_regclass('public.skadia_activity_detail_stream') IS NULL
 AND to_regclass('public.skadia_activity_detail_parent') IS NULL
 AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname=public.skadia_db_role('skadia_stream'))`).Scan(&absent); err != nil || !absent {
		t.Fatalf("activity detail views/owner must not exist: absent=%t err=%v", absent, err)
	}
}

func TestMigration_ActivityDetailStream_RoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	up, down := migrationSQLFilesByTopic(t, "activity_detail_stream")
	for _, defaults := range []bool{false, true} {
		name := "ordinary_defaults"
		if defaults {
			name = "existing_defaults_and_parent_policy"
		}
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
			detailStreamMigrationExec(t, tx, zoneProfileDown)
			_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
			detailStreamMigrationExec(t, tx, measurementDown)
			detailStreamMigrationExec(t, tx, down)
			if defaults {
				var readonly string
				if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_readonly')`).Scan(&readonly); err != nil {
					t.Fatal(err)
				}
				detailStreamMigrationExec(t, tx, "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, UPDATE ON TABLES TO "+pgx.Identifier{readonly}.Sanitize())
				detailStreamMigrationExec(t, tx, `ALTER TABLE public.activities FORCE ROW LEVEL SECURITY;
                    CREATE POLICY preexisting_detail_parent ON public.activities AS RESTRICTIVE
                     FOR SELECT TO `+pgx.Identifier{readonly}.Sanitize()+` USING (false);`)
			}
			before := detailStreamMigrationState(t, tx)
			operatorRights := detailStreamMigrationOperatorRights(t, tx)
			for range 2 {
				detailStreamMigrationExec(t, tx, up)
				detailStreamMigrationACL(t, tx)
				detailStreamMigrationColumns(t, tx)
				if got := detailStreamMigrationState(t, tx); got != before {
					t.Fatal("upgrade changed an existing ACL, owner, policy, RLS or request snapshot")
				}
				if got := detailStreamMigrationOperatorRights(t, tx); got != operatorRights {
					t.Fatal("upgrade changed existing operator/request table access")
				}
				detailStreamMigrationExec(t, tx, down)
				if got := detailStreamMigrationState(t, tx); got != before {
					t.Fatal("downgrade did not restore existing table ownership, ACLs, RLS or request snapshot")
				}
				detailStreamMigrationAbsent(t, tx)
			}
		})
	}
}

func TestMigration_ActivityDetailStream_RejectsStreamPolicies(t *testing.T) {
	pool := testdb.OpenOwn(t)
	up, down := migrationSQLFilesByTopic(t, "activity_detail_stream")
	for _, tc := range []struct {
		name, ddl            string
		enabled, force, rule bool
	}{
		{"enabled_without_policy", "ALTER TABLE public.activity_streams ENABLE ROW LEVEL SECURITY", true, false, false},
		{"forced_while_disabled", "ALTER TABLE public.activity_streams FORCE ROW LEVEL SECURITY", false, true, false},
		{"policy_while_disabled", "CREATE POLICY existing_stream_policy ON public.activity_streams FOR SELECT USING (true)", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
			detailStreamMigrationExec(t, tx, zoneProfileDown)
			_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
			detailStreamMigrationExec(t, tx, measurementDown)
			detailStreamMigrationExec(t, tx, down)
			// These settings are fixture-only, not an external install path:
			// TimescaleDB does not accept a native policy on a columnstore table.
			detailStreamMigrationExec(t, tx, `SELECT remove_compression_policy('public.activity_streams', if_exists => true);
 ALTER TABLE public.activity_streams SET (timescaledb.compress = false);`)
			detailStreamMigrationExec(t, tx, tc.ddl)
			var enabled, force, rule bool
			if err := tx.QueryRow(ctx, `SELECT relrowsecurity, relforcerowsecurity,
 EXISTS(SELECT FROM pg_policy WHERE polrelid=c.oid)
 FROM pg_class c WHERE c.oid='public.activity_streams'::regclass`).Scan(&enabled, &force, &rule); err != nil {
				t.Fatalf("read fixture row-security settings: %v", err)
			}
			if enabled != tc.enabled || force != tc.force || rule != tc.rule {
				t.Fatalf("unexpected fixture flags: enabled=%t force=%t rule=%t", enabled, force, rule)
			}
			before := detailStreamMigrationState(t, tx)
			aclBefore := detailStreamMigrationOperatorRights(t, tx)
			detailStreamMigrationAbsent(t, tx)

			attempt, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, upErr := attempt.Exec(ctx, up)
			if err := attempt.Rollback(ctx); err != nil {
				t.Fatalf("roll back rejected migration: %v", err)
			}
			var pgErr *pgconn.PgError
			if !errors.As(upErr, &pgErr) || pgErr.Code != "0A000" || !strings.Contains(pgErr.Message, "activity_streams has row-level security or row-level policies") {
				t.Fatalf("expected explicit refusal of pre-existing activity_streams row security, got %v", upErr)
			}

			detailStreamMigrationAbsent(t, tx)
			if detailStreamMigrationState(t, tx) != before || detailStreamMigrationOperatorRights(t, tx) != aclBefore {
				t.Fatal("rejected migration changed existing tables, access rights, policies, or migration version")
			}
		})
	}
}

// Exercise the real runner's bookkeeping, not just the guarded SQL in a savepoint.
func TestMigration_ActivityDetailStream_RefusalKeepsVersionClean(t *testing.T) {
	ctx := t.Context()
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
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+ident); err != nil {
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
	t.Cleanup(pool.Close)
	var actualDB string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actualDB); err != nil || actualDB != name {
		t.Fatalf("unexpected synthetic migration database %q: %v", actualDB, err)
	}
	// Previous public migration immediately before this topic. The miniature
	// table is intentionally enough for the refusal, not for successful DDL.
	const previous int64 = 448
	if _, err := pool.Exec(ctx, `
        CREATE TABLE public.schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
        INSERT INTO public.schema_migrations VALUES (448, false);
        CREATE TABLE public.activity_streams (activity_id uuid NOT NULL);
        CREATE POLICY existing_stream_policy ON public.activity_streams FOR SELECT USING (true);
    `); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := migrate.Run(ctx, pool); !errors.As(err, &pgErr) || pgErr.Code != "0A000" ||
		!strings.Contains(pgErr.Message, "activity_streams has row-level security or row-level policies") {
		t.Fatalf("expected activity stream migration refusal, got %v", err)
	}
	var count, version int64
	var dirty, unchanged bool
	if err := pool.QueryRow(ctx, `
      SELECT count(*), max(version), bool_or(dirty),
        to_regclass('public.skadia_activity_detail_stream') IS NULL
        AND to_regclass('public.skadia_activity_detail_parent') IS NULL
        AND EXISTS (SELECT FROM pg_policy WHERE polrelid='public.activity_streams'::regclass
                    AND polname='existing_stream_policy')
      FROM public.schema_migrations
    `).Scan(&count, &version, &dirty, &unchanged); err != nil {
		t.Fatal(err)
	}
	if count != 1 || version != previous || dirty || !unchanged {
		t.Fatalf("refusal changed schema or version: rows=%d version=%d dirty=%v unchanged=%v", count, version, dirty, unchanged)
	}
}
