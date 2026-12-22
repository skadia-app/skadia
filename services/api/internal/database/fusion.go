package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetFusionQueueActivities gibt Aktivitäten eines Users zurück
// die GPS-Daten haben und noch nicht als Fusion-Quelle oder Merge-Ziel bekannt sind.
// limit <= 0 gibt alle zurück; limit > 0 beschränkt auf die neuesten N.
//
// Phase 4a workshop-gate confirmed (avg 98.5% GPS overlap on group-pairs): include
// is_group_secondary rows — they're often legitimate fusion candidates where two
// devices recorded the same ride. User-visible outcome: group → fusion resolution
// from the workshop queue.
func (db *DB) GetFusionQueueActivities(ctx context.Context, userID string, limit int) ([]string, error) {
	query := `
		SELECT a.id
		FROM activities a
		WHERE a.user_id = $1
		  AND a.has_gps = TRUE
		  AND NOT EXISTS (
		      SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM activity_fusion_memberships m WHERE m.merged_id = a.id
		  )
		ORDER BY a.started_at DESC`
	var rows pgx.Rows
	var err error
	if limit > 0 {
		rows, err = db.Pool.Query(ctx, query+" LIMIT $2", userID, limit)
	} else {
		rows, err = db.Pool.Query(ctx, query, userID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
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

// GetMaxFusionActivityDurationSec returns the longest effective duration in
// seconds among a user's GPS activities (using ended_at when ended_at > started_at,
// otherwise elapsed_time_s when > 0). Callers running FindFusionCandidates across
// many activities compute this once per run so the candidate query can use a
// lossless index range scan on (user_id, started_at).
func (db *DB) GetMaxFusionActivityDurationSec(ctx context.Context, userID string) (int64, error) {
	var maxSec int64
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(
			CEIL(MAX(
				CASE
					WHEN ended_at IS NOT NULL AND ended_at > started_at
						THEN EXTRACT(EPOCH FROM (ended_at - started_at))
					WHEN elapsed_time_s IS NOT NULL AND elapsed_time_s > 0
						THEN elapsed_time_s::double precision
					ELSE 0
				END
			))::bigint,
			0
		)
		FROM activities
		WHERE user_id = $1 AND has_gps = TRUE`,
		userID,
	).Scan(&maxSec)
	if err != nil {
		return 0, fmt.Errorf("get max fusion activity duration: %w", err)
	}
	return maxSec, nil
}

// FindFusionCandidates finds GPS activities that temporally overlap with the
// given activity, or start within timeWindowMin minutes when either activity
// lacks both a valid ended_at (> started_at) and a positive elapsed_time_s.
// Sport type is intentionally unfiltered because dual-device recordings may log
// different sport types. Already-merged activities (merged_id) remain eligible
// so a third device imported later can still be paired; absorbed source
// activities (source_id) are excluded. Returns up to 10 candidate activity IDs
// ordered by closest start time.
func (db *DB) FindFusionCandidates(ctx context.Context, userID string, activityID string, timeWindowMin int) ([]string, error) {
	return db.FindFusionCandidatesWithMaxDuration(ctx, userID, activityID, timeWindowMin, 0)
}

// FindFusionCandidatesWithMaxDuration behaves like FindFusionCandidates while
// reusing a precomputed maxDurationSec from GetMaxFusionActivityDurationSec.
// Passing maxDurationSec <= 0 computes the user's maximum duration on demand.
func (db *DB) FindFusionCandidatesWithMaxDuration(ctx context.Context, userID string, activityID string, timeWindowMin int, maxDurationSec int64) ([]string, error) {
	if timeWindowMin <= 0 {
		timeWindowMin = 30
	}
	if maxDurationSec <= 0 {
		var err error
		maxDurationSec, err = db.GetMaxFusionActivityDurationSec(ctx, userID)
		if err != nil {
			return nil, err
		}
	}
	timeWindowSec := int64(timeWindowMin * 60)
	var candidateIDs []string
	rows, err := db.Pool.Query(ctx, `
        WITH ref AS (
            SELECT
                COALESCE(a.parent_id, a.id) AS recording_id,
                a.user_id,
                a.started_at,
                CASE
                    WHEN a.ended_at IS NOT NULL AND a.ended_at > a.started_at THEN a.ended_at
                    WHEN a.elapsed_time_s IS NOT NULL AND a.elapsed_time_s > 0
                        THEN a.started_at + (a.elapsed_time_s * INTERVAL '1 second')
                    ELSE NULL
                END AS eff_end
            FROM activities a
            WHERE a.id = $1 AND a.user_id = $2
        ),
        scoped AS (
            SELECT
                b.id,
                b.started_at,
                ref.started_at AS ref_started_at,
                ref.eff_end AS ref_eff_end,
                CASE
                    WHEN b.ended_at IS NOT NULL AND b.ended_at > b.started_at THEN b.ended_at
                    WHEN b.elapsed_time_s IS NOT NULL AND b.elapsed_time_s > 0
                        THEN b.started_at + (b.elapsed_time_s * INTERVAL '1 second')
                    ELSE NULL
                END AS b_eff_end
            FROM ref
            JOIN activities b
              ON b.user_id = ref.user_id
             -- Never compare a recording with itself, its legs or their siblings.
             AND COALESCE(b.parent_id, b.id) <> ref.recording_id
             AND b.has_gps = TRUE
             -- Lossless index range bounds on (user_id, started_at):
             -- no activity with duration <= $4 can overlap ref if it started earlier
             -- than ref.started_at - max($4, $3), and no activity can overlap ref or
             -- satisfy the fallback window if it started after max(ref.eff_end, ref.started_at + $3).
             AND b.started_at >= ref.started_at - (GREATEST($4::bigint, $3::bigint) * INTERVAL '1 second')
             AND b.started_at <= GREATEST(
                 COALESCE(ref.eff_end, ref.started_at),
                 ref.started_at + ($3::bigint * INTERVAL '1 second')
             )
             AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = b.id)
        )
        SELECT s.id
        FROM scoped s
        WHERE (
            -- Temporal overlap when both activities have a valid effective end timestamp
            -- (ended_at > started_at, or started_at + elapsed_time_s when elapsed_time_s > 0).
            -- Require at least 25% overlap of the shorter activity AND a minimum absolute
            -- floor (up to 60s, capped at 50% of the shorter activity) to reject sequential
            -- back-to-back recordings with minor clock skew while preserving late-start or
            -- early-battery-drain dual-device recordings regardless of start-time offset.
            (
                s.ref_eff_end IS NOT NULL
                AND s.b_eff_end IS NOT NULL
                AND s.started_at < s.ref_eff_end
                AND s.b_eff_end > s.ref_started_at
                AND EXTRACT(EPOCH FROM (LEAST(s.ref_eff_end, s.b_eff_end) - GREATEST(s.ref_started_at, s.started_at)))
                    >= GREATEST(
                        LEAST(
                            60.0,
                            0.5 * LEAST(
                                EXTRACT(EPOCH FROM (s.ref_eff_end - s.ref_started_at)),
                                EXTRACT(EPOCH FROM (s.b_eff_end - s.started_at))
                            )
                        ),
                        0.25 * LEAST(
                            EXTRACT(EPOCH FROM (s.ref_eff_end - s.ref_started_at)),
                            EXTRACT(EPOCH FROM (s.b_eff_end - s.started_at))
                        )
                    )
            )
            OR
            -- Fallback to the start-time window only when either activity lacks both
            -- a valid ended_at and a positive elapsed_time_s.
            (
                (s.ref_eff_end IS NULL OR s.b_eff_end IS NULL)
                AND ABS(EXTRACT(EPOCH FROM (s.started_at - s.ref_started_at))) <= $3
            )
        )
        ORDER BY ABS(EXTRACT(EPOCH FROM (s.started_at - s.ref_started_at))) ASC, s.id ASC
        LIMIT 10`,
		activityID, userID, timeWindowSec, maxDurationSec,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		candidateIDs = append(candidateIDs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidateIDs, nil
}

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

// FusionCandidateInsert beschreibt einen einzelnen Eintrag für ReplaceFusionCandidates.
type FusionCandidateInsert struct {
	ActivityIDA    string
	ActivityIDB    string
	OverlapPercent float64
	FieldRichnessA int
	FieldRichnessB int
	TimeDiffSec    float64
}

// GetAllFusionCandidatePairs returns all non-dismissed pair rows from
// fusion_candidates for a user, ordered by overlap_percent DESC. Used for
// automatic clique integration into recording groups.
func (db *DB) GetAllFusionCandidatePairs(ctx context.Context, userID string) ([]model.PairData, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec
		FROM fusion_candidates
		WHERE user_id = $1
		  AND dismissed_at IS NULL
		ORDER BY overlap_percent DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get all fusion candidate pairs: %w", err)
	}
	defer rows.Close()

	var pairs []model.PairData
	for rows.Next() {
		var p model.PairData
		if err := rows.Scan(&p.ActivityIDA, &p.ActivityIDB, &p.OverlapPercent, &p.FieldRichnessA, &p.FieldRichnessB, &p.TimeDiffSec); err != nil {
			return nil, fmt.Errorf("scan fusion candidate pair: %w", err)
		}
		pairs = append(pairs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate fusion candidate pairs: %w", err)
	}
	if pairs == nil {
		pairs = []model.PairData{}
	}
	return pairs, nil
}

// GetMultisportChildIDs gibt die Teilmenge der übergebenen IDs zurück,
// die aus der Clique-Bildung ausgeschlossen werden müssen:
// Multisport-Teilaktivitäten (parent_id IS NOT NULL) oder
// Fusion-Quell-Aktivitäten (Spec §3.4, geprüft via activity_fusion_memberships).
func (db *DB) GetMultisportChildIDs(ctx context.Context, activityIDs []string) (map[string]bool, error) {
	if len(activityIDs) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT a.id FROM activities a WHERE a.id = ANY($1) AND (
		    a.parent_id IS NOT NULL
		    OR EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id)
		)`,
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

// GetCachedFusionCandidates liest die gecachten Fusion-Kandidaten eines Users
// aus fusion_candidates, angereichert mit den Aktivitäts-Metadaten beider Seiten.
// Gibt einen leeren Slice (nie nil) zurück wenn keine Einträge vorhanden sind.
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
		WHERE fc.user_id = $1 AND fc.dismissed_at IS NULL
		-- Exclude candidates where both activities are already in the *same* group.
		-- NOTE: All three NOT-NULL checks are required — not redundant.
		-- SQL NULL semantics: (X = NULL) evaluates to NULL, not FALSE.
		-- Without the rgm_b.group_id IS NOT NULL guard, the case
		-- (rgm_a.group_id = X, rgm_b.group_id = NULL) would yield
		-- (true AND NULL) = NULL, NOT NULL = NULL, and WHERE treats
		-- NULL as FALSE — silently filtering out pairs where one side
		-- is in a group and the other isn't, which is the legitimate
		-- Tier-2 edge case we want to show.
		AND NOT (rgm_a.group_id IS NOT NULL AND rgm_b.group_id IS NOT NULL AND rgm_a.group_id = rgm_b.group_id)
		ORDER BY fc.overlap_percent DESC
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

// canonicalFusionCandidate normalizes a candidate pair so ActivityIDA < ActivityIDB
// (matching the primary key and DismissFusionCandidate ordering), swapping field
// richness values when the endpoints are swapped.
func canonicalFusionCandidate(c FusionCandidateInsert) FusionCandidateInsert {
	if c.ActivityIDA > c.ActivityIDB {
		c.ActivityIDA, c.ActivityIDB = c.ActivityIDB, c.ActivityIDA
		c.FieldRichnessA, c.FieldRichnessB = c.FieldRichnessB, c.FieldRichnessA
	}
	return c
}

// ReplaceFusionCandidates replaces all cached fusion candidates for a user in a
// single transaction, preserving existing dismissed_at timestamps and monotonically
// advancing fusion_computed_seq via GREATEST.
func (db *DB) ReplaceFusionCandidates(ctx context.Context, userID string, candidates []FusionCandidateInsert, computedSeq int64) error {
	_, err := db.ReplaceFusionCandidatesReturningNewCount(ctx, userID, candidates, computedSeq)
	return err
}

// SyncEmptyFusionCandidatesIfUnchanged atomically clears non-dismissed fusion
// candidates and advances fusion_computed_seq when a user has fewer than two
// eligible GPS activities, no running fusion_queue_compute job, and no newer
// invalidation has occurred since expectedInvalidationSeq.
// Locks users FOR NO KEY UPDATE first and prunes unlocked rows via FOR UPDATE
// SKIP LOCKED to avoid deadlocking with concurrent DELETE FROM activities.
// Returns true if the fast-path sync was applied, or false if skipped because
// state changed concurrently or locked rows prevented a full sync.
func (db *DB) SyncEmptyFusionCandidatesIfUnchanged(ctx context.Context, userID string, expectedInvalidationSeq int64) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('fusion_candidates:' || $1, 0))`,
		userID,
	); err != nil {
		return false, fmt.Errorf("acquire fusion_candidates advisory lock: %w", err)
	}

	var currentInvalidationSeq, currentComputedSeq int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq
		 FROM users WHERE id = $1 FOR NO KEY UPDATE`,
		userID,
	).Scan(&currentInvalidationSeq, &currentComputedSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("load user fusion sequence: %w", err)
	}
	if currentInvalidationSeq != expectedInvalidationSeq || currentComputedSeq >= expectedInvalidationSeq {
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

	var eligibleCount int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM (
			SELECT 1
			FROM activities a
			WHERE a.user_id = $1
			  AND a.has_gps = TRUE
			  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id)
			  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.merged_id = a.id)
			LIMIT 2
		) s`,
		userID,
	).Scan(&eligibleCount); err != nil {
		return false, fmt.Errorf("count eligible fusion activities: %w", err)
	}
	if eligibleCount >= 2 {
		return false, nil
	}

	if _, err := tx.Exec(ctx,
		`DELETE FROM fusion_candidates fc
		 WHERE (fc.user_id, fc.activity_id_a, fc.activity_id_b) IN (
			SELECT fc2.user_id, fc2.activity_id_a, fc2.activity_id_b
			FROM fusion_candidates fc2
			WHERE fc2.user_id = $1 AND fc2.dismissed_at IS NULL
			FOR UPDATE SKIP LOCKED
		 )`,
		userID,
	); err != nil {
		return false, fmt.Errorf("clear stale fusion candidates: %w", err)
	}

	var remainingNonDismissed bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM fusion_candidates
			WHERE user_id = $1 AND dismissed_at IS NULL
		)`,
		userID,
	).Scan(&remainingNonDismissed); err != nil {
		return false, fmt.Errorf("check remaining fusion candidates: %w", err)
	}
	if remainingNonDismissed {
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}

	if _, err := tx.Exec(ctx,
		`UPDATE users SET fusion_computed_seq = GREATEST(fusion_computed_seq, $2) WHERE id = $1`,
		userID, expectedInvalidationSeq,
	); err != nil {
		return false, fmt.Errorf("update fusion_computed_seq: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// ReplaceFusionCandidatesReturningNewCount replaces all non-dismissed cached
// fusion candidates for a user in a single transaction using in-place upserts so
// existing and concurrent dismissed_at updates survive under READ COMMITTED.
//
// Concurrency protocol against concurrent DELETE FROM activities (which locks
// activities -> fusion_candidates via ON DELETE CASCADE -> users via trigger):
//  1. Serialize fusion-cache writers per user via pg_advisory_xact_lock and
//     acquire users FOR NO KEY UPDATE first (aborting as a no-op when
//     computedSeq < current fusion_computed_seq).
//  2. Lock referenced activities with FOR KEY SHARE SKIP LOCKED so this
//     transaction never blocks waiting on a concurrent DELETE holding FOR UPDATE
//     on an activity while that DELETE waits for users.
//  3. Prune stale non-dismissed rows strictly via FOR UPDATE SKIP LOCKED so
//     this transaction never blocks on rows already locked by a concurrent
//     cascade delete or dismissal.
//  4. If any referenced activity or stale row was skipped because it was locked
//     (and still exists in the table), do NOT advance fusion_computed_seq so a
//     later retry or catch-up pass reconciles the state even if the concurrent
//     transaction rolls back.
func (db *DB) ReplaceFusionCandidatesReturningNewCount(ctx context.Context, userID string, candidates []FusionCandidateInsert, computedSeq int64) (int, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('fusion_candidates:' || $1, 0))`,
		userID,
	); err != nil {
		return 0, fmt.Errorf("acquire fusion_candidates advisory lock: %w", err)
	}

	var currentComputedSeq int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_computed_seq FROM users WHERE id = $1 FOR NO KEY UPDATE`,
		userID,
	).Scan(&currentComputedSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("load user fusion_computed_seq: %w", err)
	}
	if computedSeq < currentComputedSeq {
		return 0, nil
	}

	type pairKey struct {
		a string
		b string
	}

	// Normalize and deduplicate incoming candidates to canonical (A < B) order.
	normalized := make([]FusionCandidateInsert, 0, len(candidates))
	seenIncoming := make(map[pairKey]bool, len(candidates))
	activityIDSet := make(map[string]bool, len(candidates)*2)
	for _, raw := range candidates {
		if raw.ActivityIDA == "" || raw.ActivityIDB == "" || raw.ActivityIDA == raw.ActivityIDB {
			continue
		}
		c := canonicalFusionCandidate(raw)
		key := pairKey{a: c.ActivityIDA, b: c.ActivityIDB}
		if seenIncoming[key] {
			continue
		}
		seenIncoming[key] = true
		normalized = append(normalized, c)
		activityIDSet[c.ActivityIDA] = true
		activityIDSet[c.ActivityIDB] = true
	}

	// Lock surviving referenced activities without blocking on concurrent deletes
	// (FOR KEY SHARE SKIP LOCKED). If a skipped activity still exists, keep
	// advanceSeq=false so fusion_computed_seq is not advanced over a skipped pair.
	advanceSeq := true
	surviving := make([]FusionCandidateInsert, 0, len(normalized))
	survivingActIDs := make([]string, 0, len(activityIDSet))
	if len(activityIDSet) > 0 {
		actIDs := make([]string, 0, len(activityIDSet))
		for id := range activityIDSet {
			actIDs = append(actIDs, id)
		}
		slices.Sort(actIDs)

		alive := make(map[string]bool, len(actIDs))
		aRows, err := tx.Query(ctx,
			`SELECT id FROM activities
			 WHERE user_id = $1 AND id = ANY($2)
			 ORDER BY id ASC
			 FOR KEY SHARE SKIP LOCKED`,
			userID, actIDs,
		)
		if err != nil {
			return 0, fmt.Errorf("lock candidate activities: %w", err)
		}
		for aRows.Next() {
			var id string
			if err := aRows.Scan(&id); err != nil {
				aRows.Close()
				return 0, fmt.Errorf("scan candidate activity id: %w", err)
			}
			alive[id] = true
		}
		if err := aRows.Err(); err != nil {
			aRows.Close()
			return 0, fmt.Errorf("iterate candidate activity ids: %w", err)
		}
		aRows.Close()

		if len(alive) < len(actIDs) {
			missingIDs := make([]string, 0, len(actIDs)-len(alive))
			for _, id := range actIDs {
				if !alive[id] {
					missingIDs = append(missingIDs, id)
				}
			}
			var lockedButPresent bool
			if err := tx.QueryRow(ctx,
				`SELECT EXISTS(
					SELECT 1 FROM activities WHERE user_id = $1 AND id = ANY($2)
				)`,
				userID, missingIDs,
			).Scan(&lockedButPresent); err != nil {
				return 0, fmt.Errorf("check skipped candidate activities: %w", err)
			}
			if lockedButPresent {
				advanceSeq = false
			}
		}

		seenSurvivingAct := make(map[string]bool, len(alive))
		for _, c := range normalized {
			if alive[c.ActivityIDA] && alive[c.ActivityIDB] {
				surviving = append(surviving, c)
				if !seenSurvivingAct[c.ActivityIDA] {
					seenSurvivingAct[c.ActivityIDA] = true
					survivingActIDs = append(survivingActIDs, c.ActivityIDA)
				}
				if !seenSurvivingAct[c.ActivityIDB] {
					seenSurvivingAct[c.ActivityIDB] = true
					survivingActIDs = append(survivingActIDs, c.ActivityIDB)
				}
			}
		}
	}

	existingKeys := make(map[pairKey]bool)
	rows, err := tx.Query(ctx,
		`SELECT activity_id_a, activity_id_b
		 FROM fusion_candidates
		 WHERE user_id = $1`,
		userID,
	)
	if err != nil {
		return 0, fmt.Errorf("load existing fusion candidates: %w", err)
	}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan existing fusion candidate: %w", err)
		}
		if a > b {
			a, b = b, a
		}
		existingKeys[pairKey{a: a, b: b}] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate existing fusion candidates: %w", err)
	}
	rows.Close()

	// Look up current recording-group memberships for surviving candidate activities
	// so pairs already belonging to the same recording group are not counted as new.
	groupByActivity := make(map[string]string, len(survivingActIDs))
	if len(survivingActIDs) > 0 {
		gRows, err := tx.Query(ctx,
			`SELECT activity_id, group_id
			 FROM recording_group_members
			 WHERE activity_id = ANY($1)`,
			survivingActIDs,
		)
		if err != nil {
			return 0, fmt.Errorf("load recording group memberships: %w", err)
		}
		for gRows.Next() {
			var actID, groupID string
			if err := gRows.Scan(&actID, &groupID); err != nil {
				gRows.Close()
				return 0, fmt.Errorf("scan recording group membership: %w", err)
			}
			groupByActivity[actID] = groupID
		}
		if err := gRows.Err(); err != nil {
			gRows.Close()
			return 0, fmt.Errorf("iterate recording group memberships: %w", err)
		}
		gRows.Close()
	}

	// Upsert surviving candidates in place so dismissed_at is never cleared and
	// concurrent DismissFusionCandidate updates are not lost to PG EvalPlanQual.
	newCandidatesCount := 0
	if len(surviving) > 0 {
		batch := &pgx.Batch{}
		keepA := make([]string, len(surviving))
		keepB := make([]string, len(surviving))
		for i, c := range surviving {
			keepA[i] = c.ActivityIDA
			keepB[i] = c.ActivityIDB
			key := pairKey{a: c.ActivityIDA, b: c.ActivityIDB}
			if !existingKeys[key] {
				ga := groupByActivity[c.ActivityIDA]
				gb := groupByActivity[c.ActivityIDB]
				if ga == "" || ga != gb {
					newCandidatesCount++
				}
			}
			batch.Queue(
				`INSERT INTO fusion_candidates
					(user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec, computed_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
				ON CONFLICT (user_id, activity_id_a, activity_id_b) DO UPDATE
				SET overlap_percent  = EXCLUDED.overlap_percent,
				    field_richness_a = EXCLUDED.field_richness_a,
				    field_richness_b = EXCLUDED.field_richness_b,
				    time_diff_sec    = EXCLUDED.time_diff_sec,
				    computed_at      = NOW()`,
				userID, c.ActivityIDA, c.ActivityIDB, c.OverlapPercent, c.FieldRichnessA, c.FieldRichnessB, c.TimeDiffSec,
			)
		}
		br := tx.SendBatch(ctx, batch)
		for i := range surviving {
			if _, err := br.Exec(); err != nil {
				br.Close() //nolint:errcheck
				return 0, fmt.Errorf("upsert fusion candidate %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return 0, fmt.Errorf("close batch: %w", err)
		}

		// Delete stale non-dismissed rows using FOR UPDATE SKIP LOCKED so we never
		// deadlock with a concurrent ON DELETE CASCADE from activities.
		if _, err := tx.Exec(ctx,
			`DELETE FROM fusion_candidates fc
			 WHERE (fc.user_id, fc.activity_id_a, fc.activity_id_b) IN (
			     SELECT fc2.user_id, fc2.activity_id_a, fc2.activity_id_b
			     FROM fusion_candidates fc2
			     WHERE fc2.user_id = $1
			       AND fc2.dismissed_at IS NULL
			       AND NOT EXISTS (
			           SELECT 1
			           FROM unnest($2::uuid[], $3::uuid[]) AS keep(a, b)
			           WHERE keep.a = fc2.activity_id_a AND keep.b = fc2.activity_id_b
			       )
			     FOR UPDATE SKIP LOCKED
			 )`,
			userID, keepA, keepB,
		); err != nil {
			return 0, fmt.Errorf("prune stale fusion candidates: %w", err)
		}

		if advanceSeq {
			var skippedStale bool
			if err := tx.QueryRow(ctx,
				`SELECT EXISTS(
					SELECT 1
					FROM fusion_candidates fc
					WHERE fc.user_id = $1
					  AND fc.dismissed_at IS NULL
					  AND NOT EXISTS (
					      SELECT 1
					      FROM unnest($2::uuid[], $3::uuid[]) AS keep(a, b)
					      WHERE keep.a = fc.activity_id_a AND keep.b = fc.activity_id_b
					  )
				)`,
				userID, keepA, keepB,
			).Scan(&skippedStale); err != nil {
				return 0, fmt.Errorf("check skipped stale fusion candidates: %w", err)
			}
			if skippedStale {
				advanceSeq = false
			}
		}
	} else {
		if _, err := tx.Exec(ctx,
			`DELETE FROM fusion_candidates fc
			 WHERE (fc.user_id, fc.activity_id_a, fc.activity_id_b) IN (
			     SELECT fc2.user_id, fc2.activity_id_a, fc2.activity_id_b
			     FROM fusion_candidates fc2
			     WHERE fc2.user_id = $1 AND fc2.dismissed_at IS NULL
			     FOR UPDATE SKIP LOCKED
			 )`,
			userID,
		); err != nil {
			return 0, fmt.Errorf("clear non-dismissed fusion candidates: %w", err)
		}
		if advanceSeq {
			var skippedStale bool
			if err := tx.QueryRow(ctx,
				`SELECT EXISTS(
					SELECT 1 FROM fusion_candidates
					WHERE user_id = $1 AND dismissed_at IS NULL
				)`,
				userID,
			).Scan(&skippedStale); err != nil {
				return 0, fmt.Errorf("check remaining fusion candidates: %w", err)
			}
			if skippedStale {
				advanceSeq = false
			}
		}
	}

	if advanceSeq {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET fusion_computed_seq = GREATEST(fusion_computed_seq, $2) WHERE id = $1`,
			userID, computedSeq,
		); err != nil {
			return 0, fmt.Errorf("update fusion_computed_seq: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return newCandidatesCount, nil
}

// InvalidateFusionCache increments fusion_invalidation_seq and updates
// fusion_invalidated_at with wall-clock time for a user.
func (db *DB) InvalidateFusionCache(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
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

// DeleteFusionCandidatesForActivity löscht alle gecachten Kandidatenpaare
// in denen die gegebene Aktivität auf einer der beiden Seiten vorkommt.
// Wird nach einer erfolgreichen Fusion-Merge aufgerufen um veraltete Paare sofort zu entfernen.
func (db *DB) DeleteFusionCandidatesForActivity(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM fusion_candidates WHERE activity_id_a = $1 OR activity_id_b = $1`,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("delete fusion candidates for activity: %w", err)
	}
	return nil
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
