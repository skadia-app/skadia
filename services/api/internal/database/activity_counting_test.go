package database

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// analyzeOtherAccount gives the planner statistics about the activities of
// another account, but none about those the transaction inserts afterwards. The
// lock of ANALYZE lasts until the end of the transaction and keeps autovacuum
// away. Autovacuum does not count rows that are not committed: it would take the
// tables for empty, and then every lookup by primary key reads the whole index.
func analyzeOtherAccount(t *testing.T, tx pgx.Tx) {
	t.Helper()
	other := uuid.NewString()
	for _, sql := range []string{
		`INSERT INTO users (id, username, email, email_verified, registration_source)
			VALUES ($1::uuid, 'other-' || $1::text, $1::text || '@example.com', true, 'test')`,
		`INSERT INTO activities (user_id, sport_type, started_at)
			SELECT $1::uuid, 'cycling', '2020-01-01Z'::timestamptz + n * interval '1 day' FROM generate_series(1, 1000) n`,
		`WITH tag AS (INSERT INTO tags (user_id, name, color) VALUES ($1::uuid, 'other', '#333333') RETURNING id)
			INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
			SELECT a.id, tag.id, 'manual' FROM activities a, tag WHERE a.user_id = $1::uuid`,
	} {
		if _, err := tx.Exec(t.Context(), sql, other); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	if _, err := tx.Exec(t.Context(), `ANALYZE activities, activity_tags`); err != nil {
		t.Fatal(err)
	}
}

// Right after a large import the planner has no statistics about the account and
// expects a single activity. The conditions must not read all activities of the
// account for each one then, which took minutes for a few hundred.
func TestCountingConditionsWithoutStatistics(t *testing.T) {
	const activities = 400
	f := newVisibilityFixture(t)
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	analyzeOtherAccount(t, tx)
	if _, err := tx.Exec(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, computed_tss, tss, has_gps)
		SELECT $1, 'cycling', $2::timestamptz + n * interval '1 day', 50, 50, true FROM generate_series(1, $3::int) n`,
		f.userID, time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC), activities); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	check := func(name, condition string) {
		t.Helper()
		start := time.Now()
		var n int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM activities a WHERE a.user_id = $1 AND `+condition, f.userID).Scan(&n); err != nil {
			t.Fatalf("%s: %v after %v", name, err, time.Since(start))
		}
		if n != activities {
			t.Errorf("%s: %d activities, want %d", name, n, activities)
		}
	}
	check("visible", VisibleActivitySQL())
	check("counted", CountedActivitySQL(CountingLoad))
	check("counted, whole pool", countedActivitiesOfUserSQL(CountingLoad, "$1"))
	check("units", CountedUnitSQL(CountingLoad))
	check("units, whole pool", countedUnitsOfUserSQL(CountingLoad, "$1"))

	hrv, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`SET LOCAL statement_timeout = 0`, // the limit is for the queries
		`INSERT INTO activities (user_id, sport_type, started_at, tss)
			SELECT user_id, sport_type, started_at, 50 FROM activities, generate_series(1, 9) WHERE user_id = $1`,
		`INSERT INTO health_readiness_scores (user_id, calendar_date, hrv_weekly_avg_ms)
			SELECT DISTINCT user_id, started_at::date + 1, 50 FROM activities WHERE user_id = $1`,
		`SET LOCAL statement_timeout = '10s'`,
	} {
		var args []any
		if strings.Contains(sql, "$1") {
			args = append(args, f.userID)
		}
		if _, err := hrv.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	start, days := time.Now(), 0
	if err := hrv.QueryRow(t.Context(), `SELECT count(*) FROM (`+hrvCorrelationQuery()+`) d(day, rmssd, tss) WHERE tss = 500`,
		f.userID, "2024-01-01", "2025-12-31", "UTC").Scan(&days); err != nil {
		t.Fatalf("load before each HRV day: %v after %v", err, time.Since(start))
	}
	if days != activities {
		t.Errorf("load before %d HRV days, want %d", days, activities)
	}
	if err := hrv.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	outings := func(name string) {
		t.Helper()
		start := time.Now()
		var n, legs int
		if err := tx.QueryRow(t.Context(), `WITH `+CountedOutingsSQL(CountingTotals, OutingFilter{})+`
			SELECT (SELECT count(*) FROM outings), (SELECT count(*) FROM units WHERE id <> outing_id)`, f.userID).Scan(&n, &legs); err != nil {
			t.Fatalf("%s: %v after %v", name, err, time.Since(start))
		}
		if n != activities || legs != activities {
			t.Errorf("%s: %d outings with %d legs, want %d with one each", name, n, legs, activities)
		}
	}

	// The row policies of a request compare the account as well.
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.current_user_id', $1, true)`, f.userID); err != nil {
		t.Fatal(err)
	}
	role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
	if _, err := tx.Exec(t.Context(), `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	check("counted, whole pool, in a request", countedActivitiesOfUserSQL(CountingLoad, "$1"))

	if _, err := tx.Exec(t.Context(), `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	// One leg each, the slowest case for the query of the statistics.
	if _, err := tx.Exec(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, parent_id)
		SELECT user_id, 'running', started_at, id FROM activities WHERE user_id = $1`, f.userID); err != nil {
		t.Fatal(err)
	}
	outings("outings")
	var some OutingFilter
	ids := []string{}
	if err := tx.QueryRow(t.Context(), `SELECT array_agg(id::text) FROM (
		SELECT id FROM activities WHERE user_id = $1 AND parent_id IS NULL ORDER BY id LIMIT 100) a`, f.userID).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	some.Only(ids)
	var n, legs int
	if err := tx.QueryRow(t.Context(), `WITH `+CountedOutingsSQL(CountingTotals, some)+`
		SELECT (SELECT count(*) FROM outings), (SELECT count(*) FROM units WHERE id <> outing_id)`, some.QueryArgs(f.userID)...).Scan(&n, &legs); err != nil {
		t.Fatalf("some outings: %v", err)
	}
	if n != len(ids) || legs != len(ids) {
		t.Errorf("%d outings with %d legs, want %d with one each", n, legs, len(ids))
	}
	var device string
	if err := tx.QueryRow(t.Context(), `INSERT INTO devices (user_id, type, manufacturer) VALUES ($1, 'recorder', 'Example') RETURNING id::text`, f.userID).Scan(&device); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET recording_device_id = $2 WHERE user_id = $1`, f.userID, device); err != nil {
		t.Fatal(err)
	}
	if d, err := scanHWDevice(tx.QueryRow(t.Context(), hwDevicesSQL("d.id = $1"), device)); err != nil || d == nil || d.ActivityCount != activities {
		t.Fatalf("activities of the device: %+v, %v; want %d", d, err, activities)
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	outings("outings in a request")

	if _, err := tx.Exec(t.Context(), `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	// The tag is at every leg, and a name without a tag entry at every activity.
	var tag string
	if err := tx.QueryRow(t.Context(), `INSERT INTO tags (user_id, name, color) VALUES ($1, 'everywhere', '#333333') RETURNING id::text`, f.userID).Scan(&tag); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		SELECT id, $2, 'manual' FROM activities WHERE user_id = $1 AND parent_id IS NOT NULL`, f.userID, tag); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET tags = '{loose}' WHERE user_id = $1`, f.userID); err != nil {
		t.Fatal(err)
	}
	addPlacesAndWorkout(t, tx, f.userID)
	// TestContributionQueriesWithMergesAndGroups has the restricted roles.
	checkContributionQueries(t, tx, f.userID, tag, activities, time.Second)
}

// Many conditions must stay fast without statistics as well. The planner expects
// few recordings then, and a condition that it turns into a join compares each
// recording with each other.
func TestOutingFiltersWithoutStatistics(t *testing.T) {
	const activities = 3000
	f := newVisibilityFixture(t)
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	analyzeOtherAccount(t, tx)
	var tag string
	if err := tx.QueryRow(t.Context(), `INSERT INTO tags (user_id, name, color) VALUES ($1, 'everywhere', '#333333') RETURNING id::text`, f.userID).Scan(&tag); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`SET LOCAL session_replication_role = replica`, // the triggers take long for so many rows
		`INSERT INTO activities (user_id, sport_type, started_at)
			SELECT user_id, 'cycling', '2020-01-01Z'::timestamptz + n * interval '1 day' FROM tags, generate_series(1, ` + strconv.Itoa(activities) + `) n WHERE id = $1`,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
			SELECT a.id, tags.id, 'manual' FROM activities a JOIN tags USING (user_id) WHERE tags.id = $1`,
		`SET LOCAL session_replication_role = origin`,
		`SET LOCAL statement_timeout = '10s'`,
	} {
		var args []any
		if strings.Contains(sql, "$1") {
			args = append(args, tag)
		}
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	var filter OutingFilter
	for range 5 {
		filter.Any("a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = " + filter.Arg(tag) + ")")
	}
	check := func(name, sql string, args ...any) {
		t.Helper()
		checkFastQuery(t, name, activities, 500*time.Millisecond, func() (n int, err error) {
			err = tx.QueryRow(t.Context(), sql, args...).Scan(&n)
			return n, err
		})
	}
	check("statistics", `WITH `+CountedOutingsSQL(CountingTotals, filter)+` SELECT count(*) FROM outings`, filter.QueryArgs(f.userID)...)
	check("search", `SELECT count(*) FROM activities a WHERE a.user_id = $1 AND `+
		OutingsWithSQL("$1", "a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = $2)"), f.userID, tag)

	id := []uuid.UUID{uuid.MustParse(tag)}
	for name, filters := range map[string]model.ActivityFilters{
		"list": {},
		"list by sport, property, gear and tags": {
			SportTypes: []string{"cycling"}, IsIndoor: new(false), ExcludeGear: []uuid.UUID{uuid.New()},
			IncludeTags: id, ExcludeTags: []uuid.UUID{uuid.New()},
		},
		"list without commutes": {IsCommute: new(false)},
	} {
		listed := activityListFilter(filters)
		check(name, "SELECT count(*) FROM activities a WHERE "+listed.ListedSQL(), listed.QueryArgs(f.userID)...)
	}
}

func TestCountingOwnAndInheritedGroupChoices(t *testing.T) {
	f := newVisibilityFixture(t)
	first, second, leg := f.activity(t, 1200), f.activity(t, 1100), f.activity(t, 500)
	f.exec(t, `UPDATE activities SET sport_type='multisport', num_sessions=2 WHERE id=$1`, second)
	f.exec(t, `UPDATE activities SET parent_id=$1 WHERE id=$2`, second, leg)
	f.group(t, first, second)
	f.exec(t, `UPDATE activities SET exclude_from_places=true, exclude_from_load=id=$1,
		exclude_from_records=id=$2 WHERE id IN ($1,$2)`, first, second)
	a, err := f.db.GetActivity(t.Context(), leg)
	if err != nil {
		t.Fatal(err)
	}
	inherited := a.CountingInherited
	if len(inherited["places"]) != 2 || inherited["places"][0] != second || inherited["places"][1] != first ||
		len(inherited["load"]) != 1 || inherited["load"][0] != first ||
		len(inherited["records"]) != 1 || inherited["records"][0] != second || !a.Counting["places"] {
		t.Fatalf("inherited = %v, own = %v", inherited, a.Counting)
	}
}

func TestCountingRecordSwitchPreservesCategories(t *testing.T) {
	f := newVisibilityFixture(t)
	ctx := t.Context()
	old, recent := f.activity(t, 1000), f.activity(t, 1200)
	f.exec(t, `UPDATE activities SET started_at = started_at - interval '1 day' WHERE id=$1`, old)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	checkWake := func() {
		t.Helper()
		tag, err := f.db.Pool.Exec(ctx, `DELETE FROM background_jobs
			WHERE user_id = $1 AND job_type = $2 AND status = 'running'`, f.userID, JobTypeCountingRefresh)
		must(err)
		if tag.RowsAffected() != 1 {
			t.Fatal("no refresh job scheduled after changing the records switch")
		}
	}
	must(f.db.UpsertBestEffortExclusion(ctx, f.userID, recent, "dist_5km"))
	must(f.db.UpsertBestEffortExclusion(ctx, f.userID, old, AllEffortCategories))
	must(f.db.UpsertBestEffortExclusion(ctx, f.userID, recent, AllEffortCategories))
	checkWake()
	all, err := f.db.GetBestEffortExclusions(ctx, f.userID)
	must(err)
	if len(all) != 3 || all[0].ActivityID != recent || all[1].ActivityID != recent || all[2].ActivityID != old {
		t.Fatalf("exclusions by activity date: %v", all)
	}
	must(f.db.DeleteBestEffortExclusion(ctx, f.userID, recent, AllEffortCategories))
	checkWake()
	all, err = f.db.GetBestEffortExclusions(ctx, f.userID)
	must(err)
	if len(all) != 2 || all[0].Category != "dist_5km" || all[1].Category != AllEffortCategories ||
		all[0].CreatedAt == nil || all[1].CreatedAt != nil {
		t.Fatalf("remaining categories: %v", all)
	}
}
