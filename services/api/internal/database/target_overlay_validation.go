package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var ErrTargetOverlayValidation = errors.New("target overlay validation failed")

func validateOverlaySubjectKind(kind string) error {
	switch model.OverlaySubjectKind(strings.TrimSpace(kind)) {
	case model.OverlaySubjectCourse, model.OverlaySubjectRoutePublication, model.OverlaySubjectPlace,
		model.OverlaySubjectRegion, model.OverlaySubjectCollection:
		return nil
	default:
		return fmt.Errorf("%w: invalid overlay subject kind %q", ErrTargetOverlayValidation, kind)
	}
}

func validateObservationType(observationType string) error {
	switch strings.TrimSpace(observationType) {
	case "matched_traversal", "visit", "dwell", "check_in", "completion":
		return nil
	default:
		return fmt.Errorf("%w: invalid observation type %q", ErrTargetOverlayValidation, observationType)
	}
}

func validateReportType(reportType string) error {
	switch strings.TrimSpace(reportType) {
	case "condition", "issue", "warning", "trail_work", "closure", "metadata":
		return nil
	default:
		return fmt.Errorf("%w: invalid report type %q", ErrTargetOverlayValidation, reportType)
	}
}

func validateReportStatus(status string) error {
	switch strings.TrimSpace(status) {
	case "open", "resolved", "rejected", "superseded", "informational", "redacted":
		return nil
	default:
		return fmt.Errorf("%w: invalid report status %q", ErrTargetOverlayValidation, status)
	}
}

func validateUserContentKind(kind string) error {
	switch strings.TrimSpace(kind) {
	case "comment", "rating", "save", "completion", "check_in":
		return nil
	default:
		return fmt.Errorf("%w: invalid target content kind %q", ErrTargetOverlayValidation, kind)
	}
}

func validateRatingPayload(payload json.RawMessage) error {
	var body struct {
		Rating *float64 `json:"rating"`
	}
	if err := json.Unmarshal(rawOrDefault(payload, `{}`), &body); err != nil {
		return fmt.Errorf("%w: rating payload must be valid JSON", ErrTargetOverlayValidation)
	}
	if body.Rating == nil {
		return fmt.Errorf("%w: rating payload requires rating", ErrTargetOverlayValidation)
	}
	if *body.Rating < 1 || *body.Rating > 5 {
		return fmt.Errorf("%w: rating must be between 1 and 5", ErrTargetOverlayValidation)
	}
	return nil
}

func validateCreateTargetReportInput(input model.CreateTargetReportInput) error {
	if err := validateOverlaySubjectKind(input.SubjectKind); err != nil {
		return err
	}
	if strings.TrimSpace(input.SubjectID) == "" {
		return fmt.Errorf("%w: subject_id is required", ErrTargetOverlayValidation)
	}
	if err := validateReportType(input.ReportType); err != nil {
		return err
	}
	if err := validateOverlayVisibility(targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID); err != nil {
		return err
	}
	if err := validateAttributionMode(input.AttributionMode); err != nil {
		return err
	}
	if strings.TrimSpace(input.Description) == "" {
		return fmt.Errorf("%w: description is required", ErrTargetOverlayValidation)
	}
	return nil
}

func validateCreateTargetObservationInput(input model.CreateTargetActivityObservationInput) error {
	if err := validateOverlaySubjectKind(input.SubjectKind); err != nil {
		return err
	}
	if strings.TrimSpace(input.SubjectID) == "" || strings.TrimSpace(input.SourceType) == "" || strings.TrimSpace(input.SourceID) == "" || strings.TrimSpace(input.SourceOccurrenceKey) == "" {
		return fmt.Errorf("%w: subject and source identity are required", ErrTargetOverlayValidation)
	}
	if err := validateObservationType(input.ObservationType); err != nil {
		return err
	}
	return validateOverlayVisibility(targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID)
}

func validateCreateTargetUserContentInput(input model.CreateTargetUserContentInput) error {
	if err := validateOverlaySubjectKind(input.SubjectKind); err != nil {
		return err
	}
	if strings.TrimSpace(input.SubjectID) == "" {
		return fmt.Errorf("%w: subject_id is required", ErrTargetOverlayValidation)
	}
	if err := validateUserContentKind(input.ContentKind); err != nil {
		return err
	}
	if strings.TrimSpace(input.ContentKind) == "rating" {
		if err := validateRatingPayload(input.Payload); err != nil {
			return err
		}
	}
	return validateOverlayVisibility(targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID)
}

func rawOrDefault(raw json.RawMessage, fallback string) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(fallback)
	}
	return raw
}

func validatePinnedCourseVersion(ctx context.Context, q Querier, targetKind string, targetID *string, targetVersionID *string) error {
	if strings.TrimSpace(targetKind) != "course" || targetID == nil {
		return nil
	}
	return validateTargetOverlayVersion(ctx, q, "course", strings.TrimSpace(*targetID), targetVersionID)
}

func validateTargetOverlayVersion(ctx context.Context, q Querier, subjectKind, subjectID string, targetVersionID *string) error {
	if targetVersionID == nil || strings.TrimSpace(*targetVersionID) == "" {
		return nil
	}
	switch strings.TrimSpace(subjectKind) {
	case "course":
		exists, err := segmentVersionBelongs(ctx, q, subjectID, *targetVersionID)
		if err != nil {
			return fmt.Errorf("validate target overlay course version: %w", err)
		}
		if !exists {
			return ErrTargetNotFound
		}
	case "route_publication":
		var exists bool
		if err := q.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM route_course_publications
				WHERE id = $1 AND course_segment_version_id = $2 AND retired_at IS NULL
			)
		`, subjectID, *targetVersionID).Scan(&exists); err != nil {
			return fmt.Errorf("validate target overlay route publication version: %w", err)
		}
		if !exists {
			return ErrTargetNotFound
		}
	default:
		return fmt.Errorf("%w: target_version_id is only valid for course and route publication overlays", ErrTargetOverlayValidation)
	}
	return nil
}
