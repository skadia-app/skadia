package database

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func directionTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	var userID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id
	`, "seg-dir-"+suffix, "seg-dir-"+suffix+"@test.localhost").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}

// Covers direction conversion across all five readers after reversing a segment,
// including a negative control confirming the stored v1 direction stayed false
// and that GetActivitySegmentEffortHistory keeps the stored direction.
func TestEffortDirectionRelativeToReferenceVersionAcrossAllReaders(t *testing.T) {
	db, userID := directionTestDB(t)
	ctx := context.Background()

	segID := uuid.NewString()
	v1ID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, bidirectional, climb_type)
		VALUES ($1, $2, 'Pass Road', 'bike', 'standard', 'public', true, 'bergauf')
	`, segID, userID); err != nil {
		t.Fatalf("insert segment: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, start_point, end_point, valid_from, created_by)
		VALUES ($1, $2, 1,
		        ST_GeomFromText('LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.005)', 4326),
		        ST_GeomFromText('POINT(8.0 49.0)', 4326),
		        ST_GeomFromText('POINT(8.02 49.005)', 4326),
		        CURRENT_DATE, $3)
	`, v1ID, segID, userID); err != nil {
		t.Fatalf("insert v1: %v", err)
	}

	actBefore := uuid.NewString()
	actAfter := uuid.NewString()
	tBefore := time.Date(2025, 4, 1, 9, 0, 0, 0, time.UTC)
	tAfter := time.Date(2025, 5, 1, 9, 0, 0, 0, time.UTC)
	for _, a := range []struct {
		id    string
		title string
		at    time.Time
	}{
		{actBefore, "Uphill Before Reverse", tBefore},
		{actAfter, "Uphill After Reverse", tAfter},
	} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, title, sport_type, sub_type, started_at, moving_time_s, visibility, file_hash, enrichment_status)
			VALUES ($1, $2, $3, 'cycling', 'road', $4, 3600, 'public', $5, 'complete')
		`, a.id, userID, a.title, a.at, "dir-hash-"+a.id); err != nil {
			t.Fatalf("insert activity %s: %v", a.title, err)
		}
	}

	// Ride uphill before reverse: matches v1 forward (stored is_reverse = false).
	effortBefore := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (
			id, segment_id, segment_version_id, activity_id, user_id,
			started_at, elapsed_time_s, is_reverse, sport_type, sub_type,
			in_leaderboard, personal_rank, rank_overall
		)
		VALUES ($1, $2, $3, $4, $5, $6, 300, false, 'cycling', 'road', true, 1, 1)
	`, effortBefore, segID, v1ID, actBefore, userID, tBefore.Add(5*time.Minute)); err != nil {
		t.Fatalf("insert effort before reverse: %v", err)
	}

	// Reverse the segment into v2 (reversed = true).
	reverseTestSegment(t, db, segID, userID)
	v2ID := latestSegmentVersionID(t, db, segID)
	var v1Rev, v2Rev bool
	if err := db.Pool.QueryRow(ctx, `SELECT reversed FROM segment_versions WHERE id = $1`, v1ID).Scan(&v1Rev); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT reversed FROM segment_versions WHERE id = $1`, v2ID).Scan(&v2Rev); err != nil {
		t.Fatal(err)
	}
	if v1Rev || !v2Rev {
		t.Fatalf("version reversed flags = (v1=%v, v2=%v), want (false, true)", v1Rev, v2Rev)
	}

	// Ride uphill after reverse: matches v2 reverse (stored is_reverse = true).
	effortAfter := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (
			id, segment_id, segment_version_id, activity_id, user_id,
			started_at, elapsed_time_s, is_reverse, sport_type, sub_type,
			in_leaderboard, personal_rank, rank_overall
		)
		VALUES ($1, $2, $3, $4, $5, $6, 290, true, 'cycling', 'road', true, 2, 2)
	`, effortAfter, segID, v2ID, actAfter, userID, tAfter.Add(5*time.Minute)); err != nil {
		t.Fatalf("insert effort after reverse: %v", err)
	}

	// Negative control: the stored row on v1 is still is_reverse = false.
	var storedBefore bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_reverse FROM segment_efforts WHERE id = $1`, effortBefore).Scan(&storedBefore); err != nil {
		t.Fatal(err)
	}
	if storedBefore {
		t.Fatalf("stored v1 effort is_reverse = true, want false (negative control)")
	}

	// 1. GetSegmentPerformances (all, reverse=true, reverse=false) + leaderboard_sport_type
	perfsAll, err := db.GetSegmentPerformances(ctx, segID, userID, nil)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(nil): %v", err)
	}
	if len(perfsAll) != 2 {
		t.Fatalf("performances(nil) len = %d, want 2", len(perfsAll))
	}
	for _, p := range perfsAll {
		if !p.IsReverse {
			t.Errorf("performance %s has is_reverse = false, want true (relative to reversed v2)", p.SegmentEffortID)
		}
		if p.LeaderboardSportType != "cycling" {
			t.Errorf("performance %s leaderboard_sport_type = %q, want cycling", p.SegmentEffortID, p.LeaderboardSportType)
		}
	}
	revTrue, revFalse := true, false
	perfsRev, err := db.GetSegmentPerformances(ctx, segID, userID, &revTrue)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(true): %v", err)
	}
	if len(perfsRev) != 2 {
		t.Fatalf("performances(is_reverse=true) len = %d, want 2", len(perfsRev))
	}
	perfsFwd, err := db.GetSegmentPerformances(ctx, segID, userID, &revFalse)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(false): %v", err)
	}
	if len(perfsFwd) != 0 {
		t.Fatalf("performances(is_reverse=false) len = %d, want 0", len(perfsFwd))
	}

	// 2. GetSegmentLeaderboardWithQuery (sport_overall, filtered by converted is_reverse)
	lbRev, err := db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		ViewerID:  userID,
		OnlyOwn:   true,
		SegmentID: segID,
		SportType: "cycling",
		Scope:     "sport_overall",
		IsReverse: &revTrue,
	})
	if err != nil {
		t.Fatalf("GetSegmentLeaderboardWithQuery(true): %v", err)
	}
	if len(lbRev) != 2 {
		t.Fatalf("leaderboard(is_reverse=true) len = %d, want 2", len(lbRev))
	}
	for _, e := range lbRev {
		if !e.IsReverse {
			t.Errorf("leaderboard effort %s has is_reverse = false, want true", e.ID)
		}
	}
	lbFwd, err := db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		SegmentID: segID,
		SportType: "cycling",
		Scope:     "sport_overall",
		IsReverse: &revFalse,
	})
	if err != nil {
		t.Fatalf("GetSegmentLeaderboardWithQuery(false): %v", err)
	}
	if len(lbFwd) != 0 {
		t.Fatalf("leaderboard(is_reverse=false) len = %d, want 0", len(lbFwd))
	}

	periods, err := db.GetSegmentVersions(ctx, segID, userID, false, false)
	if err != nil || len(periods.Sports) != 1 || len(periods.Sports[0].Groups) != 2 {
		t.Fatalf("sports after reverse: %+v, %v", periods.Sports, err)
	}
	for _, g := range periods.Sports[0].Groups {
		if g.Own == nil || g.Own.Forward != 0 || g.Own.Reverse != 1 || g.Public.Forward || !g.Public.Reverse {
			t.Errorf("directions after reverse: %+v", g)
		}
	}

	// 3. GetActivitySegmentEfforts (both activities report is_reverse = true and segment_type = standard)
	for _, actID := range []string{actBefore, actAfter} {
		efforts, err := db.GetActivitySegmentEfforts(ctx, userID, actID)
		if err != nil {
			t.Fatalf("GetActivitySegmentEfforts(%s): %v", actID, err)
		}
		if len(efforts) != 1 {
			t.Fatalf("activity %s efforts len = %d, want 1", actID, len(efforts))
		}
		if !efforts[0].IsReverse {
			t.Errorf("activity %s effort is_reverse = false, want true", actID)
		}
		if efforts[0].SegmentType != "standard" {
			t.Errorf("activity %s effort segment_type = %q, want standard", actID, efforts[0].SegmentType)
		}
	}

	// 4. GetUserSegmentPRs
	prs, err := db.GetUserSegmentPRs(ctx, userID)
	if err != nil {
		t.Fatalf("GetUserSegmentPRs: %v", err)
	}
	if len(prs) != 2 {
		t.Fatalf("PRs len = %d, want 2", len(prs))
	}
	for _, pr := range prs {
		if !pr.IsReverse {
			t.Errorf("PR effort %s is_reverse = false, want true", pr.ID)
		}
	}

	// 5. GetUserGlobalTopSegmentEfforts: somebody else is slower on both courses.
	otherID := insertObjectAccessTestUser(t, db)
	for versionID, storedReverse := range map[string]bool{v1ID: false, v2ID: true} {
		if _, err := db.Pool.Exec(ctx, `
			WITH ride AS (
				INSERT INTO activities (user_id, title, sport_type, sub_type, started_at, moving_time_s, visibility, file_hash, enrichment_status)
				VALUES ($1, 'Uphill', 'cycling', 'road', $4, 3600, 'public', 'dir-hash-' || gen_random_uuid(), 'complete')
				RETURNING id
			)
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s,
				is_reverse, sport_type, sub_type, in_leaderboard)
			SELECT $2, $3, ride.id, $1, $4, 400, $5, 'cycling', 'road', true FROM ride
		`, otherID, segID, versionID, tAfter, storedReverse); err != nil {
			t.Fatalf("insert effort of another rider: %v", err)
		}
	}
	top, err := db.GetUserGlobalTopSegmentEfforts(ctx, userID)
	if err != nil {
		t.Fatalf("GetUserGlobalTopSegmentEfforts: %v", err)
	}
	if len(top) != 2 {
		t.Fatalf("global top len = %d, want 2", len(top))
	}
	for _, entry := range top {
		if !entry.IsReverse {
			t.Errorf("global top effort %s is_reverse = false, want true", entry.ID)
		}
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM segment_efforts WHERE user_id = $1`, otherID); err != nil {
		t.Fatal(err)
	}

	// History reader MUST NOT convert direction (it reports each effort's own version)
	history, err := db.GetActivitySegmentEffortHistory(ctx, actBefore, segID)
	if err != nil {
		t.Fatalf("GetActivitySegmentEffortHistory: %v", err)
	}
	if len(history) != 1 || history[0].IsReverse {
		t.Fatalf("history for v1 activity = %+v, want 1 row with stored is_reverse=false", history)
	}

	t.Run("overall ranks cross groups but stored ranks stay local", func(t *testing.T) {
		if err := db.UpdateSegmentEffortRanks(ctx, segID); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{effortBefore, effortAfter} {
			var rank int
			if err := db.Pool.QueryRow(ctx, `SELECT rank_overall FROM segment_efforts WHERE id=$1`, id).Scan(&rank); err != nil || rank != 1 {
				t.Fatalf("stored group rank = %d, want 1: %v", rank, err)
			}
		}
		// Only the best of the rider's times has a place.
		check := func(e model.SegmentEffort, id string, rank int) {
			t.Helper()
			if e.ID != id || (e.RankOverall != nil) != (rank == 1) || rank == 1 && *e.RankOverall != 1 || e.PersonalRank == nil || *e.PersonalRank != rank ||
				e.IsPersonalBest != (rank == 1) || e.IsSegmentRecord != (rank == 1) {
				t.Fatalf("want personal rank %d for %s, got %+v", rank, id, e)
			}
		}
		current, err := db.GetSegmentLeaderboard(ctx, segID, "cycling", nil, "", userID)
		if err != nil || len(current) != 1 {
			t.Fatalf("current leaderboard = %v, %v", current, err)
		}
		check(current[0], effortAfter, 1)
		for _, direction := range []*bool{nil, &revTrue} {
			overall, err := db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
				SegmentID: segID, SportType: "cycling", Scope: "sport_overall", IsReverse: direction, ViewerID: userID, OnlyOwn: true,
			})
			if err != nil || len(overall) != 2 {
				t.Fatalf("overall leaderboard = %v, %v", overall, err)
			}
			check(overall[0], effortAfter, 1)
			check(overall[1], effortBefore, 2)
		}

		// Another rider in the other direction, once in public and once faster in private.
		var other string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO users (username, email, registration_source) VALUES ($1, $1 || '@test.localhost', 'test') RETURNING id`,
			"seg-dir-other-"+segID).Scan(&other); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, other) })
		add := func(rider, versionID, visibility string, reverse bool, at time.Time, seconds int) {
			t.Helper()
			if _, err := db.Pool.Exec(ctx, `
				WITH ride AS (
					INSERT INTO activities (user_id, title, sport_type, sub_type, started_at, moving_time_s, visibility, file_hash, enrichment_status)
					VALUES ($1, 'Other Ride', 'cycling', 'road', $2, 3600, $3, gen_random_uuid()::text, 'complete')
					RETURNING id
				)
				INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard)
				SELECT $4, $5, id, $1, $2, $6, $7, 'cycling', 'road', true FROM ride
			`, rider, at, visibility, segID, versionID, seconds, reverse); err != nil {
				t.Fatal(err)
			}
		}
		add(other, v1ID, "public", true, tBefore.Add(24*time.Hour), 200)
		add(other, v2ID, "private", false, tAfter.Add(24*time.Hour), 100)
		add(userID, v1ID, "public", true, tBefore.Add(48*time.Hour), 150)
		query := model.SegmentLeaderboardQuery{SegmentID: segID, SportType: "cycling", Scope: "sport_overall"}
		places := func(onlyUser string) string {
			t.Helper()
			query.ViewerID, query.OnlyOwn = onlyUser, onlyUser != ""
			efforts, err := db.GetSegmentLeaderboardWithQuery(ctx, query)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range efforts {
				place := "-"
				if e.RankOverall != nil {
					place = strconv.Itoa(*e.RankOverall)
				}
				got = append(got, fmt.Sprintf("%d:%s:%v", e.ElapsedTimeS, place, e.IsReverse))
			}
			return strings.Join(got, " ")
		}
		if got := places(""); got != "150:1:false 200:2:false 290:1:true" {
			t.Errorf("one place per rider and direction: %s", got)
		}
		if got := places(other); got != "100:-:false 200:2:false" {
			t.Errorf("own places: %s", got)
		}
		if _, err := db.Pool.Exec(ctx, `DELETE FROM segment_efforts WHERE segment_id = $1 AND elapsed_time_s <= 200`, segID); err != nil {
			t.Fatal(err)
		}
	})

	// The same traversal stored on both versions counts once, but each copy has
	// its own direction, so a filter must not lose the copy it asks for.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (
			segment_id, segment_version_id, activity_id, user_id,
			started_at, elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard
		)
		VALUES ($1, $2, $3, $4, $5, 300, false, 'cycling', 'road', true)
	`, segID, v2ID, actBefore, userID, tBefore.Add(5*time.Minute)); err != nil {
		t.Fatalf("insert copy of the first effort: %v", err)
	}
	for _, tc := range []struct {
		filter *bool
		want   int
	}{{nil, 2}, {&revTrue, 2}, {&revFalse, 1}} {
		perfs, err := db.GetSegmentPerformances(ctx, segID, userID, tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		if len(perfs) != tc.want {
			t.Errorf("performances with a stored copy = %d, want %d", len(perfs), tc.want)
		}
	}
}

// Reference version fallback: no version valid today -> last past version;
// only future versions -> earliest future version; all retired -> stored direction.
func TestReferenceVersionFallbackRules(t *testing.T) {
	db, userID := directionTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Second)
	pastStart1 := now.Add(-72 * time.Hour)
	pastEnd1 := now.Add(-48 * time.Hour)
	pastEnd2 := now.Add(-24 * time.Hour)
	futureStart1 := now.Add(24 * time.Hour)
	futureEnd1 := now.Add(48 * time.Hour)
	futureStart2 := now.Add(72 * time.Hour)

	actID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, sub_type, started_at, moving_time_s, visibility, file_hash, enrichment_status)
		VALUES ($1, $2, 'Fallback Ride', 'cycling', 'road', $3, 1800, 'public', $4, 'complete')
	`, actID, userID, now.Add(-60*time.Hour), "fallback-hash-"+actID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	insertEffort := func(segID, verID string, storedReverse bool) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO segment_efforts (
				segment_id, segment_version_id, activity_id, user_id,
				started_at, elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard
			)
			VALUES ($1, $2, $3, $4, $5, 120, $6, 'cycling', 'road', true)
		`, segID, verID, actID, userID, now.Add(-60*time.Hour), storedReverse); err != nil {
			t.Fatalf("insert effort: %v", err)
		}
	}

	// Case 1: no version active today; two past versions (v1 reversed=false, v2 reversed=true) + future v3 (reversed=false).
	// Reference version must be v2 (last past -> reversed=true), so effort on v1 (stored false) reads as true.
	segPast := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
		VALUES ($1, $2, 'Past Fallback', 'bike', 'standard', 'public')
	`, segPast, userID); err != nil {
		t.Fatal(err)
	}
	vPast1 := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, valid_until_at, created_by, reversed)
		VALUES
			($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $3, $4, $5, false),
			(gen_random_uuid(), $2, 2, ST_GeomFromText('LINESTRING(8.01 49.01, 8 49)', 4326), CURRENT_DATE, $4, $6, $5, true),
			(gen_random_uuid(), $2, 3, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $7, NULL, $5, false)
	`, vPast1, segPast, pastStart1, pastEnd1, userID, pastEnd2, futureStart1); err != nil {
		t.Fatalf("insert past fallback versions: %v", err)
	}
	insertEffort(segPast, vPast1, false)

	perfsPast, err := db.GetSegmentPerformances(ctx, segPast, userID, nil)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(past): %v", err)
	}
	if len(perfsPast) != 1 || !perfsPast[0].IsReverse {
		t.Fatalf("past fallback performance = %+v, want 1 row with is_reverse=true (ref=last past v2)", perfsPast)
	}

	// Case 2: only future versions (v1 later reversed=false, v2 earlier reversed=true).
	// Reference version must be v2 (earliest future -> reversed=true), so effort on v1 (stored false) reads as true.
	segFuture := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
		VALUES ($1, $2, 'Future Fallback', 'bike', 'standard', 'public')
	`, segFuture, userID); err != nil {
		t.Fatal(err)
	}
	vFuture1 := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, valid_until_at, created_by, reversed)
		VALUES
			($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $3, NULL, $4, false),
			(gen_random_uuid(), $2, 2, ST_GeomFromText('LINESTRING(8.01 49.01, 8 49)', 4326), CURRENT_DATE, $5, $6, $4, true)
	`, vFuture1, segFuture, futureStart2, userID, futureStart1, futureEnd1); err != nil {
		t.Fatalf("insert future fallback versions: %v", err)
	}
	insertEffort(segFuture, vFuture1, false)

	perfsFuture, err := db.GetSegmentPerformances(ctx, segFuture, userID, nil)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(future): %v", err)
	}
	if len(perfsFuture) != 1 || !perfsFuture[0].IsReverse {
		t.Fatalf("future fallback performance = %+v, want 1 row with is_reverse=true (ref=earliest future v2)", perfsFuture)
	}

	// Case 3: all versions retired (validity_basis = 'rollback_retired').
	// No error; falls back to stored is_reverse (false on a reversed=true version stays false).
	segRetired := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
		VALUES ($1, $2, 'Retired Fallback', 'bike', 'standard', 'public')
	`, segRetired, userID); err != nil {
		t.Fatal(err)
	}
	vRetired := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, validity_basis, created_by, reversed)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $3, 'rollback_retired', $4, true)
	`, vRetired, segRetired, pastStart1, userID); err != nil {
		t.Fatalf("insert retired version: %v", err)
	}
	insertEffort(segRetired, vRetired, false)

	perfsRetired, err := db.GetSegmentPerformances(ctx, segRetired, userID, nil)
	if err != nil {
		t.Fatalf("GetSegmentPerformances(retired): %v", err)
	}
	if len(perfsRetired) != 1 || perfsRetired[0].IsReverse {
		t.Fatalf("retired fallback performance = %+v, want 1 row with stored is_reverse=false", perfsRetired)
	}
	for _, tc := range []struct {
		id                       string
		count, referencePosition int
	}{{segPast, 3, 2}, {segFuture, 2, 1}, {segRetired, 0, 0}} {
		periods, err := db.GetSegmentVersions(ctx, tc.id, "", false, false)
		if err != nil || periods.Versions == nil || len(periods.Versions) != tc.count {
			t.Fatalf("versions: %+v, %v", periods, err)
		}
		for i, v := range periods.Versions {
			if v.IsCurrent || v.Position != i+1 || (v.ID == periods.ReferenceVersionID) != (i+1 == tc.referencePosition) {
				t.Errorf("wrong fallback for position %d: %+v", tc.referencePosition, periods)
			}
		}
		if tc.count == 0 && periods.ReferenceVersionID != "" {
			t.Errorf("retired reference: %s", periods.ReferenceVersionID)
		}
	}

}

func reverseTestSegment(t *testing.T, db *DB, id, owner string) {
	t.Helper()
	segment, err := db.GetSegmentWithOptions(t.Context(), id, owner, false, GetSegmentOptions{IncludeState: true})
	if err != nil || segment == nil {
		t.Fatalf("get segment: %v", err)
	}
	if err := db.ReverseSegment(t.Context(), id, owner, segment.State); err != nil {
		t.Fatal(err)
	}
}

func TestSegmentVersionReversedLifecycleThroughTx(t *testing.T) {
	db, userID := directionTestDB(t)
	ctx := context.Background()

	cases := []struct {
		name  string
		track string
		want  []bool // v1, after 1st reverse, after 2nd reverse, after unchanged new version
	}{
		{
			name:  "open line",
			track: "LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.005)",
			want:  []bool{false, true, false, false},
		},
		{
			name:  "closed non-lap loop",
			track: "LINESTRING(8.0 49.0, 8.01 49.0, 8.01 49.01, 8.0 49.0)",
			want:  []bool{false, true, false, false},
		},
		{
			name:  "exact out-and-back stays false",
			track: "LINESTRING(8.0 49.0, 8.01 49.01, 8.0 49.0)",
			want:  []bool{false, false, false, false},
		},
		{
			name:  "almost out-and-back toggles",
			track: "LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.02, 8.0101 49.01, 8.0 49.0)",
			want:  []bool{false, true, false, false},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segID := uuid.NewString()
			if _, err := db.Pool.Exec(ctx, `
				INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
				VALUES ($1, $2, $3, 'bike', 'standard', 'public')
			`, segID, userID, tc.name); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `
				INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point, valid_from, created_by)
				VALUES ($1, 1, ST_GeomFromText($2, 4326), ST_StartPoint(ST_GeomFromText($2, 4326)), ST_EndPoint(ST_GeomFromText($2, 4326)), CURRENT_DATE, $3)
			`, segID, tc.track, userID); err != nil {
				t.Fatal(err)
			}

			shiftBack := func(days int) {
				t.Helper()
				rows, err := db.Pool.Query(ctx, `SELECT id FROM segment_versions WHERE segment_id = $1 ORDER BY version_number ASC`, segID)
				if err != nil {
					t.Fatal(err)
				}
				var ids []string
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						rows.Close()
						t.Fatal(err)
					}
					ids = append(ids, id)
				}
				rows.Close()
				for _, id := range ids {
					if _, err := db.Pool.Exec(ctx, `
						UPDATE segment_versions
						SET valid_from_at = valid_from_at - make_interval(days => $2),
						    valid_until_at = valid_until_at - make_interval(days => $2)
						WHERE id = $1`, id, days); err != nil {
						t.Fatal(err)
					}
				}
			}
			for range 2 {
				reverseTestSegment(t, db, segID, userID)
			}
			shiftBack(2)
			if _, err := updateSegmentWithState(t, db, segID, userID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(1, false)}); err != nil {
				t.Fatal(err)
			}

			// Reverse once more and keep reversed=true across a subsequent new version and a strongly extended line.
			reverseTestSegment(t, db, segID, userID)
			shiftBack(1)
			if _, err := updateSegmentWithState(t, db, segID, userID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}); err != nil {
				t.Fatal(err)
			}
			// Insert a strongly extended line as v7 -> must keep the previous reversed flag.
			if _, err := db.Pool.Exec(ctx, `
				INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by)
				VALUES ($1, 7, ST_GeomFromText('LINESTRING(8.0 49.0, 8.01 49.01, 8.05 49.05, 8.10 49.10)', 4326), CURRENT_DATE, NOW() + interval '1 hour', $2)
			`, segID, userID); err != nil {
				t.Fatalf("insert extended version: %v", err)
			}

			wantAfter3rd := tc.want[1] // same polarity as after 1st reverse
			wantFull := append(append([]bool{}, tc.want...), wantAfter3rd, wantAfter3rd, wantAfter3rd)

			rows, err := db.Pool.Query(ctx, `
				SELECT reversed FROM segment_versions WHERE segment_id = $1 ORDER BY version_number
			`, segID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []bool
			for rows.Next() {
				var v bool
				if err := rows.Scan(&v); err != nil {
					t.Fatal(err)
				}
				got = append(got, v)
			}
			if len(got) != len(wantFull) {
				t.Fatalf("reversed sequence = %v, want %v", got, wantFull)
			}
			for i := range wantFull {
				if got[i] != wantFull[i] {
					t.Errorf("version %d reversed = %v, want %v", i+1, got[i], wantFull[i])
				}
			}
		})
	}
}
