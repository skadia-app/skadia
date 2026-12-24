package migrations_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The migration runs as an owner without superuser rights, as on managed
// databases.
func TestMigration_SQLAgentDataAreas_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	state := func() string {
		t.Helper()
		var policies, others int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE permissive = 'RESTRICTIVE'), count(*) FILTER (WHERE permissive = 'PERMISSIVE')
			FROM pg_policies
			WHERE schemaname = 'public' AND roles @> ARRAY[public.skadia_db_role('skadia_sql_agent')::name]`).Scan(&policies, &others); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d restrictive, %d permissive", policies, others)
	}
	before := state()
	if !strings.HasPrefix(before, "34 ") {
		t.Fatalf("policies of the SQL role: %s", before)
	}
	owner := pgx.Identifier{"data_area_owner_" + uuid.NewString()[:8]}.Sanitize()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		CREATE ROLE %[1]s NOLOGIN NOSUPERUSER NOBYPASSRLS;
		GRANT USAGE, CREATE ON SCHEMA public TO %[1]s;
		DO $$
		DECLARE guarded regclass;
		BEGIN
			FOR guarded IN SELECT polrelid FROM pg_policy WHERE NOT polpermissive AND polname LIKE 'sql\_agent\_area\_%%' LOOP
				EXECUTE format('ALTER TABLE %%s OWNER TO %[1]s', guarded);
			END LOOP;
		END $$;
		ALTER FUNCTION public.skadia_db_role(text, text) OWNER TO %[1]s;
		SET LOCAL ROLE %[1]s`, owner)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_sql_agent_data_areas.down.sql")); err != nil {
		t.Fatal(err)
	}
	if got, want := state(), "0"+strings.TrimPrefix(before, "34"); got != want {
		t.Fatalf("after down: %s, want %s", got, want)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_sql_agent_data_areas.up.sql")); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != before {
		t.Fatalf("after up: %s, want %s", got, before)
	}
}
