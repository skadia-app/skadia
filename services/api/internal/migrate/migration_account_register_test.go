package migrate_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/auth"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Account objects in application schemas have to be classified before
// installation can give the new roles any rights on them. A function with the
// rights of its owner names its search path and searches temporary objects
// last; a function of the rules searches their schema before the shared one.
func TestMigration_AccountRegister_Coverage(t *testing.T) {
	pool := testdb.Open(t)
	var missing []string
	err := pool.QueryRow(t.Context(), `
		SELECT ARRAY(
            SELECT advice FROM skadia_rules.registration_issues WHERE rel<>'_test_meta'
            UNION ALL
			SELECT c.oid::regclass::text FROM skadia_rules.application_relations c
			WHERE c.relkind IN ('r','p','v','m','f') AND c.relnamespace<>'skadia_rules'::regnamespace
            AND NOT (c.relkind='v' AND c.relnamespace='skadia_account'::regnamespace AND (
                EXISTS (SELECT FROM skadia_rules.class WHERE guarded AND rel=c.relname)
                OR EXISTS (SELECT FROM skadia_rules.existing_view WHERE rel=c.relname)))
            AND NOT (c.relkind='v' AND c.relnamespace='skadia_task'::regnamespace
                AND EXISTS (SELECT FROM skadia_rules.class WHERE kind='series' AND rel=c.relname))
            AND c.oid IS DISTINCT FROM to_regclass('public._test_meta') AND c.oid<>'public.skadia_accounts'::regclass
			AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass AND d.objid=c.oid AND d.deptype='e')
			AND NOT EXISTS (SELECT FROM skadia_rules.class WHERE to_regclass(rel)=c.oid)
			AND NOT EXISTS (SELECT FROM skadia_rules.existing_view WHERE to_regclass(rel)=c.oid)
			UNION ALL
			SELECT p.oid::regprocedure::text FROM pg_proc p JOIN skadia_rules.application_schemas app ON app.oid=p.pronamespace
			WHERE p.prosecdef AND NOT (p.pronamespace='skadia_rules'::regnamespace
                AND p.pronargs=0 AND p.prorettype='trigger'::regtype AND EXISTS (
                    SELECT FROM skadia_rules.class WHERE kind='shared' AND p.proname='guard_'||rel))
            AND NOT EXISTS (SELECT FROM skadia_rules.routine WHERE to_regprocedure(signature)=p.oid)
			AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')
		    UNION ALL
            SELECT 'search path of '||p.oid::regprocedure FROM pg_proc p JOIN skadia_rules.application_schemas app ON app.oid=p.pronamespace
            LEFT JOIN LATERAL (SELECT c FROM unnest(p.proconfig) c WHERE starts_with(c,'search_path=')) path ON true
            WHERE (p.prosecdef OR p.pronamespace='skadia_rules'::regnamespace AND c IS NOT NULL)
            AND (c !~ '[=, ]pg_temp$' OR c ~ 'public.*skadia_rules' OR c IS NULL)
            AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')
		    UNION ALL
            SELECT rel FROM skadia_rules.class WHERE kind NOT IN ('catalog','system') AND rel<>ALL($1::text[])
        )`, slices.Sorted(maps.Keys(auth.GDPRRegistry))).Scan(&missing)
	if err != nil || len(missing) != 0 {
		t.Fatalf("register each table class, view or privileged function, order its search path and update the data export inventory for %v: %v", missing, err)
	}
}
