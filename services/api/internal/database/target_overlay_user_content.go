package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CreateTargetUserContent(ctx context.Context, userID string, input model.CreateTargetUserContentInput) (*model.TargetUserContent, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("%w: user is required", ErrTargetOverlayValidation)
	}
	if err := validateCreateTargetUserContentInput(input); err != nil {
		return nil, err
	}
	scopes, err := db.targetOverlayVisibleScopesForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if ok, err := db.CanViewTargetOverlaySubject(ctx, userID, false, input.SubjectKind, input.SubjectID, scopes); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrTargetNotFound
	}
	if err := db.validateTargetOverlayAccessScopeForSubject(ctx, userID, input.SubjectKind, input.SubjectID, targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID); err != nil {
		return nil, err
	}
	if err := validateTargetOverlayVersion(ctx, db.Pool, input.SubjectKind, input.SubjectID, input.TargetVersionID); err != nil {
		return nil, err
	}
	if input.ActivityID != nil {
		if owns, err := db.userOwnsActivity(ctx, userID, *input.ActivityID); err != nil {
			return nil, err
		} else if !owns {
			return nil, ErrTargetNotFound
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create target user content: %w", err)
	}
	defer tx.Rollback(ctx)
	content, err := upsertTargetUserContentTx(ctx, tx, userID, input)
	if err != nil {
		return nil, err
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, content.SubjectKind, content.SubjectID, content.TargetVersionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create target user content: %w", err)
	}
	return content, nil
}

func upsertTargetUserContentTx(ctx context.Context, q Querier, userID string, input model.CreateTargetUserContentInput) (*model.TargetUserContent, error) {
	visibility := targetOverlayVisibilityOrDefault(input.Visibility)
	payload := rawOrDefault(input.Payload, `{}`)
	activityTuple := rawOrDefault(input.ActivityTuple, `{}`)
	kind := strings.TrimSpace(input.ContentKind)
	conflictWhere := ""
	switch kind {
	case "save":
		conflictWhere = "content_kind = 'save' AND deleted_at IS NULL"
	case "rating":
		conflictWhere = "content_kind = 'rating' AND deleted_at IS NULL"
	}
	query := `
		INSERT INTO target_user_content (
			overlay_subject_kind, subject_id, target_version_id, user_id, content_kind,
			activity_id, activity_tuple, payload, visibility, access_scope_id, moderation_state
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'visible')`
	if conflictWhere != "" {
		query += `
		ON CONFLICT (overlay_subject_kind, subject_id, target_version_id, user_id)
		WHERE ` + conflictWhere + `
		DO UPDATE SET payload = EXCLUDED.payload,
		              visibility = EXCLUDED.visibility,
		              access_scope_id = EXCLUDED.access_scope_id,
		              updated_at = NOW()`
	}
	query += `
		RETURNING id, overlay_subject_kind, subject_id, target_version_id, user_id,
		          content_kind, activity_id, activity_tuple, payload, visibility,
		          access_scope_id, moderation_state, created_at, updated_at, deleted_at`
	content := &model.TargetUserContent{}
	if err := q.QueryRow(ctx, query,
		input.SubjectKind, input.SubjectID, input.TargetVersionID, userID, kind,
		input.ActivityID, activityTuple, payload, visibility, input.AccessScopeID,
	).Scan(
		&content.ID, &content.SubjectKind, &content.SubjectID, &content.TargetVersionID, &content.UserID,
		&content.ContentKind, &content.ActivityID, &content.ActivityTuple, &content.Payload, &content.Visibility,
		&content.AccessScopeID, &content.ModerationState, &content.CreatedAt, &content.UpdatedAt, &content.DeletedAt,
	); err != nil {
		return nil, fmt.Errorf("insert target user content: %w", err)
	}
	return content, nil
}

func (db *DB) ListTargetUserContent(ctx context.Context, params model.ListTargetUserContentParams) ([]model.TargetUserContent, error) {
	if strings.TrimSpace(params.ContentKind) != "" {
		if err := validateUserContentKind(params.ContentKind); err != nil {
			return nil, err
		}
	}
	if ok, err := db.CanViewTargetOverlaySubject(ctx, params.UserID, params.Admin, params.SubjectKind, params.SubjectID, params.VisibleAccessScopeIDs); err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	args := []any{params.SubjectKind, params.SubjectID, params.TargetVersionID, targetLimit(params.Limit), targetOffset(params.Offset)}
	where := `c.overlay_subject_kind = $1 AND c.subject_id = $2 AND c.target_version_id IS NOT DISTINCT FROM $3 AND c.deleted_at IS NULL`
	if params.ContentKind != "" {
		args = append(args, params.ContentKind)
		where += fmt.Sprintf(" AND c.content_kind = $%d", len(args))
	}
	if !params.Admin {
		where += " AND c.moderation_state = 'visible'"
	}
	where += overlayVisibilitySQL("c", "user_id", params.UserID, params.VisibleAccessScopeIDs, params.Admin, &args)
	rows, err := db.Pool.Query(ctx, `
		SELECT id, overlay_subject_kind, subject_id, target_version_id, user_id,
		       content_kind, activity_id, activity_tuple, payload, visibility,
		       access_scope_id, moderation_state, created_at, updated_at, deleted_at
		FROM target_user_content c
		WHERE `+where+`
		ORDER BY c.created_at DESC, c.id DESC
		LIMIT $4 OFFSET $5
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("list target user content: %w", err)
	}
	defer rows.Close()
	var content []model.TargetUserContent
	for rows.Next() {
		var row model.TargetUserContent
		if err := rows.Scan(
			&row.ID, &row.SubjectKind, &row.SubjectID, &row.TargetVersionID, &row.UserID,
			&row.ContentKind, &row.ActivityID, &row.ActivityTuple, &row.Payload, &row.Visibility,
			&row.AccessScopeID, &row.ModerationState, &row.CreatedAt, &row.UpdatedAt, &row.DeletedAt,
		); err != nil {
			return nil, err
		}
		content = append(content, row)
	}
	return content, rows.Err()
}

func (db *DB) DeleteTargetUserContent(ctx context.Context, userID, contentID string) error {
	userID = strings.TrimSpace(userID)
	contentID = strings.TrimSpace(contentID)
	if userID == "" || contentID == "" {
		return fmt.Errorf("%w: user and content are required", ErrTargetOverlayValidation)
	}
	var subjectKind, subjectID string
	var targetVersionID *string
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete target user content: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `
		UPDATE target_user_content
		SET deleted_at = COALESCE(deleted_at, NOW()), updated_at = NOW()
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL
		RETURNING overlay_subject_kind, subject_id, target_version_id
	`, contentID, userID).Scan(&subjectKind, &subjectID, &targetVersionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTargetNotFound
		}
		return fmt.Errorf("delete target user content: %w", err)
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, subjectKind, subjectID, targetVersionID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
