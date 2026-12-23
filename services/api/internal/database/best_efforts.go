package database

import (
	"context"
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
// Percentile is set in the activity detail when at least minEffortsForPercentile efforts exist.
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

// bestEffortPerformanceOrderSQL sorts the rows of best_efforts "be" within one
// category and sport group from best to worst: time categories by
// elapsed_time_s, power by value_numeric at the same duration, superlatives by
// value_numeric alone. Rows that compare equal are the same performance.
const bestEffortPerformanceOrderSQL = `be.elapsed_time_s ASC NULLS LAST, ` + bestEffortValueOrderSQL

const bestEffortValueOrderSQL = `be.value_numeric DESC NULLS LAST`

// bestEffortRankingOrderSQL gives every effort its own rank. Of equal
// performances the earlier one ranks first, as nobody had beaten it.
const bestEffortRankingOrderSQL = bestEffortPerformanceOrderSQL + bestEffortTieOrderSQL

const bestEffortTieOrderSQL = `, be.achieved_at ASC, be.activity_id ASC`

// bestEffortUntimedRankingOrderSQL is bestEffortRankingOrderSQL for efforts
// that all have the same elapsed time or none.
const bestEffortUntimedRankingOrderSQL = bestEffortValueOrderSQL + bestEffortTieOrderSQL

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

// bestEffortPoolFilterSQL limits best_efforts "be" joined with activities "a"
// to the efforts that count for rankings and comparisons: the activity is
// eligible and the user has not excluded the effort, alone or with '__all__'.
func bestEffortPoolFilterSQL() string {
	return bestEffortActivityEligibilitySQL("a") + `
		      AND NOT EXISTS (
		          SELECT 1 FROM public.best_effort_exclusions exc
		          WHERE exc.user_id     = be.user_id
		            AND exc.activity_id = be.activity_id
		            AND (exc.category   = '__all__' OR exc.category = be.category)
		      )`
}

// bestEffortColumnsSQL lists the columns of best_efforts "be" that make up a
// BestEffort, in the order of its fields.
const bestEffortColumnsSQL = `be.id, be.user_id, be.activity_id, be.category, be.sport_group,
		        be.elapsed_time_s, be.value_numeric, be.achieved_at,
		        be.stream_start_idx, be.stream_end_idx, be.suspicious`

const (
	// bestEffortRankLimit is the last rank shown for an activity.
	bestEffortRankLimit = 3
	// minEffortsForPercentile is the smallest pool in which a percentile says
	// something about an effort.
	minEffortsForPercentile = 5
)

// ActivityBestEffortDetail contains the ranked and near-miss results.
// Percentiles covers the ranked results.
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
		placed, err := placeActivityBestEfforts(ctx, tx, activityID, accountID)
		if err != nil {
			return err
		}
		result.Ranked = rankedBestEfforts(placed)
		result.NearMisses = nearMisses(placed)
		if len(result.Ranked) == 0 {
			return nil
		}
		var percentiles map[string]float64
		result.PercentileError, err = runReadSavepoint(ctx, tx, func(sp pgx.Tx) error {
			var readErr error
			percentiles, readErr = getEffortPercentiles(ctx, sp, placed, accountID)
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
// Only efforts in bestEffortPoolFilterSQL with a rank up to
// bestEffortRankLimit are returned.
func (db *DB) GetBestEffortsForActivity(ctx context.Context, activityID, userID string) ([]BestEffortRanked, error) {
	placed, err := placeActivityBestEfforts(ctx, db.bestEffortExecutor(ctx), activityID, userID)
	if err != nil {
		return nil, err
	}
	return rankedBestEfforts(placed), nil
}

// placedBestEffort is one effort of an activity in its place among all
// efforts of the account in the same category and sport group.
type placedBestEffort struct {
	// Rank is exact up to bestEffortRankLimit and larger for every other effort.
	BestEffortRanked
	// better counts the strictly better performances. It is exact for ranks up
	// to bestEffortRankLimit.
	better int
	// bestOtherTimeS and bestOtherValue belong to the best effort of another
	// activity. Both are nil if there is none.
	bestOtherTimeS *int
	bestOtherValue *float64
}

// placeActivityBestEffortsSQL compares each counting effort of activity $1 with
// the best efforts of the other activities of user $2. It reads no history for
// an activity without such efforts.
//
// For each effort only the first $3 rivals matter: they include the best other
// effort, and an effort behind all of them is not ranked. An index returns
// rivals in ranking order as long as elapsed times differ. In power and
// superlative categories they are all the same or missing, so the index on the
// value has to serve. "timed" tells the cases apart by the lowest and highest
// stored elapsed time; whichever applies, the rivals are the same.
//
// The index narrows the read down only while few efforts share the best values:
// efforts equal in time, or in value for the second index, are read together
// and sorted, and efforts that do not count are read and dropped.
func placeActivityBestEffortsSQL() string {
	const rivalsOfOwn = `
		        FROM public.best_efforts be
		        JOIN public.activities a ON a.id = be.activity_id
		        WHERE be.user_id = own.user_id
		          AND be.category = own.category
		          AND be.sport_group = own.sport_group
		          AND be.activity_id <> own.activity_id`
	return `WITH own AS MATERIALIZED (
		    SELECT ` + bestEffortColumnsSQL + `,
		        (SELECT low.elapsed_time_s FROM public.best_efforts low
		         WHERE low.user_id = be.user_id AND low.category = be.category AND low.sport_group = be.sport_group
		         ORDER BY low.elapsed_time_s LIMIT 1)
		        IS DISTINCT FROM
		        (SELECT high.elapsed_time_s FROM public.best_efforts high
		         WHERE high.user_id = be.user_id AND high.category = be.category AND high.sport_group = be.sport_group
		         ORDER BY high.elapsed_time_s DESC LIMIT 1) AS timed
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.activity_id = $1
		      AND be.user_id = $2
` + bestEffortPoolFilterSQL() + `
		),
		rivals AS (
		    SELECT be.*
		    FROM own
		    CROSS JOIN LATERAL (
		        (SELECT ` + bestEffortColumnsSQL + rivalsOfOwn + `
		          AND own.timed
` + bestEffortPoolFilterSQL() + `
		        ORDER BY ` + bestEffortRankingOrderSQL + `
		        LIMIT $3)
		        UNION ALL
		        (SELECT ` + bestEffortColumnsSQL + rivalsOfOwn + `
		          AND NOT own.timed
` + bestEffortPoolFilterSQL() + `
		        ORDER BY ` + bestEffortUntimedRankingOrderSQL + `
		        LIMIT $3)
		    ) be
		),
		placed AS (
		    SELECT be.*,
		        ROW_NUMBER() OVER (
		            PARTITION BY be.category, be.sport_group
		            ORDER BY ` + bestEffortRankingOrderSQL + `
		        ) AS rank,
		        RANK() OVER (
		            PARTITION BY be.category, be.sport_group
		            ORDER BY ` + bestEffortPerformanceOrderSQL + `
		        ) - 1 AS better
		    FROM (
		        SELECT ` + bestEffortColumnsSQL + `, true AS is_own FROM own be
		        UNION ALL
		        SELECT ` + bestEffortColumnsSQL + `, false FROM rivals be
		    ) be
		)
		SELECT ` + bestEffortColumnsSQL + `, be.rank, be.better,
		    best_other.elapsed_time_s, best_other.value_numeric
		FROM placed be
		LEFT JOIN placed best_other
		    ON best_other.category = be.category
		   AND best_other.sport_group = be.sport_group
		   AND best_other.rank = CASE WHEN be.rank = 1 THEN 2 ELSE 1 END
		WHERE be.is_own
		ORDER BY be.category, be.rank, be.sport_group`
}

func placeActivityBestEfforts(ctx context.Context, q dbQueryer, activityID, userID string) ([]placedBestEffort, error) {
	rows, err := q.Query(ctx, placeActivityBestEffortsSQL(), activityID, userID, bestEffortRankLimit)
	if err != nil {
		return nil, fmt.Errorf("get best efforts for activity: %w", err)
	}
	defer rows.Close()

	var placed []placedBestEffort
	for rows.Next() {
		var p placedBestEffort
		if err := rows.Scan(append(p.scanTargets(), &p.better, &p.bestOtherTimeS, &p.bestOtherValue)...); err != nil {
			return nil, fmt.Errorf("scan best effort for activity: %w", err)
		}
		placed = append(placed, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get best efforts for activity: %w", err)
	}
	return placed, nil
}

func rankedBestEfforts(placed []placedBestEffort) []BestEffortRanked {
	ranked := []BestEffortRanked{}
	for _, p := range placed {
		if p.Rank <= bestEffortRankLimit {
			ranked = append(ranked, p.BestEffortRanked)
		}
	}
	return ranked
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
		        `+bestEffortColumnsSQL+`,
		        ROW_NUMBER() OVER (
		            PARTITION BY be.user_id, be.sport_group, be.category
		            ORDER BY `+bestEffortRankingOrderSQL+`
		        ) AS rank
		    FROM public.best_efforts be
		    JOIN public.activities a ON a.id = be.activity_id
		    WHERE be.user_id = $1
		      AND ($2::text = '' OR be.sport_group = $2)
		      AND ($4::timestamptz IS NULL OR be.achieved_at >= $4)
		      AND ($5::timestamptz IS NULL OR be.achieved_at <  $5)
`+bestEffortPoolFilterSQL()+`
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
	DiffWatts   float64  `json:"diff_watts,omitempty"`   // for all others, in the unit of the category
	PRTimeS     *int     `json:"pr_time_s,omitempty"`
	PRWatts     *float64 `json:"pr_watts,omitempty"` // same unit as DiffWatts
}

// nearMisses returns the efforts that almost beat the best effort of another
// activity in the same category and sport group.
//
// Near-miss thresholds:
//   - Time-based: the effort is at most 2 % and at most 30 seconds slower.
//   - Power-based: the effort is at most 2 % lower.
func nearMisses(placed []placedBestEffort) []NearMiss {
	misses := []NearMiss{}
	for _, p := range placed {
		miss := NearMiss{
			Category:   p.Category,
			SportGroup: p.SportGroup,
			PRTimeS:    p.bestOtherTimeS,
			PRWatts:    p.bestOtherValue,
		}
		if p.ElapsedTimeS != nil && p.bestOtherTimeS != nil {
			// Whole seconds: 2 % of the record without rounding.
			if diff := *p.ElapsedTimeS - *p.bestOtherTimeS; diff > 0 && diff <= 30 && diff*50 <= *p.bestOtherTimeS {
				miss.DiffSeconds = diff
			}
		}
		if p.ValueNumeric != nil && p.bestOtherValue != nil {
			if diff := *p.bestOtherValue - *p.ValueNumeric; diff > 0 && diff <= *p.bestOtherValue*0.02 {
				miss.DiffWatts = diff
			}
		}
		if miss.DiffSeconds > 0 || miss.DiffWatts > 0 {
			misses = append(misses, miss)
		}
	}
	return misses
}

// EffortPercentileKey builds the composite map key used by getEffortPercentiles
// results. Both the DB scan and handler merge code MUST use this helper to keep
// the encoding consistent.
func EffortPercentileKey(category, sportGroup string) string {
	return category + ":" + sportGroup
}

// getEffortPercentiles computes the inverted percent rank of each ranked effort
// within the user's full eligible pool: 1.0 means the best performance, 0.0 the
// worst, and equal performances share a value. Categories with fewer than
// minEffortsForPercentile efforts are omitted.
//
// Returns a map keyed by EffortPercentileKey(category, sportGroup) → percentile.
func getEffortPercentiles(ctx context.Context, q dbQueryer, placed []placedBestEffort, userID string) (map[string]float64, error) {
	better := make(map[string]int)
	var categories, sportGroups []string
	for _, p := range placed {
		// An effort without any measured value has no position in the pool.
		if p.Rank > bestEffortRankLimit || (p.ElapsedTimeS == nil && p.ValueNumeric == nil) {
			continue
		}
		better[EffortPercentileKey(p.Category, p.SportGroup)] = p.better
		categories = append(categories, p.Category)
		sportGroups = append(sportGroups, p.SportGroup)
	}
	result := make(map[string]float64, len(better))
	if len(better) == 0 {
		return result, nil
	}

	rows, err := q.Query(ctx,
		`SELECT be.category, be.sport_group, COUNT(*)
		 FROM public.best_efforts be
		 JOIN public.activities a ON a.id = be.activity_id
		 WHERE be.user_id = $1
		   AND (be.category, be.sport_group) IN (SELECT * FROM unnest($2::text[], $3::text[]))
		   AND (be.elapsed_time_s IS NOT NULL OR be.value_numeric IS NOT NULL)
`+bestEffortPoolFilterSQL()+`
		 GROUP BY be.category, be.sport_group
		 HAVING COUNT(*) >= $4`,
		userID, categories, sportGroups, minEffortsForPercentile,
	)
	if err != nil {
		return nil, fmt.Errorf("get effort percentiles: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var category, sportGroup string
		var poolSize int
		if err := rows.Scan(&category, &sportGroup, &poolSize); err != nil {
			return nil, fmt.Errorf("scan effort percentile: %w", err)
		}
		key := EffortPercentileKey(category, sportGroup)
		result[key] = 1 - float64(better[key])/float64(poolSize-1)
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
//   - bestEffortPoolFilterSQL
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
		                `+bestEffortPerformanceOrderSQL+`
		        ) AS rank
		 FROM public.best_efforts be
		 JOIN public.activities a ON a.id = be.activity_id
		 WHERE be.user_id    = $1
		   AND be.category   = $2
		   AND be.sport_group = $3
`+bestEffortPoolFilterSQL()+`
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

// scanTargets returns the fields for the columns of bestEffortColumnsSQL
// followed by the rank.
func (r *BestEffortRanked) scanTargets() []any {
	return []any{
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
	}
}

// scanBestEffortRanked is a shared helper that drains pgx rows into a slice of
// BestEffortRanked values. The caller is responsible for closing rows.
func scanBestEffortRanked(rows pgx.Rows) ([]BestEffortRanked, error) {
	var results []BestEffortRanked
	for rows.Next() {
		var r BestEffortRanked
		if err := rows.Scan(r.scanTargets()...); err != nil {
			return nil, fmt.Errorf("scan best effort ranked: %w", err)
		}
		results = append(results, r)
	}
	if results == nil {
		results = []BestEffortRanked{}
	}
	return results, rows.Err()
}
