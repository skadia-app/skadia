package database

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The view has to call the same outings counted as the statistics do, also for
// groups and merges the application no longer creates.
func TestContributionsMatchCountedOutings(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	outings, groups := testdb.SeedOutings(t, db.Pool), testdb.SeedRecordingGroups(t, db.Pool)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	// The triggers would tidy up the old groups below.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`SET LOCAL session_replication_role = replica`)
	compare := func(name, user string, want int) {
		t.Helper()
		for _, area := range []CountingArea{CountingTotals, CountingPlaces} {
			read := func(sql string) []string {
				t.Helper()
				rows, err := tx.Query(t.Context(), sql, user)
				if err != nil {
					t.Fatal(err)
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return ids
			}
			counted := read(`WITH ` + CountedOutingsSQL(area, OutingFilter{}) + ` SELECT id::text FROM outings ORDER BY 1`)
			got := read(`WITH ` + contributionsSQL(area, "$1") + ` SELECT DISTINCT outing_id::text FROM contributions ORDER BY 1`)
			if !slices.Equal(got, counted) || len(got) != want {
				t.Errorf("%s, %s: %d outings %v, want %d as in the statistics: %v", name, countingAreaColumns[area], len(got), got, want, counted)
			}
		}
	}
	compare("outings", outings.UserID, 7)
	compare("outings of the other account", outings.OtherID, 2)
	compare("groups", groups.UserID, 6)
	compare("groups of the other account", groups.OtherID, 1)

	// Each case adds an outing to the account, or not.
	total := 6
	for i, tt := range []struct {
		name    string
		counts  int
		prepare func(insert func(parent any) string, group func(primary string, others ...string), merge func(merged, source string))
	}{
		{"result of the primary left the group", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			primary, second, merged := insert(nil), insert(nil), insert(nil)
			group(primary, second)
			merge(merged, primary)
		}},
		{"all legs excluded, second device counts", 0, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, second := insert(nil), insert(nil)
			// Replication mode also disables the trigger that expands the legacy statistics flag.
			for range 2 {
				exec(`UPDATE activities SET exclude_from_totals = true, exclude_from_places = true WHERE id = $1`, insert(whole))
			}
			group(whole, second)
		}},
		{"leg is the primary", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, second := insert(nil), insert(nil)
			leg := insert(whole)
			insert(whole)
			group(leg, second)
		}},
		{"leg is a secondary", 2, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, primary := insert(nil), insert(nil)
			leg := insert(whole)
			insert(whole)
			group(primary, leg)
		}},
		{"all legs are secondaries", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, primary := insert(nil), insert(nil)
			group(primary, insert(whole), insert(whole))
		}},
		{"sources hidden under a result through parent_id", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			merged := insert(nil)
			merge(merged, insert(merged))
			merge(merged, insert(merged))
		}},
		{"multisport activity with legs is a source", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, merged := insert(nil), insert(nil)
			insert(whole)
			merge(merged, whole)
		}},
		{"two sources and their result in a group", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			first, second, merged := insert(nil), insert(nil), insert(nil)
			merge(merged, first)
			merge(merged, second)
			group(first, second, merged)
		}},
	} {
		start := time.Date(2026, 7, i+1, 8, 0, 0, 0, time.UTC)
		tt.prepare(func(parent any) string {
			var id string
			if err := tx.QueryRow(t.Context(), `INSERT INTO activities (user_id, parent_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3) RETURNING id::text`,
				groups.UserID, parent, start).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}, func(primary string, others ...string) {
			exec(`WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id)
				INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`,
				groups.UserID, primary, append(others, primary))
			exec(`UPDATE activities SET is_group_secondary = true WHERE id = ANY($1::uuid[])`, others)
		}, func(merged, source string) {
			exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, groups.UserID)
		})
		total += tt.counts
		compare(tt.name, groups.UserID, total)
	}
}

// tagCounts returns the count of each tag of the account by name. It checks that
// the list of each tag has as many activities, and that each names all of its
// recordings with the tag, at least one.
func tagCounts(t *testing.T, db *DB, userID string) map[string]int {
	t.Helper()
	tags, err := db.ListTags(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, tag := range tags {
		counts[tag.Name] = tag.ActivityCount
		if tag.ID == "" {
			continue
		}
		activities, err := db.GetTagActivities(t.Context(), tag.ID, userID)
		if err != nil {
			t.Fatal(err)
		}
		if len(activities) != tag.ActivityCount {
			t.Errorf("tag %s: %d activities in the list, count %d", tag.Name, len(activities), tag.ActivityCount)
		}
		for _, activity := range activities {
			var tagged []string
			if err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(array_agg(activity_id::text ORDER BY activity_id::text), '{}')
				FROM activity_tags JOIN skadia_activity_contributions USING (activity_id) WHERE tag_id = $1 AND outing_id = $2`,
				tag.ID, activity.ID).Scan(&tagged); err != nil {
				t.Fatal(err)
			}
			if named := slices.Sorted(slices.Values(activity.TaggedActivityIDs)); len(tagged) == 0 || !slices.Equal(named, tagged) {
				t.Errorf("tag %s, activity %s: names the recordings %v, but %v have the tag", tag.Name, activity.ID, named, tagged)
			}
		}
	}
	return counts
}

// A tag counts an activity once, whichever of its recordings has it, and only if
// the activity counts. The recordings are those of testdb.SeedRecordingGroups.
func TestTagsCountOutings(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Names without a tag entry: at the second device, and at an excluded one.
	exec(`UPDATE activities SET tags = '{loose}' WHERE id IN ($1, $2, $3)`, id["pair"], id["pair second"], id["triathlon run"])
	exec(`UPDATE activities SET tags = '{unseen}' WHERE id = $1`, id["excluded"])
	check := func(step string, want map[string]int) {
		t.Helper()
		if got := tagCounts(t, db, seed.UserID); !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", step, got, want)
		}
		if got, want := tagCounts(t, db, seed.OtherID), map[string]int{"both": 1}; !maps.Equal(got, want) {
			t.Errorf("%s, other account: %v, want %v", step, got, want)
		}
	}
	want := map[string]int{"both": 2, "second": 2, "brick": 1, "lone": 1, "dropped": 0, "loose": 2, "unseen": 0}
	check("seeded", want)

	tags, err := db.ListTags(ctx, seed.UserID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tag := range tags {
		names = append(names, tag.Name)
	}
	if want := []string{"both", "second", "brick", "lone", "dropped", "loose", "unseen"}; !slices.Equal(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}

	rows := func(tag, user string) string {
		t.Helper()
		activities, err := db.GetTagActivities(ctx, seed.Tags[tag], user)
		if err != nil {
			t.Fatal(err)
		}
		if activities == nil {
			t.Errorf("tag %s: nil list", tag)
		}
		names := map[string]string{}
		for name, id := range id {
			names[id] = name
		}
		var out []string
		for _, activity := range activities {
			var tagged []string
			for _, id := range activity.TaggedActivityIDs {
				tagged = append(tagged, names[id])
			}
			out = append(out, fmt.Sprintf("%s %s %.0f: %s", names[activity.ID], activity.SportType, *activity.DistanceM, strings.Join(tagged, ", ")))
		}
		return strings.Join(out, "; ")
	}
	for tag, want := range map[string]string{
		"both":    "repeat cycling 30000: repeat; pair cycling 30000: pair, pair second",
		"second":  "triathlon multisport 51500: triathlon second; pair cycling 30000: pair second",
		"brick":   "triathlon multisport 51500: triathlon run",
		"lone":    "lone hiking 12000: lone second",
		"dropped": "",
	} {
		if got := rows(tag, seed.UserID); got != want {
			t.Errorf("activities with %s = %q, want %q", tag, got, want)
		}
	}
	if got := rows("both", seed.OtherID); got != "" {
		t.Errorf("another account sees %q", got)
	}

	if err := db.SetRecordingGroupPrimary(ctx, seed.UserID, seed.Groups["pair"], id["pair second"]); err != nil {
		t.Fatal(err)
	}
	check("other primary", want)
	if err := db.DissolveRecordingGroup(ctx, seed.UserID, seed.Groups["pair"]); err != nil {
		t.Fatal(err)
	}
	want["both"], want["loose"] = 3, 3
	check("group dissolved", want)
	exec(`UPDATE activities SET exclude_from_stats = false WHERE id = $1`, id["excluded"])
	want["second"], want["unseen"] = 3, 1
	check("excluded activity counts again", want)
	exec(`UPDATE activities SET exclude_from_stats = true WHERE id IN ($1, $2)`, id["triathlon"], id["lone"])
	want["second"], want["brick"], want["lone"], want["loose"] = 2, 0, 0, 2
	check("more excluded", want)
}

func TestTagsCountMultisportOnce(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	// The run leg has the tag already. Now the whole and the bike leg have it too.
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		SELECT unnest($1::uuid[]), $2, 'manual'`, []string{seed.Activities["triathlon"], seed.Activities["triathlon bike"]}, seed.Brick); err != nil {
		t.Fatal(err)
	}
	if got, want := tagCounts(t, db, seed.UserID), map[string]int{"is_commute": 1, "race": 1, "brick": 1}; !maps.Equal(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}
}

// The list ends after 50 activities, the count does not.
func TestTagActivitiesAreLimited(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	if _, err := db.Pool.Exec(t.Context(), `WITH added AS (
			INSERT INTO activities (user_id, sport_type, started_at) SELECT $1, 'running', '2026-08-01Z' FROM generate_series(1, 50) RETURNING id
		) INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT id, $2, 'manual' FROM added`, seed.UserID, seed.Tags["brick"]); err != nil {
		t.Fatal(err)
	}
	activities, err := db.GetTagActivities(t.Context(), seed.Tags["brick"], seed.UserID)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := db.GetTagByID(t.Context(), seed.Tags["brick"], seed.UserID)
	if err != nil {
		t.Fatal(err)
	}
	counted, err := db.WithActivityCounts(t.Context(), seed.UserID, []model.Tag{*tag})
	if err != nil {
		t.Fatal(err)
	}
	if len(activities) != 50 || counted[0].ActivityCount != 51 {
		t.Errorf("%d activities of %d, want 50 of 51", len(activities), counted[0].ActivityCount)
	}
	// All began at the same time, so the id decides.
	if !slices.IsSortedFunc(activities, func(a, b model.TagActivity) int { return strings.Compare(b.ID, a.ID) }) {
		t.Error("activities of the same time are not in the order of their ids")
	}
}

// addPlacesAndWorkout gives every activity of the user the same summit, a food stop
// and the same workout.
func addPlacesAndWorkout(t *testing.T, q Querier, userID string) {
	t.Helper()
	for _, sql := range []string{
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) SELECT id, 'summit', 'Peak', 'N', 9000000009, 2100 FROM activities WHERE user_id = $1`,
		`INSERT INTO activity_stops (activity_id, poi_name, poi_type, duration_s, location, started_at, ended_at)
			SELECT id, 'Hut', 'alpine_hut', 1800, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326), started_at, started_at FROM activities WHERE user_id = $1`,
		`WITH workout AS (INSERT INTO workouts (user_id, name, source_hash) VALUES ($1, 'Intervals', 'synthetic') RETURNING id)
			UPDATE activities SET workout_id = workout.id FROM workout WHERE user_id = $1`,
	} {
		if _, err := q.Exec(t.Context(), sql, userID); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

// checkContributionQueries runs each query that reads the contributions of an
// account. All of its outings must have the tag and the name loose, and the
// fastest of three runs has to stay below the limit.
func checkContributionQueries(t *testing.T, q Querier, userID, tag string, outings int, limit time.Duration, skip ...string) {
	t.Helper()
	for _, query := range []struct {
		name string
		want int
		run  func() (int, error)
	}{
		{"contributions, totals", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `WITH `+contributionsSQL(CountingTotals, "$1")+` SELECT count(DISTINCT outing_id) FROM contributions`, userID).Scan(&n)
			return n, err
		}},
		{"contributions, places", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `WITH `+contributionsSQL(CountingPlaces, "$1")+` SELECT count(DISTINCT outing_id) FROM contributions`, userID).Scan(&n)
			return n, err
		}},
		{"all tags and names", 2 * outings, func() (int, error) {
			byID, byName, err := tagActivityCounts(t.Context(), q, userID, nil, []string{"loose", "missing"})
			return byID[tag] + byName["loose"], err
		}},
		{"one tag", outings, func() (int, error) {
			byID, _, err := tagActivityCounts(t.Context(), q, userID, []string{tag}, nil)
			return byID[tag], err
		}},
		{"found tags", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `WITH matches AS MATERIALIZED (SELECT id FROM tags WHERE user_id = $1 AND name ILIKE 'every%'),
				counts AS MATERIALIZED (`+TagActivityCountsSQL("$1", "SELECT id FROM matches")+`)
				SELECT activity_count FROM matches JOIN counts ON tag_id = id`, userID).Scan(&n)
			return n, err
		}},
		{"outings by two filters", outings, func() (n int, err error) {
			var filter OutingFilter
			filter.Any("a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = " + filter.Arg(tag) + ")")
			filter.None("a.is_commute")
			err = q.QueryRow(t.Context(), `WITH `+CountedOutingsSQL(CountingTotals, filter)+` SELECT count(*) FROM outings`, filter.QueryArgs(userID)...).Scan(&n)
			return n, err
		}},
		{"activities found by a tag", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `SELECT count(*) FROM activities a WHERE a.user_id = $1 AND `+
				OutingsWithSQL("$1", "a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = $2)"), userID, tag).Scan(&n)
			return n, err
		}},
		{"list by sport and tags", outings, func() (n int, err error) {
			filter := activityListFilter(model.ActivityFilters{
				SportTypes: []string{"cycling", "running"}, IsIndoor: new(false), IncludeTags: []uuid.UUID{uuid.MustParse(tag)}, ExcludeTags: []uuid.UUID{uuid.New()},
			})
			err = q.QueryRow(t.Context(), "SELECT count(*) FROM activities a WHERE "+filter.ListedSQL(), filter.QueryArgs(userID)...).Scan(&n)
			return n, err
		}},
		{"tags of the other recordings", 1, func() (int, error) {
			var id string
			if err := q.QueryRow(t.Context(), `SELECT id::text FROM activities WHERE user_id = $1 AND parent_id IS NULL ORDER BY is_group_secondary DESC, id LIMIT 1`, userID).Scan(&id); err != nil {
				return 0, err
			}
			tags, err := groupTags(t.Context(), q, userID, id)
			return len(tags), err
		}},
		{"places", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `WITH `+PlaceVisitsSQL("$1", summitTagSQL)+` SELECT count(DISTINCT outing_id) FROM place_visits`, userID).Scan(&n)
			return n, err
		}},
		{"summits", outings, func() (int, error) {
			summits, err := summitCollection(t.Context(), q, osmBoundaryColumns{}, userID, SummitCollectionFilter{MinElevM: new(1000.0)})
			if err != nil || len(summits) != 1 {
				return len(summits), err
			}
			return summits[0].VisitCount, nil
		}},
		{"food stops", outings, func() (n int, err error) {
			err = q.QueryRow(t.Context(), `WITH `+FoodVisitsSQL("$1")+` SELECT count(DISTINCT outing_id) FROM food_visits`, userID).Scan(&n)
			return n, err
		}},
		{"workouts", outings, func() (int, error) {
			workouts, err := listWorkouts(t.Context(), q, userID, 10, 0)
			if err != nil || len(workouts) != 1 {
				return len(workouts), err
			}
			return *workouts[0].ActivityCount, nil
		}},
		{"activities of a workout", outings, func() (int, error) {
			workouts, err := listWorkouts(t.Context(), q, userID, 10, 0)
			if err != nil || len(workouts) != 1 {
				return len(workouts), err
			}
			_, _, activities, err := getWorkout(t.Context(), q, workouts[0].ID, userID)
			return len(activities), err
		}},
		{"activities of a tag", min(outings, 50), func() (int, error) {
			activities, err := tagActivities(t.Context(), q, tag, userID)
			return len(activities), err
		}},
	} {
		if slices.Contains(skip, query.name) {
			continue
		}
		checkFastQuery(t, query.name, query.want, limit, query.run)
	}
}

// checkFastQuery compares the number a query returns. The fastest of three runs
// has to stay below the limit.
func checkFastQuery(t *testing.T, name string, want int, limit time.Duration, run func() (int, error)) {
	t.Helper()
	fastest := time.Duration(0)
	for range 3 {
		start := time.Now()
		n, err := run()
		took := time.Since(start)
		if err != nil {
			t.Fatalf("%s: %v after %v", name, err, took)
		}
		if n != want {
			t.Fatalf("%s: %d, want %d", name, n, want)
		}
		if fastest == 0 || took < fastest {
			fastest = took
		}
		if took < limit {
			return
		}
	}
	t.Errorf("%s took %v, want less than %v", name, fastest, limit)
}

// Merges and groups make the plans harder than single activities. The planner
// knows nothing about them until the next automatic ANALYZE, which starts at
// some 50 new rows. The queries must stay fast on both sides of that.
func TestContributionQueriesWithMergesAndGroups(t *testing.T) {
	for _, tt := range []struct {
		name          string
		merges        int
		analyzeGroups bool
	}{
		{"many, with statistics", 500, true},
		{"few, without statistics", 48, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const single = 1000
			f := newVisibilityFixture(t)
			tx, err := f.db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context()) //nolint:errcheck
			var tag string
			if err := tx.QueryRow(t.Context(), `INSERT INTO tags (user_id, name, color) VALUES ($1, 'everywhere', '#333333') RETURNING id::text`, f.userID).Scan(&tag); err != nil {
				t.Fatal(err)
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
					t.Fatalf("%v\n%s", err, sql)
				}
			}
			exec(`SET LOCAL statement_timeout = '10s'`)
			// Only the triggers know how to keep the derived columns, so those are
			// set here, which is much faster for so many rows.
			exec(`SET LOCAL session_replication_role = replica`)
			exec(`CREATE TEMP TABLE recorded ON COMMIT DROP AS
				SELECT gen_random_uuid() AS id, kind, n, gen_random_uuid() AS grp FROM (
					SELECT 'single' AS kind, n FROM generate_series(1, $1::int) n
					UNION ALL SELECT kind, n FROM unnest('{source,result,primary,secondary}'::text[]) kind, generate_series(1, $2::int) n) r`, single, tt.merges)
			exec(`INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary, tags)
				SELECT id, $1, 'cycling', '2020-01-01Z'::timestamptz + n * interval '1 day', kind = 'secondary', '{loose}' FROM recorded`, f.userID)
			exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
				SELECT r.id, s.id, 'gps', $1 FROM recorded s JOIN recorded r USING (n) WHERE s.kind = 'source' AND r.kind = 'result'`, f.userID)
			exec(`INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice) SELECT grp, $1, id, 'user' FROM recorded WHERE kind = 'primary'`, f.userID)
			exec(`INSERT INTO recording_group_members (group_id, activity_id)
				SELECT p.grp, m.id FROM recorded p JOIN recorded m USING (n) WHERE p.kind = 'primary' AND m.kind IN ('primary', 'secondary')`)
			exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT id, $1, 'manual' FROM recorded`, tag)
			exec(`WITH tag AS (INSERT INTO tags (user_id, name, color) VALUES ($1, 'primary only', '#333333') RETURNING id)
				INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT recorded.id, tag.id, 'manual' FROM recorded, tag WHERE kind = 'primary'`, f.userID)
			addPlacesAndWorkout(t, tx, f.userID)
			exec(`SET LOCAL session_replication_role = origin`)
			exec(`ANALYZE activities, activity_tags`)
			if tt.analyzeGroups {
				exec(`ANALYZE activity_fusion_memberships, recording_groups, recording_group_members`)
			}
			exec(`SELECT set_config('app.current_user_id', $1, true)`, f.userID)
			for _, base := range []string{"", dbrole.Readonly, dbrole.Request} {
				t.Run(cmp.Or(base, "service"), func(t *testing.T) {
					var skip []string
					if base == dbrole.Readonly {
						// It has no right to the settings that the titles depend on.
						skip = []string{"activities of a tag", "activities of a workout"}
					}
					if base == dbrole.Request {
						skip = []string{"summits"} // no right to the map data
					}
					if base != "" {
						role := dbrole.ForDatabase(base, tx.Conn().Config().Database)
						exec(`SET LOCAL ROLE ` + pgx.Identifier{role}.Sanitize())
						defer exec(`RESET ROLE`)
					}
					checkContributionQueries(t, tx, f.userID, tag, single+2*tt.merges, time.Second, skip...)
				})
			}
		})
	}
}

// The statistics find an outing by what any of its recordings has, also another
// device of a recording group, but its values stay those of the primary. The
// recordings are those of testdb.SeedRecordingGroups.
func TestOutingFiltersReadAllRecordings(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	for _, change := range []struct {
		set  string
		name string
	}{
		{"elapsed_time_s = 7200, moving_time_s = 6600, title = 'Morning'", "pair"},
		{"elapsed_time_s = 7300, moving_time_s = 6700, title = 'Evening', is_commute = true, visited_country_codes = '{CH}'", "pair second"},
		{"title = 'Evening', visited_country_codes = '{CH}'", "excluded second"},
		{"title = 'Evening'", "fused source 1"},
	} {
		if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET `+change.set+` WHERE id = $1`, id[change.name]); err != nil {
			t.Fatal(err)
		}
	}
	tagged := func(f *OutingFilter, tag string) string {
		return "a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = " + f.Arg(seed.Tags[tag]) + ")"
	}
	yes, no := true, false
	for _, tt := range []struct {
		name   string
		filter func(*OutingFilter)
		want   []string
	}{
		{"with a tag", func(f *OutingFilter) { f.Any(tagged(f, "second")) }, []string{"pair", "triathlon"}},
		{"without a tag", func(f *OutingFilter) { f.None(tagged(f, "second")) }, []string{"fused", "lone", "repeat", "source"}},
		{"tag of a leg", func(f *OutingFilter) { f.Any(tagged(f, "brick")) }, []string{"triathlon"}},
		{"tag of a device left out", func(f *OutingFilter) { f.Any(tagged(f, "lone")) }, []string{"lone"}},
		{"tag of a merged source", func(f *OutingFilter) { f.Any(tagged(f, "dropped")) }, nil},
		{"not the tag of a merged source", func(f *OutingFilter) { f.None(tagged(f, "dropped")) }, []string{"fused", "lone", "pair", "repeat", "source", "triathlon"}},
		{"two tags at different recordings", func(f *OutingFilter) { f.Any(tagged(f, "second")); f.Any(tagged(f, "brick")) }, []string{"triathlon"}},
		{"one tag without another", func(f *OutingFilter) { f.Any(tagged(f, "both")); f.None(tagged(f, "second")) }, []string{"repeat"}},
		{"tag and a sport", func(f *OutingFilter) {
			f.Units("a.sport_type = " + f.Arg("cycling"))
			f.Any(tagged(f, "second"))
		}, []string{"pair", "triathlon"}},
		{"tag and the title of the activity", func(f *OutingFilter) {
			f.Any(tagged(f, "second"))
			f.Whole("a.title = " + f.Arg("Morning"))
		}, []string{"pair"}},
		{"title", func(f *OutingFilter) { f.Any("a.title = " + f.Arg("Evening")) }, []string{"pair"}},
		{"country", func(f *OutingFilter) { f.Countries([]string{"CH"}) }, []string{"pair"}},
		{"commute", func(f *OutingFilter) { f.Commute(&yes) }, []string{"pair"}},
		{"no commute", func(f *OutingFilter) { f.Commute(&no) }, []string{"fused", "lone", "repeat", "source", "triathlon"}},
	} {
		var filter OutingFilter
		tt.filter(&filter)
		rows, err := db.Pool.Query(t.Context(), `WITH `+CountedOutingsSQL(CountingTotals, filter)+` SELECT id::text FROM outings`, filter.QueryArgs(seed.UserID)...)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := namesOf(id, found); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}

	var pair OutingFilter
	pair.Any(tagged(&pair, "second"))
	pair.Units("a.sport_type = " + pair.Arg("cycling"))
	pair.Whole("a.title = " + pair.Arg("Morning"))
	stats, err := db.GetLifetimeStats(t.Context(), seed.UserID, pair)
	if err != nil {
		t.Fatal(err)
	}
	if stats.TotalActivities != 1 || stats.TotalDistanceM != 30000 || stats.TotalElapsedTimeS != 7200 || stats.TotalMovingTimeS != 6600 {
		t.Errorf("values of the activity found by its second device = %+v, want those of the primary", stats)
	}
}

// namesOf returns the sorted names of the activities with the ids.
func namesOf(activities map[string]string, ids []string) []string {
	var names []string
	for name, id := range activities {
		if slices.Contains(ids, id) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// Each recording shows the tags the others have, once, and a leg only its own.
func TestGroupTags(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	assign := func(tag string, activities ...string) {
		t.Helper()
		for _, activity := range activities {
			exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, id[activity], seed.Tags[tag])
		}
	}
	check := func(user string, want map[string]string) {
		t.Helper()
		for activity, want := range want {
			tags, err := db.GroupTags(t.Context(), user, id[activity])
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tag := range tags {
				if tag.TagID != seed.Tags[tag.Name] {
					t.Errorf("%s: tag %s has the id of another", activity, tag.Name)
				}
				got = append(got, fmt.Sprintf("%s (%s %s)", tag.Name, tag.Source, strings.Join(namesOf(id, []string{tag.ActivityID}), "")))
			}
			if got := strings.Join(got, ", "); got != want {
				t.Errorf("%s: %q, want %q", activity, got, want)
			}
		}
	}
	check(seed.UserID, map[string]string{
		"pair":             "second (recording pair second)",
		"pair second":      "",
		"repeat":           "",
		"fused":            "", // the tag of a merged source is gone
		"fused source 1":   "",
		"fused source 2":   "",
		"excluded":         "second (recording excluded second)",
		"triathlon":        "brick (part triathlon run), second (recording triathlon second)",
		"triathlon run":    "",
		"triathlon bike":   "",
		"triathlon second": "brick (recording triathlon run)",
		"lone":             "lone (recording lone second)",
		"source":           "",
		"source result":    "",
	})
	check(seed.OtherID, map[string]string{"pair": "", "triathlon": "", "other ride": ""})

	// Several recordings have the tag: an own leg goes first, then the primary.
	assign("lone", "triathlon second", "triathlon run")
	assign("dropped", "triathlon", "triathlon bike", "source")
	check(seed.UserID, map[string]string{
		"triathlon":        "brick (part triathlon run), lone (part triathlon run), second (recording triathlon second)",
		"triathlon second": "brick (recording triathlon run), dropped (recording triathlon)",
		"triathlon swim":   "",
		"source result":    "dropped (recording source)", // visible, as it is in the group
	})
	// A tag assigned to the activity as well is its own.
	assign("second", "pair")
	check(seed.UserID, map[string]string{"pair": "", "pair second": ""})
	exec(`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, id["pair"], seed.Tags["second"])
	check(seed.UserID, map[string]string{"pair": "second (recording pair second)"})

	if err := db.SetRecordingGroupPrimary(t.Context(), seed.UserID, seed.Groups["pair"], id["pair second"]); err != nil {
		t.Fatal(err)
	}
	check(seed.UserID, map[string]string{"pair": "second (recording pair second)", "pair second": ""})
	if err := db.DissolveRecordingGroup(t.Context(), seed.UserID, seed.Groups["pair"]); err != nil {
		t.Fatal(err)
	}
	check(seed.UserID, map[string]string{"pair": "", "pair second": ""})
}
