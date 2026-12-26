package migrate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Run the embedded topic through the dispatcher, as the other request read
// topics do: a refusal must leave the version clean, and the same run must
// succeed once the blocker is gone. The tables are stand-ins with the column
// names the topic grants; other pending topics do not belong to this fixture.
func TestRouteRequestReadsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target embeddedMigration
	var previous int64
	var targets int
	for i, m := range all {
		if strings.HasSuffix(m.name, "_route_request_reads.up.sql") {
			target = m
			targets++
			if i > 0 {
				previous = all[i-1].version
			}
		}
	}
	if targets != 1 || previous == 0 {
		t.Fatal("route read topic or its predecessor is missing or ambiguous")
	}
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize route migration numbering before running database tests")
	}

	admin := testdb.OpenOwn(t)
	pool, err := pgxpool.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the cleanup of the database, so the pool closes first.
	t.Cleanup(pool.Close)
	var actual, requestRole string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil ||
		actual == admin.Config().ConnConfig.Database {
		t.Fatalf("unexpected synthetic database %q: %v", actual, err)
	}
	// Only the stock NOLOGIN role is reused; nothing about it is changed.
	if err := admin.QueryRow(ctx, "SELECT public.skadia_db_role('skadia_request')").Scan(&requestRole); err != nil {
		t.Fatal(err)
	}
	var restricted bool
	if err := admin.QueryRow(ctx, `SELECT NOT (rolcanlogin OR rolsuper OR rolbypassrls)
		FROM pg_roles WHERE rolname=$1`, requestRole).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("stock request role is not restricted: %v (%v)", restricted, err)
	}
	roleLiteral := "'" + strings.ReplaceAll(requestRole, "'", "''") + "'"
	setup := fmt.Sprintf(`
		CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY,dirty boolean NOT NULL);
		INSERT INTO public.schema_migrations VALUES(%d,false);
		CREATE FUNCTION public.skadia_db_role(text) RETURNS name
			LANGUAGE sql AS $$ SELECT %s::name $$;
		CREATE TABLE public.skadia_previous_request_rls(
			relation_name name PRIMARY KEY,was_enabled boolean NOT NULL);
		CREATE TABLE public.planned_routes(
			id uuid PRIMARY KEY, user_id uuid NOT NULL, name text, description text, sport_type text,
			sub_type text, is_electric boolean, is_indoor boolean, is_virtual boolean, is_commute boolean,
			difficulty text, profile text, geometry text, waypoints jsonb, segments jsonb,
			total_distance_m double precision, total_elevation_gain double precision,
			total_elevation_loss double precision, estimated_time_min integer, time_override boolean,
			auto_tag boolean, created_at timestamptz, updated_at timestamptz, elevation_profile jsonb,
			enrichment jsonb, routing_engine text, route_schema_version integer, version integer,
			source_id text);
		ALTER TABLE public.planned_routes ENABLE ROW LEVEL SECURITY;
		CREATE TABLE public.route_photos(
			id uuid PRIMARY KEY, route_id uuid NOT NULL REFERENCES public.planned_routes(id),
			user_id uuid NOT NULL, file_id uuid, file_hash text, original_name text, width integer,
			height integer, sort_order integer, created_at timestamptz);
		INSERT INTO public.planned_routes(id,user_id,name,source_id) VALUES
			('00000000-0000-4000-8000-000000000101','00000000-0000-4000-8000-000000000001','Synthetic loop','synthetic-source'),
			('00000000-0000-4000-8000-000000000102','00000000-0000-4000-8000-000000000002','Synthetic ridge',NULL);
		INSERT INTO public.route_photos(id,route_id,user_id,file_hash) VALUES
			('00000000-0000-4000-8000-000000000201','00000000-0000-4000-8000-000000000101',
			 '00000000-0000-4000-8000-000000000001','synthetic-hash'),
			('00000000-0000-4000-8000-000000000202','00000000-0000-4000-8000-000000000102',
			 '00000000-0000-4000-8000-000000000002','synthetic-hash');
		CREATE POLICY synthetic_photo_dormant ON public.route_photos FOR SELECT TO PUBLIC USING(false);`,
		previous, roleLiteral)
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'versions',(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.version) FROM public.schema_migrations s),
			'notes',(SELECT COALESCE(jsonb_agg(to_jsonb(s) ORDER BY s.relation_name),'[]'::jsonb)
				FROM public.skadia_previous_request_rls s),
			'tables',(SELECT jsonb_agg(jsonb_build_array(c.relname,c.relowner,c.relrowsecurity,
				c.relforcerowsecurity,c.relacl,
				(SELECT jsonb_agg(jsonb_build_array(a.attname,a.attacl) ORDER BY a.attnum)
					FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
				(SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(p),
					obj_description(p.oid,'pg_policy')) ORDER BY p.polname),'[]'::jsonb)
					FROM pg_policy p WHERE p.polrelid=c.oid)) ORDER BY c.relname)
				FROM pg_class c
				WHERE c.oid IN ('public.planned_routes'::regclass,'public.route_photos'::regclass)),
			'routes',(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM public.planned_routes r),
			'photos',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM public.route_photos p)
			)::text`).Scan(&value); err != nil {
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
			t.Fatalf("route runner version rows=%d version=%d dirty=%v; want one clean %d",
				count, version, dirty, want)
		}
	}
	rows := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM public.planned_routes r),
			(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM public.route_photos p))::text`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}

	checkVersion(previous)
	before, originalRows := state(), rows()
	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) ||
		pgErr.Code != "P0001" ||
		pgErr.Message != "Cannot scope route reads: existing policies or grants for other roles on route_photos" ||
		!strings.Contains(pgErr.Hint, "PUBLIC") || !strings.HasSuffix(pgErr.Hint, "nothing was changed.") {
		t.Fatalf("expected the refusal of the route migration, got %v", err)
	}
	checkVersion(previous)
	if after := state(); after != before {
		t.Fatal("refusal changed rows, owner, policies, grants, flags, rollback note or schema version")
	}
	// Remove only the synthetic blocker. The retry must install the read
	// surface and commit its clean version together.
	if _, err := pool.Exec(ctx, "DROP POLICY synthetic_photo_dormant ON public.route_photos"); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry after removing the synthetic blocker: %v", err)
	}
	checkVersion(target.version)
	var installed bool
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT bool_and(c.relrowsecurity AND NOT c.relforcerowsecurity) FROM pg_class c
			WHERE c.oid IN ('public.planned_routes'::regclass,'public.route_photos'::regclass))
		AND (SELECT count(*)=1 AND bool_and(relation_name='route_photos' AND NOT was_enabled)
			FROM public.skadia_previous_request_rls)
		AND (SELECT count(*)=4 FROM pg_policy
			WHERE polrelid IN ('public.planned_routes'::regclass,'public.route_photos'::regclass)
			AND polcmd='r' AND polroles=ARRAY[$1::name::regrole::oid])
		AND (SELECT count(*) FILTER (WHERE a.attrelid='public.planned_routes'::regclass)=28
				AND count(*) FILTER (WHERE a.attrelid='public.route_photos'::regclass)=10
				AND count(*)=38
			FROM pg_attribute a CROSS JOIN LATERAL aclexplode(a.attacl) g
			WHERE a.attnum>0 AND NOT a.attisdropped
			AND g.grantee=$1::name::regrole::oid AND g.privilege_type='SELECT' AND NOT g.is_grantable)`,
		requestRole).Scan(&installed); err != nil || !installed {
		t.Fatalf("retry did not complete the policies, column grants and rollback note: %v (%v)", installed, err)
	}
	if rows() != originalRows {
		t.Fatal("successful retry changed existing rows")
	}
	installedState := state()
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("already applied route topic was not idempotent: %v", err)
	}
	if state() != installedState {
		t.Fatal("already applied route topic changed state")
	}
}
