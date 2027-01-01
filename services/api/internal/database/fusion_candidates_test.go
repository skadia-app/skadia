package database

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func seedOverlapTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "ovl_"+userID[:8], "ovl_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func seedOverlapTestActivity(t *testing.T, pool *pgxpool.Pool, userID string, startedAt time.Time, endedAt *time.Time, elapsedTimeS *int, hasGPS bool) string {
	t.Helper()
	actID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, has_gps)
		 VALUES ($1, $2, 'cycling', $3, $4, $5, $6)`,
		actID, userID, startedAt, endedAt, elapsedTimeS, hasGPS,
	); err != nil {
		t.Fatalf("insert test activity: %v", err)
	}
	return actID
}

func TestGetFusionTrackIDsRespectsRecordingAndOwnership(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	owner := seedOverlapTestUser(t, pool)
	other := seedOverlapTestUser(t, pool)
	start := time.Date(2030, 2, 1, 1, 0, 0, 0, time.UTC)
	parent := seedOverlapTestActivity(t, pool, owner, start, nil, nil, true)
	leg := seedOverlapTestActivity(t, pool, owner, start, nil, nil, true)
	source := seedOverlapTestActivity(t, pool, owner, start, nil, nil, true)
	foreign := seedOverlapTestActivity(t, pool, other, start, nil, nil, true)
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id=$1 WHERE id IN ($2,$3,$4)`, parent, leg, source, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id) VALUES ($1,$2,'gps',$3)`, parent, source, owner); err != nil {
		t.Fatal(err)
	}
	check := func(user string, want ...string) {
		t.Helper()
		got, err := db.GetFusionTrackIDs(ctx, user, parent)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("tracks = %v, %v, want %v", got, err, want)
		}
	}
	check(owner, parent)
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	check(owner, leg)
	check(other)
}

func TestFindFusionCandidates_TemporalOverlapAndFallback(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedOverlapTestUser(t, pool)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// Reference activity: 10:00 - 10:16 (16 min, ~1 km warm-up).
	refEnd := base.Add(16 * time.Minute)
	refID := seedOverlapTestActivity(t, pool, userID, base, &refEnd, nil, true)

	// 1. Sequential non-overlapping activity starting 8 min after ref ended (24 min after ref start).
	seqStart := base.Add(24 * time.Minute)
	seqEnd := seqStart.Add(3 * time.Hour)
	seqID := seedOverlapTestActivity(t, pool, userID, seqStart, &seqEnd, nil, true)

	// 2. Back-to-back activity with 1 min overlap (< 25% of 16 min = 4 min).
	skewStart := base.Add(15 * time.Minute)
	skewEnd := skewStart.Add(2 * time.Hour)
	skewID := seedOverlapTestActivity(t, pool, userID, skewStart, &skewEnd, nil, true)

	// 3. Short 2-min activity overlapping by only 30s clock skew (25% of 2 min, but < 60s floor).
	shortSkewStart := base.Add(15*time.Minute + 30*time.Second)
	shortSkewEnd := shortSkewStart.Add(2 * time.Minute)
	shortSkewID := seedOverlapTestActivity(t, pool, userID, shortSkewStart, &shortSkewEnd, nil, true)

	// 4. Legitimate dual-device recording: battery died after 6 min (100% of shorter duration overlaps).
	batteryEnd := base.Add(6 * time.Minute)
	batteryID := seedOverlapTestActivity(t, pool, userID, base, &batteryEnd, nil, true)

	// 5. Legitimate dual-device recording: started 5 min late, ran 2h (11 min / 16 min = 68.75% overlap).
	lateStart := base.Add(5 * time.Minute)
	lateEnd := base.Add(2 * time.Hour)
	lateID := seedOverlapTestActivity(t, pool, userID, lateStart, &lateEnd, nil, true)

	// 6. Exact 25% overlap boundary on 16 min = 4 min (240s >= 60s floor) → should match.
	exact25Start := base.Add(12 * time.Minute)
	exact25End := base.Add(40 * time.Minute)
	exact25ID := seedOverlapTestActivity(t, pool, userID, exact25Start, &exact25End, nil, true)

	// 7. Missing ended_at AND missing elapsed_time_s within 30 min window → fallback matches.
	noEndNearID := seedOverlapTestActivity(t, pool, userID, base.Add(10*time.Minute), nil, nil, true)

	// 8. Missing ended_at AND missing elapsed_time_s outside 30 min window → should NOT match.
	noEndFarID := seedOverlapTestActivity(t, pool, userID, base.Add(45*time.Minute), nil, nil, true)

	// 9. ended_at == started_at WITH elapsed_time_s > 0:
	//    - Sequential (starts at 10:20, elapsed 1800s) → effective [10:20, 10:50], NO overlap → rejected!
	//    - Overlapping (starts at 10:02, elapsed 900s) → effective [10:02, 10:17], 14 min overlap → accepted!
	elapsed1800 := 1800
	elapsed900 := 900
	badEndSeqStart := base.Add(20 * time.Minute)
	badEndSeqID := seedOverlapTestActivity(t, pool, userID, badEndSeqStart, &badEndSeqStart, &elapsed1800, true)
	badEndOvlStart := base.Add(2 * time.Minute)
	badEndOvlID := seedOverlapTestActivity(t, pool, userID, badEndOvlStart, &badEndOvlStart, &elapsed900, true)

	// 10. ended_at == started_at AND no elapsed_time_s within 30 min window → fallback matches.
	zeroNoElapsedStart := base.Add(6 * time.Minute)
	zeroNoElapsedID := seedOverlapTestActivity(t, pool, userID, zeroNoElapsedStart, &zeroNoElapsedStart, nil, true)

	// 11. Overlapping non-GPS activity → should NOT match.
	noGPSEnd := base.Add(16 * time.Minute)
	noGPSID := seedOverlapTestActivity(t, pool, userID, base, &noGPSEnd, nil, false)

	// 12. activity_fusion_memberships: absorbed source_id excluded, merged_id stays eligible
	//     so a third device imported later can still pair with an already-merged activity.
	mergedSrcEnd := base.Add(16 * time.Minute)
	mergedSrcID := seedOverlapTestActivity(t, pool, userID, base, &mergedSrcEnd, nil, true)
	mergedDstID := seedOverlapTestActivity(t, pool, userID, base.Add(30*time.Second), &mergedSrcEnd, nil, true)
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`,
		mergedDstID, mergedSrcID, userID,
	); err != nil {
		t.Fatalf("seed fusion membership: %v", err)
	}

	got, err := db.FindFusionCandidates(ctx, userID, refID, 30)
	if err != nil {
		t.Fatalf("FindFusionCandidates: %v", err)
	}

	for _, forbidden := range []struct {
		name string
		id   string
	}{
		{"sequential non-overlapping", seqID},
		{"minor clock-skew overlap", skewID},
		{"short 2-min 30s clock skew", shortSkewID},
		{"no-end outside window", noEndFarID},
		{"ended_at==started_at with elapsed_time_s sequential", badEndSeqID},
		{"non-GPS", noGPSID},
		{"fusion source_id", mergedSrcID},
	} {
		if slices.Contains(got, forbidden.id) {
			t.Errorf("FindFusionCandidates unexpectedly included %s (%s)", forbidden.name, forbidden.id)
		}
	}

	for _, required := range []struct {
		name string
		id   string
	}{
		{"battery-drain partial overlap", batteryID},
		{"late-start overlap", lateID},
		{"exact 25% boundary overlap", exact25ID},
		{"ended_at==started_at with elapsed_time_s overlap", badEndOvlID},
		{"missing ended_at within window", noEndNearID},
		{"zero-duration without elapsed_time_s fallback", zeroNoElapsedID},
		{"already-merged activity (3rd device)", mergedDstID},
	} {
		if !slices.Contains(got, required.id) {
			t.Errorf("FindFusionCandidates missed %s (%s); got=%v", required.name, required.id, got)
		}
	}

	// Day 2: Second device started >30 min late during a long ride must still match
	// (start-time window applies only to the fallback branch, not real temporal overlap).
	// Also test symmetry: querying from the late-started second device finds the long ride
	// using the lossless max-duration lower bound (no arbitrary fixed-hour cap).
	day2 := base.Add(48 * time.Hour)
	day2LongEnd := day2.Add(10 * time.Hour)
	day2LongID := seedOverlapTestActivity(t, pool, userID, day2, &day2LongEnd, nil, true)
	day2LateStart := day2.Add(6 * time.Hour)
	day2LateEnd := day2.Add(8 * time.Hour)
	day2LateID := seedOverlapTestActivity(t, pool, userID, day2LateStart, &day2LateEnd, nil, true)

	gotFromLong, err := db.FindFusionCandidates(ctx, userID, day2LongID, 30)
	if err != nil {
		t.Fatalf("FindFusionCandidates(long): %v", err)
	}
	if !slices.Contains(gotFromLong, day2LateID) {
		t.Errorf("long ride missed late-started 2nd device (6h offset, 2h overlap); got=%v", gotFromLong)
	}

	gotFromLate, err := db.FindFusionCandidates(ctx, userID, day2LateID, 30)
	if err != nil {
		t.Fatalf("FindFusionCandidates(late): %v", err)
	}
	if !slices.Contains(gotFromLate, day2LongID) {
		t.Errorf("late-started 2nd device missed long ride via max-duration lower bound; got=%v", gotFromLate)
	}
}

// fusionPlanNode is the part of a plan that shows how a table is read.
type fusionPlanNode struct {
	Alias     string           `json:"Alias"`
	IndexCond string           `json:"Index Cond"`
	Plans     []fusionPlanNode `json:"Plans"`
}

func (n fusionPlanNode) indexConds(alias string) []string {
	var conds []string
	if n.Alias == alias {
		conds = append(conds, n.IndexCond)
	}
	for _, child := range n.Plans {
		conds = append(conds, child.indexConds(alias)...)
	}
	return conds
}

// With the rights of an account the search reads only the recordings around
// each start time. The bounds of that range lose no pair, also where a partner
// lies exactly on them or stores no duration.
func TestFusionPairsTimeBounds(t *testing.T) {
	setup := testdb.Open(t)
	user, foreign := seedOverlapTestUser(t, setup), seedOverlapTestUser(t, setup)
	const window = 15 * time.Minute
	day := func(n int) time.Time { return time.Date(2030, 1, n, 12, 0, 0, 0, time.UTC) }
	seconds := func(d time.Duration) *int { s := int(d.Seconds()); return &s }
	recording := func(owner string, start time.Time, length time.Duration) string {
		if length == 0 {
			return seedOverlapTestActivity(t, setup, owner, start, nil, nil, true)
		}
		return seedOverlapTestActivity(t, setup, owner, start, nil, seconds(length), true)
	}
	var want []fusionPairKey
	// pair seeds two recordings of a day, the second one offset after the first.
	pair := func(n int, first, second, offset time.Duration, match bool) {
		a, b := recording(user, day(n), first), recording(user, day(n).Add(offset), second)
		if match {
			want = append(want, fusionPairKey{min(a, b), max(a, b)})
		}
	}
	const longest = 10 * time.Hour
	pair(1, 0, 0, window, true)
	pair(2, 0, 0, window+time.Second, false)
	pair(3, time.Hour, 0, window, true)
	pair(4, 0, time.Hour, window, true)
	pair(5, time.Hour, 0, window+time.Second, false)
	// The longest recording decides how far back the search looks.
	pair(6, longest, 2*time.Minute, longest-time.Minute, true)
	pair(7, longest, 2*time.Minute, longest-59*time.Second, false)
	pair(8, longest, time.Hour, longest, false)
	pair(9, longest, 0, window, true)
	recording(foreign, day(1), 0)
	for n := range 300 {
		recording(user, day(20+n), time.Hour)
	}
	slices.SortFunc(want, func(x, y fusionPairKey) int { return strings.Compare(x.a+x.b, y.a+y.b) })

	// Statistics from before these rows can make the table look empty. Reading a
	// whole index then seems as cheap as the range.
	if _, err := setup.Exec(t.Context(), "ANALYZE activities"); err != nil {
		t.Fatal(err)
	}

	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), user)
	maxDurationSec, err := maxFusionDurationSec(ctx, db.Pool, user)
	if err != nil || maxDurationSec != int64(longest.Seconds()) {
		t.Fatalf("longest duration %d, %v", maxDurationSec, err)
	}
	args := []any{user, int64(window.Seconds()), maxDurationSec}
	bounds := func(from, until string) string {
		return strings.NewReplacer("ref.partners_from", from, "ref.partners_until", until).Replace(fusionPairsSQL)
	}
	for _, tc := range []struct {
		name, sql string
		bounded   bool
	}{
		{"columns", fusionPairsSQL, true},
		// The index cannot use the same bounds as expressions over ref.
		{"expressions", bounds(`(ref.started_at - (GREATEST($3::bigint, $2::bigint) * INTERVAL '1 second'))`,
			`GREATEST(COALESCE(ref.eff_end, ref.started_at), ref.started_at + ($2::bigint * INTERVAL '1 second'))`), false},
		{"no bounds", bounds("'-infinity'", "'infinity'"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plans []struct{ Plan fusionPlanNode }
			var got []fusionPairKey
			err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, tc.sql, args...)
				if err != nil {
					return err
				}
				got, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (key fusionPairKey, err error) {
					err = row.Scan(&key.a, &key.b)
					return key, err
				})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off"); err != nil {
					return err
				}
				return tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+tc.sql, args...).Scan(&plans)
			})
			if err != nil || len(plans) != 1 {
				t.Fatalf("list pairs: %v %v", plans, err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("pairs %v, want %v", got, want)
			}
			if tc.name == "no bounds" {
				return
			}
			conds := plans[0].Plan.indexConds("b")
			if len(conds) == 0 {
				t.Fatal("found no scan of the partners")
			}
			for _, cond := range conds {
				if bounded := strings.Contains(cond, "started_at >=") && strings.Contains(cond, "started_at <="); bounded != tc.bounded {
					t.Errorf("index condition %q, bounded by time: want %v", cond, tc.bounded)
				}
			}
		})
	}
}
