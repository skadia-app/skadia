package database

import (
	"encoding/binary"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// insertRankedEffort stores an activity with one effort of the category
// "dist_5km" in the sport group "running".
func insertRankedEffort(t *testing.T, db *DB, userID, activityID string, achievedAt time.Time, elapsedS int) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(),
		`WITH activity AS (
		     INSERT INTO activities (id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status)
		     VALUES ($1::uuid, $2, 'running', 'Synthetic run', $3, 'ranked-effort-' || $1::uuid::text, 'private', 'complete')
		     RETURNING id, user_id, started_at
		 )
		 INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, value_numeric, achieved_at)
		 SELECT user_id, id, 'dist_5km', 'running', $4, 5000, started_at FROM activity`,
		activityID, userID, achievedAt, elapsedS,
	); err != nil {
		t.Fatalf("insert ranked effort: %v", err)
	}
}

func TestEqualBestEffortsRankInFixedOrder(t *testing.T) {
	db, userID, _ := bestEffortsCleanupDB(t)
	day := time.Date(2020, 5, 1, 8, 0, 0, 0, time.UTC)
	const low, high = "00000000-0000-4000-8000-000000361001", "ffffffff-ffff-4fff-bfff-fffff0361001"
	first := uuid.NewString()

	// Stored in reverse of the expected order.
	insertRankedEffort(t, db, userID, high, day.AddDate(0, 0, 1), 1200)
	insertRankedEffort(t, db, userID, low, day.AddDate(0, 0, 1), 1200)
	insertRankedEffort(t, db, userID, first, day, 1200)

	records, err := db.GetBestEffortPersonalRecords(t.Context(), userID, "running", 3, nil, nil)
	if err != nil {
		t.Fatalf("GetBestEffortPersonalRecords: %v", err)
	}
	want := []string{first, low, high}
	if len(records) != len(want) {
		t.Fatalf("records = %#v, want %d", records, len(want))
	}
	for i, activityID := range want {
		if records[i].ActivityID != activityID || records[i].Rank != i+1 {
			t.Errorf("record %d = %s rank %d, want %s", i+1, records[i].ActivityID, records[i].Rank, activityID)
		}
		ranked, err := db.GetBestEffortsForActivity(t.Context(), activityID, userID)
		if err != nil {
			t.Fatalf("GetBestEffortsForActivity: %v", err)
		}
		if len(ranked) != 1 || ranked[0].Rank != i+1 {
			t.Errorf("activity %s = %#v, want rank %d", activityID, ranked, i+1)
		}
	}
}

func TestSuspiciousEffortsRankBehindAllOthers(t *testing.T) {
	db, userID, _ := bestEffortsCleanupDB(t)
	day := time.Date(2020, 5, 1, 8, 0, 0, 0, time.UTC)
	suspicious, alsoSuspicious, best, second := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertRankedEffort(t, db, userID, suspicious, day, 200)
	insertRankedEffort(t, db, userID, alsoSuspicious, day, 198)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE best_efforts SET suspicious = true WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	detail := func(activityID string) ActivityBestEffortDetail {
		t.Helper()
		got, err := db.GetOwnedActivityBestEffortDetail(t.Context(), userID, activityID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// A suspicious effort stays visible, but is no record to come close to.
	if got := detail(suspicious); len(got.Ranked) != 1 || got.Ranked[0].Rank != 2 || !got.Ranked[0].Suspicious || len(got.NearMisses) != 0 {
		t.Errorf("only suspicious efforts: %+v, want rank 2 and no near miss", got)
	}

	insertRankedEffort(t, db, userID, best, day, 1200)
	insertRankedEffort(t, db, userID, second, day, 1210)
	want := []string{best, second, alsoSuspicious, suspicious}
	records, err := db.GetBestEffortPersonalRecords(t.Context(), userID, "running", 4, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	history, err := db.GetPRHistory(t.Context(), userID, "dist_5km", "running")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 4 || len(history) != 4 {
		t.Fatalf("%d records, %d in the history, want 4", len(records), len(history))
	}
	for i, id := range want {
		if records[i].ActivityID != id {
			t.Errorf("record %d = %s, want %s", i+1, records[i].ActivityID, id)
		}
		if at := slices.IndexFunc(history, func(e PRHistoryEntry) bool { return e.ActivityID == id }); history[at].Rank != i+1 {
			t.Errorf("history rank of record %d = %d", i+1, history[at].Rank)
		} else if history[at].Suspicious != (i >= 2) {
			t.Errorf("record %d in the history: suspicious = %t", i+1, history[at].Suspicious)
		}
	}
	if got := detail(best); got.Ranked[0].Rank != 1 || len(got.NearMisses) != 0 {
		t.Errorf("best effort: %+v, want rank 1", got)
	}
	if got := detail(second); got.Ranked[0].Rank != 2 || len(got.NearMisses) != 1 || got.NearMisses[0].DiffSeconds != 10 {
		t.Errorf("second effort: %+v, want rank 2, 10 s behind the best", got)
	}
}

// The reference queries below state the rules independently of the shared SQL
// in best_efforts.go: they rank the full history of the account and pick the
// rows of the activity from it.
const (
	referenceBestEffortPoolSQL = `
		    SELECT be.*
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $2
		      AND NOT COALESCE(a.exclude_from_records, false)
		      AND NOT COALESCE(a.is_group_secondary, false)
		      AND NOT EXISTS (SELECT 1 FROM public.activity_fusion_memberships m WHERE m.source_id = a.id)
		      AND (a.num_sessions IS NULL OR a.num_sessions <= 1)
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND exc.category = be.category
		      )`

	referenceRankedSQL = `
		WITH pool AS (` + referenceBestEffortPoolSQL + `),
		ranked AS (
		    SELECT *, ROW_NUMBER() OVER (
		        PARTITION BY user_id, sport_group, category
		        ORDER BY suspicious,
		            CASE WHEN elapsed_time_s IS NOT NULL THEN elapsed_time_s END ASC NULLS LAST,
		            CASE WHEN value_numeric  IS NOT NULL THEN value_numeric  END DESC NULLS LAST,
		            achieved_at, activity_id
		    ) AS rank
		    FROM pool
		)
		SELECT id, user_id, activity_id, category, sport_group, elapsed_time_s, value_numeric, achieved_at,
		       stream_start_idx, stream_end_idx, suspicious, rank
		FROM ranked
		WHERE activity_id = $1 AND rank <= 3
		ORDER BY category, rank`

	referenceNearMissSQL = `
		WITH pool AS (` + referenceBestEffortPoolSQL + `),
		current_prs AS (
		    SELECT DISTINCT ON (category, sport_group)
		        category, sport_group, elapsed_time_s AS pr_time_s, value_numeric AS pr_watts, suspicious
		    FROM pool
		    WHERE activity_id <> $1
		    ORDER BY category, sport_group, suspicious, elapsed_time_s ASC NULLS LAST, value_numeric DESC NULLS LAST
		),
		compared AS (
		    SELECT me.category, me.sport_group, pr.pr_time_s, pr.pr_watts,
		        CASE WHEN me.elapsed_time_s > pr.pr_time_s
		              AND (me.elapsed_time_s - pr.pr_time_s) <= LEAST(pr.pr_time_s * 0.02, 30)
		             THEN me.elapsed_time_s - pr.pr_time_s END AS diff_seconds,
		        CASE WHEN me.value_numeric < pr.pr_watts
		              AND (pr.pr_watts - me.value_numeric) <= pr.pr_watts * 0.02
		             THEN pr.pr_watts - me.value_numeric END AS diff_watts
		    FROM pool me
		    JOIN current_prs pr ON pr.category = me.category AND pr.sport_group = me.sport_group
		    WHERE me.activity_id = $1 AND NOT me.suspicious AND NOT pr.suspicious
		)
		SELECT category, sport_group, COALESCE(diff_seconds, 0), COALESCE(diff_watts, 0), pr_time_s, pr_watts
		FROM compared
		WHERE diff_seconds IS NOT NULL OR diff_watts IS NOT NULL
		ORDER BY category, sport_group`

	referencePercentileSQL = `
		WITH pool AS (` + referenceBestEffortPoolSQL + `
		      AND (be.elapsed_time_s IS NOT NULL OR be.value_numeric IS NOT NULL)),
		ranked AS (
		    SELECT category, sport_group, activity_id,
		        COUNT(*) OVER (PARTITION BY category, sport_group) AS cnt,
		        1.0 - PERCENT_RANK() OVER (
		            PARTITION BY category, sport_group
		            ORDER BY suspicious, elapsed_time_s ASC NULLS LAST, value_numeric DESC NULLS LAST
		        ) AS pct_rank
		    FROM pool
		)
		SELECT category, sport_group, pct_rank FROM ranked WHERE activity_id = $1 AND cnt >= 5`
)

func referenceBestEffortDetail(t *testing.T, db *DB, activityID, userID string) ActivityBestEffortDetail {
	t.Helper()
	fail := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatalf("reference best efforts: %v", err)
		}
	}
	var want ActivityBestEffortDetail
	rows, err := db.Pool.Query(t.Context(), referenceRankedSQL, activityID, userID)
	fail(err)
	want.Ranked, err = scanBestEffortRanked(rows)
	fail(err)

	rows, err = db.Pool.Query(t.Context(), referenceNearMissSQL, activityID, userID)
	fail(err)
	want.NearMisses, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (miss NearMiss, err error) {
		err = row.Scan(&miss.Category, &miss.SportGroup, &miss.DiffSeconds, &miss.DiffWatts, &miss.PRTimeS, &miss.PRWatts)
		return miss, err
	})
	fail(err)

	rows, err = db.Pool.Query(t.Context(), referencePercentileSQL, activityID, userID)
	fail(err)
	all := map[string]float64{}
	var category, sportGroup string
	var percentile float64
	_, err = pgx.ForEachRow(rows, []any{&category, &sportGroup, &percentile}, func() error {
		all[EffortPercentileKey(category, sportGroup)] = percentile
		return nil
	})
	fail(err)
	// Only ranked results show a percentile.
	for _, r := range want.Ranked {
		key := EffortPercentileKey(r.Category, r.SportGroup)
		if percentile, ok := all[key]; ok {
			if want.Percentiles == nil {
				want.Percentiles = map[string]float64{}
			}
			want.Percentiles[key] = percentile
		}
	}
	return want
}

// seedRandomBestEffortHistory stores activities of two sport groups whose
// efforts are often equal or close, and gives some of them every property that
// takes an effort out of the ranking. The same seed gives the same history.
func seedRandomBestEffortHistory(t *testing.T, db *DB, userID string, activities int, seed uint64) []string {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 361))
	chance := func(p float64) bool { return rng.Float64() < p }
	start := time.Date(2020, 1, 1, 8, 0, 0, 0, time.UTC)

	var ids []string
	var activityRows, effortRows, exclusionRows, fusionRows [][]any
	for i := range activities {
		var id uuid.UUID
		binary.BigEndian.PutUint64(id[:8], rng.Uint64())
		binary.BigEndian.PutUint64(id[8:], rng.Uint64())
		ids = append(ids, id.String())
		sport := []string{"running", "cycling"}[i%2]
		var sessions *int
		if chance(0.5) {
			sessions = new(1 + rng.IntN(5)/4)
		}
		startedAt := start.AddDate(0, 0, i/3)
		activityRows = append(activityRows, []any{id, userID, sport, "Synthetic", startedAt,
			"random-effort-" + id.String(), "private", "complete", sessions, chance(0.1), chance(0.1)})
		if i > 0 && chance(0.08) {
			fusionRows = append(fusionRows, []any{ids[0], id, "gps", userID})
		}
		if chance(0.05) {
			exclusionRows = append(exclusionRows, []any{userID, id, "__all__"})
		}

		// "mixed" combines missing and present values in every way.
		var mixedTime, mixedValue any
		if chance(0.6) {
			mixedTime = 100 + rng.IntN(5)
		}
		if chance(0.6) {
			mixedValue = 200 + float64(rng.IntN(7))
		}
		for _, effort := range []struct {
			category    string
			time, value any
			share       float64
		}{
			{"dist_5km", 1200 + rng.IntN(60), 5000.0, 0.8},
			{"dist_10km", 2500 + rng.IntN(400), 10000.0, 0.7},
			{"power_5min", 300, 250 + float64(rng.IntN(300))/10, 0.8},
			{"sup_longest_distance", nil, 40000 + float64(rng.IntN(300))*10, 0.8},
			{"mixed", mixedTime, mixedValue, 0.8},
			{"rare", 300 + rng.IntN(5), 1000.0, 0.04},
		} {
			if !chance(effort.share) {
				continue
			}
			effortRows = append(effortRows, []any{userID, id, effort.category, sport, effort.time, effort.value,
				startedAt, 1, 2, chance(0.2)})
			if chance(0.05) {
				exclusionRows = append(exclusionRows, []any{userID, id, effort.category})
			}
		}
	}
	for _, table := range []struct {
		name    string
		columns []string
		rows    [][]any
	}{
		{"activities", []string{"id", "user_id", "sport_type", "title", "started_at", "file_hash", "visibility",
			"enrichment_status", "num_sessions", "exclude_from_stats", "is_group_secondary"}, activityRows},
		{"best_efforts", []string{"user_id", "activity_id", "category", "sport_group", "elapsed_time_s", "value_numeric",
			"achieved_at", "stream_start_idx", "stream_end_idx", "suspicious"}, effortRows},
		{"best_effort_exclusions", []string{"user_id", "activity_id", "category"}, exclusionRows},
		{"activity_fusion_memberships", []string{"merged_id", "source_id", "field_key", "user_id"}, fusionRows},
	} {
		if _, err := db.Pool.CopyFrom(t.Context(), pgx.Identifier{table.name}, table.columns, pgx.CopyFromRows(table.rows)); err != nil {
			t.Fatalf("seed %s: %v", table.name, err)
		}
	}
	return ids
}

func TestActivityBestEffortsMatchRankingOfFullHistory(t *testing.T) {
	db, userID, emptyID := bestEffortsCleanupDB(t)
	_, foreignID, foreignActivityID := bestEffortsCleanupDB(t)
	ids := seedRandomBestEffortHistory(t, db, userID, 150, 1)
	seedRandomBestEffortHistory(t, db, foreignID, 60, 2)

	var ranked, near, nearUnranked, percentiles int
	for _, activityID := range append(ids, emptyID, foreignActivityID) {
		want := referenceBestEffortDetail(t, db, activityID, userID)
		got, err := db.GetOwnedActivityBestEffortDetail(t.Context(), userID, activityID)
		if err != nil {
			t.Fatalf("activity %s: %v", activityID, err)
		}
		// Near misses follow the ranked results in order of category and rank;
		// an activity has one sport group, so this equals the reference order.
		assertSameJSON(t, "ranked efforts of "+activityID, got.Ranked, want.Ranked)
		assertSameJSON(t, "near misses of "+activityID, got.NearMisses, want.NearMisses)
		if len(got.Percentiles)+len(want.Percentiles) > 0 && !maps.Equal(got.Percentiles, want.Percentiles) {
			t.Errorf("percentiles of %s = %v, want %v", activityID, got.Percentiles, want.Percentiles)
		}
		worker, err := db.GetBestEffortsForActivity(t.Context(), activityID, userID)
		if err != nil {
			t.Fatalf("GetBestEffortsForActivity: %v", err)
		}
		assertSameJSON(t, "worker efforts of "+activityID, worker, want.Ranked)

		ranked += len(want.Ranked)
		percentiles += len(want.Percentiles)
		for _, miss := range want.NearMisses {
			near++
			if !slices.ContainsFunc(want.Ranked, func(r BestEffortRanked) bool { return r.Category == miss.Category }) {
				nearUnranked++
			}
		}
	}
	// Two groups with six categories fill 36 ranks, and "rare" has too few
	// efforts for percentiles.
	if ranked < 30 || percentiles == 0 || percentiles == ranked || near == 0 || nearUnranked == 0 {
		t.Errorf("history does not cover the rules: %d ranked, %d percentiles, %d near misses, %d of them unranked",
			ranked, percentiles, near, nearUnranked)
	}
}

func assertSameJSON(t *testing.T, name string, got, want any) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("%s:\n got %s\nwant %s", name, gotJSON, wantJSON)
	}
}

func TestActivityBestEffortsFollowOtherActivities(t *testing.T) {
	db, userID, _ := bestEffortsCleanupDB(t)
	_, foreignID, _ := bestEffortsCleanupDB(t)
	day := time.Date(2020, 5, 1, 8, 0, 0, 0, time.UTC)
	insert := func(owner string, elapsedS int) string {
		id := uuid.NewString()
		insertRankedEffort(t, db, owner, id, day, elapsedS)
		return id
	}
	check := func(step, activityID string, rank int, percentile *float64, missedBy int) {
		t.Helper()
		got, err := db.GetOwnedActivityBestEffortDetail(t.Context(), userID, activityID)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		gotRank, gotMissedBy := 0, 0
		if len(got.Ranked) > 0 {
			gotRank = got.Ranked[0].Rank
		}
		if len(got.NearMisses) > 0 {
			gotMissedBy = got.NearMisses[0].DiffSeconds
		}
		gotPercentile, ok := got.Percentiles[EffortPercentileKey("dist_5km", "running")]
		if gotRank != rank || gotMissedBy != missedBy || ok != (percentile != nil) || ok && gotPercentile != *percentile {
			t.Errorf("%s: rank %d, percentile %v (%t), missed by %d s; want rank %d, percentile %v, missed by %d s",
				step, gotRank, gotPercentile, ok, gotMissedBy, rank, percentile, missedBy)
		}
	}

	target := insert(userID, 1210)
	for range 5 {
		insert(foreignID, 1100)
	}
	check("only effort, faster foreign ones", target, 1, nil, 0)
	best := insert(userID, 1200)
	insert(userID, 1202)
	insert(userID, 1300)
	check("four efforts", target, 3, nil, 10)
	insert(userID, 1300)
	check("five efforts", target, 3, new(0.5), 10)
	insert(userID, 1204)
	check("near miss outside the top three", target, 0, nil, 10)
	check("record against the best other activity", best, 1, new(1.0), 0)

	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, best); err != nil {
		t.Fatal(err)
	}
	check("best activity excluded from statistics", target, 3, new(0.5), 8)
	check("excluded activity itself", best, 0, nil, 0)

	parent := uuid.NewString()
	insertRankedEffort(t, db, userID, parent, day, 9000)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activities SET num_sessions = 2 WHERE id = $1`, parent)
	exec(`UPDATE activities SET exclude_from_stats = false, parent_id = $2 WHERE id = $1`, best, parent)
	check("included again as part of a multisport activity", best, 1, new(1.0), 0)
	exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, parent)
	check("part of an excluded multisport activity", best, 0, nil, 0)
	check("other activity next to the excluded part", target, 3, new(0.5), 8)
	if err := db.UpsertBestEffortExclusion(t.Context(), userID, target, "__all__"); err != nil {
		t.Fatal(err)
	}
	check("own efforts excluded", target, 0, nil, 0)
}

// readsToPlace explains the place query the way an activity page runs it, with
// the rights of a request. efforts is the number of rows of best_efforts that it
// reads, including those it drops, lookups how often it looks up an activity at
// most.
func readsToPlace(t *testing.T, db *DB, activityID, userID string) (efforts, lookups int) {
	t.Helper()
	var plan []struct{ Plan map[string]any }
	err := db.withRequestTxOptions(t.Context(), userID, pgx.TxOptions{}, "", func(tx pgx.Tx, accountID string) error {
		return tx.QueryRow(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON) "+placeActivityBestEffortsSQL(),
			activityID, accountID, bestEffortRankLimit).Scan(&plan)
	})
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	var visit func(node map[string]any)
	visit = func(node map[string]any) {
		loops := node["Actual Loops"].(float64)
		switch node["Relation Name"] {
		case "best_efforts":
			rows := node["Actual Rows"].(float64)
			if dropped, ok := node["Rows Removed by Filter"].(float64); ok {
				rows += dropped
			}
			efforts += int(rows * loops)
		case "activities":
			lookups = max(lookups, int(loops))
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			visit(child.(map[string]any))
		}
	}
	visit(plan[0].Plan)
	return efforts, lookups
}

// The place query must not touch other efforts when the activity has none, and
// only the best ones when it has some.
func TestPlacingBestEffortsReadsFewRows(t *testing.T) {
	db, userID, emptyID := bestEffortsCleanupDB(t)
	const activities = 1000
	// Times differ in "dist_5km" and are all the same in "power_5min".
	var ordinary string
	if err := db.Pool.QueryRow(t.Context(),
		`WITH activity AS (
		     INSERT INTO activities (user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status)
		     SELECT $1::uuid, 'running', 'Synthetic run', '2020-01-01 08:00+00'::timestamptz + n * interval '1 day',
		            'few-rows-' || $1::uuid::text || n, 'private', 'complete'
		     FROM generate_series(1, $2::int) n
		     RETURNING id, user_id, started_at
		 ),
		 numbered AS (SELECT *, ROW_NUMBER() OVER (ORDER BY started_at)::int AS n FROM activity),
		 effort AS (
		     INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, value_numeric, achieved_at)
		     SELECT user_id, id, 'dist_5km', 'running', 1200 + n, 5000, started_at FROM numbered
		     UNION ALL
		     SELECT user_id, id, 'power_5min', 'running', 300, 200 + n, started_at FROM numbered
		 )
		 SELECT id FROM numbered WHERE n = $2::int / 2`,
		userID, activities,
	).Scan(&ordinary); err != nil {
		t.Fatalf("seed history: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), "ANALYZE activities, best_efforts"); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	if got, _ := readsToPlace(t, db, emptyID, userID); got != 0 {
		t.Errorf("activity without efforts read %d efforts, want none", got)
	}
	// Two own efforts, each with the lowest and highest time and three rivals.
	got, lookups := readsToPlace(t, db, ordinary, userID)
	if got < 2 || got > 30 {
		t.Errorf("ordinary activity read %d of %d efforts, want between 2 and 30", got, 2*activities)
	}
	// Which activities count is determined once, not again for each effort.
	if lookups > activities+30 {
		t.Errorf("ordinary activity looked up activities %d times, want each of %d once", lookups, activities)
	}
}
