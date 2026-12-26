package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func checkCountingSQL(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := tx.QueryRow(t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("%s: got %t, err %v", sql, ok, err)
	}
}

func countingRole(t *testing.T, tx pgx.Tx, base, user string) {
	t.Helper()
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role($1)`, base).Scan(&role); err != nil {
		t.Fatal(err)
	}
	recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, user)
	recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
}

func TestMigration_ActivityCountingAreas_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_counting_areas")
	groupsUp, groupsDown := migrationSQLFilesByTopic(t, "automatic_primary_counting")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, groupsDown)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)
	stats := recordingsViewActivity(t, tx, user, nil)
	records := recordingsViewActivity(t, tx, user, nil)
	plain := recordingsViewActivity(t, tx, user, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, stats)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, records)
	recordingsViewExec(t, tx, `INSERT INTO best_effort_exclusions (user_id, activity_id, category) VALUES
		($1, $2, '__all__'), ($1, $3, '__all__'), ($1, $3, 'dist_5km'), ($1, $4, 'dist_10km')`, user, stats, records, plain)
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE user_id = $1`, user)

	upgrade := func() {
		t.Helper()
		recordingsViewExec(t, tx, up)
		recordingsViewExec(t, tx, groupsUp)
		checkCountingSQL(t, tx, `SELECT count(*) = 3 AND bool_and(
			in_totals = (activity_id <> $2) AND in_load = in_totals AND in_segments = in_totals AND in_places = in_totals
			AND in_records = (activity_id = $3) AND in_heatmap = (activity_id <> $4) AND in_gear)
			FROM skadia_counted_activities WHERE user_id = $1`, user, stats, plain, records)
		checkCountingSQL(t, tx, `SELECT count(*) = 2 AND bool_and(
			(activity_id = $2 AND category = 'dist_5km') OR (activity_id = $3 AND category = 'dist_10km'))
			FROM best_effort_exclusions WHERE user_id = $1`, user, records, plain)
		checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(activity_id = $2)
			FROM counting_changes WHERE user_id = $1`, user, records)
	}
	upgrade()

	// Switch the two activities' totals and give the third finer choices
	// that have no equivalent after a downgrade.
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_totals = id = $2,
		exclude_from_gear = true, exclude_from_load = true WHERE user_id = $1`, user, plain)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_records = false WHERE id = $1`, stats)
	recordingsViewExec(t, tx, groupsDown)
	recordingsViewExec(t, tx, down)
	checkCountingSQL(t, tx, `SELECT count(*) = 3 AND bool_and(exclude_from_stats = (id = $2))
		FROM activities WHERE user_id = $1`, user, plain)
	checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(activity_id = $2)
		FROM best_effort_exclusions WHERE user_id = $1 AND category = '__all__'`, user, records)
	checkCountingSQL(t, tx, `SELECT NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'activities'::regclass
		AND attname IN ('exclude_from_totals', 'exclude_from_load', 'exclude_from_records', 'exclude_from_segments',
			'exclude_from_places', 'exclude_from_gear'))`)
	checkCountingSQL(t, tx, `SELECT NOT in_segments AND NOT in_totals AND in_gear
		FROM skadia_counted_activities WHERE activity_id = $1`, plain)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_stats = id = $2 WHERE user_id = $1`, user, stats)
	recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE user_id = $1`, user)
	upgrade()
}

func TestMigration_ActivityCountingAreas_LegacyWrites(t *testing.T) {
	f := newCountingChangesFixture(t)
	other := recordingsViewActivity(t, f.tx, recordingsViewUser(t, f.tx), nil)
	countingRole(t, f.tx, "skadia_request", f.user)
	f.exec(`INSERT INTO activities (user_id, id, sport_type, started_at, exclude_from_stats)
		VALUES ($1, $2, 'cycling', now(), true)`, f.user, uuid.NewString())
	checkCountingSQL(t, f.tx, `SELECT count(*) = 1 AND bool_and(exclude_from_totals AND exclude_from_load
		AND exclude_from_records AND exclude_from_segments AND exclude_from_places
		AND NOT exclude_from_gear AND NOT exclude_from_heatmap) FROM activities WHERE exclude_from_stats`)
	f.exec(`UPDATE activities SET exclude_from_load = true, exclude_from_heatmap = true, exclude_from_gear = true
		WHERE id = $1`, f.first)
	// The legacy column already contained false.
	f.exec(`UPDATE activities SET exclude_from_stats = false WHERE id = $1`, f.first)
	checkCountingSQL(t, f.tx, `SELECT in_totals AND in_load AND in_records AND in_segments AND in_places
		AND NOT in_heatmap AND NOT in_gear FROM skadia_counted_activities WHERE activity_id = $1`, f.first)
	const legacy = `INSERT INTO best_effort_exclusions (user_id, activity_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`
	for range 2 {
		f.exec(legacy, f.user, f.second)
	}
	checkCountingSQL(t, f.tx, `SELECT in_totals AND in_load AND NOT in_records AND in_segments AND in_places
		AND in_heatmap AND in_gear FROM skadia_counted_activities WHERE activity_id = $1`, f.second)
	checkCountingSQL(t, f.tx, `SELECT NOT EXISTS (SELECT FROM best_effort_exclusions WHERE category = '__all__')`)
	f.exec(`SAVEPOINT foreign_activity`)
	if _, err := f.tx.Exec(t.Context(), legacy, f.user, other); err == nil {
		t.Fatal("request accepted an exclusion of another user's activity")
	}
	f.exec(`ROLLBACK TO SAVEPOINT foreign_activity`)
	f.exec(`RESET ROLE`)
	checkCountingSQL(t, f.tx, `SELECT NOT exclude_from_records FROM activities WHERE id = $1`, other)
	f.want("new settings, old reset and one blanket exclusion", f.first, f.first, f.second)
}

func TestMigration_ActivityCountingAreas_LegacyMirror(t *testing.T) {
	f := newCountingChangesFixture(t)
	countingRole(t, f.tx, "skadia_request", f.user)
	source, mixed := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO activities (user_id, id, sport_type, started_at, exclude_from_totals, exclude_from_load)
		VALUES ($1, $2, 'cycling', now(), true, false)`, f.user, source)
	f.exec(`INSERT INTO activities (user_id, id, sport_type, started_at, exclude_from_stats, exclude_from_totals, exclude_from_load)
		VALUES ($1, $2, 'cycling', now(), true, false, true)`, f.user, mixed)
	checkCountingSQL(t, f.tx, `SELECT count(*) = 2 AND bool_and(exclude_from_stats = exclude_from_totals
		AND exclude_from_totals = (id = $1) AND exclude_from_load = (id = $2)
		AND NOT exclude_from_records AND NOT exclude_from_segments AND NOT exclude_from_places)
		FROM activities WHERE id IN ($1, $2)`, source, mixed)

	f.exec(`UPDATE activities SET exclude_from_totals = false WHERE id = $1`, source)
	checkCountingSQL(t, f.tx, `SELECT NOT exclude_from_stats FROM activities WHERE id = $1`, source)
	f.exec(`UPDATE activities SET exclude_from_totals = true WHERE id = $1`, mixed)
	checkCountingSQL(t, f.tx, `SELECT exclude_from_stats AND exclude_from_load AND NOT exclude_from_records
		AND NOT exclude_from_segments AND NOT exclude_from_places FROM activities WHERE id = $1`, mixed)
	// An older split copies only the legacy flag to the new activity.
	f.exec(`INSERT INTO activities (user_id, sport_type, started_at, exclude_from_stats)
		SELECT user_id, sport_type, started_at, exclude_from_stats FROM activities WHERE id = $1`, mixed)
	// Even an unchanged legacy value explicitly sets all five areas.
	f.exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, mixed)
	checkCountingSQL(t, f.tx, `SELECT count(*) = 2 AND bool_and(exclude_from_totals AND exclude_from_load
		AND exclude_from_records AND exclude_from_segments AND exclude_from_places)
		FROM activities WHERE exclude_from_stats`)
	f.exec(`RESET ROLE`)
	f.want("mirrors and unchanged legacy write", source, mixed, mixed)
}

func TestMigration_ActivityCountingAreas_Changes(t *testing.T) {
	f := newCountingChangesFixture(t)
	for _, area := range []string{"totals", "load", "records", "segments", "places", "heatmap", "gear"} {
		column := "exclude_from_" + area
		f.exec(`UPDATE activities SET `+column+` = true WHERE id = $1`, f.first)
		f.want("changing "+area, f.first)
		f.exec(`UPDATE activities SET `+column+` = true WHERE id = $1`, f.first)
		f.want("repeating " + area)
	}
	// A virtual parent no longer passes its heatmap flag to outdoor legs.
	f.exec(`UPDATE activities SET is_virtual = true WHERE id = $1`, f.first)
	f.want("virtual with heatmap already excluded", f.first)
}

func TestMigration_ActivityCountingAreas_RestrictedViews(t *testing.T) {
	for _, role := range []string{"skadia_request", "skadia_readonly"} {
		t.Run(role, func(t *testing.T) {
			tx := recordingsViewTx(t)
			own := recordingsViewUser(t, tx)
			var leg, secondary string
			for _, user := range []string{recordingsViewUser(t, tx), own} {
				parent := recordingsViewActivity(t, tx, user, nil)
				leg = recordingsViewActivity(t, tx, user, &parent)
				secondary = recordingsViewActivity(t, tx, user, nil)
				recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_load = true, exclude_from_segments = true,
					exclude_from_gear = true, exclude_from_places = true WHERE id = $1`, parent)
				recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_records = true WHERE id = $1`, leg)
				recordingsViewExec(t, tx, `WITH grp AS (
					INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id
				) INSERT INTO recording_group_members (group_id, activity_id)
					SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`, user, parent, secondary)
			}
			recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
			countingRole(t, tx, role, own)
			checkCountingSQL(t, tx, `SELECT count(*) = 2 AND bool_and(user_id = $1 AND in_totals AND NOT in_load
				AND in_records = (activity_id <> $2) AND NOT in_segments AND NOT in_places AND in_heatmap AND NOT in_gear)
				FROM skadia_counted_activities`, own, leg)
			checkCountingSQL(t, tx, `SELECT count(*) = 3 AND bool_and(user_id = $1 AND in_totals AND NOT in_segments AND NOT in_places
				AND is_secondary = (activity_id = $2)) FROM skadia_activity_contributions`, own, secondary)
			checkCountingSQL(t, tx, `SELECT count(*) = 3 AND bool_and(user_id = $1 AND outing_totals AND NOT outing_places)
				FROM skadia_outing_contributions`, own)
		})
	}
}

func TestMigration_ActivityCountingAreas_SecondaryHeatmap(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_counting_areas")
	_, groupsDown := migrationSQLFilesByTopic(t, "automatic_primary_counting")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, groupsDown)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)
	other := recordingsViewUser(t, tx)
	group := func(owner string, excluded bool) string {
		t.Helper()
		primary := recordingsViewActivity(t, tx, owner, nil)
		secondary := recordingsViewActivity(t, tx, owner, nil)
		recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_heatmap = $2 WHERE id = $1`, primary, excluded)
		recordingsViewExec(t, tx, `WITH grp AS (
			INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id
		) INSERT INTO recording_group_members (group_id, activity_id)
			SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`, owner, primary, secondary)
		return secondary
	}
	excluded := group(user, true)
	leg := recordingsViewActivity(t, tx, user, &excluded)
	allowed := group(user, false)
	group(other, true) // No stored rows, so this user's coverage is still valid.
	recordingsViewExec(t, tx, `INSERT INTO activity_tracks (activity_id, track_full)
		SELECT id, ST_GeomFromText('LINESTRING(0 0,0.01 0)', 4326) FROM activities WHERE id IN ($1, $2, $3)`,
		excluded, leg, allowed)
	recordingsViewExec(t, tx, `INSERT INTO heatmap_lines (user_id, activity_id, geom)
		SELECT $1, activity_id, track_full FROM activity_tracks WHERE activity_id IN ($2, $3)`, user, excluded, allowed)
	recordingsViewExec(t, tx, `INSERT INTO heatmap_points (user_id, activity_id, geom)
		SELECT $1, activity_id, ST_StartPoint(track_full) FROM activity_tracks WHERE activity_id IN ($2, $3)`, user, leg, allowed)
	recordingsViewExec(t, tx, `INSERT INTO terra_incognita_cache (user_id, radius_m, rings)
		VALUES ($1, 100, '{}'), ($2, 100, '{}')`, user, other)
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE user_id = $1`, user)
	recordingsViewExec(t, tx, up)
	for _, table := range []string{"heatmap_lines", "heatmap_points"} {
		checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(activity_id = $2)
			FROM `+table+` WHERE user_id = $1`, user, allowed)
	}
	checkCountingSQL(t, tx, `SELECT count(*) = 3 FROM activity_tracks
		WHERE activity_id IN ($1, $2, $3) AND track_full IS NOT NULL`, excluded, leg, allowed)
	checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(user_id = $2)
		FROM terra_incognita_cache WHERE user_id IN ($1, $2)`, user, other)
	checkCountingSQL(t, tx, `SELECT NOT EXISTS (SELECT FROM counting_changes WHERE user_id = $1)`, user)
}
