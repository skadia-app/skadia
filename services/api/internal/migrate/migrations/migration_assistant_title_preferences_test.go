package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_AssistantTitlePreferences(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := migrationSQLFilesByTopic(t, "assistant_title_preferences")
	reader := dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)
	free := dbrole.ForDatabase(dbrole.SQLAgent, tx.Conn().Config().Database)
	before := titleSettingsState(t, tx)
	titleSettingsExec(t, tx, down)
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: %v %v", sql, ok, err)
		}
	}
	check(`SELECT NOT has_any_column_privilege($1::name,'user_enrichment_settings','SELECT')`, reader)
	titleSettingsExec(t, tx, up)
	if titleSettingsState(t, tx) != before {
		t.Fatal("round trip changed settings grants or policies")
	}
	check(`SELECT NOT has_any_column_privilege($1::name,'user_enrichment_settings','SELECT')
 AND NOT pg_has_role($1::name,$2::name,'MEMBER')`, free, reader)
	check(`SELECT array_agg(attname::text ORDER BY attname) = ARRAY['auto_title_display_policy','enable_auto_naming','user_id']
 FROM pg_attribute WHERE attrelid='user_enrichment_settings'::regclass AND attnum>0 AND NOT attisdropped
 AND has_column_privilege($1::name,attrelid,attnum,'SELECT')`, reader)
	a, b := titleSettingsAccount(t, tx), titleSettingsAccount(t, tx)
	titleSettingsExec(t, tx, `INSERT INTO user_enrichment_settings(user_id,enable_auto_naming,auto_title_display_policy)
 VALUES ($1,true,'auto_first'),($2,false,'source_first')`, a, b)
	titleSettingsExec(t, tx, `INSERT INTO activities(user_id,title,title_auto,sport_type,started_at)
 VALUES ($1,'Ride','Peak','cycling',now()),($2,'Ride','Peak','cycling',now())`, a, b)
	titleSettingsExec(t, tx, "SET LOCAL ROLE "+pgx.Identifier{reader}.Sanitize())
	for user, want := range map[string]string{a: "Peak", b: "Ride", "": ""} {
		titleSettingsExec(t, tx, `SELECT set_config('app.current_user_id',$1,true)`, user)
		if user == "" {
			check(`SELECT NOT EXISTS(SELECT user_id FROM user_enrichment_settings)`)
			continue
		}
		check(`SELECT count(*)=1 AND bool_and(user_id=$1) FROM user_enrichment_settings`, user)
		check(`SELECT count(*)=1 AND bool_and((`+activitytitle.DisplayTitleSQL("a")+`)=$1) FROM activities a`, want)
	}
}

func TestMigration_AssistantTitlePreferences_Preflight(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "assistant_title_preferences")
	for _, tc := range []struct{ name, ddl, problem string }{
		{"disabled", "ALTER TABLE user_enrichment_settings DISABLE ROW LEVEL SECURITY", "row security is disabled"},
		{"existing_read", "GRANT SELECT(user_id) ON user_enrichment_settings TO $READER", "existing column access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := testdb.OpenOwn(t).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			titleSettingsExec(t, tx, down)
			reader := dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)
			titleSettingsExec(t, tx, strings.ReplaceAll(tc.ddl, "$READER", pgx.Identifier{reader}.Sanitize()))
			before := titleSettingsState(t, tx)
			attempt, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, failure := attempt.Exec(ctx, up)
			if err := attempt.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			pgErr, ok := errors.AsType[*pgconn.PgError](failure)
			if !ok || pgErr.Code != "0A000" || pgErr.Hint == "" || !strings.Contains(pgErr.Message, tc.problem) {
				t.Fatalf("expected refusal with hint for %q, got %v", tc.problem, failure)
			}
			if titleSettingsState(t, tx) != before {
				t.Fatal("refusal changed settings grants or policies")
			}
		})
	}
}
