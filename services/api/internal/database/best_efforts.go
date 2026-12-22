package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type bestEffortExec interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// ---- Advisory lock helpers (satisfy bestefforts.Store) ----

// Use the pinned session for the entire computation, including effective
// stream reads. A second checkout can deadlock even across different users
// when each worker already holds one connection.
type bestEffortSessionKey struct{ pool *pgxpool.Pool }
type bestEffortSession interface {
	Querier
	Begin(context.Context) (pgx.Tx, error)
}

func (db *DB) bestEffortExecutor(ctx context.Context) bestEffortSession {
	if conn, ok := ctx.Value(bestEffortSessionKey{db.Pool}).(*pgxpool.Conn); ok {
		return conn
	}
	return db.Pool
}

// AcquireBestEffortLock waits for the user's session lock without tying up a
// pool slot between attempts. Use the returned context synchronously until
// unlock, including for stream loads. Never retain it beyond the lock.
func (db *DB) AcquireBestEffortLock(ctx context.Context, userID string) (context.Context, func(), error) {
	backoff := 10 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		conn, err := db.tryBestEffortSession(ctx, userID)
		if err != nil {
			return nil, nil, err
		}
		if conn != nil {
			return context.WithValue(ctx, bestEffortSessionKey{db.Pool}, conn), newBestEffortUnlocker(conn, bestefforts.BestEffortLockKey(userID), userID), nil
		}
		timer := time.NewTimer(backoff + time.Duration(rand.Int64N(int64(backoff/2))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
		if backoff < 80*time.Millisecond {
			backoff *= 2
		}
	}
}

// TryAcquireBestEffortLock attempts one acquisition. Call unlock if acquired.
func (db *DB) TryAcquireBestEffortLock(ctx context.Context, userID string) (func(), bool, error) {
	conn, err := db.tryBestEffortSession(ctx, userID)
	if err != nil || conn == nil {
		return nil, false, err
	}
	return newBestEffortUnlocker(conn, bestefforts.BestEffortLockKey(userID), userID), true, nil
}

func (db *DB) tryBestEffortSession(ctx context.Context, userID string) (*pgxpool.Conn, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection for best effort lock: %w", err)
	}
	var acquired bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", bestefforts.BestEffortLockKey(userID)).Scan(&acquired); err != nil {
		// A cancellation can race with lock acquisition on the server.
		destroyPooledConn(conn)
		return nil, fmt.Errorf("try best effort lock: %w", err)
	}
	if !acquired {
		conn.Release()
		return nil, nil
	}
	return conn, nil
}

func newBestEffortUnlocker(conn *pgxpool.Conn, key int64, userID string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			err := conn.QueryRow(unlockCtx, "SELECT pg_advisory_unlock($1)", key).Scan(&unlocked)
			if err != nil || !unlocked {
				slog.Warn("best_effort advisory unlock failed; closing backend session",
					"user_id", userID, "unlocked", unlocked, "error", err)
				destroyPooledConn(conn)
				return
			}
			conn.Release()
		})
	}
}

// DeleteOrphanedBestEfforts removes best_efforts rows for the user whose
// activity_id is NOT in keepActivityIDs. Called by RecalcAll after upserting
// all currently eligible activities to purge stale rows without ever leaving
// the table empty.
func (db *DB) DeleteOrphanedBestEfforts(ctx context.Context, userID string, keepActivityIDs []string) error {
	recordGroups := bestefforts.RecordGroups()
	validSportGroups := make([]string, 0, len(recordGroups))
	for _, group := range recordGroups {
		validSportGroups = append(validSportGroups, group.Key)
	}
	_, err := db.bestEffortExecutor(ctx).Exec(ctx,
		`DELETE FROM best_efforts
		 WHERE user_id = $1
		   AND (
		       activity_id != ALL($2::uuid[])
		       OR sport_group != ALL($3::text[])
		   )`,
		userID, keepActivityIDs, validSportGroups,
	)
	if err != nil {
		return fmt.Errorf("delete orphaned best efforts: %w", err)
	}
	return nil
}

// BestEffort represents a single computed best effort record.
type BestEffort struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	ActivityID     string    `json:"activity_id"`
	Category       string    `json:"category"`
	SportGroup     string    `json:"sport_group"`
	ElapsedTimeS   *int      `json:"elapsed_time_s,omitempty"`
	ValueNumeric   *float64  `json:"value_numeric,omitempty"`
	AchievedAt     time.Time `json:"achieved_at"`
	StreamStartIdx *int      `json:"stream_start_idx,omitempty"`
	StreamEndIdx   *int      `json:"stream_end_idx,omitempty"`
	Suspicious     bool      `json:"suspicious"`
}

// BestEffortRanked is a BestEffort with a rank within the user's sport group and category.
// Percentile is optionally populated by getEffortPercentiles (omitted when < 5 efforts exist).
type BestEffortRanked struct {
	BestEffort
	Rank       int      `json:"rank"`
	Percentile *float64 `json:"percentile,omitempty"`
}

func batchUpsertBestEfforts(ctx context.Context, exec bestEffortExec, records []BestEffort) error {
	if len(records) == 0 {
		return nil
	}

	ids := make([]string, len(records))
	userIDs := make([]string, len(records))
	activityIDs := make([]string, len(records))
	categories := make([]string, len(records))
	sportGroups := make([]string, len(records))
	elapsedTimes := make([]*int, len(records))
	valueNumerics := make([]*float64, len(records))
	achievedAts := make([]time.Time, len(records))
	startIdxs := make([]*int, len(records))
	endIdxs := make([]*int, len(records))
	suspiciouses := make([]bool, len(records))

	for i, r := range records {
		ids[i] = r.ID
		userIDs[i] = r.UserID
		activityIDs[i] = r.ActivityID
		categories[i] = r.Category
		sportGroups[i] = r.SportGroup
		elapsedTimes[i] = r.ElapsedTimeS
		valueNumerics[i] = r.ValueNumeric
		achievedAts[i] = r.AchievedAt
		startIdxs[i] = r.StreamStartIdx
		endIdxs[i] = r.StreamEndIdx
		suspiciouses[i] = r.Suspicious
	}

	_, err := exec.Exec(ctx,
		`INSERT INTO best_efforts
		    (id, user_id, activity_id, category, sport_group,
		     elapsed_time_s, value_numeric, achieved_at,
		     stream_start_idx, stream_end_idx, suspicious)
		 SELECT * FROM UNNEST(
		     $1::uuid[], $2::uuid[], $3::uuid[], $4::text[], $5::text[],
		     $6::int[], $7::double precision[], $8::timestamptz[],
		     $9::int[], $10::int[], $11::bool[]
		 )
		 ON CONFLICT (activity_id, category, sport_group) DO UPDATE SET
		     user_id          = EXCLUDED.user_id,
		     elapsed_time_s   = EXCLUDED.elapsed_time_s,
		     value_numeric    = EXCLUDED.value_numeric,
		     achieved_at      = EXCLUDED.achieved_at,
		     stream_start_idx = EXCLUDED.stream_start_idx,
		     stream_end_idx   = EXCLUDED.stream_end_idx,
		     suspicious       = EXCLUDED.suspicious`,
		ids, userIDs, activityIDs, categories, sportGroups,
		elapsedTimes, valueNumerics, achievedAts,
		startIdxs, endIdxs, suspiciouses,
	)
	if err != nil {
		return fmt.Errorf("batch upsert best efforts: %w", err)
	}
	return nil
}

func (db *DB) ReplaceBestEffortsForActivities(ctx context.Context, userID string, activityIDs []string, records []bestefforts.BestEffortRecord) error {
	activityIDs = bestEffortReplacementActivityIDs(activityIDs)
	if len(activityIDs) == 0 {
		return nil
	}
	if err := validateBestEffortReplacementRecords(userID, activityIDs, records); err != nil {
		return err
	}

	tx, err := db.bestEffortExecutor(ctx).Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin replace best efforts: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`DELETE FROM best_efforts WHERE user_id = $1 AND activity_id = ANY($2::uuid[])`,
		userID,
		activityIDs,
	); err != nil {
		return fmt.Errorf("delete replaced best efforts: %w", err)
	}

	bes := make([]BestEffort, len(records))
	for i, r := range records {
		bes[i] = BestEffort{
			ID:             r.ID,
			UserID:         r.UserID,
			ActivityID:     r.ActivityID,
			Category:       r.Category,
			SportGroup:     r.SportGroup,
			ElapsedTimeS:   r.ElapsedTimeS,
			ValueNumeric:   r.ValueNumeric,
			AchievedAt:     r.AchievedAt,
			StreamStartIdx: r.StreamStartIdx,
			StreamEndIdx:   r.StreamEndIdx,
			Suspicious:     r.Suspicious,
		}
	}
	if err := batchUpsertBestEfforts(ctx, tx, bes); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit replace best efforts: %w", err)
	}
	return nil
}

func bestEffortReplacementActivityIDs(activityIDs []string) []string {
	seen := make(map[string]bool, len(activityIDs))
	out := make([]string, 0, len(activityIDs))
	for _, activityID := range activityIDs {
		if activityID == "" || seen[activityID] {
			continue
		}
		seen[activityID] = true
		out = append(out, activityID)
	}
	return out
}

func validateBestEffortReplacementRecords(userID string, activityIDs []string, records []bestefforts.BestEffortRecord) error {
	allowedActivityIDs := make(map[string]bool, len(activityIDs))
	for _, activityID := range activityIDs {
		allowedActivityIDs[activityID] = true
	}
	for _, record := range records {
		if record.UserID != userID {
			return fmt.Errorf("best effort replacement record user %q outside requested user %q", record.UserID, userID)
		}
		if !allowedActivityIDs[record.ActivityID] {
			return fmt.Errorf("best effort replacement record activity %q outside delete scope", record.ActivityID)
		}
	}
	return nil
}

// DeleteBestEffortsForActivity removes all best effort records for a single activity.
func (db *DB) DeleteBestEffortsForActivity(ctx context.Context, userID, activityID string) error {
	_, err := db.bestEffortExecutor(ctx).Exec(ctx,
		`DELETE FROM best_efforts WHERE user_id = $1 AND activity_id = $2`,
		userID,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("delete best efforts for activity: %w", err)
	}
	return nil
}

// rankingOrderExpr is the ORDER BY clause shared by all ranking queries.
// TypeTimeLower categories have elapsed_time_s set, TypeValueHigher have value_numeric.
const rankingOrderExpr = `
	CASE WHEN be.elapsed_time_s IS NOT NULL THEN be.elapsed_time_s END ASC NULLS LAST,
	CASE WHEN be.value_numeric  IS NOT NULL THEN be.value_numeric  END DESC NULLS LAST`

const sharedBestEffortActivityEligibilitySQL = `
		      AND NOT COALESCE(%s.exclude_from_stats, false)
		      AND NOT COALESCE(%s.is_group_secondary, false)
		      AND NOT EXISTS (SELECT 1 FROM public.activity_fusion_memberships m WHERE m.source_id = %s.id)
		      AND (%s.num_sessions IS NULL OR %s.num_sessions <= 1)`

func bestEffortActivityEligibilitySQL(activityAlias string) string {
	return fmt.Sprintf(
		sharedBestEffortActivityEligibilitySQL,
		activityAlias,
		activityAlias,
		activityAlias,
		activityAlias,
		activityAlias,
	)
}

// ErrBestEffortNearMissRead distinguishes a required near-miss query failure.
var ErrBestEffortNearMissRead = errors.New("get near misses")

// ActivityBestEffortDetail contains the ranked and near-miss results, with
// percentiles loaded only when ranked results exist.
type ActivityBestEffortDetail struct {
	Ranked          []BestEffortRanked
	NearMisses      []NearMiss
	Percentiles     map[string]float64
	PercentileError error
}

// GetOwnedActivityBestEffortDetail reads the same account's ranking pool and
// target results in one read-only snapshot. An inaccessible or absent activity
// yields the same empty result as an activity with no stored efforts.
func (db *DB) GetOwnedActivityBestEffortDetail(ctx context.Context, userID, activityID string) (ActivityBestEffortDetail, error) {
	var result ActivityBestEffortDetail
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, options, "", func(tx pgx.Tx, accountID string) error {
		var err error
		result.Ranked, err = getBestEffortsForActivity(ctx, tx, activityID, accountID)
		if err != nil {
			return err
		}
		result.NearMisses, err = getNearMisses(ctx, tx, activityID, accountID)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBestEffortNearMissRead, err)
		}
		if len(result.Ranked) == 0 {
			return nil
		}
		var percentiles map[string]float64
		result.PercentileError, err = runReadSavepoint(ctx, tx, func(sp pgx.Tx) error {
			var readErr error
			percentiles, readErr = getEffortPercentiles(ctx, sp, activityID, accountID)
			return readErr
		})
		if err == nil && result.PercentileError == nil {
			result.Percentiles = percentiles
		}
		return err
	})
	if err != nil {
		return ActivityBestEffortDetail{}, err
	}
	return result, nil
}

// GetBestEffortsForActivity ranks the activity's stored efforts for the worker.
// The worker must keep its pinned connection while holding the advisory lock.
//
// Eligibility guards applied to ranked activities:
//
//	(activities use hard delete — ON DELETE CASCADE handles cleanup)
//	- sharedBestEffortActivityEligibilitySQL
//	- No active best_effort_exclusions for (user, activity, category OR '__all__')
//
// Only ranks 1–3 are returned.
func (db *DB) GetBestEffortsForActivity(ctx context.Context, activityID, userID string) ([]BestEffortRanked, error) {
	return getBestEffortsForActivity(ctx, db.bestEffortExecutor(ctx), activityID, userID)
}

func getBestEffortsForActivity(ctx context.Context, q dbQueryer, activityID, userID string) ([]BestEffortRanked, error) {
	rows, err := q.Query(ctx,
		`WITH ranked AS (
		    SELECT
		        be.id,
		        be.user_id,
		        be.activity_id,
		        be.category,
		        be.sport_group,
		        be.elapsed_time_s,
		        be.value_numeric,
		        be.achieved_at,
		        be.stream_start_idx,
		        be.stream_end_idx,
		        be.suspicious,
		        ROW_NUMBER() OVER (
		            PARTITION BY be.user_id, be.sport_group, be.category
		            ORDER BY `+rankingOrderExpr+`
		        ) AS rank
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $2
`+bestEffortActivityEligibilitySQL("a")+`
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id    = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND (exc.category  = '__all__' OR exc.category = be.category)
		      )
		)
		SELECT
		    id, user_id, activity_id, category, sport_group,
		    elapsed_time_s, value_numeric, achieved_at,
		    stream_start_idx, stream_end_idx, suspicious, rank
		FROM ranked
		WHERE activity_id = $1
		  AND rank <= 3
		ORDER BY category, rank`,
		activityID, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get best efforts for activity: %w", err)
	}
	defer rows.Close()

	return scanBestEffortRanked(rows)
}

// GetBestEffortPersonalRecords returns the top-N best effort records for a user
// across all activities, optionally filtered by sport group and time window.
//
// sportGroup may be empty to include all sport groups.
// achievedAfter / achievedBefore may be nil to disable the time filter.
func (db *DB) GetBestEffortPersonalRecords(
	ctx context.Context,
	userID, sportGroup string,
	topN int,
	achievedAfter, achievedBefore *time.Time,
) ([]BestEffortRanked, error) {
	var result []BestEffortRanked
	err := db.withRequestTxOptions(ctx, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, "", func(tx pgx.Tx, accountID string) error {
		var err error
		result, err = getBestEffortPersonalRecords(ctx, tx, accountID, sportGroup, topN, achievedAfter, achievedBefore)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func getBestEffortPersonalRecords(ctx context.Context, q dbQueryer, userID string, sportGroup string, topN int, achievedAfter, achievedBefore *time.Time) ([]BestEffortRanked, error) {
	rows, err := q.Query(ctx,
		`WITH ranked AS (
		    SELECT
		        be.id,
		        be.user_id,
		        be.activity_id,
		        be.category,
		        be.sport_group,
		        be.elapsed_time_s,
		        be.value_numeric,
		        be.achieved_at,
		        be.stream_start_idx,
		        be.stream_end_idx,
		        be.suspicious,
		        ROW_NUMBER() OVER (
		            PARTITION BY be.user_id, be.sport_group, be.category
		            ORDER BY `+rankingOrderExpr+`
		        ) AS rank
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $1
		      AND ($2::text = '' OR be.sport_group = $2)
		      AND ($4::timestamptz IS NULL OR be.achieved_at >= $4)
		      AND ($5::timestamptz IS NULL OR be.achieved_at <  $5)
`+bestEffortActivityEligibilitySQL("a")+`
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id     = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND (exc.category   = '__all__' OR exc.category = be.category)
		      )
		)
		SELECT
		    id, user_id, activity_id, category, sport_group,
		    elapsed_time_s, value_numeric, achieved_at,
		    stream_start_idx, stream_end_idx, suspicious, rank
		FROM ranked
		WHERE rank <= $3
		ORDER BY sport_group, category, rank`,
		userID, sportGroup, topN, achievedAfter, achievedBefore,
	)
	if err != nil {
		return nil, fmt.Errorf("get personal records: %w", err)
	}
	defer rows.Close()

	return scanBestEffortRanked(rows)
}

// UpsertBestEffortExclusion marks an activity's best effort (or all efforts if
// category is "__all__") as excluded from ranking for the given user.
// Duplicate inserts are silently ignored.
func (db *DB) UpsertBestEffortExclusion(ctx context.Context, userID, activityID, category string) error {
	return db.withRequestTx(ctx, userID, func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, activityID, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO public.best_effort_exclusions (user_id, activity_id, category)
			 VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, accountID, activityID, category); err != nil {
				return fmt.Errorf("upsert best effort exclusion: %w", err)
			}
			return nil
		})(tx, accountID)
	})
}

// BestEffortExclusion represents a single exclusion record for the authenticated user.
type BestEffortExclusion struct {
	ActivityID string    `json:"activity_id"`
	Category   string    `json:"category"`
	CreatedAt  time.Time `json:"created_at"`
}

// GetBestEffortExclusions returns all exclusion records for a user, newest first.
func (db *DB) GetBestEffortExclusions(ctx context.Context, userID string) ([]BestEffortExclusion, error) {
	var result []BestEffortExclusion
	err := db.withRequestTxOptions(ctx, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, "", func(tx pgx.Tx, accountID string) error {
		var err error
		result, err = getBestEffortExclusions(ctx, tx, accountID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func getBestEffortExclusions(ctx context.Context, q dbQueryer, userID string) ([]BestEffortExclusion, error) {
	rows, err := q.Query(ctx,
		`SELECT activity_id, category, created_at
		 FROM public.best_effort_exclusions
		 WHERE user_id = $1
		 ORDER BY created_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get best effort exclusions: %w", err)
	}
	defer rows.Close()

	var results []BestEffortExclusion
	for rows.Next() {
		var e BestEffortExclusion
		if err := rows.Scan(&e.ActivityID, &e.Category, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan best effort exclusion: %w", err)
		}
		results = append(results, e)
	}
	if results == nil {
		results = []BestEffortExclusion{}
	}
	return results, rows.Err()
}

// DeleteBestEffortExclusion removes an exclusion so the effort is ranked again.
func (db *DB) DeleteBestEffortExclusion(ctx context.Context, userID, activityID, category string) error {
	return db.withRequestTx(ctx, userID, func(tx pgx.Tx, accountID string) error {
		if _, err := tx.Exec(ctx, `DELETE FROM public.best_effort_exclusions
		 WHERE user_id = $1 AND activity_id = $2 AND category = $3`, accountID, activityID, category); err != nil {
			return fmt.Errorf("delete best effort exclusion: %w", err)
		}
		return nil
	})
}

// GetBestEffortRecalcIDs returns the IDs of all activities eligible for best
// effort computation for a user, in chronological order (started_at ASC).
//
// NOTE: RecalcAll uses GetBestEffortRecalcActivities (returns full ActivityInfo,
// eliminates N+1). This function is retained as a lightweight alternative for
// callers that only need IDs (e.g. counting eligible activities).
//
// Excluded activities: deleted, excluded_from_stats, group secondaries, fusion sources.
func (db *DB) GetBestEffortRecalcIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM activities
		 WHERE user_id = $1
`+bestEffortActivityEligibilitySQL("activities")+`
		 ORDER BY started_at ASC, id ASC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get best effort recalc ids: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan recalc id: %w", err)
		}
		ids = append(ids, id)
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, rows.Err()
}

// GetBestEffortRecalcActivities returns all activities eligible for best effort
// computation for a user with full ActivityInfo, in chronological order.
// This combines the logic of GetBestEffortRecalcIDs + GetBestEffortActivityInfo
// into a single query, eliminating the N+1 pattern in RecalcAll.
func (db *DB) GetBestEffortRecalcActivities(ctx context.Context, userID string) ([]bestefforts.ActivityInfo, error) {
	rows, err := db.bestEffortExecutor(ctx).Query(ctx,
		`SELECT
		     a.id,
		     a.user_id,
		     a.sport_type,
		     COALESCE(a.sub_type, ''),
		     COALESCE(a.is_indoor, false),
		     COALESCE(a.is_virtual, false),
		     COALESCE(a.is_electric, false),
		     a.started_at,
		     COALESCE(a.distance_m, 0),
		     COALESCE(a.elevation_gain_m, 0),
		     COALESCE(a.elapsed_time_s, 0),
		     COALESCE(cl.biggest_climb, 0)
		 FROM activities a
		 LEFT JOIN LATERAL (
		     SELECT MAX(elevation_gain_m) AS biggest_climb
		     FROM activity_climbs
		     WHERE activity_id = a.id
		 ) cl ON true
		 WHERE a.user_id = $1
`+bestEffortActivityEligibilitySQL("a")+`
		 ORDER BY a.started_at ASC, a.id ASC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get best effort recalc activities: %w", err)
	}
	defer rows.Close()

	var activities []bestefforts.ActivityInfo
	for rows.Next() {
		var info bestefforts.ActivityInfo
		if err := rows.Scan(
			&info.ID,
			&info.UserID,
			&info.SportType,
			&info.SubType,
			&info.IsIndoor,
			&info.IsVirtual,
			&info.IsElectric,
			&info.StartedAt,
			&info.DistanceM,
			&info.ElevationGainM,
			&info.ElapsedTimeS,
			&info.BiggestClimbM,
		); err != nil {
			return nil, fmt.Errorf("scan best effort recalc activity: %w", err)
		}
		activities = append(activities, info)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if activities == nil {
		return []bestefforts.ActivityInfo{}, nil
	}
	// One context query for the whole run; the sources are read after the
	// list rows are closed.
	rows.Close()
	ids := make([]string, len(activities))
	for i := range activities {
		ids[i] = activities[i].ID
	}
	sources, err := LoadEffectiveStreamSources(ctx, db.bestEffortExecutor(ctx), ids)
	if err != nil {
		return nil, fmt.Errorf("get best effort recalc activities: %w", err)
	}
	for i := range activities {
		if src, ok := sources[activities[i].ID]; ok {
			activities[i].Effective = src
		} else {
			activities[i].Effective = model.EffectiveStreamSources{ActivityID: activities[i].ID}
		}
	}
	return activities, nil
}

// GetBestEffortActivityInfo loads the activity metadata required to compute
// best efforts for a single activity.
func (db *DB) GetBestEffortActivityInfo(ctx context.Context, activityID string) (*bestefforts.ActivityInfo, error) {
	row := db.bestEffortExecutor(ctx).QueryRow(ctx,
		`SELECT
		     a.id,
		     a.user_id,
		     a.sport_type,
		     COALESCE(a.sub_type, ''),
		     COALESCE(a.is_indoor, false),
		     COALESCE(a.is_virtual, false),
		     COALESCE(a.is_electric, false),
		     a.started_at,
		     COALESCE(a.distance_m, 0),
		     COALESCE(a.elevation_gain_m, 0),
		     COALESCE(a.elapsed_time_s, 0),
		     COALESCE(cl.biggest_climb, 0)
		 FROM activities a
		 LEFT JOIN LATERAL (
		     SELECT MAX(elevation_gain_m) AS biggest_climb
		     FROM activity_climbs
		     WHERE activity_id = a.id
		 ) cl ON true
		 WHERE a.id = $1
`+bestEffortActivityEligibilitySQL("a")+``,
		activityID,
	)
	var info bestefforts.ActivityInfo
	err := row.Scan(
		&info.ID,
		&info.UserID,
		&info.SportType,
		&info.SubType,
		&info.IsIndoor,
		&info.IsVirtual,
		&info.IsElectric,
		&info.StartedAt,
		&info.DistanceM,
		&info.ElevationGainM,
		&info.ElapsedTimeS,
		&info.BiggestClimbM,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get best effort activity info: %w", err)
	}
	return &info, nil
}

// GetBestEffortsForActivityRec returns ranked best efforts as bestefforts.BestEffortRankedRecord
// slices, satisfying bestefforts.Store without a direct import from service.go.
func (db *DB) GetBestEffortsForActivityRec(ctx context.Context, activityID, userID string) ([]bestefforts.BestEffortRankedRecord, error) {
	ranked, err := db.GetBestEffortsForActivity(ctx, activityID, userID)
	if err != nil {
		return nil, err
	}
	out := make([]bestefforts.BestEffortRankedRecord, len(ranked))
	for i, r := range ranked {
		out[i] = bestefforts.BestEffortRankedRecord{
			ID:             r.ID,
			UserID:         r.UserID,
			ActivityID:     r.ActivityID,
			Category:       r.Category,
			SportGroup:     r.SportGroup,
			ElapsedTimeS:   r.ElapsedTimeS,
			ValueNumeric:   r.ValueNumeric,
			AchievedAt:     r.AchievedAt,
			StreamStartIdx: r.StreamStartIdx,
			StreamEndIdx:   r.StreamEndIdx,
			Suspicious:     r.Suspicious,
			Rank:           r.Rank,
		}
	}
	return out, nil
}

// NearMiss describes a best effort from an activity that narrowly missed the
// user's current personal record for that category.
type NearMiss struct {
	Category    string   `json:"category"`
	SportGroup  string   `json:"sport_group"`
	DiffSeconds int      `json:"diff_seconds,omitempty"` // for time-based PRs (dist / hm)
	DiffWatts   float64  `json:"diff_watts,omitempty"`   // for power PRs
	PRTimeS     *int     `json:"pr_time_s,omitempty"`
	PRWatts     *float64 `json:"pr_watts,omitempty"`
}

// getNearMisses returns the efforts from activityID that almost beat the user's
// current PR (rank=1) for each category / sport-group combination.
//
// Near-miss thresholds:
//   - Time-based: effort is within LEAST(pr_time * 0.02, 30) seconds of the PR.
//   - Power-based: effort is within pr_watts * 0.02 watts below the PR.
//
// The same eligibility guards used in GetBestEffortsForActivity apply to the
// pool of ranked activities that determine the current PR.
func getNearMisses(ctx context.Context, q dbQueryer, activityID, userID string) ([]NearMiss, error) {
	rows, err := q.Query(ctx,
		`WITH current_prs AS (
		    -- Rank-1 effort per (user, category, sport_group), excluding the
		    -- target activity so that an activity cannot be compared with itself.
		    SELECT DISTINCT ON (be.category, be.sport_group)
		        be.category,
		        be.sport_group,
		        be.elapsed_time_s  AS pr_time_s,
		        be.value_numeric   AS pr_watts
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $2
		      AND be.activity_id <> $1
`+bestEffortActivityEligibilitySQL("a")+`
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id     = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND (exc.category   = '__all__' OR exc.category = be.category)
		      )
		    ORDER BY
		        be.category,
		        be.sport_group,
		        CASE WHEN be.elapsed_time_s IS NOT NULL THEN be.elapsed_time_s END ASC NULLS LAST,
		        CASE WHEN be.value_numeric  IS NOT NULL THEN be.value_numeric  END DESC NULLS LAST
		),
		my_efforts AS (
		    SELECT
		        be.category,
		        be.sport_group,
		        be.elapsed_time_s,
		        be.value_numeric
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.activity_id = $1
		      AND be.user_id     = $2
`+bestEffortActivityEligibilitySQL("a")+`
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id     = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND (exc.category   = '__all__' OR exc.category = be.category)
		      )
		)
		SELECT
		    me.category,
		    me.sport_group,
		    -- time-based near-miss: elapsed_time_s set, effort is slower than PR but within threshold
		    CASE
		        WHEN me.elapsed_time_s IS NOT NULL
		             AND pr.pr_time_s   IS NOT NULL
		             AND me.elapsed_time_s > pr.pr_time_s
		             AND (me.elapsed_time_s - pr.pr_time_s) <= LEAST(pr.pr_time_s * 0.02, 30)
		        THEN (me.elapsed_time_s - pr.pr_time_s)
		    END AS diff_seconds,
		    -- power-based near-miss: value_numeric set, effort is lower than PR but within threshold
		    CASE
		        WHEN me.value_numeric IS NOT NULL
		             AND pr.pr_watts   IS NOT NULL
		             AND me.value_numeric < pr.pr_watts
		             AND (pr.pr_watts - me.value_numeric) <= pr.pr_watts * 0.02
		        THEN (pr.pr_watts - me.value_numeric)
		    END AS diff_watts,
		    pr.pr_time_s,
		    pr.pr_watts
		FROM my_efforts me
		JOIN current_prs pr
		    ON pr.category   = me.category
		   AND pr.sport_group = me.sport_group
		WHERE
		    -- time-based near-miss
		    (
		        me.elapsed_time_s IS NOT NULL
		        AND pr.pr_time_s   IS NOT NULL
		        AND me.elapsed_time_s > pr.pr_time_s
		        AND (me.elapsed_time_s - pr.pr_time_s) <= LEAST(pr.pr_time_s * 0.02, 30)
		    )
		    OR
		    -- power-based near-miss
		    (
		        me.value_numeric IS NOT NULL
		        AND pr.pr_watts   IS NOT NULL
		        AND me.value_numeric < pr.pr_watts
		        AND (pr.pr_watts - me.value_numeric) <= pr.pr_watts * 0.02
		    )
		ORDER BY me.category, me.sport_group`,
		activityID, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get near misses: %w", err)
	}
	defer rows.Close()

	var results []NearMiss
	for rows.Next() {
		var nm NearMiss
		var diffSecondsRaw *int
		var diffWattsRaw *float64
		if err := rows.Scan(
			&nm.Category,
			&nm.SportGroup,
			&diffSecondsRaw,
			&diffWattsRaw,
			&nm.PRTimeS,
			&nm.PRWatts,
		); err != nil {
			return nil, fmt.Errorf("scan near miss: %w", err)
		}
		if diffSecondsRaw != nil {
			nm.DiffSeconds = *diffSecondsRaw
		}
		if diffWattsRaw != nil {
			nm.DiffWatts = *diffWattsRaw
		}
		results = append(results, nm)
	}
	if results == nil {
		results = []NearMiss{}
	}
	return results, rows.Err()
}

// EffortPercentileKey builds the composite map key used by getEffortPercentiles
// results. Both the DB scan and handler merge code MUST use this helper to keep
// the encoding consistent.
func EffortPercentileKey(category, sportGroup string) string {
	return category + ":" + sportGroup
}

// getEffortPercentiles computes the PERCENT_RANK for each best effort belonging
// to activityID within the user's full eligible pool (same eligibility guards as
// GetBestEffortsForActivity). Categories with fewer than 5 eligible efforts are
// omitted — the percentile is not meaningful with too small a sample.
//
// Returns a map keyed by EffortPercentileKey(category, sportGroup) → percentile
// (0.0 = worst, 1.0 = best).
// For time-based efforts lower is better, for value-based higher is better;
// PERCENT_RANK is inverted so that 1.0 always means "best in pool".
func getEffortPercentiles(ctx context.Context, q dbQueryer, activityID, userID string) (map[string]float64, error) {
	rows, err := q.Query(ctx,
		`WITH eligible AS (
		    SELECT
		        be.category,
		        be.sport_group,
		        be.activity_id,
		        be.elapsed_time_s,
		        be.value_numeric
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $1
		      AND (be.elapsed_time_s IS NOT NULL OR be.value_numeric IS NOT NULL)
`+bestEffortActivityEligibilitySQL("a")+`
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions ex
		          WHERE ex.user_id     = be.user_id
		            AND ex.activity_id = be.activity_id
		            AND (ex.category   = '__all__' OR ex.category = be.category)
		      )
		),
		counts AS (
		    SELECT category, sport_group, COUNT(*) AS cnt
		    FROM eligible
		    GROUP BY category, sport_group
		),
		ranked AS (
		    SELECT
		        e.category,
		        e.sport_group,
		        e.activity_id,
		        -- PERCENT_RANK: 0.0 = worst rank, 1.0 = best rank.
		        -- For time-based (lower elapsed = better) we order ASC, which
		        -- gives rank 0 to the slowest; we invert with (1 - pct_rank).
		        -- For value-based (higher value = better) we order DESC, which
		        -- gives rank 0 to the lowest; we invert with (1 - pct_rank).
		        1.0 - PERCENT_RANK() OVER (
		            PARTITION BY e.category, e.sport_group
		            ORDER BY
		                CASE WHEN e.elapsed_time_s IS NOT NULL THEN e.elapsed_time_s END ASC  NULLS LAST,
		                CASE WHEN e.value_numeric  IS NOT NULL THEN e.value_numeric  END DESC NULLS LAST
		        ) AS pct_rank
		    FROM eligible e
		)
		SELECT r.category, r.sport_group, r.pct_rank
		FROM ranked r
		JOIN counts c ON c.category = r.category AND c.sport_group = r.sport_group
		WHERE r.activity_id = $2
		  AND c.cnt >= 5`,
		userID, activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get effort percentiles: %w", err)
	}
	defer rows.Close()

	result := make(map[string]float64)
	for rows.Next() {
		var category, sportGroup string
		var pctRank float64
		if err := rows.Scan(&category, &sportGroup, &pctRank); err != nil {
			return nil, fmt.Errorf("scan effort percentile: %w", err)
		}
		result[EffortPercentileKey(category, sportGroup)] = pctRank
	}
	return result, rows.Err()
}

// PRHistoryEntry is a single row in the PR progression timeline for a given
// (user, category, sport_group) triple, ordered chronologically.
// Rank is the all-time performance rank at that point in history (window
// function over the full eligible pool, not incremental).
type PRHistoryEntry struct {
	ActivityID   string    `json:"activity_id"`
	AchievedAt   time.Time `json:"achieved_at"`
	ElapsedTimeS *float64  `json:"elapsed_time_s,omitempty"`
	ValueNumeric *float64  `json:"value_numeric,omitempty"`
	Rank         int       `json:"rank"`
}

// GetPRHistory returns up to 200 best effort rows for the given
// (userID, category, sportGroup) triple, ordered chronologically by
// activity start time. Each row includes an all-time performance rank
// computed via a window function over the full eligible pool.
//
// Eligibility guards match GetBestEffortsForActivity:
//   - sharedBestEffortActivityEligibilitySQL
//   - No active best_effort_exclusions for (user, activity, category OR '__all__')
func (db *DB) GetPRHistory(ctx context.Context, userID, category, sportGroup string) ([]PRHistoryEntry, error) {
	var result []PRHistoryEntry
	err := db.withRequestTxOptions(ctx, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, "", func(tx pgx.Tx, accountID string) error {
		var err error
		result, err = getPRHistory(ctx, tx, accountID, category, sportGroup)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func getPRHistory(ctx context.Context, q dbQueryer, userID string, category, sportGroup string) ([]PRHistoryEntry, error) {
	rows, err := q.Query(ctx,
		`SELECT be.activity_id,
		        a.started_at AS achieved_at,
		        be.elapsed_time_s::double precision,
		        be.value_numeric,
		        RANK() OVER (
		            ORDER BY
		                CASE WHEN be.elapsed_time_s IS NOT NULL THEN be.elapsed_time_s END ASC NULLS LAST,
		                CASE WHEN be.value_numeric  IS NOT NULL THEN be.value_numeric  END DESC NULLS LAST
		        ) AS rank
		 FROM public.best_efforts be
		 JOIN public.activities a ON a.id = be.activity_id
		 WHERE be.user_id    = $1
		   AND be.category   = $2
		   AND be.sport_group = $3
`+bestEffortActivityEligibilitySQL("a")+`
		   AND NOT EXISTS (
		       SELECT 1 FROM public.best_effort_exclusions exc
		       WHERE exc.user_id     = be.user_id
		         AND exc.activity_id = be.activity_id
		         AND (exc.category   = '__all__' OR exc.category = be.category)
		   )
		 ORDER BY a.started_at ASC
		 LIMIT 200`,
		userID, category, sportGroup,
	)
	if err != nil {
		return nil, fmt.Errorf("get pr history: %w", err)
	}
	defer rows.Close()

	var results []PRHistoryEntry
	for rows.Next() {
		var e PRHistoryEntry
		if err := rows.Scan(
			&e.ActivityID,
			&e.AchievedAt,
			&e.ElapsedTimeS,
			&e.ValueNumeric,
			&e.Rank,
		); err != nil {
			return nil, fmt.Errorf("scan pr history entry: %w", err)
		}
		results = append(results, e)
	}
	if results == nil {
		results = []PRHistoryEntry{}
	}
	return results, rows.Err()
}

// scanBestEffortRanked is a shared helper that drains pgx rows into a slice of
// BestEffortRanked values. The caller is responsible for closing rows.
func scanBestEffortRanked(rows pgx.Rows) ([]BestEffortRanked, error) {
	var results []BestEffortRanked
	for rows.Next() {
		var r BestEffortRanked
		if err := rows.Scan(
			&r.ID,
			&r.UserID,
			&r.ActivityID,
			&r.Category,
			&r.SportGroup,
			&r.ElapsedTimeS,
			&r.ValueNumeric,
			&r.AchievedAt,
			&r.StreamStartIdx,
			&r.StreamEndIdx,
			&r.Suspicious,
			&r.Rank,
		); err != nil {
			return nil, fmt.Errorf("scan best effort ranked: %w", err)
		}
		results = append(results, r)
	}
	if results == nil {
		results = []BestEffortRanked{}
	}
	return results, rows.Err()
}
