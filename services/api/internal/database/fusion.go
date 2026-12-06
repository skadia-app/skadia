package database

import (
	"context"
	"errors"
	"fmt"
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
                a.id,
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
             AND b.id != ref.id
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

// GetAllFusionCandidatePairs gibt alle Paar-Daten aus fusion_candidates für einen User zurück,
// sortiert nach overlap_percent DESC. Wird für die Clique-Berechnung verwendet.
func (db *DB) GetAllFusionCandidatePairs(ctx context.Context, userID string) ([]model.PairData, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec
		FROM fusion_candidates
		WHERE user_id = $1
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

// IsFusionCacheStale prüft ob der Fusion-Cache eines Users veraltet ist.
// Gibt stale=true zurück wenn fusion_invalidation_seq > fusion_computed_seq.
// invalidationSeq wird zurückgegeben damit der Background-Job den Wert snapshotten kann.
// Wenn der User nicht gefunden wird, wird stale=true, invalidationSeq=0, err=nil zurückgegeben.
func (db *DB) IsFusionCacheStale(ctx context.Context, userID string) (stale bool, invalidationSeq int64, err error) {
	var invalidation, computed int64
	err = db.Pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq FROM users WHERE id = $1`,
		userID,
	).Scan(&invalidation, &computed)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return true, 0, nil
		}
		return false, 0, fmt.Errorf("check fusion cache staleness: %w", err)
	}
	return invalidation > computed, invalidation, nil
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

// ReplaceFusionCandidates ersetzt alle gecachten Fusion-Kandidaten eines Users
// in einer einzelnen Transaktion: löscht alte Einträge, fügt neue ein und
// aktualisiert fusion_computed_seq auf den übergebenen computedSeq-Wert.
// Wenn candidates leer ist, werden nur alte Einträge gelöscht und computed_seq gesetzt.
func (db *DB) ReplaceFusionCandidates(ctx context.Context, userID string, candidates []FusionCandidateInsert, computedSeq int64) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`DELETE FROM fusion_candidates WHERE user_id = $1`,
		userID,
	); err != nil {
		return fmt.Errorf("delete old fusion candidates: %w", err)
	}

	if len(candidates) > 0 {
		batch := &pgx.Batch{}
		for _, c := range candidates {
			batch.Queue(
				`INSERT INTO fusion_candidates
					(user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				userID, c.ActivityIDA, c.ActivityIDB, c.OverlapPercent, c.FieldRichnessA, c.FieldRichnessB, c.TimeDiffSec,
			)
		}
		br := tx.SendBatch(ctx, batch)
		for i := range candidates {
			if _, err := br.Exec(); err != nil {
				br.Close() //nolint:errcheck
				return fmt.Errorf("insert fusion candidate %d: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("close batch: %w", err)
		}
	}

	if _, err := tx.Exec(ctx,
		`UPDATE users SET fusion_computed_seq = $2 WHERE id = $1`,
		userID, computedSeq,
	); err != nil {
		return fmt.Errorf("update fusion_computed_seq: %w", err)
	}

	return tx.Commit(ctx)
}

// InvalidateFusionCache erhöht fusion_invalidation_seq eines Users um 1.
// Wird aufgerufen wenn sich Import-Einstellungen ändern, die den Fusion-Queue beeinflussen.
func (db *DB) InvalidateFusionCache(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET fusion_invalidation_seq = fusion_invalidation_seq + 1 WHERE id = $1`,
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
