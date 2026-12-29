package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CreateTargetReport(ctx context.Context, userID string, input model.CreateTargetReportInput) (*model.TargetReport, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("%w: user is required", ErrTargetOverlayValidation)
	}
	if err := validateCreateTargetReportInput(input); err != nil {
		return nil, err
	}
	scopes, err := db.targetOverlayVisibleScopesForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	visible, err := db.CanViewTargetOverlaySubject(ctx, userID, false, input.SubjectKind, input.SubjectID, scopes)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, ErrTargetNotFound
	}
	if err := db.validateTargetOverlayAccessScopeForSubject(ctx, userID, input.SubjectKind, input.SubjectID, targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID); err != nil {
		return nil, err
	}
	if input.SourceActivityID != nil {
		if owns, err := db.userOwnsActivity(ctx, userID, *input.SourceActivityID); err != nil {
			return nil, err
		} else if !owns {
			return nil, ErrTargetNotFound
		}
	}
	if err := validateTargetOverlayVersion(ctx, db.Pool, input.SubjectKind, input.SubjectID, input.TargetVersionID); err != nil {
		return nil, err
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create target report: %w", err)
	}
	defer tx.Rollback(ctx)

	report, err := insertTargetReportTx(ctx, tx, userID, input)
	if err != nil {
		return nil, err
	}
	if _, err := insertTargetReportStatusTx(ctx, tx, userID, report.ID, "open", "created"); err != nil {
		return nil, err
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, report.SubjectKind, report.SubjectID, report.TargetVersionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create target report: %w", err)
	}
	status := "open"
	report.LatestStatus = &status
	return report, nil
}

func insertTargetReportTx(ctx context.Context, tx pgx.Tx, userID string, input model.CreateTargetReportInput) (*model.TargetReport, error) {
	visibility := targetOverlayVisibilityOrDefault(input.Visibility)
	attribution := strings.TrimSpace(input.AttributionMode)
	if attribution == "" {
		attribution = "named"
	}
	sourcePolicy := strings.TrimSpace(input.SourcePolicyKey)
	if sourcePolicy == "" {
		sourcePolicy = "none"
	}
	observedAt := input.ObservedAt
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	appliesTo := rawOrDefault(input.AppliesTo, `{}`)
	mediaRefs := rawOrDefault(input.MediaRefs, `[]`)

	report := &model.TargetReport{}
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_reports (
			overlay_subject_kind, subject_id, target_version_id, author_user_id,
			report_type, visibility, access_scope_id, attribution_mode, applies_to,
			condition_state, condition_severity, description, source_activity_id,
			source_policy_key, media_refs, observed_at, valid_from, valid_until,
			moderation_state, resolver_effect, redaction_policy_key
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, 'visible', 'none', $19)
		RETURNING id, overlay_subject_kind, subject_id, target_version_id, author_user_id,
		          report_type, visibility, access_scope_id, attribution_mode, applies_to,
		          condition_state, condition_severity, description, source_activity_id,
		          source_policy_key, media_refs, observed_at, valid_from, valid_until,
		          moderation_state, resolver_effect, redaction_policy_key, created_at, updated_at
	`, strings.TrimSpace(input.SubjectKind), strings.TrimSpace(input.SubjectID), input.TargetVersionID, userID,
		strings.TrimSpace(input.ReportType), visibility, input.AccessScopeID, attribution, appliesTo,
		input.ConditionState, input.ConditionSeverity, strings.TrimSpace(input.Description), input.SourceActivityID,
		sourcePolicy, mediaRefs, observedAt, input.ValidFrom, input.ValidUntil, input.RedactionPolicyKey).Scan(
		&report.ID, &report.SubjectKind, &report.SubjectID, &report.TargetVersionID, &report.AuthorUserID,
		&report.ReportType, &report.Visibility, &report.AccessScopeID, &report.AttributionMode, &report.AppliesTo,
		&report.ConditionState, &report.ConditionSeverity, &report.Description, &report.SourceActivityID,
		&report.SourcePolicyKey, &report.MediaRefs, &report.ObservedAt, &report.ValidFrom, &report.ValidUntil,
		&report.ModerationState, &report.ResolverEffect, &report.RedactionPolicyKey, &report.CreatedAt, &report.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert target report: %w", err)
	}
	return report, nil
}

func (db *DB) GetTargetReport(ctx context.Context, userID string, seesDeleted bool, reportID string, visibleScopes []string) (*model.TargetReport, error) {
	reportID = strings.TrimSpace(reportID)
	if reportID == "" {
		return nil, fmt.Errorf("%w: report id is required", ErrTargetOverlayValidation)
	}
	report, err := db.loadTargetReport(ctx, userID, seesDeleted, reportID)
	if err != nil {
		return nil, err
	}
	if ok, err := db.canReadOverlayRow(ctx, userID, seesDeleted, report.SubjectKind, report.SubjectID, report.Visibility, report.AccessScopeID, report.AuthorUserID, visibleScopes); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrTargetNotFound
	}
	if !canReadTargetReportAfterModeration(report, userID, false) {
		return nil, ErrTargetNotFound
	}
	if err := db.redactTargetReportForViewer(ctx, report, userID, false); err != nil {
		return nil, err
	}
	return report, nil
}

func (db *DB) GetTargetReportForManagement(ctx context.Context, userID string, isAdmin bool, reportID string) (*model.TargetReport, error) {
	reportID = strings.TrimSpace(reportID)
	if reportID == "" {
		return nil, fmt.Errorf("%w: report id is required", ErrTargetOverlayValidation)
	}
	return db.loadTargetReport(ctx, userID, isAdmin, reportID)
}

// loadTargetReport reads a report whatever its visibility. To others than
// administrators, one by a deleted account or on an object of one does not
// exist.
func (db *DB) loadTargetReport(ctx context.Context, userID string, isAdmin bool, reportID string) (*model.TargetReport, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	report, err := scanTargetReportRow(db.Pool.QueryRow(ctx, targetReportSelectSQL()+`
		WHERE r.id = $1
		  AND (r.author_user_id = $2::uuid OR `+accesssql.KeptForViewerSQL("$3::boolean", accesssql.NoDeletedAccountSQL("r.author_user_id"))+`)
		  AND `+accesssql.KeptForViewerSQL("$3::boolean", targetKeptSQL("r.overlay_subject_kind", "r.subject_id")),
		reportID, userArg, isAdmin))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTargetNotFound
	}
	if err != nil {
		return nil, err
	}
	return report, nil
}

func (db *DB) ListTargetReports(ctx context.Context, params model.ListTargetReportsParams) ([]model.TargetReport, error) {
	if strings.TrimSpace(params.ReportType) != "" {
		if err := validateReportType(params.ReportType); err != nil {
			return nil, err
		}
	}
	if ok, err := db.CanViewTargetOverlaySubject(ctx, params.UserID, params.Admin, params.SubjectKind, params.SubjectID, params.VisibleAccessScopeIDs); err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	args := []any{params.SubjectKind, params.SubjectID, params.TargetVersionID, targetLimit(params.Limit), targetOffset(params.Offset)}
	where := `r.overlay_subject_kind = $1 AND r.subject_id = $2 AND r.target_version_id IS NOT DISTINCT FROM $3`
	if params.ReportType != "" {
		args = append(args, params.ReportType)
		where += fmt.Sprintf(" AND r.report_type = $%d", len(args))
	}
	if !params.Admin {
		where += " AND r.moderation_state = 'visible'"
	}
	where += overlayVisibilitySQL("r", "author_user_id", params.UserID, params.VisibleAccessScopeIDs, params.Admin, &args)
	rows, err := db.Pool.Query(ctx, targetReportSelectSQL()+`
		WHERE `+where+`
		ORDER BY r.observed_at DESC, r.id DESC
		LIMIT $4 OFFSET $5
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("list target reports: %w", err)
	}
	defer rows.Close()
	var reports []model.TargetReport
	for rows.Next() {
		report, err := scanTargetReportRows(rows)
		if err != nil {
			return nil, err
		}
		if err := db.redactTargetReportForViewer(ctx, report, params.UserID, params.Admin); err != nil {
			return nil, err
		}
		reports = append(reports, *report)
	}
	return reports, rows.Err()
}

func targetReportSelectSQL() string {
	return `
		SELECT r.id, r.overlay_subject_kind, r.subject_id, r.target_version_id, r.author_user_id,
		       r.report_type, r.visibility, r.access_scope_id, r.attribution_mode, r.applies_to,
		       r.condition_state, r.condition_severity, r.description, r.source_activity_id,
		       r.source_policy_key, r.media_refs, r.observed_at, r.valid_from, r.valid_until,
		       r.moderation_state, r.resolver_effect, r.redaction_policy_key, r.created_at, r.updated_at,
		       ls.status
		FROM target_reports r
		LEFT JOIN LATERAL (
			SELECT status
			FROM target_report_status_events e
			WHERE e.report_id = r.id
			ORDER BY e.created_at DESC, e.id DESC
			LIMIT 1
		) ls ON true`
}

func scanTargetReportRow(row pgx.Row) (*model.TargetReport, error) {
	report := &model.TargetReport{}
	err := row.Scan(
		&report.ID, &report.SubjectKind, &report.SubjectID, &report.TargetVersionID, &report.AuthorUserID,
		&report.ReportType, &report.Visibility, &report.AccessScopeID, &report.AttributionMode, &report.AppliesTo,
		&report.ConditionState, &report.ConditionSeverity, &report.Description, &report.SourceActivityID,
		&report.SourcePolicyKey, &report.MediaRefs, &report.ObservedAt, &report.ValidFrom, &report.ValidUntil,
		&report.ModerationState, &report.ResolverEffect, &report.RedactionPolicyKey, &report.CreatedAt, &report.UpdatedAt,
		&report.LatestStatus,
	)
	return report, err
}

func scanTargetReportRows(rows pgx.Rows) (*model.TargetReport, error) {
	return scanTargetReportRow(rows)
}
