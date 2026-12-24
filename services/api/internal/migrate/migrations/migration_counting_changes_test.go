package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readCountingChangesMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_counting_changes." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// countingChangesFixture is an account with two activities in one transaction
// that is rolled back at the end.
type countingChangesFixture struct {
	t             *testing.T
	tx            pgx.Tx
	user          string
	first, second string
}

func newCountingChangesFixture(t *testing.T) *countingChangesFixture {
	t.Helper()
	return newCountingChangesFixtureTx(t, pgx.TxOptions{})
}

func newCountingChangesFixtureTx(t *testing.T, options pgx.TxOptions) *countingChangesFixture {
	t.Helper()
	tx, err := migrationTestPool(t).BeginTx(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	f := &countingChangesFixture{t: t, tx: tx, user: uuid.NewString(), first: uuid.NewString(), second: uuid.NewString()}
	f.exec(`INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1::uuid, 'counting-' || $1::text, $1::text || '@example.com', true, 'test')`, f.user)
	f.exec(`INSERT INTO activities (id, user_id, started_at, sport_type)
		SELECT id, $1, '2026-05-01 08:00Z', 'cycling' FROM unnest(ARRAY[$2, $3]::uuid[]) id`, f.user, f.first, f.second)
	return f
}

func (f *countingChangesFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.tx.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatalf("%.80s: %v", sql, err)
	}
}

// changed returns the activities recorded since the last call.
func (f *countingChangesFixture) changed() []string {
	f.t.Helper()
	rows, err := f.tx.Query(f.t.Context(), `WITH gone AS (DELETE FROM counting_changes WHERE user_id = $1 RETURNING id, activity_id)
		SELECT activity_id::text FROM gone ORDER BY id`, f.user)
	if err != nil {
		f.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return ids
}

func (f *countingChangesFixture) want(what string, ids ...string) {
	f.t.Helper()
	if got := f.changed(); !slices.Equal(got, ids) {
		f.t.Errorf("%s recorded %v, want %v", what, got, ids)
	}
}

func TestMigration_CountingChanges_RecordsWhatChangesCounting(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.want("creating activities")

	for _, c := range []struct{ column, value string }{
		{"exclude_from_stats", "true"}, {"exclude_from_heatmap", "true"}, {"is_group_secondary", "true"},
		{"parent_id", "'" + f.second + "'"}, {"started_at", "started_at + interval '1 day'"}, {"timezone", "'Europe/Rome'"},
	} {
		f.exec(`UPDATE activities SET `+c.column+` = `+c.value+` WHERE id = $1`, f.first)
		f.want("changing "+c.column, f.first)
		f.exec(`UPDATE activities SET `+c.column+` = `+c.column+` WHERE id = $1`, f.first)
		f.want("rewriting the same " + c.column)
	}
	f.exec(`UPDATE activities SET title = 'x', distance_m = 5000 WHERE id = $1`, f.first)
	f.want("an unrelated change")

	f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3), ($1, $2, 'hr', $3)`, f.first, f.second, f.user)
	f.want("a fusion", f.second)
	f.exec(`DELETE FROM activity_fusion_memberships WHERE merged_id = $1`, f.first)
	f.want("undoing a fusion", f.second)
}

func TestMigration_CountingChanges_KeepsSegmentsAndGearOfDeletedActivity(t *testing.T) {
	f := newCountingChangesFixture(t)
	segment, version := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type) VALUES ($1, $2, 'climb', 'bike', 'standard')`, segment, f.user)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $3)`, version, segment, f.user)
	f.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, '2026-05-01 08:10Z', 100, 'cycling', 'road'), ($1, $2, $3, $4, '2026-05-01 08:20Z', 110, 'cycling', 'road')`,
		segment, version, f.first, f.user)
	gear := uuid.NewString()
	f.exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Bike', 'bike', 'bike')`, gear, f.user)
	f.exec(`INSERT INTO activity_gear_assignments (activity_id, gear_id, user_id, role_key) VALUES ($1, $2, $3, 'primary')`, f.first, gear, f.user)
	f.changed()

	f.exec(`DELETE FROM activities WHERE user_id = $1`, f.user)
	// A later migration records the segments in a row of their own, after the gear.
	rows, err := f.tx.Query(t.Context(), `SELECT activity_id::text, (segment_ids || gear_ids)::text[] FROM counting_changes
		WHERE user_id = $1 ORDER BY id DESC`, f.user)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	var id string
	var kept []string
	if _, err := pgx.ForEachRow(rows, []any{&id, &kept}, func() error { got[id] = append(got[id], kept...); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Equal(got[f.first], []string{segment, gear}) || len(got[f.second]) != 0 {
		t.Errorf("recorded %v, want segment %s and gear %s for %s and none for %s", got, segment, gear, f.first, f.second)
	}
}

// Deletes run with custom plans. The trigger must not plan its read again for
// every activity.
func TestMigration_CountingChanges_KeepsGenericPlan(t *testing.T) {
	f := newCountingChangesFixture(t)
	var config []string
	if err := f.tx.QueryRow(t.Context(), `SELECT proconfig FROM pg_proc WHERE oid = 'counting_changes_from_activity'::regproc`).Scan(&config); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(config, "plan_cache_mode=force_generic_plan") {
		t.Fatalf("settings of the trigger function: %v", config)
	}
}

func TestMigration_CountingChanges_IgnoresDeletedAccount(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, f.first, f.second, f.user)
	f.changed()
	f.exec(`DELETE FROM users WHERE id = $1`, f.user)
	f.want("deleting the account")
}

// Requests change activities under a role without access to the table.
func TestMigration_CountingChanges_RecordsForRequestRole(t *testing.T) {
	f := newCountingChangesFixture(t)
	var role string
	if err := f.tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	f.exec(`SELECT set_config('app.current_user_id', $1, true)`, f.user)
	f.exec(`SET LOCAL ROLE ` + pgx.Identifier{role}.Sanitize())
	f.exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, f.first)
	f.exec(`DELETE FROM activities WHERE id = $1`, f.second)
	denied, err := f.tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := denied.Exec(t.Context(), `SELECT FROM counting_changes`); err == nil {
		t.Error("the request role reads counting_changes")
	}
	if err := denied.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.exec(`RESET ROLE`)
	f.want("changes of a request", f.first, f.second)
}

func TestMigration_CountingChanges_RoundTrip(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.exec(readCountingChangesMigration(t, "down"))
	f.exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, f.first)
	f.exec(readCountingChangesMigration(t, "up"))
	f.want("a change while the table was missing")
	f.exec(`UPDATE activities SET exclude_from_stats = false WHERE id = $1`, f.first)
	f.want("a change after the upgrade", f.first)
}
