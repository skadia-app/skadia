package migrations_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/automation"
)

func TestMigration_AutomationRuleDefaults_OwnerRoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Restore the trigger dependencies and ownership of the historical schema.
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_revisions.down.sql")); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("check failed: %s (%v)", sql, err)
		}
	}
	up := readMigrationSQL(t, "*_frost_and_night_rule_defaults.up.sql")
	down := readMigrationSQL(t, "*_frost_and_night_rule_defaults.down.sql")
	owner := "defaults_owner_" + uuid.NewString()[:8]
	exec("CREATE ROLE " + owner + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	exec("GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO " + owner)
	exec("GRANT ALL ON SCHEMA public TO " + owner)
	exec("GRANT SELECT ON users TO " + owner)
	exec("ALTER TABLE automation_rules OWNER TO " + owner)
	exec("ALTER TABLE tags OWNER TO " + owner)

	asUser := func(uid string) {
		t.Helper()
		exec("SELECT set_config('app.current_user_id', $1, true)", uid)
	}
	old := map[string]string{
		"frost": `[{"field":"min_temperature_c","op":"lte","value":0}]`,
		"nacht": `[{"field":"sun_elevation","op":"lte","value":-6}]`,
	}
	seed := func(current bool) string {
		t.Helper()
		uid := uuid.NewString()
		exec("RESET ROLE")
		exec(`INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`, uid, "defaults_"+uid[:8], uid+"@example.test")
		asUser(uid)
		for code, conditions := range old {
			spec, found := automation.SystemRuleSpecByType(code)
			if !found {
				t.Fatalf("missing default %s", code)
			}
			trigger := "on_import"
			if current {
				conditions, trigger = spec.Conditions, spec.TriggerEvent
			}
			id := uuid.NewString()
			exec(`INSERT INTO tags (id, user_id, name, color, is_system, system_code)
				VALUES ($1, $2, $3, '#ABCDEF', true, $4)`, id, uid, spec.TagName, code)
			exec(`INSERT INTO automation_rules (user_id,name,is_system,system_type,is_active,priority,
				conditions,conditions_logic,actions,trigger_event,updated_at,condition_groups,branches)
				VALUES ($1,$2,true,$3,false,$4,$5::jsonb,'and',$6::jsonb,$7,now()-interval '1 year', '[]', NULL)`,
				uid, spec.TagName, code, spec.Priority, conditions,
				`[{"action":"add_tag","params":{"tag_id":"`+id+`"}}]`, trigger)
		}
		exec("SET LOCAL ROLE " + owner)
		return uid
	}
	checkDefaults := func(uid string, current bool, version int) {
		t.Helper()
		asUser(uid)
		for code, conditions := range old {
			trigger := "on_import"
			if current {
				spec, _ := automation.SystemRuleSpecByType(code)
				conditions, trigger = spec.Conditions, spec.TriggerEvent
			}
			check(`SELECT NOT is_active AND version=$3 AND updated_at=now() AND conditions=$4::jsonb AND trigger_event=$5
				FROM automation_rules WHERE user_id=$1 AND system_type=$2`, uid, code, version, conditions, trigger)
		}
	}

	a, b := seed(false), seed(false)
	var edited []string
	for _, change := range []string{
		"priority = -1", "trigger_event = 'on_manual_apply'", "conditions_logic = 'or'",
		"stop_on_match = true", "apply_retroactively = true", "branches = '[{}]'",
		"condition_groups = '[{}]'", "conditions = '[]'",
		`actions = jsonb_set(actions, '{0,params,tag_id}', to_jsonb(gen_random_uuid()::text))`,
	} {
		uid := seed(false)
		exec("UPDATE automation_rules SET "+change+" WHERE user_id=$1", uid)
		edited = append(edited, uid)
	}
	asUser(a)
	exec(up)
	check(`SELECT current_setting('app.current_user_id') = $1`, a)
	checkDefaults(a, true, 2)
	checkDefaults(b, true, 2)
	for _, uid := range edited {
		asUser(uid)
		check(`SELECT count(*)=2 AND bool_and(version=1 AND updated_at<now()) FROM automation_rules WHERE user_id=$1`, uid)
	}
	createdLater := seed(true)
	asUser(b)
	exec(`UPDATE automation_rules SET stop_on_match=true WHERE user_id=$1`, b)
	exec(down)
	check(`SELECT current_setting('app.current_user_id') = $1`, b)
	checkDefaults(a, false, 3)
	checkDefaults(b, true, 2)
	checkDefaults(createdLater, false, 2)
	asUser("")
	exec(up)
	check(`SELECT current_setting('app.current_user_id') = ''`)
	checkDefaults(a, true, 4)
	checkDefaults(b, true, 2)
	checkDefaults(createdLater, true, 3)
}
