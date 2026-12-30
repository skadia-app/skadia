package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) AddTargetReportStatus(ctx context.Context, userID string, reportID string, input model.AddTargetReportStatusInput) (*model.TargetReportStatusEvent, error) {
	userID = strings.TrimSpace(userID)
	reportID = strings.TrimSpace(reportID)
	status := strings.TrimSpace(input.Status)
	if userID == "" || reportID == "" {
		return nil, fmt.Errorf("%w: user and report are required", ErrTargetOverlayValidation)
	}
	if err := validateReportStatus(status); err != nil {
		return nil, err
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin add target report status: %w", err)
	}
	defer tx.Rollback(ctx)
	var subjectKind, subjectID string
	var targetVersionID *string
	if err := tx.QueryRow(ctx, `
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_reports
		WHERE id = $1
	`, reportID).Scan(&subjectKind, &subjectID, &targetVersionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTargetNotFound
		}
		return nil, fmt.Errorf("load target report for status: %w", err)
	}
	if status == "redacted" {
		if _, err := tx.Exec(ctx, `
			UPDATE target_reports
			SET moderation_state = 'redacted', updated_at = NOW()
			WHERE id = $1
		`, reportID); err != nil {
			return nil, fmt.Errorf("redact target report: %w", err)
		}
	}
	event, err := insertTargetReportStatusTx(ctx, tx, userID, reportID, status, input.Reason)
	if err != nil {
		return nil, err
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, subjectKind, subjectID, targetVersionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit add target report status: %w", err)
	}
	return event, nil
}

func insertTargetReportStatusTx(ctx context.Context, tx pgx.Tx, userID, reportID, status, reason string) (*model.TargetReportStatusEvent, error) {
	event := &model.TargetReportStatusEvent{}
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_report_status_events (report_id, actor_user_id, status, reason)
		VALUES ($1, $2, $3, $4)
		RETURNING id, report_id, actor_user_id, status, reason, created_at
	`, reportID, userID, strings.TrimSpace(status), strings.TrimSpace(reason)).Scan(
		&event.ID, &event.ReportID, &event.ActorUserID, &event.Status, &event.Reason, &event.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert target report status: %w", err)
	}
	return event, nil
}

func (db *DB) ListTargetReportStatusEvents(ctx context.Context, userID, reportID string) ([]model.TargetReportStatusEvent, error) {
	report, err := db.GetTargetReport(ctx, userID, false, reportID, nil)
	if err != nil {
		return nil, err
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT id, report_id, actor_user_id, status, reason, created_at
		FROM target_report_status_events
		WHERE report_id = $1
		ORDER BY created_at ASC, id ASC
	`, report.ID)
	if err != nil {
		return nil, fmt.Errorf("list target report statuses: %w", err)
	}
	defer rows.Close()
	var events []model.TargetReportStatusEvent
	for rows.Next() {
		var event model.TargetReportStatusEvent
		if err := rows.Scan(&event.ID, &event.ReportID, &event.ActorUserID, &event.Status, &event.Reason, &event.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}
