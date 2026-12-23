package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// addedSports names what the migration adds, as JSON predicates.
var addedSports = []string{
	`{"sport":"softball"}`,
	`{"sport":"ultimate"}`,
	`{"sport":"hybrid_racing"}`,
	`{"sport":"running","sub_type":"canicross"}`,
	`{"sport":"cross_country_skiing","sub_type":"skijoring"}`,
}

func TestMigration_SportTaxonomyMissingSports_UpAndDown(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	upSQL := readMigrationSQL(t, "*_sport_taxonomy_missing_sports.up.sql")
	downSQL := readMigrationSQL(t, "*_sport_taxonomy_missing_sports.down.sql")

	valid := func(predicate string) bool {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT fn_validate_predicates(jsonb_build_array($1::text::jsonb))`, predicate).Scan(&ok); err != nil {
			t.Fatalf("validate %s: %v", predicate, err)
		}
		return ok
	}
	const currentUser = "00000000-0000-4000-8000-00000000000a"
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, currentUser); err != nil {
		t.Fatal(err)
	}
	seedDerivedQueueFixture(t, ctx, tx) // the rollback goes through all users
	for _, step := range []struct {
		name, sql string
		added     bool
	}{
		{"up", upSQL, true},
		{"down", downSQL, false},
		{"up again", upSQL, true},
	} {
		if _, err := tx.Exec(ctx, step.sql); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var user string
		if err := tx.QueryRow(ctx, `SELECT current_setting('app.current_user_id')`).Scan(&user); err != nil || user != currentUser {
			t.Errorf("%s: app.current_user_id = %q (%v), want it unchanged", step.name, user, err)
		}
		for _, predicate := range addedSports {
			if got := valid(predicate); got != step.added {
				t.Errorf("%s: %s valid = %v, want %v", step.name, predicate, got, step.added)
			}
		}
		for predicate, want := range map[string]bool{
			`{"sport":"baseball"}`:                          true,
			`{"sport":"running","sub_type":"obstacle"}`:     true,
			`{"sport":"not_a_sport"}`:                       false,
			`{"sport":"cycling","sub_type":"canicross"}`:    false,
			`{"sport":"running","sub_type":"skijoring"}`:    false,
			`{"sport":"softball","sub_type":"not_a_match"}`: false,
		} {
			if got := valid(predicate); got != want {
				t.Errorf("%s: %s valid = %v, want %v", step.name, predicate, got, want)
			}
		}
	}

	var allowed, winterOnly bool
	if err := tx.QueryRow(ctx, `
		SELECT fn_validate_segment_predicates_for_type('standard', '[{"sport":"ultimate"},{"sport":"running","sub_type":"canicross"}]'),
		       fn_validate_segment_predicates_for_type('standard', '[{"sport":"cross_country_skiing","sub_type":"skijoring"}]')
	`).Scan(&allowed, &winterOnly); err != nil {
		t.Fatal(err)
	}
	if !allowed || winterOnly {
		t.Errorf("segment predicates: standard = %v, winter sport in a standard segment = %v; want true, false", allowed, winterOnly)
	}
}

// A rollback must neither leave rows that break their constraint nor replace
// the sport a user chose.
func TestMigration_SportTaxonomyMissingSports_DownStopsWhileInUse(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	upSQL := readMigrationSQL(t, "*_sport_taxonomy_missing_sports.up.sql")
	downSQL := readMigrationSQL(t, "*_sport_taxonomy_missing_sports.down.sql")
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up: %v", err)
	}
	f := seedDerivedQueueFixture(t, ctx, tx)

	for name, c := range map[string]struct {
		insert string
		args   []any
	}{
		"activities":                   {`UPDATE activities SET sport_type = 'running', sub_type = 'canicross' WHERE id = $1`, []any{f.activityA}},
		"activities.parsed_sport_type": {`UPDATE activities SET parsed_sport_type = 'ultimate' WHERE id = $1`, []any{f.activityA}},
		"activities.parsed_sport_type/kind only": {`UPDATE activities SET parsed_sport_type = 'running', parsed_sub_type = 'canicross' WHERE id = $1`,
			[]any{f.activityA}},
		"planned_routes": {`INSERT INTO planned_routes (user_id, name, sport_type, sub_type, profile, geometry, waypoints, segments)
			VALUES ($1, 'route', 'cross_country_skiing', 'skijoring', 'hiking', ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), '[]', '[]')`, []any{f.userA}},
		"routing_profiles": {`INSERT INTO routing_profiles (user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source)
			VALUES ($1, 'profile', 'hiking', ARRAY['running'], '[{"sport":"running","sub_type":"canicross"}]', '{}', '{}', 'user')`, []any{f.userA}},
		"segments": {`INSERT INTO segments (created_by, name, sport_group, allowed_predicates)
			VALUES ($1, 'segment', 'generic', '[{"sport":"ultimate"}]')`, []any{f.userA}},
		"gear": {`INSERT INTO gear (user_id, name, type, scope, applicable_sport_predicates)
			VALUES ($1, 'shoes', 'shoes', 'personal', '[{"sport_type":"hybrid_racing"}]')`, []any{f.userA}},
		"automation_rules": {`INSERT INTO automation_rules (user_id, name, conditions, actions)
			VALUES ($1, 'rule', '[]', '[{"action":"set_sport_type","params":{"sport_type":"softball"}}]')`, []any{f.userA}},
		"recording_groups": {`INSERT INTO recording_groups (user_id, sport_type) VALUES ($1, 'softball')`, []any{f.userA}},
		"recording_groups/kind only": {`INSERT INTO recording_groups (user_id, sport_type, sub_type)
			VALUES ($1, 'cross_country_skiing', 'skijoring')`, []any{f.userA}},
	} {
		t.Run(name, func(t *testing.T) {
			table, _, _ := strings.Cut(name, "/")
			err := downWithRow(t, ctx, tx, c.insert, c.args, downSQL)
			if err == nil || !strings.Contains(err.Error(), table+" (1)") {
				t.Fatalf("down = %v, want an error that names %s (1)", err, table)
			}
		})
	}
}

// Every way a rule can name a sport stops the rollback, the same word in
// another place does not.
func TestMigration_SportTaxonomyMissingSports_DownReadsRuleSports(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_sport_taxonomy_missing_sports.up.sql")); err != nil {
		t.Fatalf("up: %v", err)
	}
	downSQL := readMigrationSQL(t, "*_sport_taxonomy_missing_sports.down.sql")
	f := seedDerivedQueueFixture(t, ctx, tx)
	const insert = `INSERT INTO automation_rules (user_id, name, conditions, actions) VALUES ($1, 'rule', $2::text::jsonb, '[]')`
	const inBranch = `INSERT INTO automation_rules (user_id, name, conditions, actions, branches)
		VALUES ($1, 'rule', '[]', '[]', $2::text::jsonb)`

	for _, c := range []struct {
		name, conditions string
		stops            bool
	}{
		{"single sport", `[{"field":"sport_type","op":"eq","value":"ultimate"}]`, true},
		{"sport in a list", `[{"field":"sport_type","op":"in","value":["running","softball"]}]`, true},
		{"sport and kind", `[{"field":"sport_tuple","op":"in","value":[{"sport_type":"cycling"},{"sport_type":"running","sub_type":"canicross"}]}]`, true},
		{"kind of sport", `[{"field":"sub_type","op":"eq","value":"canicross"}]`, true},
		{"kinds in a list", `[{"field":"sub_type","op":"in","value":["trail","skijoring"]}]`, true},
		{"other sport", `[{"field":"sport_type","op":"in","value":["running","cycling"]}]`, false},
		{"word in a title", `[{"field":"title","op":"eq","value":"ultimate"}]`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, sql := range []string{insert, inBranch} {
				err := downWithRow(t, ctx, tx, sql, []any{f.userA, c.conditions}, downSQL)
				if c.stops && (err == nil || !strings.Contains(err.Error(), "automation_rules (1)")) {
					t.Errorf("down = %v, want an error that names automation_rules (1)", err)
				}
				if !c.stops && err != nil {
					t.Errorf("down = %v, want success", err)
				}
			}
		})
	}
}

// FORCE ROW LEVEL SECURITY hides rules from a table owner without BYPASSRLS.
// The rollback has to find the rules of every user anyway.
func TestMigration_SportTaxonomyMissingSports_DownFindsRulesAsPlainOwner(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
	}
	exec(readMigrationSQL(t, "*_sport_taxonomy_missing_sports.up.sql"))
	f := seedDerivedQueueFixture(t, ctx, tx)
	for _, user := range []string{f.userA, f.userB} {
		exec(`INSERT INTO automation_rules (user_id, name, conditions, actions)
			VALUES ($1, 'rule', '[{"field":"sport_type","op":"eq","value":"ultimate"}]', '[]')`, user)
	}

	owner := "sport_owner_" + uuid.NewString()[:8]
	exec("CREATE ROLE " + owner + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	exec("GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO " + owner)
	exec("GRANT ALL ON SCHEMA public TO " + owner)
	for _, table := range []string{"users", "activities", "planned_routes", "routing_profiles", "segments", "gear",
		"recording_groups", "automation_rules"} {
		exec("ALTER TABLE " + table + " OWNER TO " + owner)
	}
	for _, function := range []string{"fn_validate_predicates(jsonb)", "fn_validate_segment_predicates_for_type(text, jsonb)"} {
		exec("ALTER FUNCTION " + function + " OWNER TO " + owner)
	}
	exec("SET LOCAL ROLE " + owner)

	_, err := tx.Exec(ctx, readMigrationSQL(t, "*_sport_taxonomy_missing_sports.down.sql"))
	if err == nil || !strings.Contains(err.Error(), "automation_rules (2)") {
		t.Fatalf("down = %v, want an error that names automation_rules (2)", err)
	}
}

func downWithRow(t *testing.T, ctx context.Context, tx pgx.Tx, insert string, args []any, downSQL string) error {
	t.Helper()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sp.Rollback(ctx) }()
	if _, err := sp.Exec(ctx, insert, args...); err != nil {
		t.Fatalf("insert: %v", err)
	}
	_, err = sp.Exec(ctx, downSQL)
	return err
}
