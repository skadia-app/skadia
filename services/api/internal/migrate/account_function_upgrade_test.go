package migrate

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// unboundOutcome runs what a program without account binding does with the
// tag functions, the recording functions and the older row rules, as the
// login of pool, and lists what it saw. Everything is rolled back.
func unboundOutcome(t *testing.T, pool *pgxpool.Pool) (seen []string) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	account, reader := uuid.NewString(), "skadia_test_"+strings.ReplaceAll(uuid.NewString(), "-", "")
	note := func(step, query string, args ...any) {
		t.Helper()
		var value string
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error { return sp.QueryRow(ctx, query, args...).Scan(&value) })
		if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
			value = pg.Code + " " + pg.Message
		} else if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		seen = append(seen, step+": "+value)
	}
	execRuleSQL(t, tx, `INSERT INTO users (id,username,registration_source) SELECT id,id::text,'test' FROM unnest($1::uuid[]) id`, []string{account})
	execRuleSQL(t, tx, `INSERT INTO activities (id,user_id,sport_type,started_at,tags) VALUES ($1,$1,'cycling',now(),'{System," plain "}')`, account)
	execRuleSQL(t, tx, `INSERT INTO tags (user_id,name,is_system) VALUES ($1,'System',true),($1,'Plain',false),($1,'Spare',false)`, account)
	execRuleSQL(t, tx, `SET LOCAL skadia.tag_rename_in_progress='outer'`)
	note("rename", `WITH renamed AS (UPDATE tags SET name='Renamed' WHERE user_id=$1 AND is_system RETURNING 1)
        SELECT count(*)::text FROM renamed`, account)
	note("activity after the rename", `SELECT tags::text FROM activities WHERE id=$1`, account)
	note("memberships", `SELECT cardinality(skadia_materialize_legacy_tag_memberships($1, NULL))::text`, account)
	note("activity after the memberships", `SELECT tags::text FROM activities WHERE id=$1`, account)
	note("linked tags", `SELECT string_agg(t.name, ',' ORDER BY t.name) FROM activity_tags a JOIN tags t ON t.id=a.tag_id WHERE a.activity_id=$1`, account)
	note("settings", `SELECT concat_ws('|', current_setting('skadia.tag_rename_in_progress',true),
        coalesce(current_setting('skadia.skip_system_modifier_tag_sync',true),''))`)
	note("delete a plain tag", `WITH gone AS (DELETE FROM tags WHERE user_id=$1 AND name='Spare' RETURNING 1) SELECT count(*)::text FROM gone`, account)
	note("delete a system tag", `WITH gone AS (DELETE FROM tags WHERE user_id=$1 AND is_system RETURNING 1) SELECT count(*)::text FROM gone`, account)
	note("sport snapshot", `SELECT public.recording_sport_snapshot('cycling','',false,true)::text`)
	note("carried exclusions", `SELECT coalesce(public.counting_carry_exclusions($1,$1,'{}')::text,'done')`, account)
	note("sport choices", `SELECT coalesce(public.classify_recording_group_sports($1,NULL)::text,'done')`, account)
	// A role that only the older row rules govern reads the rows of its account.
	execRuleSQL(t, tx, `CREATE ROLE `+reader+` NOLOGIN`)
	execRuleSQL(t, tx, `GRANT SELECT ON agent_audit_log, automation_rules, chat_write_trust TO `+reader)
	execRuleSQL(t, tx, `INSERT INTO automation_rules (user_id,name,conditions,actions) VALUES ($1,'rule','[]','[]')`, account)
	execRuleSQL(t, tx, `SELECT set_config('app.current_user_id',$1,true)`, account)
	execRuleSQL(t, tx, `SET LOCAL ROLE `+reader)
	note("older row rules", `SELECT concat_ws('|', (SELECT count(*) FROM agent_audit_log), (SELECT count(*) FROM automation_rules),
        (SELECT count(*) FROM chat_write_trust))`)
	return seen
}

// definitionsOf lists the installed definitions that name one of the given
// functions, without the name of the database, which its roles carry.
func definitionsOf(t *testing.T, pool *pgxpool.Pool, signatures []string) (out []string) {
	t.Helper()
	var name string
	if err := pool.QueryRow(t.Context(), `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	for _, entry := range installedDefinitions(t, pool) {
		if slices.ContainsFunc(signatures, func(signature string) bool { return strings.Contains(entry, signature) }) {
			out = append(out, strings.ReplaceAll(entry, name, "database"))
		}
	}
	return out
}

// The four migrations go forward, back and forward again from the schema
// before them. Forward they change the three function bodies, three rights
// of the account role and four row rules, and nothing else. The way back
// restores every definition and right by itself. A program without account
// binding sees the same before and after, and an upgraded installation ends
// with the definitions a new one has for these functions and their triggers.
func TestMigration_AccountFunctionGaps_Upgrade(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	from := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_tag_function_settings.up.sql") })
	to := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_guest_row_rules.up.sql") })
	if from < 1 || to != from+3 {
		t.Fatalf("expected the four migrations next to each other, found them at %d to %d", from, to)
	}
	install := func(migrations ...embeddedMigration) {
		t.Helper()
		for _, m := range migrations {
			if err := applyPendingMigration(ctx, pool, m); err != nil {
				t.Fatalf("%s: %v", m.name, err)
			}
		}
		if err := registerIntermediateTables(ctx, pool); err != nil {
			t.Fatal(err)
		}
		requireSettled(t, pool)
	}
	changedRoutines := func(got, want []string) (names []string) {
		for _, entry := range got {
			if fields := strings.Split(entry, "|"); fields[0] == "routine" && !slices.Contains(want, entry) {
				names = append(names, fields[1])
			}
		}
		return names
	}

	install(all[:from]...)
	grants, definitions, rules, unbound := startupGrants(t, pool), installedDefinitions(t, pool), ruleSnapshot(t, pool), unboundOutcome(t, pool)

	install(all[from : to+1]...)
	upgraded, upgradedDefinitions := startupGrants(t, pool), installedDefinitions(t, pool)
	roles := textRows(t, pool, "SELECT id, dbrole::text FROM skadia_rules.identities")
	var owner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	expected := maps.Clone(grants)
	granted := []string{"recording_sport_snapshot(text,text,boolean,boolean)", "counting_carry_exclusions(uuid,uuid,uuid[])", "classify_recording_group_sports(uuid,uuid[])"}
	for _, signature := range granted {
		expected["routine public."+signature] = "{account}"
		expected["function "+signature+" "+roles["account"]+" EXECUTE"] = owner + " f"
		for id, role := range roles {
			var may bool
			if err := pool.QueryRow(ctx, "SELECT has_function_privilege($1,$2,'EXECUTE')", role, signature).Scan(&may); err != nil || may != (id == "account") {
				t.Errorf("%s may execute %s: %t, %v", id, signature, may, err)
			}
		}
	}
	for _, policy := range []string{"agent_audit_log.agent_audit_owner_rw", "agent_audit_log.agent_audit_purge_anonymize", "automation_rules.automation_rules_owner_all", "chat_write_trust.cwt_rw"} {
		key := "policy public." + policy
		expected[key] = strings.ReplaceAll(grants[key], "(current_setting('app.current_user_id'::text, true))::uuid",
			"(NULLIF(current_setting('app.current_user_id'::text, true), ''::text))::uuid")
		if expected[key] == grants[key] {
			t.Fatalf("%s did not have the earlier condition: %s", key, grants[key])
		}
	}
	requireSame(t, "upgrade", upgraded, expected)
	if !strings.HasSuffix(expected["policy public.agent_audit_log.agent_audit_purge_anonymize"], "|(user_id IS NULL)") {
		t.Errorf("the purge rule lost its check: %s", expected["policy public.agent_audit_log.agent_audit_purge_anonymize"])
	}
	touched := slices.Sorted(slices.Values(append([]string{"prevent_system_tag_delete()", "skadia_materialize_legacy_tag_memberships(uuid,uuid[])",
		"sync_system_tag_rename_into_activities_tags()"}, granted...)))
	if got := changedRoutines(upgradedDefinitions, definitions); !slices.Equal(got, touched) {
		t.Errorf("functions the upgrade changed: %v, want %v", got, touched)
	}
	if got := unboundOutcome(t, pool); !slices.Equal(got, unbound) {
		t.Errorf("a program without account binding sees\n%s\nafter the upgrade, before it saw\n%s", strings.Join(got, "\n"), strings.Join(unbound, "\n"))
	}
	if got := definitionsOf(t, pool, touched); len(got) != len(touched)+len(granted)+2 {
		t.Errorf("upgraded installation has\n%s", strings.Join(got, "\n"))
	}

	// The way back needs no installation step to restore the earlier state.
	for _, m := range slices.Backward(all[from : to+1]) {
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[from-1].version)
	requireSame(t, "way back", startupGrants(t, pool), grants)
	if got := installedDefinitions(t, pool); !slices.Equal(got, definitions) {
		t.Errorf("functions the way back left changed: %v", changedRoutines(got, definitions))
	}
	install()
	requireSame(t, "installation after the way back", startupGrants(t, pool), grants)
	if !slices.Equal(ruleSnapshot(t, pool), rules) || !slices.Equal(installedDefinitions(t, pool), definitions) {
		t.Error("the installation after the way back changed rules or definitions")
	}

	install(all[from : to+1]...)
	requireSame(t, "second upgrade", startupGrants(t, pool), upgraded)
	if got := installedDefinitions(t, pool); !slices.Equal(got, upgradedDefinitions) {
		t.Errorf("functions the second upgrade left different: %v", changedRoutines(got, upgradedDefinitions))
	}

	// With the later migrations it equals a new installation.
	install(all[to+1:]...)
	if err := registerTables(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got, want := definitionsOf(t, pool, touched), definitionsOf(t, testdb.Open(t), touched); !slices.Equal(got, want) {
		t.Errorf("upgraded installation has\n%s\na new one has\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
