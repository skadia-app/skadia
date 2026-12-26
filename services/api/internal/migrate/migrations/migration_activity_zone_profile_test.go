package migrations_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_ActivityZoneProfile_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_zone_profile")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(down)
	var request, readonly string
	if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request'), public.skadia_db_role('skadia_readonly')`).Scan(&request, &readonly); err != nil {
		t.Fatal(err)
	}
	exec("ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO PUBLIC, " + pgx.Identifier{readonly}.Sanitize())
	snapshot := func() string {
		t.Helper()
		var state string
		err := tx.QueryRow(ctx, `
            SELECT jsonb_agg(jsonb_build_array(c.relname, c.relowner, c.relacl, c.reloptions,
                        c.relrowsecurity, c.relforcerowsecurity) ORDER BY c.relname)::text
            FROM pg_catalog.pg_class AS c
            WHERE c.oid IN ('public.users'::regclass, 'public.skadia_activity_measurement_sources'::regclass)`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	assertACL := func() {
		t.Helper()
		var ok bool
		err := tx.QueryRow(ctx, `
            SELECT has_table_privilege($1::name, c.oid, 'SELECT')
                AND NOT has_table_privilege($1::name, c.oid, 'INSERT,UPDATE,DELETE')
                AND NOT has_any_column_privilege($1::name, 'public.users', 'SELECT')
                AND NOT has_table_privilege($2::name, c.oid, 'SELECT')
                AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) WHERE grantee = 0)
                AND ARRAY['security_barrier=true','security_invoker=false'] <@ c.reloptions
                AND (SELECT array_agg(attname::text ORDER BY attnum)
                     FROM pg_catalog.pg_attribute
                     WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped)
                    = ARRAY['max_hr_bpm','max_hr_detected_bpm','birth_year']
            FROM pg_catalog.pg_class AS c
            WHERE c.oid = 'public.skadia_activity_zone_profile'::regclass`, request, readonly).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("zone profile view shape or permissions invalid: ok=%v, err=%v", ok, err)
		}
	}

	own, other := uuid.New(), uuid.New()
	activity, foreign := uuid.New(), uuid.New()
	exec(`INSERT INTO public.users (id, username, registration_source, max_hr_bpm, max_hr_detected_bpm, birth_date)
          VALUES ($1, $1::uuid::text, 'test', 193, 184, DATE '1988-09-10'),
                 ($2, $2::uuid::text, 'test', 190, 177, DATE '0001-01-01 BC')`, own, other)
	exec(`INSERT INTO public.activities (id, user_id, sport_type, started_at)
          VALUES ($1, $2, 'running', '2026-03-10 08:00:00+00'),
                 ($3, $4, 'running', '2026-03-10 08:00:00+00')`, activity, own, foreign, other)

	type facts struct{ manual, detected, year int }
	check := func(account, root, mode string, want *facts) {
		t.Helper()
		exec(`SELECT set_config('app.current_user_id', $1, true),
                     set_config('skadia.activity_measurement_id', $2, true),
                     set_config('skadia.activity_measurement_mode', $3, true)`, account, root, mode)
		exec("SET LOCAL ROLE " + pgx.Identifier{request}.Sanitize())
		var got facts
		err := tx.QueryRow(ctx, `SELECT max_hr_bpm, max_hr_detected_bpm, birth_year
                               FROM public.skadia_activity_zone_profile`).Scan(&got.manual, &got.detected, &got.year)
		exec("RESET ROLE")
		if want == nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("expected no profile, got %+v: %v", got, err)
			}
		} else if err != nil || got != *want {
			t.Fatalf("profile facts = %+v, want %+v: %v", got, *want, err)
		}
	}

	exec(up)
	assertACL()
	check(own.String(), activity.String(), "self", &facts{193, 184, 1988})
	check(other.String(), foreign.String(), "self", &facts{190, 177, 0})
	check(own.String(), foreign.String(), "self", nil)
	check(other.String(), activity.String(), "self", nil)
	check("", activity.String(), "self", nil)
	check(own.String(), "", "self", nil)
	check(own.String(), activity.String(), "stored", nil)
	check(own.String(), activity.String(), "", nil)
	exec(`CREATE POLICY test_zone_profile_invisible ON public.activities AS RESTRICTIVE FOR SELECT TO ` +
		pgx.Identifier{request}.Sanitize() + ` USING (false)`)
	check(own.String(), activity.String(), "self", nil)
	exec(`DROP POLICY test_zone_profile_invisible ON public.activities`)
	if snapshot() != before {
		t.Fatal("profile migration changed prior grants or ownership")
	}
	exec(down)
	var absent bool
	err = tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass('public.skadia_activity_zone_profile') IS NULL`).Scan(&absent)
	if err != nil || !absent || snapshot() != before {
		t.Fatalf("profile downgrade changed prior objects or did not drop the view: absent=%v, err=%v", absent, err)
	}
	exec(up)
	assertACL()
	check(own.String(), activity.String(), "self", &facts{193, 184, 1988})
}
