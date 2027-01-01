package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// fusionRefSQL is the condition for an activity a to look for partners: it has
// GPS and is neither absorbed into a fusion nor the result of one.
var fusionRefSQL = `a.has_gps = TRUE
		  AND ` + NotFusionSourceSQL("a") + `
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.merged_id = a.id)`

// knownEndSQL is the stored end of an activity (activitytime), or
// NULL when the row stores neither an end after the start nor a duration.
func knownEndSQL(alias string) string {
	return `NULLIF(` + strings.ReplaceAll(activitytime.StoredEndSQL, "a.", alias+".") + `, ` + alias + `.started_at)`
}

// fusionPartnerEligibleSQL is the condition for an activity b to be offered as
// a partner: it has GPS and is not absorbed into a fusion. The result of a
// fusion stays eligible, so a recording imported later joins its group. Two
// results are not compared with each other, because a result does not look for
// partners itself (fusionRefSQL).
var fusionPartnerEligibleSQL = `b.has_gps = TRUE AND ` + NotFusionSourceSQL("b")

// NotFusionSourceSQL is the condition for the activity alias not to be hidden
// behind the result of a fusion.
func NotFusionSourceSQL(alias string) string {
	return `NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = ` + alias + `.id)`
}

// HasFusionPartners reports whether a user has an activity that looks for
// partners and another one that could be its partner. Without both, a candidate
// pass finds nothing.
func (db *DB) HasFusionPartners(ctx context.Context, userID string) (bool, error) {
	return hasFusionPartnersOn(ctx, db.Pool, userID)
}

func hasFusionPartnersOn(ctx context.Context, q Querier, userID string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activities a
			WHERE a.user_id = $1 AND `+fusionRefSQL+`
			  AND EXISTS (
			      SELECT 1 FROM activities b
			      WHERE b.user_id = a.user_id AND b.id <> a.id AND `+fusionPartnerEligibleSQL+`
			  )
		)`, userID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check for fusion partners: %w", err)
	}
	return found, nil
}

// GetFusionTrackIDs resolves the raw recordings of a route. A multisport
// parent's GPS belongs to its legs, ordered by start time. Ordinary activities
// (including a leg considered on its own) have their own stream.
func (db *DB) GetFusionTrackIDs(ctx context.Context, userID, activityID string) ([]string, error) {
	return FusionTrackIDsOn(ctx, db.Pool, userID, activityID)
}

// FusionTrackIDsOn also resolves sources inside a merge transaction.
func FusionTrackIDsOn(ctx context.Context, q Querier, userID, activityID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT source_id::text
        FROM public.skadia_activity_recording_sources
        WHERE user_id = $1 AND root_id = $2
        ORDER BY source_started_at, source_id`, userID, activityID)
	if err != nil {
		return nil, fmt.Errorf("resolve fusion tracks: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// maxFusionDurationSec returns the longest effective duration in seconds among
// a user's GPS activities. It bounds the index range scan of fusionPartnersSQL
// and does not affect which activities are found.
func maxFusionDurationSec(ctx context.Context, q Querier, userID string) (int64, error) {
	var maxSec int64
	err := q.QueryRow(ctx, `
		SELECT COALESCE(CEIL(MAX(EXTRACT(EPOCH FROM (`+knownEndSQL("a")+` - a.started_at))))::bigint, 0)
		FROM activities a
		WHERE a.user_id = $1 AND a.has_gps = TRUE`,
		userID,
	).Scan(&maxSec)
	if err != nil {
		return 0, fmt.Errorf("get max fusion activity duration: %w", err)
	}
	return maxSec, nil
}

// fusionReferenceSQL selects the columns fusionPartnersSQL reads from ref, among
// them the earliest and latest start of a partner. A caller materializes the
// rows: with row-level security the index takes a bound only as a finished
// value. An expression over ref would read the whole account for each row.
// For $2 and $3 see fusionPartnersSQL.
//
// The bounds lose no partner: no activity with duration <= $3 can overlap ref if
// it started earlier than ref.started_at - max($3, $2), and no activity can
// overlap ref or satisfy the fallback window if it started after
// max(ref.eff_end, ref.started_at + $2).
var fusionReferenceSQL = `
	SELECT a.id, a.user_id, COALESCE(a.parent_id, a.id) AS recording_id, a.started_at, s.eff_end,
	       a.started_at - (GREATEST($3::bigint, $2::bigint) * INTERVAL '1 second') AS partners_from,
	       GREATEST(
	           COALESCE(s.eff_end, a.started_at),
	           a.started_at + ($2::bigint * INTERVAL '1 second')
	       ) AS partners_until
	FROM activities a
	CROSS JOIN LATERAL (SELECT ` + knownEndSQL("a") + ` AS eff_end) s`

// fusionPartnersSQL is the lateral subquery that lists the partners of a row
// ref (see fusionReferenceSQL): GPS activities that temporally overlap with it,
// or start within the time window when either side has no effective end.
// Sport type is intentionally unfiltered because dual-device recordings may log
// different sport types. It lists up to 10 activities, the closest start time
// first.
// $2 is the time window and $3 the result of maxFusionDurationSec, in seconds.
var fusionPartnersSQL = `
        SELECT b.id
        FROM activities b
        CROSS JOIN LATERAL (SELECT ` + knownEndSQL("b") + ` AS eff_end) s
        WHERE b.user_id = ref.user_id
          -- Never compare a recording with itself, its legs or their siblings.
          AND COALESCE(b.parent_id, b.id) <> ref.recording_id
          AND ` + fusionPartnerEligibleSQL + `
          -- Index range on (user_id, started_at), see fusionReferenceSQL.
          AND b.started_at >= ref.partners_from
          AND b.started_at <= ref.partners_until
          AND (
            -- Temporal overlap when both activities have an effective end.
            -- Require at least 25% overlap of the shorter activity AND a minimum absolute
            -- floor (up to 60s, capped at 50% of the shorter activity) to reject sequential
            -- back-to-back recordings with minor clock skew while preserving late-start or
            -- early-battery-drain dual-device recordings regardless of start-time offset.
            (
                ref.eff_end IS NOT NULL
                AND s.eff_end IS NOT NULL
                AND b.started_at < ref.eff_end
                AND s.eff_end > ref.started_at
                AND EXTRACT(EPOCH FROM (LEAST(ref.eff_end, s.eff_end) - GREATEST(ref.started_at, b.started_at)))
                    >= GREATEST(
                        LEAST(
                            60.0,
                            0.5 * LEAST(
                                EXTRACT(EPOCH FROM (ref.eff_end - ref.started_at)),
                                EXTRACT(EPOCH FROM (s.eff_end - b.started_at))
                            )
                        ),
                        0.25 * LEAST(
                            EXTRACT(EPOCH FROM (ref.eff_end - ref.started_at)),
                            EXTRACT(EPOCH FROM (s.eff_end - b.started_at))
                        )
                    )
            )
            OR
            -- Fallback to the start-time window only when either activity lacks both
            -- a valid ended_at and a positive elapsed_time_s.
            (
                (ref.eff_end IS NULL OR s.eff_end IS NULL)
                AND ABS(EXTRACT(EPOCH FROM (b.started_at - ref.started_at))) <= $2
            )
        )
        ORDER BY ABS(EXTRACT(EPOCH FROM (b.started_at - ref.started_at))) ASC, b.id ASC
        LIMIT 10`

// FindFusionCandidates lists the partners of one activity by the rule of
// fusionPartnersSQL. The candidate job lists all pairs at once
// (LoadFusionPass); this is the reference its tests compare with.
func (db *DB) FindFusionCandidates(ctx context.Context, userID string, activityID string, timeWindowMin int) ([]string, error) {
	if timeWindowMin <= 0 {
		timeWindowMin = model.DefaultFusionTimeWindowMin
	}
	maxDurationSec, err := maxFusionDurationSec(ctx, db.Pool, userID)
	if err != nil {
		return nil, err
	}
	rows, err := db.Pool.Query(ctx, `
		WITH ref AS MATERIALIZED (`+fusionReferenceSQL+` WHERE a.user_id = $1 AND a.id = $4)
		SELECT partner.id::text FROM ref CROSS JOIN LATERAL (`+fusionPartnersSQL+`) partner`,
		userID, int64(timeWindowMin)*60, maxDurationSec, activityID,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// openFusionPairSQL selects candidates still awaiting a decision.
const openFusionPairSQL = `fc.dismissed_at IS NULL AND NOT EXISTS (
	SELECT 1 FROM recording_group_members ga
	JOIN recording_group_members gb ON gb.group_id = ga.group_id
	WHERE ga.activity_id = fc.activity_id_a AND gb.activity_id = fc.activity_id_b)`

// FusionCandidateRow ist das Ergebnis einer GetCachedFusionCandidates-Abfrage,
// inklusive der zugehörigen Aktivitäts-Metadaten für beide Seiten des Paares.
type FusionCandidateRow struct {
	ActivityIDA         string
	ActivityIDB         string
	OverlapPercent      float64
	FieldRichnessA      int
	FieldRichnessB      int
	TimeDiffSec         float64
	TitleA              *string
	TitleAutoA          *string
	StartedAtA          time.Time
	SportTypeA          string
	SubTypeA            *string
	IsElectricA         bool
	IsIndoorA           bool
	IsVirtualA          bool
	DistanceMA          *float64
	SourceDeviceA       *string
	SourceA             *string
	OriginalFileFormatA *string
	TitleB              *string
	TitleAutoB          *string
	StartedAtB          time.Time
	SportTypeB          string
	SubTypeB            *string
	IsElectricB         bool
	IsIndoorB           bool
	IsVirtualB          bool
	DistanceMB          *float64
	SourceDeviceB       *string
	SourceB             *string
	OriginalFileFormatB *string
	GroupIDA            *string
	GroupIDB            *string
}

// FusionCandidateInsert holds the values a pass stores for a matching pair.
type FusionCandidateInsert struct {
	ActivityIDA    string
	ActivityIDB    string
	OverlapPercent float64
	FieldRichnessA int
	FieldRichnessB int
	TimeDiffSec    float64
}

// RecordingMatchRules apply the same settings and pending comparisons
// when finding groups and when checking their current members under lock.
type RecordingMatchRules struct {
	threshold     float64
	timeWindowMin int
	unsettled     map[fusionPairKey]bool
}

// NewRecordingMatchRules takes the settings the pass has read. The time window
// decided which pairs it compared.
func NewRecordingMatchRules(threshold float64, timeWindowMin int, unsettled []FusionPair) RecordingMatchRules {
	rules := RecordingMatchRules{threshold: threshold, timeWindowMin: timeWindowMin, unsettled: make(map[fusionPairKey]bool, len(unsettled))}
	for _, p := range unsettled {
		rules.unsettled[p.key()] = true
	}
	return rules
}

// current reports whether the user still has the settings of the pass.
func (r RecordingMatchRules) current(s *model.ImportSettings) bool {
	return float64(s.GPSDuplicateThreshold) == r.threshold && s.FusionTimeWindowMin == r.timeWindowMin
}

// GetAllFusionCandidatePairs returns the pairs eligible for automatic grouping.
// The queue still offers partial recordings for a manual decision.
func (db *DB) GetAllFusionCandidatePairs(ctx context.Context, userID string, rules RecordingMatchRules) ([]model.PairData, error) {
	return rules.pairs(ctx, db.Pool, userID, nil)
}

// On an out-and-back route a single leg can cover the entire track. Require
// comparable positive distances as well as mutual coverage. A non-nil subset
// limits the final check to the proposed group and holds the matches until commit.
func (r RecordingMatchRules) pairs(ctx context.Context, q Querier, userID string, subset []string) ([]model.PairData, error) {
	query := `
		SELECT fc.activity_id_a, fc.activity_id_b, fc.overlap_percent
		  FROM fusion_candidates fc
		  JOIN activities a ON a.id = fc.activity_id_a AND a.user_id = $1::text::uuid
		  JOIN activities b ON b.id = fc.activity_id_b AND b.user_id = a.user_id
		 WHERE fc.user_id = $1 AND fc.dismissed_at IS NULL
		   AND fc.overlap_percent >= $2
		   AND a.distance_m > 0 AND b.distance_m > 0
		   AND GREATEST(a.distance_m, b.distance_m) < 'Infinity'::float8
		   AND LEAST(a.distance_m, b.distance_m) * 100 >= GREATEST(a.distance_m, b.distance_m) * $2`
	args := []any{userID, r.threshold}
	if subset != nil {
		query += ` AND fc.activity_id_a = ANY($3::uuid[]) AND fc.activity_id_b = ANY($3::uuid[])
			ORDER BY fc.activity_id_a, fc.activity_id_b FOR SHARE`
		args = append(args, subset)
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load matching recordings: %w", err)
	}
	var pairs []model.PairData
	var ids []string
	var p model.PairData
	_, err = pgx.ForEachRow(rows, []any{&p.ActivityIDA, &p.ActivityIDB, &p.OverlapPercent}, func() error {
		if !r.unsettled[fusionPairKey{p.ActivityIDA, p.ActivityIDB}] {
			pairs = append(pairs, p)
			ids = append(ids, p.ActivityIDA, p.ActivityIDB)
		}
		return nil
	})
	if err != nil || len(pairs) == 0 {
		return nil, err
	}
	// A dismissal of a merge source also applies to the result.
	dismissed, err := dismissedPairs(ctx, q, userID, ids)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pairs, func(p model.PairData) bool {
		return dismissed[fusionPairKey{p.ActivityIDA, p.ActivityIDB}]
	}), nil
}

// GetMultisportChildIDs gibt die Teilmenge der übergebenen IDs zurück,
// die aus der Clique-Bildung ausgeschlossen werden müssen:
// Multisport-Teilaktivitäten (parent_id IS NOT NULL) oder
// Fusion-Quell-Aktivitäten (Spec §3.4, geprüft via activity_fusion_memberships).
func (db *DB) GetMultisportChildIDs(ctx context.Context, activityIDs []string) (map[string]bool, error) {
	return ungroupableActivityIDs(ctx, db.Pool, activityIDs)
}

// A standalone recording cannot join a group if it has a parent or is
// the source of a fusion. An existing group can already contain sources.
var ungroupableActivitySQL = `(a.parent_id IS NOT NULL OR NOT (` + NotFusionSourceSQL("a") + `))`

// ungroupableActivityIDs implements GetMultisportChildIDs on q.
func ungroupableActivityIDs(ctx context.Context, q Querier, activityIDs []string) (map[string]bool, error) {
	if len(activityIDs) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := q.Query(ctx,
		`SELECT a.id FROM activities a WHERE a.id = ANY($1) AND `+ungroupableActivitySQL,
		activityIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("get multisport child ids: %w", err)
	}
	defer rows.Close()

	children := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan multisport child id: %w", err)
		}
		children[id] = true
	}
	return children, rows.Err()
}

// FusionCacheState captures the per-user fusion cache sequence counters and
// DB-side invalidation timestamp so callers can debounce safely without clock skew.
type FusionCacheState struct {
	Stale           bool
	InvalidationSeq int64
	ComputedSeq     int64
	InvalidatedAt   *time.Time
	DBNow           time.Time
}

// GetFusionCacheState returns the current fusion cache staleness and DB wall-clock
// timestamps for a user. When the user does not exist, Stale is false because a
// nonexistent account cannot own activities or background jobs.
func (db *DB) GetFusionCacheState(ctx context.Context, userID string) (FusionCacheState, error) {
	var state FusionCacheState
	err := db.Pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq, fusion_invalidated_at, clock_timestamp()
		 FROM users
		 WHERE id = $1`,
		userID,
	).Scan(&state.InvalidationSeq, &state.ComputedSeq, &state.InvalidatedAt, &state.DBNow)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return FusionCacheState{Stale: false}, nil
		}
		return FusionCacheState{}, fmt.Errorf("check fusion cache staleness: %w", err)
	}
	state.Stale = state.InvalidationSeq > state.ComputedSeq
	return state, nil
}

// FusionJobStart is the outcome of InsertFusionJob: the ID of a new job, or
// that another one is running, or how long automatic starts still have to wait.
type FusionJobStart struct {
	JobID   string
	Running bool
	RetryIn time.Duration
}

// InsertFusionJob starts a comparison job unless one is running. Except for a
// rescan it also waits after failed jobs. It reserves the running slot before
// it reads the history: another process may have failed its job while this
// insert waited for the unique index. That needs a new snapshot for the second
// statement, hence READ COMMITTED. A paused attempt is rolled back.
func (db *DB) InsertFusionJob(ctx context.Context, userID string, rescan bool) (FusionJobStart, error) {
	const jobType = "fusion_queue_compute"
	var start FusionJobStart
	if rescan {
		id, created, err := db.InsertBackgroundJobGuarded(ctx, userID, jobType, nil, nil, 0)
		return FusionJobStart{JobID: id, Running: err == nil && !created}, err
	}
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return start, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	id, created, err := insertBackgroundJobGuarded(ctx, tx, userID, jobType, nil, nil, 0)
	if err != nil || !created {
		return FusionJobStart{Running: err == nil}, err
	}
	start.RetryIn, err = fusionRetryIn(ctx, tx, userID, jobType)
	if err != nil || start.RetryIn > 0 {
		return start, err
	}
	if err := tx.Commit(ctx); err != nil {
		return start, err
	}
	start.JobID = id
	return start, nil
}

// fusionRetryIn returns the rest of the pause after failed jobs, zero without
// one. Imports can invalidate the cache again during an outage, so only a
// successful comparison resets the streak. Five failures reach the 16-minute
// cap. Job retention can shorten a streak, and with it the pause.
func fusionRetryIn(ctx context.Context, tx pgx.Tx, userID, jobType string) (time.Duration, error) {
	rows, err := tx.Query(ctx, `
		SELECT status, finished_at, clock_timestamp()
		FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND finished_at IS NOT NULL
		  AND (status = 'completed' OR
		       (status = 'failed' AND COALESCE(error, '') NOT IN ('cancelled', 'shutdown', 'interrupted')))
		ORDER BY finished_at DESC LIMIT 5`, userID, jobType)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var age time.Duration
	failures := 0
	for rows.Next() {
		var status string
		var finished, now time.Time
		if err := rows.Scan(&status, &finished, &now); err != nil {
			return 0, err
		}
		if status == "completed" {
			break
		}
		if failures == 0 {
			age = now.Sub(finished)
		}
		failures++
	}
	if err := rows.Err(); err != nil || failures == 0 {
		return 0, err
	}
	return max(leaseJobBackoff(failures)-age, 0), nil
}

// GetCachedFusionCandidates returns the open pairs of a user from
// fusion_candidates with the metadata of both activities: not dismissed and not
// in one recording group. Without any it returns an empty slice, never nil.
//
// The order is complete, so that a pair keeps its place between requests and the
// limit always cuts at the same one: largest overlap, then newest tour (the later
// start of the two), then the IDs.
func (db *DB) GetCachedFusionCandidates(ctx context.Context, userID string, limit int) ([]FusionCandidateRow, error) {
	activityTitleASQL := ActivityDisplayTitleSQL("a1")
	activityTitleBSQL := ActivityDisplayTitleSQL("a2")
	rows, err := db.Pool.Query(ctx, `
		SELECT
			fc.activity_id_a, fc.activity_id_b,
			fc.overlap_percent, fc.field_richness_a, fc.field_richness_b, fc.time_diff_sec,
			`+activityTitleASQL+`,
			a1.title_auto, a1.started_at, a1.sport_type, a1.sub_type, a1.is_electric, a1.is_indoor, a1.is_virtual, a1.distance_m,
			a1.source_device, a1.source, a1.original_file_format,
			`+activityTitleBSQL+`,
			a2.title_auto, a2.started_at, a2.sport_type, a2.sub_type, a2.is_electric, a2.is_indoor, a2.is_virtual, a2.distance_m,
			a2.source_device, a2.source, a2.original_file_format,
			rgm_a.group_id AS group_id_a, rgm_b.group_id AS group_id_b
		FROM fusion_candidates fc
		JOIN activities a1 ON a1.id = fc.activity_id_a
		JOIN activities a2 ON a2.id = fc.activity_id_b
		LEFT JOIN recording_group_members rgm_a ON rgm_a.activity_id = fc.activity_id_a
		LEFT JOIN recording_group_members rgm_b ON rgm_b.activity_id = fc.activity_id_b
		WHERE fc.user_id = $1 AND `+openFusionPairSQL+`
		ORDER BY fc.overlap_percent DESC, GREATEST(a1.started_at, a2.started_at) DESC,
			fc.activity_id_a, fc.activity_id_b
		LIMIT $2`,
		userID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query cached fusion candidates: %w", err)
	}
	defer rows.Close()
	result := []FusionCandidateRow{}
	for rows.Next() {
		var r FusionCandidateRow
		if err := rows.Scan(
			&r.ActivityIDA, &r.ActivityIDB,
			&r.OverlapPercent, &r.FieldRichnessA, &r.FieldRichnessB, &r.TimeDiffSec,
			&r.TitleA, &r.TitleAutoA, &r.StartedAtA, &r.SportTypeA, &r.SubTypeA, &r.IsElectricA, &r.IsIndoorA, &r.IsVirtualA, &r.DistanceMA,
			&r.SourceDeviceA, &r.SourceA, &r.OriginalFileFormatA,
			&r.TitleB, &r.TitleAutoB, &r.StartedAtB, &r.SportTypeB, &r.SubTypeB, &r.IsElectricB, &r.IsIndoorB, &r.IsVirtualB, &r.DistanceMB,
			&r.SourceDeviceB, &r.SourceB, &r.OriginalFileFormatB,
			&r.GroupIDA, &r.GroupIDB,
		); err != nil {
			return nil, fmt.Errorf("scan fusion candidate row: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate fusion candidates: %w", err)
	}
	return result, nil
}

// SyncEmptyFusionCandidatesIfUnchanged applies an empty pass when a user has no
// possible pair (HasFusionPartners), no running fusion_queue_compute job, and
// no newer invalidation has occurred since expectedInvalidationSeq.
// Returns true if the cache is computed now, or false if skipped because state
// changed concurrently or locked rows prevented a full sync.
func (db *DB) SyncEmptyFusionCandidatesIfUnchanged(ctx context.Context, userID string, expectedInvalidationSeq int64) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockFusionPassesTx(ctx, tx, userID); err != nil {
		return false, err
	}

	var currentInvalidationSeq int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_invalidation_seq FROM users WHERE id = $1 FOR NO KEY UPDATE`,
		userID,
	).Scan(&currentInvalidationSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("load user fusion sequence: %w", err)
	}
	if currentInvalidationSeq != expectedInvalidationSeq {
		return false, nil
	}

	var running bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM background_jobs
			WHERE user_id = $1 AND job_type = 'fusion_queue_compute' AND status = 'running'
		)`,
		userID,
	).Scan(&running); err != nil {
		return false, fmt.Errorf("check running fusion job: %w", err)
	}
	if running {
		return false, nil
	}

	possible, err := hasFusionPartnersOn(ctx, tx, userID)
	if err != nil || possible {
		return false, err
	}

	outcome, err := applyFusionPassTx(ctx, tx, userID, FusionPass{InvalidationSeq: expectedInvalidationSeq}, nil)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return outcome.Complete, nil
}

// InvalidateFusionCache increments fusion_invalidation_seq and updates
// fusion_invalidated_at with wall-clock time for a user. The next pass finds
// out itself which pairs changed; use RequestFusionRescan to compare all.
func (db *DB) InvalidateFusionCache(ctx context.Context, userID string) error {
	return invalidateFusionCacheOn(ctx, db.Pool, userID)
}

func invalidateFusionCacheOn(ctx context.Context, q Querier, userID string) error {
	_, err := q.Exec(ctx,
		`UPDATE users
		 SET fusion_invalidation_seq = fusion_invalidation_seq + 1,
		     fusion_invalidated_at = clock_timestamp()
		 WHERE id = $1`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("invalidate fusion cache: %w", err)
	}
	return nil
}

// RequestFusionRescan invalidates the cache like InvalidateFusionCache and
// makes the next pass compare every pair again. A pass that is running does so
// in a catch-up pass; only the comparisons it is storing right now count as
// done.
func (db *DB) RequestFusionRescan(ctx context.Context, userID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// The users row first and no wait for the rows of an activity that is
		// being deleted: that transaction holds them and then needs the users row.
		if err := invalidateFusionCacheOn(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`DELETE FROM fusion_pair_checks
			 WHERE ctid = ANY (ARRAY(
			     SELECT ctid FROM fusion_pair_checks WHERE user_id = $1 FOR UPDATE SKIP LOCKED
			 ))`,
			userID,
		); err != nil {
			return fmt.Errorf("forget compared fusion pairs: %w", err)
		}
		return nil
	})
}

// DeleteFusionCandidatesForActivity removes the candidates of an activity that
// was merged, or whose merge is undone. Dismissed ones stay: they also count
// for the result of the merge (see dismissedPairs), and again for the
// activity once the merge is undone.
func (db *DB) DeleteFusionCandidatesForActivity(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM fusion_candidates WHERE $1 IN (activity_id_a, activity_id_b) AND dismissed_at IS NULL`,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("delete fusion candidates for activity: %w", err)
	}
	return nil
}

// fusionPairsAmongSQL is the condition for the pairs of user $1 whose two
// recordings are both in $2. The table has no row security: user_id is the
// boundary between accounts.
const fusionPairsAmongSQL = `user_id = $1 AND activity_id_a = ANY($2::uuid[]) AND activity_id_b = ANY($2::uuid[])`

const dismissFusionSQL = `UPDATE fusion_candidates SET dismissed_at = clock_timestamp() WHERE ` + fusionPairsAmongSQL

// DismissFusionCandidates records a new decision for every pair in a
// dissolved group, superseding any earlier individual dismissal.
func DismissFusionCandidates(ctx context.Context, q Querier, userID string, activityIDs []string) error {
	_, err := q.Exec(ctx, dismissFusionSQL, userID, activityIDs)
	return err
}

// DismissFusionPair gives the caller an undo token only for its own change.
// A repeated request leaves the original decision and its time alone.
func (db *DB) DismissFusionPair(ctx context.Context, userID string, pair []string) (*time.Time, error) {
	var stamp time.Time
	err := db.Pool.QueryRow(ctx, dismissFusionSQL+` AND dismissed_at IS NULL RETURNING dismissed_at`, userID, pair).Scan(&stamp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &stamp, err
}

var ErrFusionDismissalChanged = errors.New("fusion dismissal changed")

// RestoreFusionPair takes back a dismissal. Only a pair that the last
// comparison confirmed is open again at once. Any other row was kept just to
// remember the dismissal, and automatic grouping must not see it: it goes, and
// without a stored comparison the next pass decides whether the pair returns.
//
// It serializes with passes so a negative check cannot be missed while the pass
// is storing it or deciding which candidates to prune. The statement after the
// lock needs a new snapshot, hence READ COMMITTED. The users row comes last, as
// in a cascade. A writer with the opposite order ends in a lock timeout here,
// before the server looks for a deadlock.
//
// Older clients omit the timestamp. An already open pair stays open.
func (db *DB) RestoreFusionPair(ctx context.Context, userID string, pair []string, expected *time.Time) error {
	return pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockFusionPassesTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := boundSportLockWaitTx(ctx, tx); err != nil {
			return err
		}
		var current *time.Time
		var match *bool // the stored comparison, nil without one
		err := tx.QueryRow(ctx, `
			SELECT dismissed_at, (
				SELECT c.is_candidate FROM fusion_pair_checks c
				WHERE c.user_id = fc.user_id::uuid AND c.activity_id_a = fc.activity_id_a
				  AND c.activity_id_b = fc.activity_id_b
			)
			FROM fusion_candidates fc WHERE `+fusionPairsAmongSQL+` FOR UPDATE`, userID, pair).Scan(&current, &match)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || current == nil {
			return err
		}
		if expected != nil && !current.Equal(*expected) {
			return ErrFusionDismissalChanged
		}
		if match != nil && *match {
			_, err = tx.Exec(ctx, `UPDATE fusion_candidates SET dismissed_at = NULL WHERE `+fusionPairsAmongSQL, userID, pair)
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM fusion_candidates WHERE `+fusionPairsAmongSQL, userID, pair); err != nil || match != nil {
			return err
		}
		return invalidateFusionCacheOn(ctx, tx, userID)
	})
}

// FusionSourceIDs includes physical multisport streams, but never expands an
// earlier fusion into its hidden recordings. Use canonical IDs for lock keys.
func FusionSourceIDs(ctx context.Context, q Querier, userID string, sources []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT a.id::text FROM activities a
   WHERE a.user_id=$1 AND (a.id=ANY($2::uuid[]) OR (
      a.parent_id=ANY($2::uuid[]) AND EXISTS (
       SELECT FROM activities p WHERE p.id=a.parent_id AND p.user_id=a.user_id AND p.sport_type='multisport')
      AND NOT EXISTS (SELECT FROM activity_fusion_memberships m WHERE m.source_id=a.id)))
   ORDER BY a.id`, userID, sources)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LockFusionStreamsTx pins the stream windows of the sorted ids through commit.
// Stream locks come before every recording group and activity row lock, so call
// it first. The caller already holds the postprocessing locks of the set and
// the user's multisport import gate.
func LockFusionStreamsTx(ctx context.Context, tx pgx.Tx, ids []string) error {
	for _, id := range ids {
		if err := LockActivityStreamsTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// LoadLockedFusionSourcesTx pins the original identities of the sources and
// their legs through commit and returns the current rows of the sources. The
// caller holds the stream locks (LockFusionStreamsTx) and the recording group
// and source row locks. Like those, this does not wait for a busy row. The set
// is checked again because membership may have changed since it was resolved.
func LoadLockedFusionSourcesTx(ctx context.Context, tx pgx.Tx, userID string, sources, ids []string) (map[string]*model.Activity, error) {
	if _, err := tx.Exec(ctx, `SELECT id FROM activities WHERE user_id=$1 AND id=ANY($2::uuid[]) ORDER BY id FOR UPDATE NOWAIT`, userID, ids); err != nil {
		return nil, err
	}
	current, err := FusionSourceIDs(ctx, tx, userID, sources)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(ids, current) {
		return nil, fmt.Errorf("recording membership changed")
	}
	acts := make(map[string]*model.Activity, len(sources))
	for _, id := range sources {
		a, err := getActivity(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if a == nil || a.UserID != userID {
			return nil, fmt.Errorf("recording no longer available")
		}
		acts[id] = a
	}
	return acts, nil
}
