package database

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

func (f *effortCountingFixture) setExcluded(excluded bool, activityIDs ...string) {
	f.t.Helper()
	f.exec(`UPDATE activities SET exclude_from_stats = $2 WHERE id = ANY($1::uuid[])`, activityIDs, excluded)
}

// ownTimes returns the times of a rider in every place that lists only efforts
// that count, and fails if two places disagree.
func (f *effortCountingFixture) ownTimes(riderID string) []int {
	f.t.Helper()
	performances, err := f.db.GetSegmentPerformances(f.t.Context(), f.segmentID, riderID, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	times := []int{}
	for _, p := range performances {
		times = append(times, p.ElapsedTimeS)
	}
	slices.Sort(times)

	board, err := f.db.GetSegmentLeaderboard(f.t.Context(), f.segmentID, "", nil, "", riderID)
	if err != nil {
		f.t.Fatal(err)
	}
	onBoard := []int{}
	for _, e := range board {
		onBoard = append(onBoard, e.ElapsedTimeS)
	}
	prs, err := f.db.GetUserSegmentPRs(f.t.Context(), riderID)
	if err != nil {
		f.t.Fatal(err)
	}
	stored := []int{}
	for _, e := range prs {
		stored = append(stored, e.ElapsedTimeS)
	}
	rows, err := f.db.Pool.Query(f.t.Context(), `SELECT elapsed_time_s FROM `+CountedEffortsOfUserSQL("$1::uuid")+` se
		WHERE se.segment_id = $2 ORDER BY 1`, riderID, f.segmentID)
	if err != nil {
		f.t.Fatal(err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		f.t.Fatal(err)
	}
	if !slices.Equal(onBoard, times) || !slices.Equal(counted, times) || !slices.Equal(stored, times[:min(3, len(times))]) {
		f.t.Fatalf("times are %v, on the leaderboard %v, for the assistant %v, stored records %v", times, onBoard, counted, stored)
	}
	return times
}

// Leaving out the best time removes it everywhere and the next one moves up,
// whichever way the activity stops counting.
func TestExcludedEffortsDoNotCount(t *testing.T) {
	for _, tc := range []struct {
		name string
		// exclude makes the activity with the best time stop counting.
		exclude func(f *effortCountingFixture, riderID, activityID string)
	}{
		{"the activity", func(f *effortCountingFixture, _, id string) { f.setExcluded(true, id) }},
		{"its multisport activity", func(f *effortCountingFixture, riderID, id string) {
			whole := f.activity(riderID, "public", effortTestStart)
			f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, id, whole)
			f.setExcluded(true, whole)
		}},
		{"the primary of its group", func(f *effortCountingFixture, riderID, id string) {
			primary := f.activity(riderID, "public", effortTestStart)
			f.group(riderID, primary, id)
			f.setExcluded(true, primary)
		}},
		{"replaced by a fused activity", func(f *effortCountingFixture, riderID, id string) {
			f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`,
				f.activity(riderID, "public", effortTestStart), id, riderID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEffortCountingFixture(t)
			riderID, otherID := f.user(), f.user()
			best := f.activity(riderID, "public", effortTestStart)
			next := f.activity(riderID, "public", effortTestStart.Add(time.Hour))
			other := f.activity(otherID, "public", effortTestStart)
			bestEffort := f.effort(best, effortTestStart, 60)
			f.effort(next, effortTestStart.Add(time.Hour), 70)
			f.effort(other, effortTestStart, 80)
			f.observe()
			f.rank()
			if got := f.leaderboard(); !slices.Equal(got, []string{best, next, other}) {
				t.Fatalf("leaderboard before = %v", got)
			}
			if got := f.ownTimes(riderID); !slices.Equal(got, []int{60, 70}) {
				t.Fatalf("times before = %v", got)
			}

			tc.exclude(f, riderID, best)
			f.rank()
			if got := f.leaderboard(); !slices.Equal(got, []string{next, other}) {
				t.Errorf("leaderboard = %v, want %v", got, []string{next, other})
			}
			if got := f.ownTimes(riderID); !slices.Equal(got, []int{70}) {
				t.Errorf("own times = %v, want 70 only", got)
			}
			f.wantCounts(f.ownerID, 2, 2, 0)
			f.wantCounts(riderID, 2, 2, 1)
			f.wantCounts(otherID, 2, 2, 1)
			for _, viewer := range []string{f.ownerID, riderID} {
				if got := f.observations(viewer, false); !slices.Equal(got, sortedIDs(next, other)) {
					t.Errorf("observations = %v, want %v", got, sortedIDs(next, other))
				}
			}
			// The page of the activity still shows the time, without a rank.
			shown, err := f.db.GetActivitySegmentEfforts(t.Context(), best)
			if err != nil {
				t.Fatal(err)
			}
			if len(shown) != 1 || shown[0].ID != bestEffort || shown[0].RankOverall != nil || shown[0].PersonalRank != nil ||
				shown[0].IsPersonalBest || shown[0].IsSegmentRecord {
				t.Errorf("efforts of the activity = %+v", shown)
			}
		})
	}
}

// A traversal several recordings of a group have counts once, by the primary or
// else by the oldest recording that counts itself.
func TestGroupedEffortsCountOnce(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	primary, second, third := f.activity(riderID, "public", effortTestStart), f.activity(riderID, "public", effortTestStart), f.activity(riderID, "public", effortTestStart)
	f.group(riderID, primary, second, third)
	lap := effortTestStart.Add(10 * time.Minute)
	f.effort(third, effortTestStart, 60)
	f.effort(second, effortTestStart, 60)
	f.effort(primary, effortTestStart, 60)
	// The primary missed the second lap.
	f.effort(second, lap, 90)
	f.exec(`UPDATE segment_efforts SET created_at = created_at - interval '1 minute' WHERE activity_id = $1`, second)
	f.effort(third, lap, 90)

	want := func(ids ...string) {
		t.Helper()
		f.rank()
		if got := f.leaderboard(); !slices.Equal(got, ids) {
			t.Fatalf("leaderboard = %v, want %v", got, ids)
		}
		f.wantCounts(riderID, len(ids), min(1, len(ids)), len(ids))
	}
	want(primary, second)
	f.setExcluded(true, second)
	want(primary, third)
	f.setExcluded(true, primary)
	f.setExcluded(false, second)
	want()
}

// Two legs of the same multisport activity can ride the same segment. Both
// count.
func TestEffortsOfMultisportLegsCountEach(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	whole := f.activity(riderID, "public", effortTestStart)
	first, second := f.activity(riderID, "public", effortTestStart), f.activity(riderID, "public", effortTestStart.Add(time.Hour))
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, []string{first, second})
	f.effort(first, effortTestStart, 60)
	f.effort(second, effortTestStart.Add(time.Hour), 70)
	f.rank()
	if got := f.leaderboard(); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("leaderboard = %v", got)
	}
}

// Lists and rules ask about each effort of a user. Without statistics, as right
// after a large import, and under row policies, that must not
// read all activities again for each one.
func TestCountedEffortsWithoutStatistics(t *testing.T) {
	const activities = 400
	f := newEffortCountingFixture(t)
	riderID := f.user()
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	// Not committed, so no automatic ANALYZE sees them.
	for _, sql := range []string{
		`INSERT INTO activities (user_id, sport_type, started_at) SELECT $1, 'cycling', $4::timestamptz + n * interval '1 hour' FROM generate_series(1, $5::int) n WHERE $2::uuid IS DISTINCT FROM $3::uuid`,
		`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type)
			SELECT $2, $3, id, user_id, started_at, 60, 'cycling' FROM activities WHERE user_id = $1 AND $4::timestamptz IS NOT NULL AND $5::int > 0`,
	} {
		if _, err := tx.Exec(t.Context(), sql, riderID, f.segmentID, f.versionID, effortTestStart, activities); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	check := func(step string) {
		t.Helper()
		var n int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM `+CountedEffortsOfUserSQL("$1::uuid")+` se`, riderID).Scan(&n); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		ids := []string{}
		if err := tx.QueryRow(t.Context(), `SELECT array_agg(id::text) FROM activities WHERE user_id = $1`, riderID).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		efforts, err := getRuleSegmentEfforts(t.Context(), tx, riderID, ids)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if n != activities || len(efforts) != activities {
			t.Errorf("%s: %d efforts, %d activities with ranks; want %d", step, n, len(efforts), activities)
		}
	}
	check("owner")
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.current_user_id', $1, true)`, riderID); err != nil {
		t.Fatal(err)
	}
	role := dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)
	if _, err := tx.Exec(t.Context(), `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	check("read-only role")
}
