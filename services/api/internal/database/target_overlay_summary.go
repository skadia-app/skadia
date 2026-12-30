package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) RebuildTargetOverlaySummary(ctx context.Context, subjectKind, subjectID string, targetVersionID *string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin rebuild target overlay summary: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, subjectKind, subjectID, targetVersionID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockTargetSummaryTx lets only one transaction at a time rebuild a stored
// summary, or one that began earlier could overwrite it with what it had read
// before the other's change.
func lockTargetSummaryTx(ctx context.Context, tx pgx.Tx, summary string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, summary); err != nil {
		return fmt.Errorf("lock target summary: %w", err)
	}
	return nil
}

// rebuildTargetOverlaySummaryTx stores the public numbers of an object. They
// leave out deleted accounts; the counting refresh calls this when an account
// is deleted or restored. A transaction that rebuilds several objects sorts
// them, since each one stays locked until it ends.
func rebuildTargetOverlaySummaryTx(ctx context.Context, tx pgx.Tx, subjectKind, subjectID string, targetVersionID *string) error {
	if err := validateOverlaySubjectKind(subjectKind); err != nil {
		return err
	}
	return dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
		return storeTargetOverlaySummaryTx(part, tx, subjectKind, subjectID, targetVersionID)
	})
}

func storeTargetOverlaySummaryTx(ctx context.Context, tx pgx.Tx, subjectKind, subjectID string, targetVersionID *string) error {
	version := ""
	if targetVersionID != nil {
		version = *targetVersionID
	}
	if err := lockTargetSummaryTx(ctx, tx, "target_overlay_summary:"+subjectKind+":"+subjectID+":"+version); err != nil {
		return err
	}
	var summary model.TargetOverlaySummary
	if err := tx.QueryRow(ctx, `
		WITH public_reports AS (
			SELECT r.*
			FROM target_reports r
			JOIN LATERAL (
				SELECT status
				FROM target_report_status_events e
				WHERE e.report_id = r.id
				ORDER BY e.created_at DESC, e.id DESC
				LIMIT 1
			) ls ON true
			WHERE r.overlay_subject_kind = $1
			  AND r.subject_id = $2
			  AND r.target_version_id IS NOT DISTINCT FROM $3
			  AND r.visibility = 'public'
			  AND r.moderation_state = 'visible'
			  AND `+accesssql.NoDeletedAccountSQL("r.author_user_id")+`
			  AND ls.status IN ('open', 'informational')
			  AND (r.valid_from IS NULL OR r.valid_from <= NOW())
			  AND (r.valid_until IS NULL OR r.valid_until >= NOW())
		),
		condition AS (
			SELECT condition_state, condition_severity, observed_at
			FROM public_reports
			WHERE report_type IN ('condition', 'warning', 'closure', 'trail_work')
			ORDER BY COALESCE(condition_severity, 0) DESC, observed_at DESC, id DESC
			LIMIT 1
		),
		public_observations AS (
			SELECT occurred_at
			FROM target_activity_observations
			WHERE overlay_subject_kind = $1
			  AND subject_id = $2
			  AND target_version_id IS NOT DISTINCT FROM $3
			  AND visibility = 'public'
			  AND superseded_at IS NULL
			  AND activity_id IS NULL
			  AND `+accesssql.NoDeletedAccountSQL("user_id")+`
		),
		public_content AS (
			SELECT content_kind, payload
			FROM target_user_content
			WHERE overlay_subject_kind = $1
			  AND subject_id = $2
			  AND target_version_id IS NOT DISTINCT FROM $3
			  AND visibility = 'public'
			  AND moderation_state = 'visible'
			  AND deleted_at IS NULL
			  AND `+accesssql.AccountNotDeletedSQL("user_id")+`
		)
		SELECT
			(SELECT COUNT(*)::int FROM public_reports),
			(SELECT MAX(observed_at) FROM public_reports),
			(SELECT condition_state FROM condition),
			(SELECT condition_severity FROM condition),
			(SELECT observed_at FROM condition),
			(SELECT COUNT(*)::int FROM public_observations WHERE occurred_at >= NOW() - INTERVAL '30 days'),
			(SELECT MAX(occurred_at) FROM public_observations),
			(SELECT COUNT(*)::int FROM public_content WHERE content_kind = 'comment'),
			(SELECT COUNT(*)::int FROM public_content WHERE content_kind = 'rating'),
			(
				SELECT AVG((payload->>'rating')::double precision)
				FROM public_content
				WHERE content_kind = 'rating'
				  AND jsonb_typeof(payload->'rating') = 'number'
			),
			(SELECT COUNT(*)::int FROM public_content WHERE content_kind = 'completion'),
			(SELECT COUNT(*)::int FROM public_content WHERE content_kind = 'check_in')
	`, subjectKind, subjectID, targetVersionID).Scan(
		&summary.PublicOpenReportCount,
		&summary.LatestReportAt,
		&summary.CurrentConditionState,
		&summary.CurrentConditionSeverity,
		&summary.CurrentConditionObservedAt,
		&summary.PublicRecentObservationCount30d,
		&summary.LastObservationAt,
		&summary.PublicCommentCount,
		&summary.PublicRatingCount,
		&summary.PublicRatingMean,
		&summary.PublicCompletionCount,
		&summary.PublicCheckInCount,
	); err != nil {
		return fmt.Errorf("build target overlay summary: %w", err)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO target_overlay_summary_projection (
			overlay_subject_kind, subject_id, target_version_id, visibility_scope,
			public_open_report_count, latest_report_at, current_condition_state,
			current_condition_severity, current_condition_observed_at,
			public_recent_observation_count_30d, last_observation_at,
			public_comment_count, public_rating_count, public_rating_mean,
			public_completion_count, public_check_in_count, updated_at, source_hash
		)
		VALUES ($1, $2, $3, 'public', $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, NOW(), '')
		ON CONFLICT (overlay_subject_kind, subject_id, target_version_id, visibility_scope)
		DO UPDATE SET
			public_open_report_count = EXCLUDED.public_open_report_count,
			latest_report_at = EXCLUDED.latest_report_at,
			current_condition_state = EXCLUDED.current_condition_state,
			current_condition_severity = EXCLUDED.current_condition_severity,
			current_condition_observed_at = EXCLUDED.current_condition_observed_at,
			public_recent_observation_count_30d = EXCLUDED.public_recent_observation_count_30d,
			last_observation_at = EXCLUDED.last_observation_at,
			public_comment_count = EXCLUDED.public_comment_count,
			public_rating_count = EXCLUDED.public_rating_count,
			public_rating_mean = EXCLUDED.public_rating_mean,
			public_completion_count = EXCLUDED.public_completion_count,
			public_check_in_count = EXCLUDED.public_check_in_count,
			updated_at = NOW()
	`, subjectKind, subjectID, targetVersionID,
		summary.PublicOpenReportCount, summary.LatestReportAt, summary.CurrentConditionState,
		summary.CurrentConditionSeverity, summary.CurrentConditionObservedAt,
		summary.PublicRecentObservationCount30d, summary.LastObservationAt,
		summary.PublicCommentCount, summary.PublicRatingCount, summary.PublicRatingMean,
		summary.PublicCompletionCount, summary.PublicCheckInCount)
	if err != nil {
		return fmt.Errorf("upsert target overlay summary: %w", err)
	}
	return nil
}

func (db *DB) GetTargetOverlaySummary(ctx context.Context, subjectKind, subjectID string, targetVersionID *string) (*model.TargetOverlaySummary, error) {
	return getTargetOverlaySummary(ctx, db.Pool, subjectKind, subjectID, targetVersionID)
}

func getTargetOverlaySummary(ctx context.Context, q dbQueryer, subjectKind, subjectID string, targetVersionID *string) (*model.TargetOverlaySummary, error) {
	summary := &model.TargetOverlaySummary{}
	if err := q.QueryRow(ctx, `
		SELECT overlay_subject_kind, subject_id, target_version_id, visibility_scope,
		       public_open_report_count, latest_report_at, current_condition_state,
		       current_condition_severity, current_condition_observed_at,
		       public_recent_observation_count_30d, last_observation_at,
		       public_comment_count, public_rating_count, public_rating_mean,
		       public_completion_count, public_check_in_count, updated_at
		FROM target_overlay_summary_projection
		WHERE overlay_subject_kind = $1
		  AND subject_id = $2
		  AND target_version_id IS NOT DISTINCT FROM $3
		  AND visibility_scope = 'public'
	`, subjectKind, subjectID, targetVersionID).Scan(
		&summary.SubjectKind, &summary.SubjectID, &summary.TargetVersionID, &summary.VisibilityScope,
		&summary.PublicOpenReportCount, &summary.LatestReportAt, &summary.CurrentConditionState,
		&summary.CurrentConditionSeverity, &summary.CurrentConditionObservedAt,
		&summary.PublicRecentObservationCount30d, &summary.LastObservationAt,
		&summary.PublicCommentCount, &summary.PublicRatingCount, &summary.PublicRatingMean,
		&summary.PublicCompletionCount, &summary.PublicCheckInCount, &summary.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get target overlay summary: %w", err)
	}
	return summary, nil
}

func (db *DB) GetTargetOverlaySummaryForViewer(ctx context.Context, userID string, seesDeleted bool, subjectKind, subjectID string, targetVersionID *string, visibleScopes []string) (*model.TargetOverlaySummary, error) {
	if ok, err := db.CanViewTargetOverlaySubject(ctx, userID, seesDeleted, subjectKind, subjectID, visibleScopes); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrTargetNotFound
	}
	return db.GetTargetOverlaySummary(ctx, subjectKind, subjectID, targetVersionID)
}
