package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func liftReadsMigrationTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func liftReadsExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func liftReadsTrue(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := tx.QueryRow(t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("lift migration assertion: %v (%v)", ok, err)
	}
}

func TestMigration_ActivityLiftReads_RoundTripPreservesGrants(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, down)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	// Existing partial grants and operator policies are not owned by this migration.
	liftReadsExec(t, tx, `GRANT SELECT(id) ON public.segment_efforts TO `+pgx.Identifier{role}.Sanitize())
	liftReadsExec(t, tx, `GRANT SELECT(enable_lift_detection) ON public.user_enrichment_settings TO `+pgx.Identifier{role}.Sanitize())
	liftReadsExec(t, tx, `CREATE POLICY synthetic_lift_effort_policy ON public.segment_efforts FOR SELECT TO `+pgx.Identifier{role}.Sanitize()+` USING (false)`)
	before := titleSettingsState(t, tx)
	liftReadsExec(t, tx, up)
	liftReadsTrue(t, tx, `SELECT NOT has_table_privilege($1::name,'public.segment_efforts','SELECT,INSERT,UPDATE,DELETE')
        AND has_column_privilege($1::name,'public.segment_efforts','segment_id','SELECT')
        AND NOT has_column_privilege($1::name,'public.segment_efforts','avg_power_w','SELECT')
        AND NOT has_table_privilege($1::name,'public.segments','SELECT,INSERT,UPDATE,DELETE')
        AND has_column_privilege($1::name,'public.segments','osm_lift_id','SELECT')
        AND NOT has_column_privilege($1::name,'public.segments','name','SELECT')
        AND NOT has_any_column_privilege($1::name,'public.osm_lifts','SELECT')
        AND NOT EXISTS (SELECT FROM pg_policy WHERE polrelid='public.segment_efforts'::regclass AND polname='request_lift_read')`, role)
	testdb.SetRequestAccount(t, tx, uuid.NewString())
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT id FROM public.segment_efforts)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	liftReadsExec(t, tx, down)
	if after := titleSettingsState(t, tx); after != before {
		t.Fatal("rollback changed existing settings grants or policies")
	}
	liftReadsTrue(t, tx, `SELECT has_column_privilege($1::name,'public.segment_efforts','id','SELECT')
        AND NOT has_column_privilege($1::name,'public.segment_efforts','segment_id','SELECT')
        AND EXISTS(SELECT FROM pg_policy WHERE polrelid='public.segment_efforts'::regclass AND polname='synthetic_lift_effort_policy')
        AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.segment_efforts'::regclass)
        AND to_regclass('public.skadia_activity_lift_labels') IS NULL`, role)
	liftReadsExec(t, tx, up)
}

func TestMigration_ActivityLiftReads_CatalogReplacement(t *testing.T) {
	tx := liftReadsMigrationTx(t)
	// Prime the function's plan before replacing the catalog relation.
	testdb.SetRequestAccount(t, tx, uuid.NewString())
	liftReadsTrue(t, tx, `SELECT count(*) >= 0 FROM public.skadia_lift_osm_metadata(780001)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	// Same DROP/RENAME contract as OSM repair; no global or shared sequence changes.
	liftReadsExec(t, tx, `CREATE TABLE public.synthetic_lift_catalog AS SELECT * FROM public.osm_lifts WITH NO DATA`)
	liftReadsExec(t, tx, `DROP TABLE public.osm_lifts`)
	liftReadsExec(t, tx, `ALTER TABLE public.synthetic_lift_catalog RENAME TO osm_lifts`)
	liftReadsExec(t, tx, `INSERT INTO public.osm_lifts(osm_id,name,aerialway,geom,source_region)
        VALUES(780001,NULL,NULL,ST_GeomFromText('LINESTRING(1 1,1.03 1.03)',4326),'fixture-b'),
              (780001,'Synthetic lift','gondola',ST_GeomFromText('LINESTRING(1 1,1.01 1.01)',4326),'fixture-a')`)
	testdb.SetRequestAccount(t, tx, uuid.NewString())
	liftReadsTrue(t, tx, `SELECT count(*)=1 AND bool_and(osm_name='Synthetic lift' AND osm_aerialway='gondola')
        FROM public.skadia_lift_osm_metadata(780001)`)
}

func TestMigration_ActivityLiftReads_PreservesChangedPolicy(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, `ALTER POLICY request_lift_scope ON public.segments USING(false)`)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), down)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failure == nil || !strings.Contains(failure.Error(), "installed policies changed") {
		t.Fatalf("expected rollback refusal, got %v", failure)
	}
	liftReadsTrue(t, tx, `SELECT to_regclass('public.skadia_activity_lift_labels') IS NOT NULL`)
}

func TestMigration_ActivityLiftReads_ProtectedCatalogIsNotBypassed(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, down)
	liftReadsExec(t, tx, `ALTER TABLE public.osm_lifts ENABLE ROW LEVEL SECURITY`)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), up)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failure == nil || !strings.Contains(failure.Error(), "local row security rules") {
		t.Fatalf("expected unchanged protected catalog: %v", failure)
	}
	liftReadsTrue(t, tx, `SELECT (SELECT relrowsecurity FROM pg_class WHERE oid='public.osm_lifts'::regclass)
        AND to_regclass('public.skadia_activity_lift_refs') IS NULL`)
}

func TestMigration_ActivityLiftReads_AccountBindingAndOperatorRules(t *testing.T) {
	tx := liftReadsMigrationTx(t)
	a, b, actA, actB, seg, version, effort, candidate := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	liftReadsExec(t, tx, `INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test'),($2,$2::uuid::text,'test')`, a, b)
	liftReadsExec(t, tx, `INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'running',now()),($3,$4,'running',now())`, actA, a, actB, b)
	liftReadsExec(t, tx, `INSERT INTO segments(id,name,created_by,visibility) VALUES($1,'Synthetic lift',$2,'public')`, seg, a)
	liftReadsExec(t, tx, `INSERT INTO segment_versions(id,segment_id,version_number,track,valid_from) VALUES($1,$2,1,ST_GeomFromText('LINESTRING(1 1,1.01 1.01)',4326),CURRENT_DATE)`, version, seg)
	liftReadsExec(t, tx, `INSERT INTO segment_efforts(id,segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s) VALUES($1,$2,$3,$4,$5,now(),180)`, effort, seg, version, actA, a)
	liftReadsExec(t, tx, `INSERT INTO activity_lift_candidates(id,activity_id,started_at,ended_at,duration_s,ascent_m,confidence,segment_effort_id) VALUES($1,$2,now(),now()+interval '3 minutes',180,120,'high',$3)`, candidate, actA, effort)
	bind := func(account, activity string) {
		t.Helper()
		liftReadsExec(t, tx, `SELECT set_config('skadia.activity_detail_id',$1,true)`, activity)
		testdb.SetRequestAccount(t, tx, account)
	}
	bind(a, actA)
	liftReadsTrue(t, tx, `SELECT (SELECT count(*)=1 FROM segment_efforts WHERE id=$1) AND (SELECT count(*)=1 FROM segments WHERE id=$2)`, effort, seg)
	liftReadsExec(t, tx, `RESET ROLE`)
	bind(b, actA)
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT id FROM segment_efforts) AND NOT EXISTS(SELECT id FROM segments)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	bind(a, "")
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT id FROM segment_efforts)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	// These are normal per-installation filters on existing reads.
	liftReadsExec(t, tx, `CREATE POLICY synthetic_lift_label_filter ON segments AS RESTRICTIVE FOR SELECT TO `+pgx.Identifier{role}.Sanitize()+` USING(false)`)
	bind(a, actA)
	liftReadsTrue(t, tx, `SELECT (SELECT count(*)=1 FROM segment_efforts) AND NOT EXISTS(SELECT id FROM segments)
        AND (SELECT count(*)=1 AND bool_and(osm_name IS NULL) FROM skadia_activity_lift_labels)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	liftReadsExec(t, tx, `DROP POLICY synthetic_lift_label_filter ON segments`)
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	liftReadsExec(t, tx, down)
	liftReadsExec(t, tx, `CREATE POLICY synthetic_existing_lift_filter ON segment_efforts FOR SELECT TO `+pgx.Identifier{role}.Sanitize()+` USING(false)`)
	liftReadsExec(t, tx, up)
	bind(a, actA)
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT id FROM segment_efforts) AND NOT EXISTS(SELECT id FROM segments)
        AND (SELECT count(*)=1 FROM skadia_activity_lift_refs)`)
}

func TestMigration_ActivityLiftReads_PreservesChangedColumnGrant(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	liftReadsExec(t, tx, `GRANT SELECT(osm_lift_id) ON public.segments TO `+pgx.Identifier{role}.Sanitize()+` WITH GRANT OPTION`)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), down)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failure == nil || !strings.Contains(failure.Error(), "installed column grant changed") {
		t.Fatalf("expected unchanged column grant: %v", failure)
	}
	liftReadsTrue(t, tx, `SELECT has_column_privilege($1::name,'public.segments','osm_lift_id','SELECT WITH GRANT OPTION')
        AND to_regclass('public.skadia_activity_lift_labels') IS NOT NULL`, role)
}

// A permissive local policy must not broaden the new direct column access.
func TestMigration_ActivityLiftReads_SettingsScopeIsMandatory(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, down)
	a, b := titleSettingsAccount(t, tx), titleSettingsAccount(t, tx)
	liftReadsExec(t, tx, `INSERT INTO public.user_enrichment_settings(user_id,enable_lift_detection,enable_lift_detection_osm,enable_lift_detection_heuristic)
        VALUES($1,true,false,true),($2,false,true,false)`, a, b)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	liftReadsExec(t, tx, `CREATE POLICY synthetic_settings_access ON public.user_enrichment_settings FOR SELECT TO `+pgx.Identifier{role}.Sanitize()+` USING(true)`)
	before := titleSettingsState(t, tx)
	liftReadsExec(t, tx, up)
	for i, account := range []string{a, b} {
		testdb.SetRequestAccount(t, tx, account)
		liftReadsTrue(t, tx, `SELECT count(*)=1 AND bool_and(user_id=$1::uuid)
            AND bool_and(enable_lift_detection=$2) AND bool_and(enable_lift_detection_osm=(NOT $2::boolean))
            AND bool_and(enable_lift_detection_heuristic=$2) FROM public.user_enrichment_settings`, account, i == 0)
		liftReadsExec(t, tx, `RESET ROLE`)
	}
	testdb.SetRequestAccount(t, tx, uuid.NewString())
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT enable_lift_detection FROM public.user_enrichment_settings)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	liftReadsExec(t, tx, down)
	if after := titleSettingsState(t, tx); after != before {
		t.Fatal("rollback changed the existing settings policy or grants")
	}
}

func TestMigration_ActivityLiftReads_CachedCatalogProtection(t *testing.T) {
	tx := liftReadsMigrationTx(t)
	testdb.SetRequestAccount(t, tx, uuid.NewString())
	liftReadsTrue(t, tx, `SELECT count(*)>=0 FROM public.skadia_lift_osm_metadata(780001)`)
	liftReadsExec(t, tx, `RESET ROLE`)
	liftReadsExec(t, tx, `ALTER TABLE public.osm_lifts ENABLE ROW LEVEL SECURITY`)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testdb.SetRequestAccount(t, attempt, uuid.NewString())
	_, failure := attempt.Exec(t.Context(), `SELECT * FROM public.skadia_lift_osm_metadata(780001)`)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failure == nil || !strings.Contains(failure.Error(), "local row security rules") {
		t.Fatalf("cached helper must refuse protected catalog: %v", failure)
	}
	liftReadsTrue(t, tx, `SELECT (SELECT relrowsecurity FROM pg_class WHERE oid='public.osm_lifts'::regclass)
        AND to_regclass('public.skadia_activity_lift_labels') IS NOT NULL`)
}

func TestMigration_ActivityLiftReads_PreservesChangedScopeGrant(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, down)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	liftReadsExec(t, tx, `REVOKE EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(uuid) FROM PUBLIC, `+pgx.Identifier{role}.Sanitize())
	liftReadsExec(t, tx, up)
	liftReadsTrue(t, tx, `SELECT (obj_description('public.skadia_activity_lift_refs'::regclass,'pg_class')::jsonb->>'scope_execute')::boolean`)
	liftReadsExec(t, tx, `GRANT EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(uuid) TO `+pgx.Identifier{role}.Sanitize()+` WITH GRANT OPTION`)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), down)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failure == nil || !strings.Contains(failure.Error(), "installed scope function grant changed") {
		t.Fatalf("expected unchanged scope function grant: %v", failure)
	}
	liftReadsTrue(t, tx, `SELECT has_function_privilege($1::name,'public.skadia_current_user_can_view_access_scope(uuid)','EXECUTE WITH GRANT OPTION')
        AND to_regclass('public.skadia_activity_lift_labels') IS NOT NULL`, role)
}

func TestMigration_ActivityLiftReads_PreservesSettingsDefaultDeny(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_lift_reads")
	tx := liftReadsMigrationTx(t)
	liftReadsExec(t, tx, down)
	a, b := titleSettingsAccount(t, tx), titleSettingsAccount(t, tx)
	liftReadsExec(t, tx, `INSERT INTO public.user_enrichment_settings(user_id) VALUES($1),($2)`, a, b)
	// The operator retained the title grants but removed their read policy.
	liftReadsExec(t, tx, `DROP POLICY request_activity_title_settings ON public.user_enrichment_settings`)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	liftReadsTrue(t, tx, `SELECT has_column_privilege($1::name,'public.user_enrichment_settings','enable_auto_naming','SELECT')
        AND NOT EXISTS(SELECT FROM pg_policy p WHERE p.polrelid='public.user_enrichment_settings'::regclass AND p.polcmd IN ('*','r')
            AND EXISTS(SELECT FROM unnest(p.polroles) role_oid WHERE CASE WHEN role_oid=0 THEN true ELSE pg_has_role($1::name,role_oid,'USAGE') END))`, role)
	before := titleSettingsState(t, tx)
	for _, account := range []string{a, b} {
		testdb.SetRequestAccount(t, tx, account)
		liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT enable_auto_naming FROM public.user_enrichment_settings)`)
		liftReadsExec(t, tx, `RESET ROLE`)
	}
	liftReadsExec(t, tx, up)
	for _, account := range []string{a, b} {
		testdb.SetRequestAccount(t, tx, account)
		liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT enable_auto_naming,enable_lift_detection,enable_lift_detection_osm,enable_lift_detection_heuristic FROM public.user_enrichment_settings)`)
		liftReadsExec(t, tx, `RESET ROLE`)
	}
	liftReadsTrue(t, tx, `SELECT NOT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.user_enrichment_settings'::regclass AND polname='request_lift_read')`)
	liftReadsExec(t, tx, down)
	if after := titleSettingsState(t, tx); after != before {
		t.Fatal("rollback changed the default-deny settings configuration")
	}
}
