package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Use the actual numbered topic and the production dispatcher. Health needs
// the complete real predecessor schema, not miniature stand-in Health tables.
func TestHealthRequestReadsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	targetIndex, matches, legacyPairs := -1, 0, 0
	for i, m := range all {
		if i > 0 && m.version <= all[i-1].version {
			if !healthKnownLegacyMigrationPair(all[i-1], m) {
				t.Fatal("unexpected embedded migration version collision or order")
			}
			legacyPairs++
		}
		if strings.HasSuffix(m.name, "_health_request_reads.up.sql") {
			targetIndex, matches = i, matches+1
		}
	}
	if legacyPairs != 2 {
		t.Fatal("expected exactly the two known historical migration version pairs")
	}
	if matches != 1 || targetIndex <= 0 {
		t.Fatal("the actual health_request_reads topic or predecessor is missing/ambiguous")
	}
	target, previous := all[targetIndex], all[targetIndex-1].version
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize Health migration numbering before database tests")
	}

	admin := testdb.OpenOwn(t)
	// The wrapper has already migrated its ordinary stock database. Legacy
	// bootstrap names must exist: this test must not leave new global roles.
	var legacyReady bool
	if err := admin.QueryRow(ctx, `SELECT count(*)=3 FROM pg_roles
		WHERE rolname IN ('skadia_readonly','skadia_sql_agent','skadia_tiles')`).Scan(&legacyReady); err != nil || !legacyReady {
		t.Fatalf("the normal migrated test installation is required: %v (%v)", legacyReady, err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	ident := pgx.Identifier{name}.Sanitize()
	var ownedRoles []string
	for _, base := range []string{dbrole.Readonly, dbrole.SQLAgent, dbrole.Tiles, dbrole.Request, "skadia_stream"} {
		ownedRoles = append(ownedRoles, dbrole.ForDatabase(base, name))
	}
	var collisions int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname=ANY($1::text[])", ownedRoles).Scan(&collisions); err != nil || collisions != 0 {
		t.Fatalf("synthetic installation role names are not free: %d (%v)", collisions, err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	// The side pool closes first (LIFO). Capture only this new database's
	// marked dependent roles before DROP, following test_db.sh cleanup.
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		type roleRef struct {
			oid  uint32
			name string
		}
		var roles []roleRef
		rows, err := admin.Query(cleanup, `SELECT r.oid,r.rolname FROM pg_roles r
			JOIN pg_database d ON d.datname=$1
			WHERE r.rolname=ANY($2::text[])
				AND shobj_description(r.oid,'pg_authid')='Skadia database role for '||d.datname
				AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
				AND EXISTS(SELECT FROM pg_shdepend s WHERE s.dbid=d.oid
					AND s.refclassid='pg_authid'::regclass AND s.refobjid=r.oid)`, name, ownedRoles)
		if err != nil {
			t.Errorf("capture owned synthetic roles: %v", err)
		} else {
			for rows.Next() {
				var r roleRef
				if err := rows.Scan(&r.oid, &r.name); err != nil {
					t.Errorf("scan owned synthetic role: %v", err)
					roles = nil
					break
				}
				roles = append(roles, r)
			}
			if err := rows.Err(); err != nil {
				t.Errorf("read owned synthetic roles: %v", err)
				roles = nil
			}
			rows.Close()
		}
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+ident); err != nil {
			t.Errorf("drop owned synthetic Health database: %v", err)
			return // Never remove roles while that database still exists.
		}
		for _, r := range roles {
			var stillOwned bool
			err := admin.QueryRow(cleanup, `SELECT EXISTS(SELECT FROM pg_roles
				WHERE oid=$1 AND rolname=$2
					AND shobj_description(oid,'pg_authid')='Skadia database role for '||$3
					AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls))
				AND NOT EXISTS(SELECT FROM pg_database WHERE datname=$3)`, r.oid, r.name, name).Scan(&stillOwned)
			if err != nil || !stillOwned {
				t.Errorf("synthetic role identity changed, not dropping %s: %v", r.name, err)
				continue
			}
			if _, err := admin.Exec(cleanup, "DROP ROLE "+pgx.Identifier{r.name}.Sanitize()); err != nil {
				t.Errorf("drop marked synthetic role %s: %v", r.name, err)
			}
		}
	})
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var actual string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != name {
		t.Fatalf("unexpected synthetic database %q: %v", actual, err)
	}
	// This is the same schema marker and numbered dispatcher used by Run.
	// Every predecessor's real embedded SQL and bootstrapRoleSQL are applied.
	// No Health table, role-name function, privilege or version is faked.
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, m := range all[:targetIndex] {
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatalf("real stock predecessor %s: %v", m.name, err)
		}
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
			t.Fatalf("Health runner rows=%d version=%d dirty=%v; want one clean %d", count, version, dirty, want)
		}
	}
	checkVersion(previous)
	request := dbrole.ForDatabase(dbrole.Request, name)
	var scoped string
	var restricted bool
	if err := pool.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request'),
		NOT (rolcanlogin OR rolsuper OR rolbypassrls) FROM pg_roles WHERE rolname=$1`, request).Scan(&scoped, &restricted); err != nil || scoped != request || !restricted {
		t.Fatalf("real installation-local Request role: %q %v (%v)", scoped, restricted, err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var accounts [2]string
	for i := range accounts {
		if err := pool.QueryRow(ctx, `INSERT INTO public.users(username,registration_source,timezone,height_cm)
			VALUES(gen_random_uuid()::text,'test','UTC',175) RETURNING id::text`).Scan(&accounts[i]); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO public.health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,source_type)
			VALUES($1,'2026-06-15','2026-06-15 00:00+00','2026-06-15 08:00+00','manual')`, accounts[i])
	}
	data := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'sleep',(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.user_id,h.calendar_date) FROM public.health_sleep h),
			'profiles',(SELECT jsonb_agg(jsonb_build_array(id,username,timezone,height_cm) ORDER BY id)
				FROM public.users WHERE id=ANY($1::uuid[])))::text`, accounts[:]).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	originalData := data()
	healthTables := []string{"health_daily_summary", "health_sleep", "health_snapshots", "health_weight_entries",
		"health_readiness_scores", "health_hrv_night_values", "health_training_load", "health_stress_snapshots",
		"health_spo2_snapshots", "health_blood_pressure", "health_fitness_age", "users"}
	state := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'versions',(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.version) FROM public.schema_migrations s),
			'tables',(SELECT jsonb_object_agg(c.relname,jsonb_build_object(
				'owner',c.relowner,'kind',c.relkind,'enabled',c.relrowsecurity,'forced',c.relforcerowsecurity,
				'acl',c.relacl,'options',c.reloptions,'comment',obj_description(c.oid,'pg_class'),
				'columns',(SELECT jsonb_agg(jsonb_build_array(a.attname,a.atttypid,a.attacl) ORDER BY a.attnum)
					FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
				'policies',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.polname) FROM pg_policy p WHERE p.polrelid=c.oid),
				'view',CASE WHEN c.relkind='v' THEN pg_get_viewdef(c.oid,false) END))
				FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relname::text=ANY($1::text[])),
			'functions',(SELECT jsonb_object_agg(p.proname,jsonb_build_object(
				'owner',p.proowner,'acl',p.proacl,'definition',pg_get_functiondef(p.oid)))
				FROM pg_proc p WHERE p.pronamespace='public'::regnamespace
					AND p.proname = 'health_hrv_days'),
			'role',(SELECT jsonb_build_array(rolcanlogin,rolsuper,rolbypassrls,rolinherit)
				FROM pg_roles WHERE rolname=$2),
			'notes',(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.relation_name)
				FROM public.skadia_previous_request_rls n WHERE n.relation_name::text=ANY($1::text[])),
			'rows',(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.user_id,h.calendar_date) FROM public.health_sleep h)
			)::text`, healthTables, request).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	// Alter only this side installation's role, never the wrapper's Request.
	exec("ALTER ROLE " + pgx.Identifier{request}.Sanitize() + " LOGIN")
	before := state()
	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) ||
		pgErr.Code != "P0001" || pgErr.Message != "Cannot scope health reads: incompatible request role" {
		t.Fatalf("expected actual Health role preflight refusal, got %v", err)
	}
	checkVersion(previous)
	if state() != before {
		t.Fatal("refusal changed Health schema, policies, grants, function, rows, role or clean predecessor")
	}
	var absent bool
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM pg_policy WHERE polname IN ('request_health_account','request_health_read'))
		AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name::text LIKE 'health\_%')`).Scan(&absent); err != nil || !absent {
		t.Fatalf("refusal left migration objects: %v (%v)", absent, err)
	}
	// Remove only the synthetic blocker; the exact same numbered dispatcher
	// must now install the Health permissions.
	exec("ALTER ROLE " + pgx.Identifier{request}.Sanitize() + " NOLOGIN")
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("Health retry after restoring only NOLOGIN: %v", err)
	}
	checkVersion(target.version)
	if data() != originalData {
		t.Fatal("Health migration retry changed existing synthetic readings or profiles")
	}
	var installed bool
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*)=5 AND bool_and(NOT was_enabled) FROM public.skadia_previous_request_rls
			WHERE relation_name::text LIKE 'health\_%')
		AND (SELECT count(*)=22 FROM pg_policy
			WHERE polname IN ('request_health_account','request_health_read')
				AND polcmd='r' AND polroles=ARRAY[$1::name::regrole::oid])
		AND has_function_privilege($1,'public.health_hrv_days(uuid,date,date,text,timestamptz)','EXECUTE')`, request).Scan(&installed); err != nil || !installed {
		t.Fatalf("retry did not complete the integrated Health installation: %v (%v)", installed, err)
	}
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Bind the account under the login and switch roles afterwards, in the
	// order of the request transaction: the stock Request role may not call
	// set_config, and the probe must not need that right either.
	if _, err := probe.Exec(ctx, "SELECT set_config('app.current_user_id',$1,true)", accounts[0]); err != nil {
		_ = probe.Rollback(ctx)
		t.Fatal(err)
	}
	if _, err := probe.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{request}.Sanitize()); err != nil {
		_ = probe.Rollback(ctx)
		t.Fatal(err)
	}
	var mayCall bool
	if err := probe.QueryRow(ctx, `SELECT has_function_privilege(current_user,
		'pg_catalog.set_config(text,text,boolean)','EXECUTE')`).Scan(&mayCall); err != nil || mayCall {
		_ = probe.Rollback(ctx)
		t.Fatalf("stock Request role has EXECUTE on set_config: %v (%v)", mayCall, err)
	}
	var ownRows int
	err = probe.QueryRow(ctx, `SELECT count(*) FROM public.health_sleep`).Scan(&ownRows)
	if rollbackErr := probe.Rollback(ctx); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if err != nil || ownRows != 1 {
		t.Fatalf("installed real Request read: own rows=%d (%v)", ownRows, err)
	}
	installedState := state()
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("already-applied Health topic replay: %v", err)
	}
	if state() != installedState {
		t.Fatal("already-applied Health topic changed installed state")
	}
}

// The two historical duplicate versions are part of the existing stock
// migration chain, not permission for new collisions or renumbering.
func healthKnownLegacyMigrationPair(a, b embeddedMigration) bool {
	if a.version != b.version {
		return false
	}
	if a.name > b.name {
		a, b = b, a
	}
	switch a.version {
	case 258:
		return a.name == "000258_fusion_candidates_idx.up.sql" && b.name == "000258_stamina_gap_fields.up.sql"
	case 295:
		return a.name == "000295_fix_system_tag_category.up.sql" && b.name == "000295_time_in_zone_register_constraint.up.sql"
	default:
		return false
	}
}
