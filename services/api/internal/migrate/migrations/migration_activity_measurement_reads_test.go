package migrations_test

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func measurementMigrationExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func measurementMigrationACL(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var ok bool
	err := tx.QueryRow(t.Context(), `
		WITH roles AS (
			SELECT public.skadia_db_role('skadia_request') AS request_role,
			       public.skadia_db_role('skadia_stream') AS stream_role
		)
		SELECT
			NOT has_any_column_privilege(request_role, 'public.activity_streams', 'SELECT')
			AND NOT has_any_column_privilege(request_role, 'public.developer_field_definitions', 'SELECT')
			AND NOT has_any_column_privilege(stream_role, 'public.developer_field_definitions', 'SELECT')
			AND NOT has_table_privilege(request_role, 'public.skadia_activity_measurement_field_catalog', 'SELECT')
			AND has_table_privilege(request_role, 'public.skadia_activity_measurement_fields', 'SELECT')
			AND has_table_privilege(request_role, 'public.skadia_activity_measurement_stream', 'SELECT')
			AND NOT has_table_privilege(request_role, 'public.skadia_activity_measurement_stream', 'INSERT,UPDATE,DELETE')
			AND has_table_privilege(stream_role, 'public.skadia_activity_measurement_field_catalog', 'SELECT')
			AND NOT has_table_privilege(public.skadia_db_role('skadia_readonly'), 'public.skadia_activity_measurement_stream', 'SELECT')
			AND (
				SELECT count(*) FROM pg_catalog.pg_class AS c
				WHERE c.oid IN ('public.skadia_activity_measurement_stream'::regclass,
				               'public.skadia_activity_measurement_fields'::regclass)
				  AND c.relowner = stream_role::regrole
				  AND ARRAY['security_barrier=true'] <@ c.reloptions
			) = 2
			AND (
				SELECT count(*) FROM pg_catalog.pg_class AS c
				WHERE c.oid IN ('public.skadia_activity_recording_sources'::regclass,
				               'public.skadia_activity_measurement_sources'::regclass)
				  AND ARRAY['security_barrier=true', 'security_invoker=true'] <@ c.reloptions
			) = 2
		FROM roles`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("measurement ACLs or view options invalid: %v, %v", ok, err)
	}
}

func TestMigration_ActivityMeasurementReads_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())

	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	measurementMigrationExec(t, tx, zoneProfileDown)
	measurementMigrationExec(t, tx, down)
	var readonly string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_readonly')").Scan(&readonly); err != nil {
		t.Fatal(err)
	}
	measurementMigrationExec(t, tx, "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO "+
		pgx.Identifier{readonly}.Sanitize())
	observer := pgx.Identifier{"measurement_observer_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	measurementMigrationExec(t, tx, "CREATE ROLE "+observer+" NOLOGIN")
	measurementMigrationExec(t, tx, "GRANT pg_read_all_data TO "+observer)

	snapshot := func() string {
		t.Helper()
		var value string
		err := tx.QueryRow(t.Context(), `
			SELECT jsonb_agg(jsonb_build_object('name', c.relname, 'acl', c.relacl,
				'owner', c.relowner, 'flags', c.reloptions) ORDER BY c.relname)::text
			FROM pg_catalog.pg_class AS c
			WHERE c.oid IN ('public.activity_streams'::regclass,
			               'public.developer_field_definitions'::regclass,
			               'public.skadia_activity_detail_parent'::regclass,
			               'public.skadia_activity_detail_stream'::regclass)`).Scan(&value)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	for range 2 {
		measurementMigrationExec(t, tx, up)
		measurementMigrationACL(t, tx)
		if snapshot() != before {
			t.Fatal("upgrade changed an existing object")
		}
		measurementMigrationExec(t, tx, down)
		var absent bool
		err := tx.QueryRow(t.Context(), `
			SELECT to_regclass('public.skadia_activity_recording_sources') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_sources') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_stream') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_field_catalog') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_fields') IS NULL
			   AND EXISTS (SELECT FROM pg_roles WHERE rolname=public.skadia_db_role('skadia_stream'))`).Scan(&absent)
		if err != nil || !absent || snapshot() != before {
			t.Fatalf("downgrade changed a prior object or left a measurement view: absent=%v err=%v", absent, err)
		}
	}
	var request string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
		t.Fatal(err)
	}
	measurementMigrationExec(t, tx, "GRANT pg_read_all_data TO "+pgx.Identifier{request}.Sanitize()+" WITH INHERIT TRUE")
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, upErr := attempt.Exec(t.Context(), up)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var dbErr *pgconn.PgError
	if !errors.As(upErr, &dbErr) || dbErr.Code != "0A000" || !strings.Contains(dbErr.Message, "request role has incompatible rights") {
		t.Fatalf("migration must reject effective broad Request rights: %v", upErr)
	}
}

func TestMigration_ActivityMeasurementReads_NonSuperuserOwner(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	// Keep every role, grant and schema change inside the stock fixture transaction.
	// This tests the real migration SQL under CURRENT_USER, not pool/version bookkeeping.
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	measurementMigrationExec(t, tx, zoneProfileDown)
	measurementMigrationExec(t, tx, down)
	var stream string
	if err := tx.QueryRow(ctx, "SELECT public.skadia_db_role('skadia_stream')").Scan(&stream); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_measurement_owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	owner := pgx.Identifier{name}.Sanitize()
	streamIdent := pgx.Identifier{stream}.Sanitize()
	measurementMigrationExec(t, tx, "CREATE ROLE "+owner+" NOLOGIN NOSUPERUSER NOCREATEROLE NOBYPASSRLS")
	measurementMigrationExec(t, tx, "GRANT USAGE ON SCHEMA public TO "+owner)
	measurementMigrationExec(t, tx, "GRANT CREATE ON SCHEMA public TO "+owner+" WITH GRANT OPTION")
	measurementMigrationExec(t, tx, "GRANT SELECT (id,user_id,sport_type,parent_id,started_at,streams_rev,stream_time_rev,stream_time_min,stream_time_max) ON public.activities TO "+owner)
	measurementMigrationExec(t, tx, "GRANT SELECT (source_id) ON public.activity_fusion_memberships TO "+owner)
	measurementMigrationExec(t, tx, "GRANT SELECT ON public.activity_streams TO "+owner)
	measurementMigrationExec(t, tx, "GRANT SELECT (field_name,units,application_id,developer_data_index,field_definition_number) ON public.developer_field_definitions TO "+owner)
	measurementMigrationExec(t, tx, "GRANT "+streamIdent+" TO "+owner+" WITH ADMIN TRUE, INHERIT FALSE, SET FALSE")

	snapshot := func(wantAdmin bool) string {
		t.Helper()
		var state string
		var temporaryGrantsAbsent, admin bool
		err := tx.QueryRow(ctx, `
			SELECT jsonb_build_object(
				'schema', (SELECT nspacl FROM pg_namespace WHERE nspname='public'),
				'memberships', (SELECT jsonb_agg(to_jsonb(m) ORDER BY m.roleid,m.member,m.grantor)
				                FROM pg_auth_members AS m
				                WHERE m.roleid=$2::name::regrole OR m.member=$1::name::regrole),
				'prior_relations', (SELECT jsonb_agg(jsonb_build_array(c.relname,c.relowner,c.relacl,c.reloptions,
				                        c.relrowsecurity,c.relforcerowsecurity) ORDER BY c.relname)
				                    FROM pg_class AS c
				                    WHERE c.oid IN ('public.activities'::regclass,'public.activity_fusion_memberships'::regclass,
				                                    'public.activity_streams'::regclass,'public.developer_field_definitions'::regclass,
				                                    'public.skadia_activity_detail_parent'::regclass,
				                                    'public.skadia_activity_detail_stream'::regclass)),
				'versions', (SELECT jsonb_agg(to_jsonb(m) ORDER BY m.version) FROM public.schema_migrations AS m)
			)::text,
			NOT pg_has_role(r.oid,$2::name::regrole,'SET')
			  AND NOT pg_has_role(r.oid,$2::name::regrole,'USAGE')
			  AND NOT has_schema_privilege($2::name,'public','CREATE')
			  AND NOT (r.rolcanlogin OR r.rolsuper OR r.rolcreaterole OR r.rolbypassrls),
			pg_has_role(r.oid,$2::name::regrole,'MEMBER WITH ADMIN OPTION')
			FROM pg_roles AS r WHERE r.rolname=$1`, name, stream).Scan(&state, &temporaryGrantsAbsent, &admin)
		if err != nil || !temporaryGrantsAbsent || admin != wantAdmin {
			t.Fatalf("unexpected migration role state: temporary grants absent=%v, ADMIN=%v (want %v), err=%v",
				temporaryGrantsAbsent, admin, wantAdmin, err)
		}
		return state
	}
	assertNoViews := func() {
		t.Helper()
		var absent bool
		err := tx.QueryRow(ctx, `
			SELECT to_regclass('public.skadia_activity_recording_sources') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_sources') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_stream') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_field_catalog') IS NULL
			   AND to_regclass('public.skadia_activity_measurement_fields') IS NULL`).Scan(&absent)
		if err != nil || !absent {
			t.Fatalf("measurement views still present: absent=%v, err=%v", absent, err)
		}
	}

	before := snapshot(true)
	measurementMigrationExec(t, tx, "SET LOCAL ROLE "+owner)
	measurementMigrationExec(t, tx, up)
	measurementMigrationExec(t, tx, "RESET ROLE")
	measurementMigrationACL(t, tx)
	var invokerOwners int
	err = tx.QueryRow(ctx, `
		SELECT count(*) FROM pg_class AS c
		WHERE c.oid IN ('public.skadia_activity_recording_sources'::regclass,
		                'public.skadia_activity_measurement_sources'::regclass,
		                'public.skadia_activity_measurement_field_catalog'::regclass)
		  AND c.relowner=$1::name::regrole`, name).Scan(&invokerOwners)
	if err != nil || invokerOwners != 3 || snapshot(true) != before {
		t.Fatalf("non-superuser upgrade changed prior state or left wrong owners: owners=%d, err=%v", invokerOwners, err)
	}
	measurementMigrationExec(t, tx, "SET LOCAL ROLE "+owner)
	measurementMigrationExec(t, tx, down)
	measurementMigrationExec(t, tx, "RESET ROLE")
	assertNoViews()
	if snapshot(true) != before {
		t.Fatal("non-superuser downgrade changed prior objects, membership or schema access")
	}

	// Remove only ADMIN. The rejected upgrade must roll back temporary grants
	// and all new objects without touching the old scoped stream view.
	measurementMigrationExec(t, tx, "REVOKE ADMIN OPTION FOR "+streamIdent+" FROM "+owner)
	before = snapshot(false)
	attempt, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	measurementMigrationExec(t, attempt, "SET LOCAL ROLE "+owner)
	_, upErr := attempt.Exec(ctx, up)
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var dbErr *pgconn.PgError
	if !errors.As(upErr, &dbErr) || dbErr.Code != "42501" {
		t.Fatalf("upgrade without ADMIN and SET must fail with insufficient privilege: %v", upErr)
	}
	assertNoViews()
	if snapshot(false) != before {
		t.Fatal("refusal changed prior objects, membership, schema access or the version table")
	}
}

func TestMigration_ActivityMeasurementReads_FieldProjection(t *testing.T) {
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	own, other := uuid.New(), uuid.New()
	activity, foreign := uuid.New(), uuid.New()
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	measurementMigrationExec(t, tx, `
		INSERT INTO public.users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test'), ($2, $2::uuid::text, 'test')`, own, other)
	measurementMigrationExec(t, tx, `
		INSERT INTO public.activities (id, user_id, sport_type, started_at, ended_at)
		VALUES ($1, $2, 'running', $5::timestamptz, $5::timestamptz + interval '1 minute'),
		       ($3, $4, 'running', $5::timestamptz, $5::timestamptz + interval '1 minute')`, activity, own, foreign, other, start)
	key := "measurement_" + uuid.NewString()
	legacyKey := strings.Repeat("0", 64) + "32767"
	longKey := strings.Repeat("9", 80)
	app := uuid.New()
	appID := strings.ReplaceAll(app.String(), "-", "")
	measurementMigrationExec(t, tx, `
		INSERT INTO public.developer_field_definitions
			(application_id, developer_data_index, field_definition_number, field_name, units)
		VALUES (uuid_send($1), 0, 1, $2, 'm'),
		       (uuid_send($1), 0, 0, $2 || '_zero', 'W'),
		       (uuid_send($1), 0, 32767, $2 || '_legacy', 's')`, app, key)
	measurementMigrationExec(t, tx, `
		INSERT INTO public.activity_streams (activity_id, time, developer_fields)
		SELECT $1::uuid, $3::timestamptz - g * interval '1 second',
		       CASE WHEN g = 0 THEN jsonb_build_object('too_late', 1)
		            WHEN g = 5000 THEN jsonb_build_object(
		                $4::text, 1, '_skadia_format', 1, $5::text, 1,
		                '000', 1, '32768', 1, $6::text, 1, '', 1)
		            ELSE jsonb_build_object($4::text, 1, '_skadia_format', 1) END
		FROM generate_series(0, 5000) AS g
		UNION ALL SELECT $2::uuid, $3::timestamptz, jsonb_build_object('foreign_field', 1)`, activity, foreign, start, key, legacyKey, longKey)

	// A lossless stored range can include samples before the display window.
	measurementMigrationExec(t, tx, `
		UPDATE public.activities SET stream_time_rev=streams_rev,
		    stream_time_min=$2::timestamptz - interval '5000 seconds', stream_time_max=$2
		WHERE id=$1`, activity, start)
	var request string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		account, root uuid.UUID
		mode          string
		want          bool
	}{
		{own, activity, "self", true},
		{own, foreign, "self", false},
		{other, activity, "self", false},
		{own, activity, "stored", false},
		{own, activity, "", false},
	} {
		measurementMigrationExec(t, tx, `
			SELECT set_config('app.current_user_id', $1::uuid::text, true),
			       set_config('skadia.activity_measurement_id', $2::uuid::text, true),
			       set_config('skadia.activity_measurement_mode', $3, true)`, tc.account, tc.root, tc.mode)
		measurementMigrationExec(t, tx, "SET LOCAL ROLE "+pgx.Identifier{request}.Sanitize())
		var got map[string][3]string
		err := tx.QueryRow(t.Context(), `
			SELECT coalesce(jsonb_object_agg(field_key, jsonb_build_array(field_name, units, app_id)), '{}'::jsonb)
			FROM public.skadia_activity_measurement_fields`).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		var want map[string][3]string
		if tc.want {
			want = map[string][3]string{
				key:       {key, "m", appID},
				legacyKey: {key + "_legacy", "s", appID},
				"000":     {key + "_zero", "W", appID},
				"32768":   {"32768", "", ""},
				longKey:   {longKey, "", ""},
				"":        {"", "", ""},
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("fields for mode %q = %v, want %v", tc.mode, got, want)
		}
		measurementMigrationExec(t, tx, "RESET ROLE")
	}
}
