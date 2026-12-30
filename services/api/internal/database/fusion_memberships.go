package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// FusionMembership is a single (merged_id, source_id, field_key, user_id) row.
// This is the DATABASE-layer type. The API-response type (handler.FusionMembershipResponse)
// only carries source_id + field_key and lives in the handler package.
type FusionMembership struct {
	MergedID string
	SourceID string
	FieldKey string
	UserID   string
}

// InsertFusionMemberships writes memberships transactionally.
// tx MUST be an active pgx.Tx — passing *pgxpool.Pool would send the batch on an
// auto-commit connection and break atomicity with the surrounding write.
// The restrictive type guarantees the caller is inside a transaction.
//
// pgx batch-mode note: if op N fails with FK-violation, iteration stops; remaining
// queued ops are not executed but the connection is cleanly reset by br.Close().
// The surrounding tx-rollback reverts everything.
func InsertFusionMemberships(ctx context.Context, tx pgx.Tx, memberships []FusionMembership) error {
	if len(memberships) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, m := range memberships {
		batch.Queue(
			`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			 VALUES ($1, $2, $3, $4)
			 ON CONFLICT DO NOTHING`,
			m.MergedID, m.SourceID, m.FieldKey, m.UserID,
		)
	}
	br := tx.SendBatch(ctx, batch)
	defer br.Close()
	for i := range memberships {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("insert membership %d: %w", i, err)
		}
	}
	return nil
}

// DeleteFusionMembershipsForMerged removes all memberships for a merged activity.
// Reverting a fusion calls it in the transaction that deletes the merged activity.
func DeleteFusionMembershipsForMerged(ctx context.Context, tx pgx.Tx, mergedID string) error {
	_, err := tx.Exec(ctx,
		`DELETE FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID)
	return err
}

// IsFusionResult reports whether this account's activity is a derived result.
// Original recordings remain eligible even when they are fusion sources.
func (db *DB) IsFusionResult(ctx context.Context, userID, activityID string) (bool, error) {
	var result bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activity_fusion_memberships
		WHERE user_id = $1 AND merged_id = $2)`, userID, activityID).Scan(&result)
	return result, err
}

// GetFusionMembershipsForMerged returns all memberships for a merged activity.
func (db *DB) GetFusionMembershipsForMerged(ctx context.Context, mergedID string) ([]FusionMembership, error) {
	return getFusionMembershipsForMergedOnQuerier(ctx, db.Pool, mergedID)
}

// GetFusionMembershipsForMergedTx is the tx-bound variant of GetFusionMembershipsForMerged.
// Use when the read must participate in a transaction — e.g. under an advisory lock in
// RevertFusion, so that a concurrent revert cannot see stale membership state between
// the lock acquisition and the actual membership read.
//
// The parameter type is pgx.Tx (not Querier) to enforce the contract at compile-time:
// passing a *pgxpool.Pool here would silently bypass the advisory-lock scope, allowing
// a concurrent revert to interleave between lock acquisition and the membership read.
func (db *DB) GetFusionMembershipsForMergedTx(ctx context.Context, tx pgx.Tx, mergedID string) ([]FusionMembership, error) {
	return getFusionMembershipsForMergedOnQuerier(ctx, tx, mergedID)
}

// getFusionMembershipsForMergedOnQuerier is the shared implementation for both
// GetFusionMembershipsForMerged and GetFusionMembershipsForMergedTx.
func getFusionMembershipsForMergedOnQuerier(ctx context.Context, q Querier, mergedID string) ([]FusionMembership, error) {
	rows, err := q.Query(ctx,
		`SELECT merged_id, source_id, field_key, user_id
		 FROM activity_fusion_memberships
		 WHERE merged_id = $1
		 ORDER BY field_key, source_id`, mergedID)
	if err != nil {
		return nil, fmt.Errorf("query memberships for merged: %w", err)
	}
	defer rows.Close()
	var out []FusionMembership
	for rows.Next() {
		var m FusionMembership
		if err := rows.Scan(&m.MergedID, &m.SourceID, &m.FieldKey, &m.UserID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetFusionMembershipsAsSource returns memberships where activityID is a source.
// Used by tests to assert "this activity is a fusion source" and by RevertFusion
// cross-fusion-check.
func (db *DB) GetFusionMembershipsAsSource(ctx context.Context, activityID string) ([]FusionMembership, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT merged_id, source_id, field_key, user_id
		 FROM activity_fusion_memberships
		 WHERE source_id = $1
		 ORDER BY merged_id, field_key`, activityID)
	if err != nil {
		return nil, fmt.Errorf("query memberships as source: %w", err)
	}
	defer rows.Close()
	var out []FusionMembership
	for rows.Next() {
		var m FusionMembership
		if err := rows.Scan(&m.MergedID, &m.SourceID, &m.FieldKey, &m.UserID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountFusionMembershipsAsSource returns how many distinct merged activities
// of the owner reference activityID as a source (fusionSourceCountSQL). Drives
// the Cross-Fusion badge.
func (db *DB) CountFusionMembershipsAsSource(ctx context.Context, activityID string) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx,
		`SELECT `+fusionSourceCountSQL+` FROM activities a WHERE a.id = $1`,
		activityID).Scan(&n)
	return n, err
}

// AnyUsedAsFusionSource reports whether one of these activities of the account
// already went into a merged recording (fusionSourceCountSQL).
func AnyUsedAsFusionSource(ctx context.Context, q Querier, userID string, activityIDs []string) (bool, error) {
	var used bool
	err := q.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities a WHERE a.id = ANY($1) AND a.user_id = $2 AND `+fusionSourceCountSQL+` > 0)`,
		activityIDs, userID).Scan(&used)
	return used, err
}

// GetFusionMembershipsForActivities returns every membership row whose merged_id is in
// the given slice, plus the source-count per activity. One roundtrip instead of N+1
// per-row queries on list endpoints.
//
// Returns:
//   - memberships: map[mergedID] -> []FusionMembership  (only merged activities are keys)
//   - sourceCounts: map[sourceID] -> int                (only source activities are keys)
func (db *DB) GetFusionMembershipsForActivities(
	ctx context.Context,
	activityIDs []string,
) (memberships map[string][]FusionMembership, sourceCounts map[string]int, err error) {
	return getFusionMembershipsForActivities(ctx, db.Pool, activityIDs, "")
}

func getFusionMembershipsForActivities(ctx context.Context, q dbQueryer, activityIDs []string, accountID string) (memberships map[string][]FusionMembership, sourceCounts map[string]int, err error) {
	if len(activityIDs) == 0 {
		return map[string][]FusionMembership{}, map[string]int{}, nil
	}

	memberships = make(map[string][]FusionMembership)
	sourceCounts = make(map[string]int)
	membershipTable := "activity_fusion_memberships"
	accountPredicate := ""
	args := []any{activityIDs}
	if accountID != "" {
		membershipTable = "public.activity_fusion_memberships"
		// Check both activities as well as the denormalized membership owner.
		accountPredicate = ` AND m.user_id = $2
			AND EXISTS (SELECT 1 FROM public.activities a WHERE a.id = m.merged_id AND a.user_id = $2)
			AND EXISTS (SELECT 1 FROM public.activities a WHERE a.id = m.source_id AND a.user_id = $2)`
		args = append(args, accountID)
	}

	// Memberships where any given id is the merged_id.
	rows, err := q.Query(ctx,
		`SELECT m.merged_id, m.source_id, m.field_key, m.user_id
		 FROM `+membershipTable+` m
		 WHERE m.merged_id = ANY($1)`+accountPredicate+`
		 ORDER BY m.merged_id, m.field_key, m.source_id`,
		args...,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query memberships for batch: %w", err)
	}
	for rows.Next() {
		var m FusionMembership
		if err := rows.Scan(&m.MergedID, &m.SourceID, &m.FieldKey, &m.UserID); err != nil {
			rows.Close()
			return nil, nil, err
		}
		memberships[m.MergedID] = append(memberships[m.MergedID], m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()

	// Source counts where any given id is the source_id.
	countRows, err := q.Query(ctx,
		`SELECT m.source_id, COUNT(DISTINCT m.merged_id)
		 FROM `+membershipTable+` m
		 WHERE m.source_id = ANY($1)`+accountPredicate+`
		 GROUP BY m.source_id`,
		args...,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query source counts for batch: %w", err)
	}
	defer countRows.Close()
	for countRows.Next() {
		var sid string
		var cnt int
		if err := countRows.Scan(&sid, &cnt); err != nil {
			return nil, nil, err
		}
		sourceCounts[sid] = cnt
	}
	if err := countRows.Err(); err != nil {
		return nil, nil, err
	}
	return memberships, sourceCounts, nil
}

// GetLatestEditData returns the edit_data JSONB of the most recent activity_edits
// row for (activity_id, edit_type). Returns nil (no error) if no row exists.
//
// SCOPE WARNING: this function does NOT filter by user_id. Callers MUST
// confirm the activityID belongs to the authenticated user BEFORE calling
// this helper — otherwise edit metadata could leak across users.
// Today's only caller (postCommitFusionCleanup) enforces this via
// prior GetActivity + ownership-check.
func (db *DB) GetLatestEditData(ctx context.Context, activityID, editType string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := db.Pool.QueryRow(ctx,
		`SELECT edit_data FROM activity_edits
		 WHERE activity_id = $1 AND edit_type = $2
		 ORDER BY created_at DESC LIMIT 1`,
		activityID, editType).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("GetLatestEditData(%s, %s): %w", activityID, editType, err)
	}
	return raw, nil
}

// GetActivityTitle returns the display title of an activity.
// Used by the sidecar writer to embed a human-readable source title in the
// FusionMemberSnapshot.
func (db *DB) GetActivityTitle(ctx context.Context, activityID string) (string, error) {
	var title string
	err := db.Pool.QueryRow(ctx,
		`SELECT `+ActivityDisplayTitleSQL("a")+`
		FROM activities a WHERE a.id = $1`,
		activityID).Scan(&title)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return title, err
}

// GetActivityTitles returns a map of activity_id -> title for the given IDs.
// Missing IDs are absent from the returned map (not an error).
// Used by postCommitFusionCleanup to batch-load source titles in one query.
func (db *DB) GetActivityTitles(ctx context.Context, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT a.id, `+ActivityDisplayTitleSQL("a")+`
		FROM activities a WHERE a.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string, len(ids))
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, rows.Err()
}

// ListSourcesForMerged returns distinct source_ids of a merged activity.
// Used by RevertFusion to restore sources.
func (db *DB) ListSourcesForMerged(ctx context.Context, mergedID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT DISTINCT source_id FROM activity_fusion_memberships WHERE merged_id = $1`,
		mergedID)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
