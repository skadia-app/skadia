package migrations_test

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_ActivityRequestRules_RoundTrip(t *testing.T) {
	ctx := t.Context()
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := migrationSQLFilesByTopic(t, "activity_request_rules")
	// Exercise an upgrade with existing rows without committing cluster DDL.
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	requestAccountScopeRollback(t, tx)
	_, storedAnalyticsDown := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	exec(storedAnalyticsDown) // Remove later stored analytics policies and grants before dropping the request role.
	_, deletedSegmentsDown := migrationSQLFilesByTopic(t, "deleted_account_segments")
	exec(deletedSegmentsDown) // A later segment policy also uses the request role.
	_, contributionsDown := migrationSQLFilesByTopic(t, "contribution_outings")
	exec(contributionsDown) // It builds on the view of the next one.
	_, summitsDown := migrationSQLFilesByTopic(t, "summits_of_counting_activities")
	exec(summitsDown) // It builds on the recordings view, like the next one.
	_, countedDown := migrationSQLFilesByTopic(t, "counted_activities_view")
	exec(countedDown)
	_, notificationsDown := migrationSQLFilesByTopic(t, "notification_request_reads")
	exec(notificationsDown)
	_, workoutDown := migrationSQLFilesByTopic(t, "workout_request_reads")
	if _, err := tx.Exec(ctx, workoutDown); err != nil {
		t.Fatal(err)
	}
	_, liftDown := migrationSQLFilesByTopic(t, "activity_lift_reads")
	exec(liftDown)
	_, recordingsDown := migrationSQLFilesByTopic(t, "activity_recordings_view")
	exec(recordingsDown) // The view grants read access to the request role.
	_, bestEffortDown := migrationSQLFilesByTopic(t, "best_effort_request_rules")
	exec(bestEffortDown)
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	exec(zoneProfileDown)
	_, gearRemovalsDown := migrationSQLFilesByTopic(t, "activity_gear_removals")
	exec(gearRemovalsDown) // A later table also uses the request policy.
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	exec(measurementDown)
	_, titleSettingsDown := migrationSQLFilesByTopic(t, "activity_title_settings")
	exec(titleSettingsDown) // Remove later title-setting grants before dropping the request role.
	_, errorsDown := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	exec(errorsDown) // The enrichment error policy also depends on the request role.
	_, streamDown := migrationSQLFilesByTopic(t, "activity_detail_stream")
	exec(streamDown) // Remove later grants before dropping the request role.
	exec(down)
	var restored bool
	if err := tx.QueryRow(ctx, `
        SELECT NOT EXISTS (SELECT FROM pg_roles WHERE rolname=public.skadia_db_role('skadia_request'))
           AND to_regprocedure('public.skadia_request_policy(regclass,boolean,boolean)') IS NULL
           AND NOT (SELECT prosecdef FROM pg_proc WHERE oid='public.invalidate_fusion_cache()'::regprocedure)
           AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.activities'::regclass)
           AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid='public.activity_events'::regclass)`).Scan(&restored); err != nil || !restored {
		t.Fatalf("restore pre-upgrade state: %v, %v", restored, err)
	}
	var uid string
	if err := tx.QueryRow(ctx, `
        WITH u AS (INSERT INTO users(username) VALUES(gen_random_uuid()::text) RETURNING id)
        INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM u RETURNING user_id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	exec(up)
	testdb.SetRequestAccount(t, tx, uid)
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM activities").Scan(&count); err != nil || count != 1 {
		t.Fatalf("upgraded rows: %d, %v", count, err)
	}
}

func TestMigration_ActivityRequestRules_PreservesTableSettings(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_request_rules")
	pool := testdb.OpenOwn(t)
	for _, tc := range []struct {
		name  string
		setup string
	}{
		{name: "pristine"},
		{
			name: "pre-hardened",
			setup: `
				ALTER TABLE public.user_files ENABLE ROW LEVEL SECURITY;
				ALTER TABLE public.activity_events ENABLE ROW LEVEL SECURITY;
				ALTER TABLE public.activity_events FORCE ROW LEVEL SECURITY;
				CREATE POLICY preexisting_activity_events ON public.activity_events
					FOR SELECT TO CURRENT_USER USING (false);`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			exec := func(step, sql string) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
			}

			requestAccountScopeRollback(t, tx)
			_, storedAnalyticsDown := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
			exec("later stored analytics request reads downgrade", storedAnalyticsDown)
			_, deletedSegmentsDown := migrationSQLFilesByTopic(t, "deleted_account_segments")
			exec("later deleted account segments downgrade", deletedSegmentsDown)
			_, contributionsDown := migrationSQLFilesByTopic(t, "contribution_outings")
			exec("later contribution outings downgrade", contributionsDown)
			_, summitsDown := migrationSQLFilesByTopic(t, "summits_of_counting_activities")
			exec("later summits downgrade", summitsDown)
			_, countedDown := migrationSQLFilesByTopic(t, "counted_activities_view")
			exec("later counted activities view downgrade", countedDown)
			_, notificationsDown := migrationSQLFilesByTopic(t, "notification_request_reads")
			exec("later notification reads downgrade", notificationsDown)
			_, workoutDown := migrationSQLFilesByTopic(t, "workout_request_reads")
			if _, err := tx.Exec(ctx, workoutDown); err != nil {
				t.Fatal(err)
			}
			_, liftDown := migrationSQLFilesByTopic(t, "activity_lift_reads")
			exec("later lift reads downgrade", liftDown)
			_, recordingsDown := migrationSQLFilesByTopic(t, "activity_recordings_view")
			exec("later recordings view downgrade", recordingsDown)
			_, bestEffortDown := migrationSQLFilesByTopic(t, "best_effort_request_rules")
			exec("later best effort request rules downgrade", bestEffortDown)
			_, gearRemovalsDown := migrationSQLFilesByTopic(t, "activity_gear_removals")
			exec("later gear removals downgrade", gearRemovalsDown)
			var targets []string
			if err := tx.QueryRow(ctx, `
				SELECT array_agg(c.relname::text ORDER BY c.relname)
				FROM pg_catalog.pg_policy p
				JOIN pg_catalog.pg_class c ON c.oid = p.polrelid
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = 'public' AND p.polname = 'request_account'
				  AND (SELECT oid FROM pg_catalog.pg_roles
				       WHERE rolname = public.skadia_db_role('skadia_request')) = ANY(p.polroles)
			`).Scan(&targets); err != nil || len(targets) != 46 {
				t.Fatalf("read request-policy targets: %d tables, %v", len(targets), err)
			}

			_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
			exec("later activity zone profile downgrade", zoneProfileDown)
			_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
			exec("later measurement reads downgrade", measurementDown)
			_, titleSettingsDown := migrationSQLFilesByTopic(t, "activity_title_settings")
			exec("later title settings downgrade", titleSettingsDown)
			_, errorsDown := migrationSQLFilesByTopic(t, "enrichment_status_errors")
			exec("later enrichment errors downgrade", errorsDown)
			_, streamDown := migrationSQLFilesByTopic(t, "activity_detail_stream")
			exec("later detail stream downgrade", streamDown)
			exec("initial downgrade", down)
			if tc.setup != "" {
				exec("prepare installation state", tc.setup)
			}
			tableSettings := func() string {
				t.Helper()
				var state string
				if err := tx.QueryRow(ctx, `
					SELECT jsonb_object_agg(c.relname, jsonb_build_object(
						'enabled', c.relrowsecurity,
						'forced', c.relforcerowsecurity,
						'owner', pg_catalog.pg_get_userbyid(c.relowner),
						'acl', (
							SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantor, a.grantee, a.privilege_type)
							FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) a
						),
						'policies', (
							SELECT jsonb_agg(to_jsonb(p) ORDER BY p.policyname)
							FROM pg_catalog.pg_policies p
							WHERE p.schemaname = n.nspname AND p.tablename = c.relname
						)))::text
					FROM pg_catalog.pg_class c
					JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
					WHERE n.nspname = 'public' AND c.relname::text = ANY($1::text[])
				`, targets).Scan(&state); err != nil {
					t.Fatalf("read table settings: %v", err)
				}
				return state
			}
			before := tableSettings()
			for range 2 {
				exec("upgrade", up)
				exec("downgrade", down)
				if got := tableSettings(); got != before {
					t.Fatal("downgrade changed pre-upgrade table settings")
				}
			}
		})
	}
}

func TestMigration_ActivityRequestRules_DownIsOneStatement(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "activity_request_rules")
	header, body, ok := strings.Cut(strings.TrimSpace(down), "\n")
	if !ok {
		t.Fatal("downgrade has no dollar-quoted DO block")
	}
	delimiter, ok := strings.CutPrefix(strings.TrimSpace(header), "DO ")
	if !ok || len(delimiter) < 2 || !strings.HasPrefix(delimiter, "$") || !strings.HasSuffix(delimiter, "$") {
		t.Fatal("downgrade must begin with a dollar-quoted DO block")
	}
	// A manual client may continue to the next statement after an error.
	// Keep every rollback mutation inside the snapshot validation block.
	_, tail, ok := strings.Cut(body, delimiter)
	if !ok || strings.TrimSpace(tail) != ";" {
		t.Fatal("downgrade must not contain statements outside the guarded DO block")
	}
}

func TestMigration_ActivityRequestRules_RejectsInvalidRollbackSnapshot(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "activity_request_rules")
	pool := testdb.OpenOwn(t)
	for _, tc := range []struct {
		name, setup, want string
	}{
		{
			name:  "missing",
			setup: "DROP TABLE public.skadia_previous_request_rls",
			want:  "RLS snapshot is missing",
		},
		{
			name:  "incomplete",
			setup: "DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'activity_events'",
			want:  "RLS snapshot does not match installed policies",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			requestAccountScopeRollback(t, tx)
			_, deletedSegmentsDown := migrationSQLFilesByTopic(t, "deleted_account_segments")
			if _, err := tx.Exec(ctx, deletedSegmentsDown); err != nil {
				t.Fatal(err)
			}
			_, notificationsDown := migrationSQLFilesByTopic(t, "notification_request_reads")
			if _, err := tx.Exec(ctx, notificationsDown); err != nil {
				t.Fatal(err)
			}
			_, workoutDown := migrationSQLFilesByTopic(t, "workout_request_reads")
			if _, err := tx.Exec(ctx, workoutDown); err != nil {
				t.Fatal(err)
			}
			_, liftDown := migrationSQLFilesByTopic(t, "activity_lift_reads")
			if _, err := tx.Exec(ctx, liftDown); err != nil {
				t.Fatal(err)
			}
			_, bestEffortDown := migrationSQLFilesByTopic(t, "best_effort_request_rules")
			if _, err := tx.Exec(ctx, bestEffortDown); err != nil {
				t.Fatal(err)
			}
			_, gearRemovalsDown := migrationSQLFilesByTopic(t, "activity_gear_removals")
			if _, err := tx.Exec(ctx, gearRemovalsDown); err != nil {
				t.Fatal(err)
			}
			// Establish the healthy original snapshot before corrupting it. Later
			// migrations must not make this negative fixture fail for another reason.
			var validSnapshot bool
			if err := tx.QueryRow(ctx, `
                SELECT (SELECT count(*) = 46 FROM public.skadia_previous_request_rls)
                   AND NOT EXISTS (
                       SELECT FROM public.skadia_previous_request_rls s
                       FULL JOIN (
                           SELECT c.relname
                           FROM pg_catalog.pg_policy p
                           JOIN pg_catalog.pg_class c ON c.oid = p.polrelid
                           WHERE c.relnamespace = 'public'::regnamespace
                             AND p.polname = 'request_account'
                             AND p.polroles = ARRAY[public.skadia_db_role('skadia_request')::regrole::oid]
                       ) p ON p.relname = s.relation_name
                       WHERE s.relation_name IS NULL OR p.relname IS NULL
                   )`).Scan(&validSnapshot); err != nil || !validSnapshot {
				t.Fatalf("expected the intact 46-table request policy snapshot: %v (%v)", validSnapshot, err)
			}
			if _, err := tx.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			attempt, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, downErr := attempt.Exec(ctx, down)
			if err := attempt.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if downErr == nil || !strings.Contains(downErr.Error(), tc.want) {
				t.Fatalf("downgrade error = %v, want %q", downErr, tc.want)
			}

			var intact bool
			if err := tx.QueryRow(ctx, `
				SELECT (SELECT relrowsecurity FROM pg_catalog.pg_class
				        WHERE oid = 'public.activity_events'::regclass)
				   AND EXISTS (SELECT FROM pg_catalog.pg_policy
				               WHERE polrelid = 'public.activity_events'::regclass
				                 AND polname = 'request_account')
				   AND EXISTS (SELECT FROM pg_catalog.pg_roles
				               WHERE rolname = public.skadia_db_role('skadia_request'))
			`).Scan(&intact); err != nil || !intact {
				t.Fatalf("failed downgrade changed migration state: intact=%v, %v", intact, err)
			}
		})
	}
}
