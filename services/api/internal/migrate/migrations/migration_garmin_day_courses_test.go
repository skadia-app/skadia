package migrations_test

import "testing"

// The curves are on for a connection with all other kinds on, and for no other.
func TestMigration_GarminDayCourses_FollowsTheOtherKinds(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "garmin_day_courses")
	tx := recordingsViewTx(t)
	connect := func(kinds ...string) string {
		user := recordingsViewUser(t, tx)
		recordingsViewExec(t, tx, `INSERT INTO garmin_connections (user_id, api_key_enc, since) VALUES ($1, 'synthetic', '2026-05-01')`, user)
		recordingsViewExec(t, tx, `INSERT INTO garmin_health (user_id, kind, enabled) SELECT $1, kind, COALESCE(kind = ANY($2), false)
			FROM unnest(ARRAY['daily', 'sleep', 'hrv', 'weight', 'fitness_age']) kind`, user, kinds)
		return user
	}
	all, some, none := connect("daily", "sleep", "hrv", "weight", "fitness_age"), connect("daily", "sleep", "hrv", "weight"), connect()
	recordingsViewExec(t, tx, down)
	recordingsViewExec(t, tx, up)
	checkCountingSQL(t, tx, `SELECT count(*) = 3 AND bool_and(enabled AND due_at <= now() AND NOT complete AND read_back_to IS NULL)
		FROM garmin_health WHERE user_id = $1 AND kind IN ('heart_rate', 'body_battery', 'oxygen')`, all)
	checkCountingSQL(t, tx, `SELECT count(*) = 10 FROM garmin_health WHERE user_id IN ($1, $2)`, some, none)

	// What the account switched meanwhile stays.
	recordingsViewExec(t, tx, `UPDATE garmin_health SET enabled = false WHERE user_id = $1 AND kind = 'oxygen'`, all)
	recordingsViewExec(t, tx, up)
	checkCountingSQL(t, tx, `SELECT NOT enabled FROM garmin_health WHERE user_id = $1 AND kind = 'oxygen'`, all)
	recordingsViewExec(t, tx, down)
	checkCountingSQL(t, tx, `SELECT count(*) = 5 AND bool_and(enabled) FROM garmin_health WHERE user_id = $1`, all)
}
