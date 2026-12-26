package migrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Both directions of the migration are looked up by this topic, so the tests
// follow a later renumbering. A missing file fails the lookup.
const healthRequestTopic = "health_request_reads"

type healthRequestTable struct {
	name, columns, values       string
	stockRLS, legacyExpr, agent bool
}

var healthRequestTables = []healthRequestTable{
	{"health_daily_summary", "calendar_date", "$2::date", true, false, true},
	{"health_sleep", "calendar_date,sleep_start_utc,sleep_end_utc", "$2::date,$2::timestamptz,$2::timestamptz+interval '8 hours'", true, true, true},
	{"health_snapshots", "measured_at_utc,rmssd_ms", "$2::timestamptz,41", true, true, true},
	{"health_weight_entries", "measured_at_utc,weight_g", "$2::timestamptz,71000", true, true, true},
	{"health_readiness_scores", "calendar_date,hrv_weekly_avg_ms", "($2::date+4),81", true, false, false},
	{"health_hrv_night_values", "ts,rmssd_ms", "$2::timestamptz+interval '2 days',61", true, false, false},
	{"health_training_load", "calendar_date", "$2::date", false, false, false},
	{"health_stress_snapshots", "measured_at_utc,stress_level", "$2::timestamptz,21", false, false, false},
	{"health_spo2_snapshots", "measured_at_utc,spo2_pct", "$2::timestamptz,98", false, false, false},
	{"health_blood_pressure", "measured_at_utc,systolic,diastolic", "$2::timestamptz,121,79", false, false, false},
	{"health_fitness_age", "calendar_date,fitness_age", "$2::date,38", false, false, false},
}

// Explicit current reader projection; neither SELECT * nor later columns are authorized.
var healthRequestReadColumns = map[string][]string{
	"health_daily_summary":    strings.Fields("user_id calendar_date total_steps step_goal total_distance_m active_seconds highly_active_seconds resting_heart_rate metric_meta resting_heart_rate_7d_avg min_heart_rate max_heart_rate total_calories active_calories bmr_calories stress_avg body_battery_min body_battery_max hydration_ml hydration_goal_ml source_type extra_data created_at"),
	"health_sleep":            strings.Fields("user_id calendar_date sleep_start_utc sleep_end_utc deep_seconds light_seconds rem_seconds awake_seconds score_overall score_quality score_duration score_deep score_rem respiration_avg awake_count restless_moments avg_sleep_stress source_type extra_data score_light score_awake_time score_awakenings score_combined_awake score_restlessness score_interruptions score_recovery created_at"),
	"health_snapshots":        strings.Fields("user_id measured_at_utc rmssd_ms sdrr_ms avg_heart_rate_bpm spo2_pct respiration_brpm stress_level title time_of_day source_type extra_data created_at metric_meta"),
	"health_weight_entries":   strings.Fields("user_id measured_at_utc weight_g bmi body_fat_pct muscle_mass_g bone_mass_g source_type extra_data percent_hydration visceral_fat_mass_g basal_met active_met physique_rating metabolic_age visceral_fat_rating subcutaneous_fat_pct protein_pct skeletal_muscle_pct lean_body_mass_g total_body_water_l created_at metric_meta"),
	"health_readiness_scores": strings.Fields("user_id calendar_date score level sleep_score hrv_weekly_avg_ms recovery_time_min acwr_pct hrv_factor_pct sleep_history_factor_pct stress_history_factor_pct recovery_time_factor_pct source_type extra_data created_at"),
	"health_hrv_night_values": strings.Fields("user_id ts rmssd_ms source_type calendar_date"),
	"health_training_load":    strings.Fields("user_id calendar_date atl_acute ctl_chronic acwr_pct acwr_status source_type extra_data created_at"),
	"health_stress_snapshots": strings.Fields("user_id measured_at_utc stress_level source_type extra_data created_at metric_meta"),
	"health_spo2_snapshots":   strings.Fields("user_id measured_at_utc spo2_pct source_type extra_data confidence created_at metric_meta"),
	"health_blood_pressure":   strings.Fields("user_id measured_at_utc systolic diastolic pulse source_type extra_data created_at metric_meta"),
	"health_fitness_age":      strings.Fields("user_id calendar_date fitness_age source_type extra_data created_at"),
}

func healthRequestExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("health fixture SQL: %v", err)
	}
}

func healthRequestBegin(t *testing.T, parent pgx.Tx) pgx.Tx {
	t.Helper()
	tx, err := parent.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	return tx
}

func healthRequestFixture(t *testing.T, down string) (pgx.Tx, [2]string, string) {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	// The ordinary test runner installs the branch tip. Restore pre-topic
	// state in this transaction only, never on a shared/live database.
	rollBackLaterRequestMigrations(t, tx, healthRequestTopic)
	healthRequestExec(t, tx, down)
	healthRequestExec(t, tx, "SET LOCAL TIME ZONE 'UTC'")
	healthRequestAssertStock(t, tx)
	var role string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&role); err != nil {
		t.Fatal(err)
	}
	accounts := [2]string{uuid.NewString(), uuid.NewString()}
	for _, account := range accounts {
		healthRequestExec(t, tx, `INSERT INTO public.users(id,username,registration_source)
			VALUES($1,$1::uuid::text,'test')`, account)
		for _, table := range healthRequestTables {
			for i, source := range []string{"manual", "garmin"} {
				date := fmt.Sprintf("2026-06-%02d", 15+i)
				healthRequestExec(t, tx, "INSERT INTO public."+pgx.Identifier{table.name}.Sanitize()+
					"(user_id,source_type,"+table.columns+") VALUES($1,$3,"+table.values+")",
					account, date, source)
			}
		}
	}
	return tx, accounts, role
}

func healthRequestPolicies(t *testing.T, tx pgx.Tx, table string) map[string]string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `SELECT polname, jsonb_build_object(
		'command',polcmd,'permissive',polpermissive,
		'roles',(SELECT jsonb_agg(CASE WHEN r=0 THEN 'PUBLIC' ELSE pg_get_userbyid(r) END ORDER BY r) FROM unnest(polroles) r),
		'using',pg_get_expr(polqual,polrelid),'check',pg_get_expr(polwithcheck,polrelid))::text
		FROM pg_policy WHERE polrelid=$1::regclass ORDER BY polname`, "public."+table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var name, signature string
		if err := rows.Scan(&name, &signature); err != nil {
			t.Fatal(err)
		}
		result[name] = signature
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func healthRequestAssertStock(t *testing.T, tx pgx.Tx) {
	t.Helper()
	// Independently parse the historical expressions and the canonical SQL
	// agent area rule; never depend on whitespace or replace the E111 form.
	healthRequestExec(t, tx, `CREATE TEMP TABLE health_policy_expression(user_id uuid NOT NULL) ON COMMIT DROP;
		CREATE POLICY legacy ON health_policy_expression USING (user_id=current_setting('app.current_user_id')::uuid);
		CREATE POLICY modern ON health_policy_expression USING (user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid);
		CREATE POLICY area_rule ON health_policy_expression AS RESTRICTIVE FOR SELECT
			USING (CASE WHEN (SELECT current_user <> public.skadia_db_role('skadia_sql_agent')
				OR 'health' = ANY (string_to_array(current_setting('app.sql_agent_areas', true), ',')))
				THEN user_id IS NOT NULL ELSE false END)`)
	var legacy, modern, area, reader, agent string
	if err := tx.QueryRow(t.Context(), `SELECT
		(SELECT pg_get_expr(polqual,polrelid) FROM pg_policy WHERE polrelid='pg_temp.health_policy_expression'::regclass AND polname='legacy'),
		(SELECT pg_get_expr(polqual,polrelid) FROM pg_policy WHERE polrelid='pg_temp.health_policy_expression'::regclass AND polname='modern'),
		(SELECT pg_get_expr(polqual,polrelid) FROM pg_policy WHERE polrelid='pg_temp.health_policy_expression'::regclass AND polname='area_rule'),
		public.skadia_db_role('skadia_readonly'),public.skadia_db_role('skadia_sql_agent')`).Scan(&legacy, &modern, &area, &reader, &agent); err != nil {
		t.Fatal(err)
	}
	for _, table := range healthRequestTables {
		var enabled, forced bool
		if err := tx.QueryRow(t.Context(), "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass",
			"public."+table.name).Scan(&enabled, &forced); err != nil || enabled != table.stockRLS || forced {
			t.Fatalf("%s stock RLS flags: %v/%v, %v", table.name, enabled, forced, err)
		}
		var stockACL bool
		wantGrants := 0
		if table.stockRLS {
			wantGrants++
		}
		if table.agent {
			wantGrants++
		}
		if err := tx.QueryRow(t.Context(), `SELECT
			(SELECT count(*)=$2 AND COALESCE(bool_and(a.privilege_type='SELECT' AND NOT a.is_grantable
				AND (a.grantee=$3::regrole OR ($4 AND a.grantee=$5::regrole))),true)
				FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) a WHERE a.grantee<>c.relowner)
			AND NOT EXISTS(SELECT FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND attacl IS NOT NULL)
			FROM pg_class c WHERE c.oid=$1::regclass`, "public."+table.name, wantGrants, reader, table.agent, agent).Scan(&stockACL); err != nil || !stockACL {
			t.Fatalf("%s stock ACL mismatch: %v (%v)", table.name, stockACL, err)
		}
		got := healthRequestPolicies(t, tx, table.name)
		type stockPolicy struct {
			role, expression string
			permissive       bool
		}
		want := map[string]stockPolicy{}
		if table.stockRLS {
			expr := modern
			if table.legacyExpr {
				expr = legacy
			}
			want["user_isolation_direct"] = stockPolicy{reader, expr, true}
		}
		if table.agent {
			want["sql_agent_isolation"] = stockPolicy{agent, modern, true}
			want["sql_agent_area_health"] = stockPolicy{agent, area, false}
		}
		if len(got) != len(want) {
			t.Fatalf("%s stock policy count=%d, want %d", table.name, len(got), len(want))
		}
		for name, expected := range want {
			var p struct {
				Command    string
				Permissive bool
				Roles      []string
				Using      string
				Check      *string
			}
			if err := json.Unmarshal([]byte(got[name]), &p); err != nil || p.Command != "r" || p.Permissive != expected.permissive ||
				!slices.Equal(p.Roles, []string{expected.role}) || p.Using != expected.expression || p.Check != nil {
				t.Fatalf("%s/%s is not canonical stock: %s (%v)", table.name, name, got[name], err)
			}
		}
	}
	healthRequestExec(t, tx, "DROP TABLE pg_temp.health_policy_expression")
}

func healthRequestState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	names := []string{"users"}
	for _, table := range healthRequestTables {
		names = append(names, table.name)
	}
	var state string
	if err := tx.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'tables',(SELECT jsonb_object_agg(c.relname,jsonb_build_object(
			'owner',pg_get_userbyid(c.relowner),'rls',c.relrowsecurity,'force',c.relforcerowsecurity,
			'acl',(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantor,a.grantee,a.privilege_type,a.is_grantable)
				FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) a),
			'columns',(SELECT jsonb_agg(jsonb_build_object('name',attname,'acl',attacl) ORDER BY attnum)
				FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped),
			'policies',(SELECT jsonb_agg(jsonb_build_object('name',polname,'command',polcmd,'permissive',polpermissive,
				'roles',polroles,'using',pg_get_expr(polqual,polrelid),'check',pg_get_expr(polwithcheck,polrelid),
				'comment',obj_description(oid,'pg_policy')) ORDER BY polname)
				FROM pg_policy WHERE polrelid=c.oid)))
			FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relname::text=ANY($1::text[])),
		'notes',(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.relation_name)
			FROM public.skadia_previous_request_rls n WHERE n.relation_name::text=ANY($1::text[])),
		'hrv',(SELECT jsonb_build_object('definition',pg_get_functiondef(p.oid),'owner',p.proowner,
			'acl',(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantor,a.grantee,a.privilege_type,a.is_grantable)
				FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a))
			FROM pg_proc p WHERE oid='public.health_hrv_days(uuid,date,date,text,timestamptz)'::regprocedure),
		'memberships',(SELECT jsonb_agg(to_jsonb(m) ORDER BY roleid,member,grantor)
			FROM pg_auth_members m WHERE member=public.skadia_db_role('skadia_request')::regrole
				OR roleid=public.skadia_db_role('skadia_request')::regrole))::text`, names).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// healthRequestOtherRoles describes what the migration must leave alone: the
// table and column rights of every role but the request role, the rules that
// are not its own, the row security flags of the owner, and the HRV function
// with the rights of its other callers.
func healthRequestOtherRoles(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var names []string
	for _, table := range healthRequestTables {
		names = append(names, table.name)
	}
	var state string
	if err := tx.QueryRow(t.Context(), `WITH role AS (SELECT public.skadia_db_role('skadia_request')::regrole oid)
		SELECT jsonb_build_object('tables',(SELECT jsonb_object_agg(c.relname,jsonb_build_object(
			'owner',c.relowner,'force',c.relforcerowsecurity,
			'acl',(SELECT jsonb_agg(to_jsonb(a) ORDER BY grantor,grantee,privilege_type,is_grantable)
				FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) a WHERE a.grantee<>role.oid),
			'columns',(SELECT jsonb_agg(jsonb_build_object('column',attname,'grant',to_jsonb(a))
				ORDER BY attnum,grantor,grantee,privilege_type,is_grantable)
				FROM pg_attribute at CROSS JOIN LATERAL aclexplode(at.attacl) a
				WHERE at.attrelid=c.oid AND at.attnum>0 AND a.grantee<>role.oid),
			'policies',(SELECT jsonb_agg(jsonb_build_array(polname,polcmd,polpermissive,polroles,
				pg_get_expr(polqual,polrelid),pg_get_expr(polwithcheck,polrelid)) ORDER BY polname)
				FROM pg_policy WHERE polrelid=c.oid AND polname NOT LIKE 'request\_health\_%')))
			FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relname::text=ANY($1::text[])),
			'hrv',(SELECT jsonb_build_object('definition',pg_get_functiondef(p.oid),'owner',p.proowner,
				'acl',(SELECT jsonb_agg(to_jsonb(a) ORDER BY grantor,grantee,privilege_type,is_grantable)
					FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a WHERE a.grantee<>role.oid))
				FROM pg_proc p WHERE oid='public.health_hrv_days(uuid,date,date,text,timestamptz)'::regprocedure))
		::text FROM role`, names).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func healthRequestRows(t *testing.T, tx pgx.Tx, accounts [2]string) string {
	t.Helper()
	var result strings.Builder
	for _, table := range healthRequestTables {
		var rows string
		if err := tx.QueryRow(t.Context(), "SELECT COALESCE(jsonb_agg(to_jsonb(h) ORDER BY to_jsonb(h)::text),'[]'::jsonb)::text FROM public."+
			pgx.Identifier{table.name}.Sanitize()+" h WHERE user_id=ANY($1::uuid[])", accounts[:]).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		result.WriteString(table.name + rows + "\n")
	}
	return result.String()
}

func healthRequestProbe(t *testing.T, tx pgx.Tx, account, table string, want int) {
	t.Helper()
	probe := healthRequestBegin(t, tx)
	testdb.SetRequestAccount(t, probe, account)
	var role, bound string
	var bypass bool
	if err := probe.QueryRow(t.Context(), `SELECT current_user,current_setting('app.current_user_id',true),
		(SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname=current_user)`).Scan(&role, &bound, &bypass); err != nil || bound != account || bypass {
		t.Fatalf("real request context: bound=%q bypass=%v (%v)", bound, bypass, err)
	}
	var expectedRole string
	if err := probe.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&expectedRole); err != nil || role != expectedRole {
		t.Fatalf("request role=%s, want %s (%v)", role, expectedRole, err)
	}
	var count, foreign int
	if err := probe.QueryRow(t.Context(), "SELECT count(*),count(*) FILTER(WHERE user_id::text IS DISTINCT FROM $1) FROM public."+
		pgx.Identifier{table}.Sanitize(), account).Scan(&count, &foreign); err != nil || count != want || foreign != 0 {
		t.Fatalf("%s account probe: rows=%d foreign=%d want=%d (%v)", table, count, foreign, want, err)
	}
	if err := probe.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The SQL agent policy is restrictive for the agent, but its readonly member
// is not restricted by the area setting. Both must keep their original
// account boundary while the independent Request reader is installed.
func healthRequestAgentAreaProbe(t *testing.T, tx pgx.Tx, account, roleKind string, areas *string, want int) {
	t.Helper()
	probe := healthRequestBegin(t, tx)
	defer probe.Rollback(context.Background())
	var role string
	if err := probe.QueryRow(t.Context(), "SELECT public.skadia_db_role($1)", roleKind).Scan(&role); err != nil {
		t.Fatal(err)
	}
	healthRequestExec(t, probe, "SELECT pg_catalog.set_config('app.current_user_id',$1,true)", account)
	wantAreas := ""
	if areas != nil {
		wantAreas = *areas
		healthRequestExec(t, probe, "SELECT pg_catalog.set_config('app.sql_agent_areas',$1,true)", wantAreas)
	}
	healthRequestExec(t, probe, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize())
	var current, bound, actualAreas string
	var bypass bool
	if err := probe.QueryRow(t.Context(), `SELECT current_user,current_setting('app.current_user_id',true),
		COALESCE(current_setting('app.sql_agent_areas',true),''),
		(SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname=current_user)`).Scan(&current, &bound, &actualAreas, &bypass); err != nil || current != role || bound != account || actualAreas != wantAreas || bypass {
		t.Fatalf("area-reader context: role=%s account=%q areas=%q bypass=%v (%v)", current, bound, actualAreas, bypass, err)
	}
	for _, table := range healthRequestTables {
		if !table.agent {
			continue
		}
		var n, foreign int
		if err := probe.QueryRow(t.Context(), "SELECT count(*),count(*) FILTER(WHERE user_id::text IS DISTINCT FROM $1) FROM public."+
			pgx.Identifier{table.name}.Sanitize(), account).Scan(&n, &foreign); err != nil || n != want || foreign != 0 {
			t.Fatalf("%s/%s areas=%q rows=%d foreign=%d want=%d (%v)", roleKind, table.name, wantAreas, n, foreign, want, err)
		}
	}
	if err := probe.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func healthRequestAssertAgentAreas(t *testing.T, tx pgx.Tx, accounts [2]string) {
	t.Helper()
	for _, account := range accounts {
		healthRequestAgentAreaProbe(t, tx, account, "skadia_sql_agent", nil, 0)
		healthRequestAgentAreaProbe(t, tx, account, "skadia_sql_agent", new(""), 0)
		healthRequestAgentAreaProbe(t, tx, account, "skadia_sql_agent", new("activities"), 0)
		healthRequestAgentAreaProbe(t, tx, account, "skadia_sql_agent", new("health"), 2)
		healthRequestAgentAreaProbe(t, tx, account, "skadia_readonly", new(""), 2)
	}
}

func healthRequestPrivileges(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var ok bool
	if err := tx.QueryRow(t.Context(), `WITH role AS (SELECT public.skadia_db_role('skadia_request')::name n)
		SELECT NOT has_any_column_privilege(n,'public.users','SELECT')
			AND NOT pg_has_role(n,public.skadia_db_role('skadia_readonly'),'MEMBER')
			AND NOT pg_has_role(n,public.skadia_db_role('skadia_sql_agent'),'MEMBER')
			AND has_function_privilege(n,'public.health_hrv_days(uuid,date,date,text,timestamptz)','EXECUTE')
			AND NOT has_function_privilege(n,'public.health_hrv_days(uuid,date,date,text,timestamptz)','EXECUTE WITH GRANT OPTION')
		FROM role`).Scan(&ok); err != nil || !ok {
		t.Fatalf("request profile/function/role boundary: %v (%v)", ok, err)
	}
	for _, table := range healthRequestTables {
		var readable []string
		if err := tx.QueryRow(t.Context(), `SELECT ARRAY(
			SELECT attname::text FROM pg_attribute
			WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped
				AND has_column_privilege(public.skadia_db_role('skadia_request'),attrelid,attnum,'SELECT')
			ORDER BY attname::text)`, "public."+table.name).Scan(&readable); err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(healthRequestReadColumns[table.name])
		slices.Sort(want)
		if len(want) == 0 || !slices.Equal(readable, want) {
			t.Fatalf("%s readable columns=%v, want exactly %v", table.name, readable, want)
		}
		if err := tx.QueryRow(t.Context(), `WITH role AS (SELECT public.skadia_db_role('skadia_request')::name n)
			SELECT NOT has_table_privilege(n,$1,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
				AND NOT has_any_column_privilege(n,$1,'INSERT,UPDATE,REFERENCES')
				AND NOT EXISTS (SELECT FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) a
					WHERE c.oid=$1::regclass AND a.grantee=n::regrole AND a.is_grantable)
				AND NOT EXISTS (SELECT FROM pg_attribute c CROSS JOIN LATERAL aclexplode(c.attacl) a
					WHERE c.attrelid=$1::regclass AND a.grantee=n::regrole AND a.is_grantable)
			FROM role`, "public."+table.name).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s unexpected request write/grant option: %v (%v)", table.name, ok, err)
		}
	}
	if err := tx.QueryRow(t.Context(), `SELECT NOT prosecdef
		AND has_function_privilege(public.skadia_db_role('skadia_readonly'),oid,'EXECUTE')
		AND NOT has_function_privilege(public.skadia_db_role('skadia_sql_agent'),oid,'EXECUTE')
		AND NOT EXISTS(SELECT FROM aclexplode(COALESCE(proacl,acldefault('f',proowner))) a WHERE grantee=0 AND privilege_type='EXECUTE')
		FROM pg_proc WHERE oid='public.health_hrv_days(uuid,date,date,text,timestamptz)'::regprocedure`).Scan(&ok); err != nil || !ok {
		t.Fatalf("HRV invoker/old role contract: %v (%v)", ok, err)
	}
}

// healthRequestAssertInstalled checks what the migration adds: both rules for
// the request role alone on every table, row security without FORCE, a note
// only for the tables whose row security is new, and the receipt.
func healthRequestAssertInstalled(t *testing.T, tx pgx.Tx) {
	t.Helper()
	var names, unprotected []string
	for _, table := range healthRequestTables {
		names = append(names, table.name)
		if !table.stockRLS {
			unprotected = append(unprotected, table.name)
		}
	}
	var problems []string
	if err := tx.QueryRow(t.Context(), `WITH role AS (SELECT public.skadia_db_role('skadia_request')::regrole::oid AS oid),
		tables AS (SELECT c.* FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relname::text=ANY($1::text[]))
		SELECT ARRAY(
			SELECT t.relname::text FROM tables t, role WHERE NOT (
				t.relrowsecurity AND NOT t.relforcerowsecurity
				AND (SELECT count(*)=1 FROM pg_policy p WHERE p.polrelid=t.oid AND p.polname='request_health_account'
					AND NOT p.polpermissive AND p.polcmd='r' AND p.polroles=ARRAY[role.oid] AND p.polwithcheck IS NULL
					AND obj_description(p.oid,'pg_policy') LIKE 'Skadia health request reads v1: {%')
				AND (SELECT count(*)=1 FROM pg_policy p WHERE p.polrelid=t.oid AND p.polname='request_health_read'
					AND p.polpermissive AND p.polcmd='r' AND p.polroles=ARRAY[role.oid] AND p.polwithcheck IS NULL
					AND pg_get_expr(p.polqual,p.polrelid)='true')
				AND (t.relname::text=ANY($2::text[])) = EXISTS(SELECT FROM public.skadia_previous_request_rls n
					WHERE n.relation_name=t.relname AND NOT n.was_enabled))
			ORDER BY 1)`, names, unprotected).Scan(&problems); err != nil || len(problems) != 0 {
		t.Fatalf("tables without the installed rules, flags or notes: %v (%v)", problems, err)
	}
}

// healthRequestDenied runs sql as the request role bound to account and
// expects a permission error, never an empty result.
func healthRequestDenied(t *testing.T, tx pgx.Tx, account, sql string) {
	t.Helper()
	probe := healthRequestBegin(t, tx)
	testdb.SetRequestAccount(t, probe, account)
	_, err := probe.Exec(t.Context(), sql)
	if rollbackErr := probe.Rollback(t.Context()); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected a permission error, not an empty result: %s (%v)", sql, err)
	}
}

// healthRequestRefused runs sql in a nested transaction that is always rolled
// back. It expects the migration's own refusal, starting with prefix and
// naming reason, and an unchanged configuration. The refusal must say how to
// go on, and it names PUBLIC exactly when everyone is concerned.
func healthRequestRefused(t *testing.T, tx pgx.Tx, sql, prefix, reason string, everyone bool) {
	t.Helper()
	before := healthRequestState(t, tx)
	attempt := healthRequestBegin(t, tx)
	_, err := attempt.Exec(t.Context(), sql)
	if rollbackErr := attempt.Rollback(t.Context()); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" ||
		!strings.HasPrefix(pgErr.Message, prefix) || !strings.Contains(pgErr.Message, reason) {
		t.Fatalf("expected the refusal %q with %q, not an incidental SQL error or success: %v", prefix, reason, err)
	}
	if healthRequestState(t, tx) != before {
		t.Fatal("refusal changed rules, grants, flags, notes or the HRV function")
	}
	if !strings.Contains(pgErr.Hint, "nothing was changed") || strings.Contains(pgErr.Hint, "PUBLIC") != everyone {
		t.Fatalf("refusal %q needs a hint that names PUBLIC only if everyone is concerned (%t): %q", pgErr.Message, everyone, pgErr.Hint)
	}
}

func healthRequestSyntheticRole() string {
	return pgx.Identifier{"synthetic_health_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]}.Sanitize()
}

const healthRequestHRV = "public.health_hrv_days(uuid,date,date,text,timestamptz)"

func TestMigration_HealthRequestReads_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	tx, accounts, role := healthRequestFixture(t, down)
	request := pgx.Identifier{role}.Sanitize()
	before, rows := healthRequestState(t, tx), healthRequestRows(t, tx, accounts)
	others := healthRequestOtherRoles(t, tx)
	healthRequestAssertAgentAreas(t, tx, accounts)
	for range 2 {
		healthRequestExec(t, tx, up)
		healthRequestPrivileges(t, tx)
		healthRequestAssertInstalled(t, tx)
		healthRequestAssertAgentAreas(t, tx, accounts)
		if healthRequestOtherRoles(t, tx) != others {
			t.Fatal("Up changed a right or rule of another role, a FORCE flag or the HRV function")
		}
		for _, table := range healthRequestTables {
			for _, account := range []string{accounts[0], accounts[1], accounts[0], ""} {
				want := 2
				if account == "" {
					want = 0
				}
				healthRequestProbe(t, tx, account, table.name, want)
			}
			name := pgx.Identifier{"public", table.name}.Sanitize()
			healthRequestDenied(t, tx, accounts[0], "UPDATE "+name+" SET source_type = source_type")
			healthRequestDenied(t, tx, accounts[0], "DELETE FROM "+name)
			// The owner still reads and writes without a filter.
			var all int
			if err := tx.QueryRow(t.Context(), "SELECT count(*) FROM "+name+" WHERE user_id = ANY($1::uuid[])", accounts[:]).Scan(&all); err != nil || all != 4 {
				t.Fatalf("%s owner rows: %d (%v)", table.name, all, err)
			}
		}
		for _, account := range []string{accounts[0], accounts[1], accounts[0]} {
			probe := healthRequestBegin(t, tx)
			testdb.SetRequestAccount(t, probe, account)
			for _, target := range accounts {
				var count int
				err := probe.QueryRow(t.Context(), `SELECT count(*) FROM public.health_hrv_days($1,'2026-06-15','2026-06-20','UTC',NULL)`, target).Scan(&count)
				want := 0
				if target == account {
					want = 6
				}
				if err != nil || count != want {
					t.Fatalf("HRV days of the caller: count=%d want=%d (%v)", count, want, err)
				}
			}
			if err := probe.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		// A later rule for everyone also filters the HRV function, which reads
		// with the rights of its caller.
		filtered := healthRequestBegin(t, tx)
		healthRequestExec(t, filtered, "CREATE POLICY synthetic_hrv_deny ON public.health_hrv_night_values AS RESTRICTIVE FOR SELECT TO PUBLIC USING(false)")
		testdb.SetRequestAccount(t, filtered, accounts[0])
		var days int
		if err := filtered.QueryRow(t.Context(), `SELECT count(*) FROM public.health_hrv_days($1,'2026-06-15','2026-06-20','UTC',NULL)`, accounts[0]).Scan(&days); err != nil || days != 4 {
			t.Fatalf("HRV function ignored a rule on the night values: %d (%v)", days, err)
		}
		if err := filtered.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		// A grant taken away by an operator is an error for the reader, never
		// an empty list.
		revoked := healthRequestBegin(t, tx)
		healthRequestExec(t, revoked, "REVOKE SELECT (calendar_date) ON public.health_sleep FROM "+request)
		healthRequestDenied(t, revoked, accounts[0], "SELECT user_id, calendar_date FROM public.health_sleep")
		if err := revoked.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := healthRequestRows(t, tx, accounts); got != rows {
			t.Fatal("Up changed existing health data")
		}
		healthRequestExec(t, tx, down)
		if got := healthRequestState(t, tx); got != before {
			t.Fatal("Down did not restore the eleven tables, the users rights, the notes, the HRV function and the request memberships")
		}
		if got := healthRequestRows(t, tx, accounts); got != rows {
			t.Fatal("Down changed existing health data")
		}
		healthRequestAssertAgentAreas(t, tx, accounts)
	}
	healthRequestExec(t, tx, up)
	healthRequestAssertInstalled(t, tx)
}

// The three hypertables have chunks before the upgrade. The request role reads
// their rows through the tables only: it holds no right on a chunk, neither
// on one that existed at the upgrade nor on a later one, and the rollback
// leaves none behind.
func TestMigration_HealthRequestReads_ChunksStayClosed(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	tx, accounts, _ := healthRequestFixture(t, down)
	var names []string
	for _, table := range healthRequestTables {
		names = append(names, table.name)
	}
	existing := requestChunks(t, tx, names)
	if len(existing) < 3 {
		t.Fatalf("the fixture must leave chunks of the three hypertables behind, got %v", existing)
	}
	if held := requestChunkRights(t, tx, names); len(held) != 0 {
		t.Fatalf("request rights on chunks before the upgrade: %v", held)
	}
	for range 2 {
		healthRequestExec(t, tx, up)
		// A row far from the fixture days opens a new chunk in each hypertable.
		later := healthRequestBegin(t, tx)
		for _, table := range healthRequestTables {
			healthRequestExec(t, later, "INSERT INTO public."+pgx.Identifier{table.name}.Sanitize()+
				"(user_id,source_type,"+table.columns+") VALUES($1,'manual',"+table.values+")", accounts[1], "2031-03-10")
		}
		chunks := requestChunks(t, later, names)
		if len(chunks) <= len(existing) {
			t.Fatalf("no later chunk was created: %v", chunks)
		}
		if held := requestChunkRights(t, later, names); len(held) != 0 {
			t.Fatalf("request rights on chunks after the upgrade: %v", held)
		}
		for _, chunk := range chunks {
			healthRequestDenied(t, later, accounts[0], "SELECT count(*) FROM "+chunk)
		}
		for _, table := range healthRequestTables {
			healthRequestProbe(t, later, accounts[0], table.name, 2)
			healthRequestProbe(t, later, accounts[1], table.name, 3)
		}
		if err := later.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		healthRequestExec(t, tx, down)
		if held := requestChunkRights(t, tx, names); len(held) != 0 {
			t.Fatalf("request rights on chunks after the rollback: %v", held)
		}
	}
}

// Rights and rules of other roles do not decide what the request role reads.
// It reads its own rows beside them, they keep what they had, and the
// rollback leaves them in place.
func TestMigration_HealthRequestReads_ReadsBesideOtherRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	other := healthRequestSyntheticRole()
	for name, setup := range map[string]string{
		"other role reads the table":   `GRANT SELECT ON public.health_daily_summary TO ` + other,
		"other role reads one column":  `GRANT SELECT (total_steps) ON public.health_daily_summary TO ` + other,
		"reader rule has another name": `ALTER POLICY user_isolation_direct ON public.health_daily_summary RENAME TO synthetic_reader_rule`,
		"other role has its own rule":  `CREATE POLICY synthetic_other ON public.health_daily_summary AS RESTRICTIVE FOR SELECT TO ` + other + ` USING (false)`,
		"assistant rule was removed":   `DROP POLICY sql_agent_isolation ON public.health_daily_summary`,
		"reader rule was replaced":     `ALTER POLICY user_isolation_direct ON public.health_daily_summary USING (false)`,
		"other role reads every row": `GRANT SELECT ON public.health_daily_summary TO ` + other + `;
			CREATE POLICY synthetic_reader ON public.health_daily_summary FOR SELECT TO ` + other + ` USING (true)`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, accounts, _ := healthRequestFixture(t, down)
			healthRequestExec(t, tx, "CREATE ROLE "+other+" NOLOGIN")
			healthRequestExec(t, tx, setup)
			// What the other role reads of the two accounts, or its refusal.
			otherReads := func() string {
				t.Helper()
				probe := healthRequestBegin(t, tx)
				healthRequestExec(t, probe, "SET LOCAL ROLE "+other)
				var seen int
				err := probe.QueryRow(t.Context(), `SELECT count(total_steps) + count(*) FROM public.health_daily_summary
					WHERE user_id = ANY($1::uuid[])`, accounts[:]).Scan(&seen)
				if rollbackErr := probe.Rollback(t.Context()); rollbackErr != nil {
					t.Fatal(rollbackErr)
				}
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
					return pgErr.Code
				}
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprint(seen)
			}
			before, others, read := healthRequestState(t, tx), healthRequestOtherRoles(t, tx), otherReads()
			if name == "other role reads every row" && read != "4" {
				t.Fatalf("fixture: the other role reads %s, want the four rows", read)
			}
			for range 2 {
				healthRequestExec(t, tx, up)
				for _, account := range []string{accounts[0], accounts[1], accounts[0]} {
					healthRequestProbe(t, tx, account, "health_daily_summary", 2)
				}
				healthRequestProbe(t, tx, "", "health_daily_summary", 0)
				healthRequestAssertInstalled(t, tx)
				if healthRequestOtherRoles(t, tx) != others || otherReads() != read {
					t.Fatal("Up changed a right, a rule or the rows of another role")
				}
				healthRequestExec(t, tx, down)
				if healthRequestState(t, tx) != before || otherReads() != read {
					t.Fatal("the operator's configuration changed across Up and Down")
				}
			}
		})
	}
}

// Turning row security on must stop only for roles that would lose rows: a
// role that bypasses row security keeps them, and a privilege that reaches no
// rows is not affected. A member of the request role stops the upgrade only
// if the account rule would filter its own reads: not without inheritance,
// not with a rule for writes alone, and not when it bypasses row security.
func TestMigration_HealthRequestReads_KeepsHarmlessGrants(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	other := healthRequestSyntheticRole()
	var role string
	if err := testdb.OpenOwn(t).QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	request := pgx.Identifier{role}.Sanitize()
	const memberRule = `SELECT EXISTS(SELECT FROM pg_policy WHERE polrelid = 'public.health_sleep'::regclass
		AND polname = 'synthetic_member' AND polroles = ARRAY[$1::regrole::oid])`
	for name, c := range map[string]struct{ setup, kept string }{
		"reader that bypasses row security": {
			`CREATE ROLE ` + other + ` NOLOGIN BYPASSRLS; GRANT SELECT ON public.health_training_load TO ` + other,
			`SELECT has_table_privilege($1, 'public.health_training_load', 'SELECT')`,
		},
		"superuser with a column grant": {
			`CREATE ROLE ` + other + ` NOLOGIN SUPERUSER; GRANT UPDATE (atl_acute) ON public.health_training_load TO ` + other,
			`SELECT EXISTS(SELECT FROM pg_attribute AS att CROSS JOIN LATERAL aclexplode(att.attacl) AS a
				WHERE att.attrelid = 'public.health_training_load'::regclass AND a.grantee = $1::regrole AND a.privilege_type = 'UPDATE')`,
		},
		"member without inheritance has a read rule": {
			`CREATE ROLE ` + other + ` NOLOGIN; GRANT ` + request + ` TO ` + other + ` WITH INHERIT FALSE;
				CREATE POLICY synthetic_member ON public.health_sleep FOR SELECT TO ` + other + ` USING (true)`,
			memberRule,
		},
		"inheriting member has a rule for inserts only": {
			`CREATE ROLE ` + other + ` NOLOGIN IN ROLE ` + request + `;
				CREATE POLICY synthetic_member ON public.health_sleep FOR INSERT TO ` + other + ` WITH CHECK (true)`,
			memberRule,
		},
		"inheriting member bypasses row security": {
			`CREATE ROLE ` + other + ` NOLOGIN BYPASSRLS IN ROLE ` + request + `;
				CREATE POLICY synthetic_member ON public.health_sleep FOR ALL TO ` + other + ` USING (true) WITH CHECK (true)`,
			memberRule,
		},
		"references only": {
			`CREATE ROLE ` + other + ` NOLOGIN; GRANT REFERENCES ON public.health_training_load TO ` + other,
			`SELECT has_table_privilege($1, 'public.health_training_load', 'REFERENCES')
				AND NOT has_any_column_privilege($1, 'public.health_training_load', 'SELECT')`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, accounts, _ := healthRequestFixture(t, down)
			healthRequestExec(t, tx, c.setup)
			before := healthRequestState(t, tx)
			healthRequestExec(t, tx, up)
			healthRequestProbe(t, tx, accounts[0], "health_training_load", 2)
			healthRequestProbe(t, tx, accounts[0], "health_sleep", 2)
			healthRequestExec(t, tx, down)
			if healthRequestState(t, tx) != before {
				t.Fatal("the operator's configuration changed across Up and Down")
			}
			healthRequestExec(t, tx, up)
			var kept bool
			if err := tx.QueryRow(t.Context(), c.kept, strings.Trim(other, `"`)).Scan(&kept); err != nil || !kept {
				t.Fatalf("grant of the other role lost: %v", err)
			}
		})
	}
}

// An installation whose tables belong to an ordinary role instead of a
// superuser, and whose owner may act as the request role: the owner keeps
// reading and writing every row, with and without the migration.
func TestMigration_HealthRequestReads_OrdinaryOwner(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	tx, accounts, role := healthRequestFixture(t, down)
	ownerName := strings.Trim(healthRequestSyntheticRole(), `"`)
	owner := pgx.Identifier{ownerName}.Sanitize()
	healthRequestExec(t, tx, "CREATE ROLE "+owner+" NOLOGIN NOSUPERUSER NOBYPASSRLS INHERIT")
	healthRequestExec(t, tx, "GRANT USAGE ON SCHEMA public TO "+owner)
	healthRequestExec(t, tx, "GRANT "+pgx.Identifier{role}.Sanitize()+" TO "+owner+" WITH INHERIT TRUE")
	for _, table := range healthRequestTables {
		healthRequestExec(t, tx, "ALTER TABLE public."+pgx.Identifier{table.name}.Sanitize()+" OWNER TO "+owner)
	}
	ownerReachesAll := func() {
		t.Helper()
		probe := healthRequestBegin(t, tx)
		healthRequestExec(t, probe, "SET LOCAL ROLE "+owner)
		for _, table := range healthRequestTables {
			name := "public." + pgx.Identifier{table.name}.Sanitize()
			var seen int
			if err := probe.QueryRow(t.Context(), "SELECT count(*) FROM "+name+" WHERE user_id = ANY($1::uuid[])", accounts[:]).Scan(&seen); err != nil || seen != 4 {
				t.Fatalf("%s: the owner reads %d rows of the two accounts (%v)", table.name, seen, err)
			}
			for _, sql := range []string{
				"UPDATE " + name + " SET source_type = source_type WHERE user_id = ANY($1::uuid[])",
				"DELETE FROM " + name + " WHERE user_id = ANY($1::uuid[])",
			} {
				if tag, err := probe.Exec(t.Context(), sql, accounts[:]); err != nil || tag.RowsAffected() != 4 {
					t.Fatalf("the owner must reach both accounts' rows: %s: %v (%v)", sql, tag, err)
				}
			}
		}
		if err := probe.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ownerReachesAll()
	before := healthRequestState(t, tx)
	healthRequestExec(t, tx, up)
	healthRequestAssertInstalled(t, tx)
	ownerReachesAll()
	for _, table := range healthRequestTables {
		healthRequestProbe(t, tx, accounts[0], table.name, 2)
		healthRequestProbe(t, tx, accounts[1], table.name, 2)
	}
	healthRequestExec(t, tx, down)
	if healthRequestState(t, tx) != before {
		t.Fatal("the configuration of the ordinary owner changed across Up and Down")
	}
	ownerReachesAll()
	healthRequestExec(t, tx, up)
}

func TestMigration_HealthRequestReads_RefusesOtherStartingStates(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	fixture := testdb.OpenOwn(t)
	var role, tableOwner string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text, pg_get_userbyid(relowner)
		FROM pg_class WHERE oid='public.health_sleep'::regclass`).Scan(&role, &tableOwner); err != nil {
		t.Fatal(err)
	}
	request, owner := pgx.Identifier{role}.Sanitize(), pgx.Identifier{tableOwner}.Sanitize()
	member := healthRequestSyntheticRole()
	for _, tc := range []struct {
		name, reason, setup string
		everyone            bool
	}{
		{"deny rule for everyone", "existing policy for the request role", `CREATE POLICY synthetic_deny ON public.health_sleep AS RESTRICTIVE FOR SELECT TO PUBLIC USING (false)`, true},
		{"read rule for everyone", "existing policy for the request role", `CREATE POLICY synthetic_allow ON public.health_sleep FOR SELECT TO PUBLIC USING (source_type = 'manual')`, true},
		{"own rule for the request role", "existing policy for the request role", `CREATE POLICY synthetic_allow ON public.health_sleep FOR SELECT TO ` + request + ` USING (source_type = 'manual')`, false},
		{"deny rule for the request role", "existing policy for the request role", `CREATE POLICY synthetic_deny ON public.health_sleep AS RESTRICTIVE FOR SELECT TO ` + request + ` USING (false)`, false},
		{"rule for a role the request role inherits", "existing policy for the request role", `CREATE ROLE ` + member + ` NOLOGIN; GRANT ` + member + ` TO ` + request + `;
			CREATE POLICY synthetic_inherited ON public.health_daily_summary FOR SELECT TO ` + member + ` USING (source_type = 'manual')`, false},
		{"write rule for everyone", "existing policy for the request role", `CREATE POLICY synthetic_write ON public.health_readiness_scores FOR UPDATE TO PUBLIC USING (true)`, true},
		{"table grant for the request role", "existing request grant", `GRANT SELECT ON public.health_sleep TO ` + request + ` WITH GRANT OPTION`, false},
		{"column grant for the request role", "existing request grant", `GRANT SELECT (calendar_date) ON public.health_sleep TO ` + request, false},
		{"write grant for the request role", "existing request grant", `GRANT UPDATE (calendar_date) ON public.health_sleep TO ` + request, false},
		{"read grant for everyone", "existing request grant", `GRANT SELECT ON public.health_sleep TO PUBLIC`, true},
		{"chunk open to everyone", "existing request grant", `DO $$ DECLARE chunk regclass; BEGIN
			SELECT inhrelid::regclass INTO STRICT chunk FROM pg_inherits
			WHERE inhparent = 'public.health_daily_summary'::regclass LIMIT 1;
			EXECUTE format('GRANT SELECT ON TABLE %s TO PUBLIC', chunk); END $$`, true},
		{"row security turned off", "unexpected row security state", `ALTER TABLE public.health_sleep DISABLE ROW LEVEL SECURITY`, false},
		{"row security already on", "unexpected row security state", `ALTER TABLE public.health_fitness_age ENABLE ROW LEVEL SECURITY`, false},
		{"row security forced", "unexpected row security state", `ALTER TABLE public.health_sleep FORCE ROW LEVEL SECURITY`, false},
		{"row security forced without being on", "unexpected row security state", `ALTER TABLE public.health_training_load FORCE ROW LEVEL SECURITY`, false},
		{"dormant rule", "existing policies or grants for other roles", `CREATE POLICY synthetic_dormant ON public.health_training_load FOR SELECT TO ` + owner + ` USING (false)`, false},
		{"other role reads a table without row security", "existing policies or grants for other roles", `CREATE ROLE ` + member + ` NOLOGIN; GRANT SELECT ON public.health_training_load TO ` + member, false},
		{"other role reads a column without row security", "existing policies or grants for other roles", `CREATE ROLE ` + member + ` NOLOGIN; GRANT SELECT (atl_acute) ON public.health_training_load TO ` + member, false},
		{"other role writes a table without row security", "existing policies or grants for other roles", `CREATE ROLE ` + member + ` NOLOGIN; GRANT INSERT, UPDATE, DELETE ON public.health_training_load TO ` + member, false},
		{"reader inherits the request role", "inherits the request role", `CREATE ROLE ` + member + ` NOLOGIN IN ROLE ` + request + `;
			CREATE POLICY synthetic_member ON public.health_sleep FOR ALL TO ` + member + ` USING (true) WITH CHECK (true)`, false},
		{"request role may sign in", "incompatible request role", `ALTER ROLE ` + request + ` LOGIN`, false},
		{"request role bypasses row security", "incompatible request role", `ALTER ROLE ` + request + ` BYPASSRLS`, false},
		{"request role has owner rights", "request role has owner rights", `GRANT ` + owner + ` TO ` + request, false},
		{"column is missing", "columns changed", `ALTER TABLE public.health_sleep RENAME COLUMN score_recovery TO synthetic_score`, false},
		{"managed rule name is taken", "conflicting rollback state or policy name", `CREATE POLICY request_health_read ON public.health_fitness_age FOR INSERT TO ` + owner + ` WITH CHECK (false)`, false},
		{"rollback note is present", "conflicting rollback state or policy name", `INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled) VALUES ('health_fitness_age', false)`, false},
		{"HRV function reads as its owner", "does not read with the rights of its caller", `ALTER FUNCTION ` + healthRequestHRV + ` SECURITY DEFINER`, false},
		{"HRV function open to everyone", "existing request grant", `GRANT EXECUTE ON FUNCTION ` + healthRequestHRV + ` TO PUBLIC`, true},
		{"HRV function granted to the request role", "existing request grant", `GRANT EXECUTE ON FUNCTION ` + healthRequestHRV + ` TO ` + request, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, _, _ := healthRequestFixture(t, down)
			healthRequestExec(t, tx, tc.setup)
			healthRequestRefused(t, tx, up, "Cannot scope health reads: ", tc.reason, tc.everyone)
		})
	}
}

func TestMigration_HealthRequestReads_RollbackRefusesChanges(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	fixture := testdb.OpenOwn(t)
	var role string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	request := pgx.Identifier{role}.Sanitize()
	for _, tc := range []struct {
		name, reason, change string
		everyone             bool
	}{
		{"account rule changed", "managed policies changed", `ALTER POLICY request_health_account ON public.health_fitness_age USING (true)`, false},
		{"read rule changed", "managed policies changed", `ALTER POLICY request_health_read ON public.health_sleep USING (source_type <> 'manual')`, false},
		{"rule given to everyone", "managed policies changed", `ALTER POLICY request_health_account ON public.health_sleep TO PUBLIC`, true},
		{"read rule removed", "managed policies changed", `DROP POLICY request_health_read ON public.health_sleep`, false},
		{"grant taken away", "request grants changed", `REVOKE SELECT (calendar_date) ON public.health_sleep FROM ` + request, false},
		{"grant may be passed on", "request grants changed", `GRANT SELECT (fitness_age) ON public.health_fitness_age TO ` + request + ` WITH GRANT OPTION`, false},
		{"further grant for the request role", "request grants changed", `GRANT UPDATE (fitness_age) ON public.health_fitness_age TO ` + request, false},
		{"later rule on newly protected table", "independent policies or grants added", `CREATE POLICY synthetic_later ON public.health_fitness_age FOR SELECT TO PUBLIC USING (true)`, true},
		{"later grant on newly protected table", "independent policies or grants added", `GRANT SELECT ON public.health_fitness_age TO PUBLIC`, true},
		{"later column grant on newly protected", "independent policies or grants added", `GRANT SELECT (fitness_age) ON public.health_fitness_age TO PUBLIC`, true},
		{"row security forced", "row security changed", `ALTER TABLE public.health_sleep FORCE ROW LEVEL SECURITY`, false},
		{"row security forced on newly protected", "row security changed", `ALTER TABLE public.health_fitness_age FORCE ROW LEVEL SECURITY`, false},
		{"row security off", "row security changed", `ALTER TABLE public.health_sleep DISABLE ROW LEVEL SECURITY`, false},
		{"row security off on newly protected", "row security changed", `ALTER TABLE public.health_fitness_age DISABLE ROW LEVEL SECURITY`, false},
		{"receipt removed", "missing policy receipt", `COMMENT ON POLICY request_health_account ON public.health_sleep IS NULL`, false},
		{"receipt replaced", "owner, role or receipt changed", `COMMENT ON POLICY request_health_account ON public.health_fitness_age IS 'Skadia health request reads v1: {}'`, false},
		{"rollback note removed", "missing rollback state", `DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'health_fitness_age'`, false},
		{"rollback note says protected", "missing rollback state", `UPDATE public.skadia_previous_request_rls SET was_enabled = true WHERE relation_name = 'health_fitness_age'`, false},
		{"HRV function grant taken away", "request grant changed on", `REVOKE EXECUTE ON FUNCTION ` + healthRequestHRV + ` FROM ` + request, false},
		{"HRV function grant may be passed on", "request grant changed on", `GRANT EXECUTE ON FUNCTION ` + healthRequestHRV + ` TO ` + request + ` WITH GRANT OPTION`, false},
		{"request role may sign in", "incompatible request role", `ALTER ROLE ` + request + ` LOGIN`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, _, _ := healthRequestFixture(t, down)
			healthRequestExec(t, tx, up)
			healthRequestExec(t, tx, tc.change)
			healthRequestRefused(t, tx, down, "Cannot roll back health reads: ", tc.reason, tc.everyone)
		})
	}
	// Where row security stays on, a later right or rule of another role is
	// not this migration's business: the rollback removes its own and keeps it.
	t.Run("later rights of other roles are kept", func(t *testing.T) {
		tx, accounts, _ := healthRequestFixture(t, down)
		before := healthRequestState(t, tx)
		other := healthRequestSyntheticRole()
		later := []string{
			`CREATE ROLE ` + other + ` NOLOGIN`,
			`GRANT SELECT ON public.health_sleep TO ` + other,
			`GRANT SELECT (calendar_date) ON public.health_daily_summary TO ` + other,
			`CREATE POLICY synthetic_later ON public.health_sleep FOR SELECT TO ` + other + ` USING (true)`,
		}
		healthRequestExec(t, tx, up)
		for _, sql := range later {
			healthRequestExec(t, tx, sql)
		}
		healthRequestProbe(t, tx, accounts[0], "health_sleep", 2)
		healthRequestExec(t, tx, down)
		var kept bool
		if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege($1::regrole,'public.health_sleep','SELECT')
			AND has_column_privilege($1::regrole,'public.health_daily_summary','calendar_date','SELECT')
			AND EXISTS(SELECT FROM pg_policy WHERE polrelid='public.health_sleep'::regclass AND polname='synthetic_later')
			AND NOT EXISTS(SELECT FROM pg_policy WHERE polname LIKE 'request\_health\_%')`, strings.Trim(other, `"`)).Scan(&kept); err != nil || !kept {
			t.Fatalf("rollback did not keep the later rights of another role: %t (%v)", kept, err)
		}
		// Without them the configuration is the one before the upgrade.
		for _, sql := range []string{
			`DROP POLICY synthetic_later ON public.health_sleep`,
			`REVOKE SELECT ON public.health_sleep FROM ` + other,
			`REVOKE SELECT (calendar_date) ON public.health_daily_summary FROM ` + other,
		} {
			healthRequestExec(t, tx, sql)
		}
		if healthRequestState(t, tx) != before {
			t.Fatal("rollback beside later rights of another role left something of its own")
		}
		healthRequestExec(t, tx, up)
	})
}

// Both directions give up a lock wait behind another session within the wait
// limit they set, with the error the runner starts again after.
func TestMigration_HealthRequestReads_LockWaitEnds(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	pool := testdb.OpenOwn(t)
	reader, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = reader.Rollback(ctx)
	})
	healthRequestExec(t, reader, "LOCK TABLE ONLY public.health_sleep IN ACCESS SHARE MODE")
	for direction, sql := range map[string]string{"up": up, "down": down} {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		_, err = tx.Exec(t.Context(), sql)
		waited := time.Since(started)
		if rollbackErr := tx.Rollback(t.Context()); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
			t.Fatalf("%s behind a reader: want a lock wait that ran out, got %v", direction, err)
		}
		if waited > 5*time.Second {
			t.Fatalf("%s waited %s for the lock", direction, waited)
		}
	}
}

// Each direction is one statement, so a client that goes on after an error
// cannot leave half of it behind.
func TestMigration_HealthRequestReads_EachDirectionIsOneGuardedStatement(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	for direction, sql := range map[string]string{"up": up, "down": down} {
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSpace(sql), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") || len(lines) > 0 {
				lines = append(lines, line)
			}
		}
		header, body, ok := strings.Cut(strings.Join(lines, "\n"), "\n")
		delimiter, prefixOK := strings.CutPrefix(strings.TrimSpace(header), "DO ")
		if !ok || !prefixOK || len(delimiter) < 2 || !strings.HasPrefix(delimiter, "$") || !strings.HasSuffix(delimiter, "$") {
			t.Fatalf("%s must begin with one dollar-quoted DO block", direction)
		}
		if _, tail, ok := strings.Cut(body, delimiter); !ok || strings.TrimSpace(tail) != ";" {
			t.Fatalf("%s must not change anything outside its DO block", direction)
		}
	}
}

// The name of the database user that owns the tables and runs the migration
// needs quoting: both directions work on it and keep it in the receipt.
func TestMigration_HealthRequestReads_QuotedDatabaseUser(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, healthRequestTopic)
	tx, accounts, _ := healthRequestFixture(t, down)
	userName := "Synthetic.Health Owner " + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	user := pgx.Identifier{userName}.Sanitize()
	healthRequestExec(t, tx, "CREATE ROLE "+user+" NOLOGIN SUPERUSER")
	for _, table := range healthRequestTables {
		healthRequestExec(t, tx, "ALTER TABLE public."+pgx.Identifier{table.name}.Sanitize()+" OWNER TO "+user)
	}
	healthRequestExec(t, tx, "ALTER FUNCTION "+healthRequestHRV+" OWNER TO "+user)
	healthRequestExec(t, tx, "SET LOCAL ROLE "+user)
	var current string
	if err := tx.QueryRow(t.Context(), "SELECT current_user::text").Scan(&current); err != nil || current != userName {
		t.Fatalf("fixture: current user %q, want %q (%v)", current, userName, err)
	}
	before := healthRequestState(t, tx)
	for range 2 {
		healthRequestExec(t, tx, up)
		healthRequestAssertInstalled(t, tx)
		var recorded bool
		if err := tx.QueryRow(t.Context(), `SELECT bool_and(
				substr(obj_description(p.oid,'pg_policy'), length('Skadia health request reads v1: ')+1)::jsonb->>'owner' = $1)
			FROM pg_policy p WHERE p.polname='request_health_account'`, userName).Scan(&recorded); err != nil || !recorded {
			t.Fatalf("receipts do not name the owner as it is written: %t (%v)", recorded, err)
		}
		for _, table := range healthRequestTables {
			for _, account := range []string{accounts[0], accounts[1], ""} {
				want := 2
				if account == "" {
					want = 0
				}
				probe := healthRequestBegin(t, tx)
				healthRequestExec(t, probe, "RESET ROLE")
				healthRequestProbe(t, probe, account, table.name, want)
				if err := probe.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
		healthRequestExec(t, tx, down)
		if healthRequestState(t, tx) != before {
			t.Fatal("the configuration of the quoted database user changed across Up and Down")
		}
	}
	healthRequestExec(t, tx, up)
}
