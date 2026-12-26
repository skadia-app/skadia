package migrations_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The restricted readers see the segments of an account that is marked as
// deleted as the application shows them: only the owner does, except for
// imported lifts. Going back and forth keeps the rights of the roles.
func TestMigration_DeletedAccountSegments_RowSecurity(t *testing.T) {
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner, granted, stranger := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, granted, stranger} {
		exec(`INSERT INTO users (id, username, email) VALUES ($1::uuid, $1::text, $1::text || '@example.test')`, id)
	}
	scope := uuid.NewString()
	exec(`INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind, created_by) VALUES ($1, 'user', $2, 'manual', $2)`, scope, owner)
	exec(`INSERT INTO object_access_grants (access_scope_id, principal_kind, principal_user_id, permission) VALUES ($1, 'user', $2, 'view')`, scope, granted)
	exec(`INSERT INTO segments (created_by, name, segment_type, osm_lift_id, visibility, access_scope_id) VALUES
		($1, 'drawn', 'standard', NULL, 'public', NULL),
		($1, 'drawn lift', 'lift', NULL, 'public', NULL),
		($1, 'imported lift', 'lift', -4711, 'public', NULL),
		($1, 'private', 'standard', NULL, 'private', NULL),
		($1, 'shared', 'standard', NULL, 'shared', $2)`, owner, scope)

	all := []string{"drawn", "drawn lift", "imported lift", "private", "shared"}
	want := func(when string, seenByOthers map[string][]string) {
		t.Helper()
		seenByOthers[owner] = all
		for _, role := range []string{"skadia_readonly", "skadia_sql_agent"} {
			for viewer, names := range seenByOthers {
				exec(`SELECT set_config('app.current_user_id', $1, true), set_config('app.sql_agent_areas', 'activities', true), set_config('role', public.skadia_db_role($2), true)`, viewer, role)
				rows, err := tx.Query(t.Context(), `SELECT name FROM segments WHERE created_by = $1 ORDER BY name`, owner)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, names) {
					t.Errorf("%s, %s, viewer %s: sees %v, want %v", when, role, viewer, got, names)
				}
				exec(`RESET ROLE`)
			}
		}
	}
	active := func(when string) {
		t.Helper()
		want(when, map[string][]string{granted: {"drawn", "drawn lift", "imported lift", "shared"}, stranger: {"drawn", "drawn lift", "imported lift"}, "": {"drawn", "drawn lift", "imported lift"}})
	}
	active("active")
	exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, owner)
	want("deleted", map[string][]string{granted: {"imported lift"}, stranger: {"imported lift"}, "": {"imported lift"}})
	rollBackLaterRequestMigrations(t, tx, "deleted_account_segments")
	exec(zoneMigrationSQL(t, "deleted_account_segments.down"))
	active("deleted, without the migration")
	exec(zoneMigrationSQL(t, "deleted_account_segments.up"))
	want("deleted, applied again", map[string][]string{granted: {"imported lift"}, stranger: {"imported lift"}, "": {"imported lift"}})
	exec(`UPDATE users SET deleted_at = NULL WHERE id = $1`, owner)
	active("restored")

	// Each reader may call only the function that its own policy needs.
	for function, want := range map[string]map[string]bool{
		"public.skadia_accounts_with_visible_segments()": {"skadia_readonly": true, "skadia_sql_agent": true, "skadia_request": false},
		"public.skadia_account_active(uuid)":             {"skadia_readonly": false, "skadia_sql_agent": false, "skadia_request": true},
	} {
		for role, allowed := range want {
			var everyone, got bool
			if err := tx.QueryRow(t.Context(), `
				SELECT EXISTS (SELECT FROM aclexplode(proacl) WHERE grantee = 0), has_function_privilege(public.skadia_db_role($2), oid, 'EXECUTE')
				FROM pg_proc WHERE oid = $1::regprocedure`, function, role).Scan(&everyone, &got); err != nil {
				t.Fatal(err)
			}
			if everyone || got != allowed {
				t.Errorf("%s: everyone may call it %t, %s %t; want only the reader that needs it", function, everyone, role, got)
			}
		}
	}
}

// The function names only accounts whose segments the reader sees anyway, so
// neither a deleted account nor one without shared content.
func TestMigration_DeletedAccountSegments_NamesOnlyVisibleAccounts(t *testing.T) {
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	ids := map[string]string{}
	for _, name := range []string{"public", "private", "deleted", "without"} {
		ids[name] = uuid.NewString()
		liftReadsExec(t, tx, `INSERT INTO users (id, username, email, deleted_at) VALUES ($1::uuid, $1::text, $1::text || '@example.test', CASE WHEN $2 THEN now() END)`,
			ids[name], name == "deleted")
	}
	for name, visibility := range map[string]string{"public": "public", "private": "private", "deleted": "public"} {
		liftReadsExec(t, tx, `INSERT INTO segments (created_by, name, segment_type, visibility) VALUES ($1, 'drawn', 'standard', $2)`, ids[name], visibility)
	}
	liftReadsExec(t, tx, `SELECT set_config('app.current_user_id', $1, true), set_config('role', public.skadia_db_role('skadia_sql_agent'), true)`, ids["without"])
	rows, err := tx.Query(t.Context(), `SELECT id::text FROM public.skadia_accounts_with_visible_segments() AS id`)
	if err != nil {
		t.Fatal(err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range ids {
		if got := slices.Contains(named, id); got != (name == "public") {
			t.Errorf("account %s is named: %t", name, got)
		}
	}
}

// Requests of the application read the lifts of one activity through a rule of
// their own.
func TestMigration_DeletedAccountSegments_ActivityLifts(t *testing.T) {
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	owner, rider, activity := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, rider} {
		liftReadsExec(t, tx, `INSERT INTO users (id, username, email) VALUES ($1::uuid, $1::text, $1::text || '@example.test')`, id)
	}
	liftReadsExec(t, tx, `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'alpine_skiing', now())`, activity, rider)
	lift := func(createdBy string, osmLift *int64) string {
		t.Helper()
		segment, version, effort := uuid.NewString(), uuid.NewString(), uuid.NewString()
		liftReadsExec(t, tx, `INSERT INTO segments (id, name, created_by, segment_type, osm_lift_id, visibility) VALUES ($1, 'Test lift', $2, 'lift', $3, 'public')`, segment, createdBy, osmLift)
		liftReadsExec(t, tx, `INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from) VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(1 1,1.01 1.01)', 4326), CURRENT_DATE)`, version, segment)
		liftReadsExec(t, tx, `INSERT INTO segment_efforts (id, segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s) VALUES ($1, $2, $3, $4, $5, now(), 180)`, effort, segment, version, activity, rider)
		liftReadsExec(t, tx, `INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, confidence, segment_effort_id)
			SELECT $1, now() + lifts * interval '1 hour', now() + lifts * interval '1 hour 3 minutes', 180, 120, 'high', $2
			FROM (SELECT count(*) AS lifts FROM activity_lift_candidates WHERE activity_id = $1) before`, activity, effort)
		return segment
	}
	osmLift := int64(-4712)
	drawn, own, imported := lift(owner, nil), lift(rider, nil), lift(owner, &osmLift)
	check := func(when string, want map[string]bool) {
		t.Helper()
		liftReadsExec(t, tx, `SELECT set_config('skadia.activity_detail_id', $1, true)`, activity)
		testdb.SetRequestAccount(t, tx, rider)
		for id, visible := range want {
			var got bool
			if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT id FROM segments WHERE id = $1)`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != visible {
				t.Errorf("%s: lift of the account %t, imported %t: seen %t, want %t", when, id == own, id == imported, got, visible)
			}
		}
		liftReadsExec(t, tx, `RESET ROLE`)
	}
	all := map[string]bool{drawn: true, own: true, imported: true}
	check("active", all)
	liftReadsExec(t, tx, `UPDATE users SET deleted_at = now() WHERE id = $1`, owner)
	hidden := map[string]bool{drawn: false, own: true, imported: true}
	check("deleted", hidden)
	rollBackLaterRequestMigrations(t, tx, "deleted_account_segments")
	liftReadsExec(t, tx, zoneMigrationSQL(t, "deleted_account_segments.down"))
	check("deleted, without the migration", all)
	liftReadsExec(t, tx, zoneMigrationSQL(t, "deleted_account_segments.up"))
	check("deleted, applied again", hidden)
}

// The database can fail to plan a DISTINCT over the many chunks of the efforts
// together with an uncorrelated condition. The rule for segments contains one.
func TestMigration_DeletedAccountSegments_DistinctOverManyChunks(t *testing.T) {
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	owner, rider, activity, segment, version := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, rider} {
		liftReadsExec(t, tx, `INSERT INTO users (id, username, email) VALUES ($1::uuid, $1::text, $1::text || '@example.test')`, id)
	}
	liftReadsExec(t, tx, `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', now())`, activity, rider)
	liftReadsExec(t, tx, `INSERT INTO segments (id, name, created_by, visibility) VALUES ($1, 'Test climb', $2, 'public')`, segment, owner)
	liftReadsExec(t, tx, `INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from) VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(1 1,1.01 1.01)', 4326), CURRENT_DATE)`, version, segment)
	liftReadsExec(t, tx, `INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s)
		SELECT $1, $2, $3, $4, now() - week * interval '7 days', 100 FROM generate_series(1, 80) AS week`, segment, version, activity, rider)
	liftReadsExec(t, tx, `ANALYZE segment_efforts`)
	liftReadsExec(t, tx, `SELECT set_config('app.current_user_id', $1, true), set_config('app.sql_agent_areas', 'activities', true), set_config('role', public.skadia_db_role('skadia_sql_agent'), true)`, rider)
	for _, query := range []string{
		`SELECT DISTINCT e.segment_id FROM segment_efforts e JOIN segments s ON s.id = e.segment_id`,
		`SELECT DISTINCT segment_id FROM segment_efforts WHERE segment_id IN (SELECT id FROM segments)`,
		`SELECT DISTINCT segment_id FROM segment_efforts e WHERE EXISTS (SELECT FROM segments s WHERE s.id = e.segment_id)`,
		`SELECT DISTINCT e.segment_id FROM segment_efforts e LEFT JOIN segments s ON s.id = e.segment_id WHERE s.name IS NOT NULL`,
	} {
		rows, err := tx.Query(t.Context(), query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %d rows, error %v; want the segment", query, len(got), err)
		}
	}
}
