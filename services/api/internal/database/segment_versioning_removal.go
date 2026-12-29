package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Reasons why a segment version cannot be removed.
const (
	SegmentVersionNotRemovableOnlyVersion = "only_version"
	SegmentVersionNotRemovableNotNewest   = "not_newest"
	SegmentVersionNotRemovableFromRoute   = "from_route"
)

// SegmentVersionNotRemovableError reports that a segment version does not meet
// the removal rules.
type SegmentVersionNotRemovableError struct {
	Reason string
}

func (e *SegmentVersionNotRemovableError) Error() string {
	switch e.Reason {
	case SegmentVersionNotRemovableOnlyVersion:
		return "the only version of a segment cannot be removed"
	case SegmentVersionNotRemovableNotNewest:
		return "only the newest version of a segment can be removed"
	case SegmentVersionNotRemovableFromRoute:
		return "versions published from a route cannot be removed"
	default:
		return "segment version cannot be removed"
	}
}

// evaluateSegmentVersionRemoval is the single rule deciding whether versionID
// can be removed from timeline (GET /versions and DELETE /versions/{version}).
func evaluateSegmentVersionRemoval(timeline []segmentTimelineVersion, versionID string) (target, prev segmentTimelineVersion, err error) {
	idx := -1
	for i := range timeline {
		if timeline[i].ID == versionID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return segmentTimelineVersion{}, segmentTimelineVersion{}, ErrSegmentNotFound
	}
	if len(timeline) < 2 {
		return segmentTimelineVersion{}, segmentTimelineVersion{}, &SegmentVersionNotRemovableError{Reason: SegmentVersionNotRemovableOnlyVersion}
	}
	if idx != len(timeline)-1 {
		return segmentTimelineVersion{}, segmentTimelineVersion{}, &SegmentVersionNotRemovableError{Reason: SegmentVersionNotRemovableNotNewest}
	}
	target, prev = timeline[idx], timeline[idx-1]
	if target.FromRoutePublication {
		return segmentTimelineVersion{}, segmentTimelineVersion{}, &SegmentVersionNotRemovableError{Reason: SegmentVersionNotRemovableFromRoute}
	}
	return target, prev, nil
}

func segmentVersionRemovalChanges(current *segmentUpdateState, target, prev segmentTimelineVersion) ([]model.SegmentFieldChange, error) {
	var rawPrevPreds []byte
	if prev.EligibilityAllowedPredicatesSet {
		rawPrevPreds = prev.EligibilityAllowedPredicates
	}
	prevPreds, err := decodeSegmentPredicates(rawPrevPreds)
	if err != nil {
		return nil, fmt.Errorf("decode previous version predicates: %w", err)
	}
	prevSettings := segmentSettings{
		segmentType:   prev.EligibilitySegmentType,
		typeMeta:      prev.SegmentTypeMeta,
		predicates:    prevPreds,
		bidirectional: prev.EligibilityBidirectional,
	}
	diff, err := classifySegmentChange(current.segmentSettings, prevSettings)
	if err != nil {
		return nil, err
	}
	changed := diff.fields
	if !prev.sameLine(target.segmentLineSummary) {
		changed = append(changed, segmentCourseField(target.DistanceM, prev.DistanceM))
	}
	if target.Reversed != prev.Reversed {
		changed = append(changed, model.SegmentFieldChange{
			Field:    "reversed",
			Concerns: model.SegmentChangeConcernsWay,
			Old:      target.Reversed,
			New:      prev.Reversed,
		})
	}
	if current.elevationKind != prev.EligibilityElevationKind {
		changed = append(changed, model.SegmentFieldChange{
			Field:    "elevation_kind",
			Concerns: model.SegmentChangeConcernsWay,
			Old:      current.elevationKind,
			New:      prev.EligibilityElevationKind,
		})
	}
	if current.climbType != prev.ClimbType {
		changed = append(changed, model.SegmentFieldChange{
			Field:    "climb_type",
			Concerns: model.SegmentChangeConcernsWay,
			Old:      current.climbType,
			New:      prev.ClimbType,
		})
	}
	if current.terrainType != prev.TerrainType {
		changed = append(changed, model.SegmentFieldChange{
			Field:    "terrain_type",
			Concerns: model.SegmentChangeConcernsWay,
			Old:      current.terrainType,
			New:      prev.TerrainType,
		})
	}
	if changed == nil {
		changed = []model.SegmentFieldChange{}
	}
	return changed, nil
}

func loadSegmentRemovalOwnerStateTx(ctx context.Context, q dbQueryer, segmentID, ownerID string) (*segmentUpdateState, error) {
	return scanSegmentUpdateState(q.QueryRow(ctx, `
		SELECT `+segmentUpdateStateColumnsSQL+`
		FROM segments s
		WHERE s.id = $1 AND s.created_by = $2
	`, segmentID, ownerID), "load segment for version removal view")
}

func attachSegmentVersionRemovalTx(ctx context.Context, q dbQueryer, segmentID, viewerID string, editState segmentEditState, versions []model.SegmentVersionPeriod, timeline []segmentTimelineVersion) error {
	if viewerID == "" || len(versions) < 2 {
		return nil
	}
	current, err := loadSegmentRemovalOwnerStateTx(ctx, q, segmentID, viewerID)
	if err != nil || current == nil {
		return err
	}
	if checkSegmentVersionEditable(current, editState) != nil {
		return nil
	}
	last := &versions[len(versions)-1]
	target, prev, err := evaluateSegmentVersionRemoval(timeline, last.ID)
	if err != nil {
		if notRemovable, ok := errors.AsType[*SegmentVersionNotRemovableError](err); ok && notRemovable.Reason == SegmentVersionNotRemovableFromRoute {
			last.Removal = &model.SegmentVersionRemoval{BlockedReason: SegmentVersionNotRemovableFromRoute}
			return nil
		}
		if errors.Is(err, ErrSegmentNotFound) {
			return nil
		}
		if _, ok := errors.AsType[*SegmentVersionNotRemovableError](err); ok {
			return nil
		}
		return err
	}
	changed, err := segmentVersionRemovalChanges(current, target, prev)
	if err != nil {
		return err
	}
	last.Removal = &model.SegmentVersionRemoval{Changed: changed}
	return nil
}

func removalAffectedFromAt(prev, target segmentTimelineVersion) *time.Time {
	switch {
	case prev.ValidUntilAt == nil && target.ValidFromAt == nil:
		return nil
	case prev.ValidUntilAt == nil:
		t := *target.ValidFromAt
		return &t
	case target.ValidFromAt == nil:
		t := *prev.ValidUntilAt
		return &t
	case prev.ValidUntilAt.Before(*target.ValidFromAt):
		t := *prev.ValidUntilAt
		return &t
	default:
		t := *target.ValidFromAt
		return &t
	}
}

func restoreSegmentSettingsFromVersionTx(ctx context.Context, tx pgx.Tx, segmentID string, prev segmentTimelineVersion) error {
	var rawPreds []byte
	if prev.EligibilityAllowedPredicatesSet {
		rawPreds = prev.EligibilityAllowedPredicates
	}
	// Apply in two statements so trg_segments_normalize_elevation_kind does not
	// overwrite elevation_kind when climb_type also changes (e.g. hilly + uphill).
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET segment_type = $2,
		    sport_group = $3,
		    allowed_predicates = $4,
		    bidirectional = $5,
		    segment_type_meta = $6,
		    climb_type = $7,
		    terrain_type = $8
		WHERE id = $1
	`, segmentID, prev.EligibilitySegmentType, prev.EligibilitySportGroup, rawPreds,
		prev.EligibilityBidirectional, prev.SegmentTypeMeta, prev.ClimbType, prev.TerrainType); err != nil {
		return fmt.Errorf("restore segment settings from previous version: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET elevation_kind = $2
		WHERE id = $1
		  AND elevation_kind IS DISTINCT FROM $2
	`, segmentID, prev.EligibilityElevationKind); err != nil {
		return fmt.Errorf("restore segment elevation kind from previous version: %w", err)
	}
	return nil
}

// RemoveSegmentVersion retires the newest version of a segment owned by userID,
// reopens the previous version, restores its settings on the segment, supersedes
// active efforts on the removed version, updates ranks and queues recalculation.
func (db *DB) RemoveSegmentVersion(ctx context.Context, segmentID, versionID, userID string, request model.SegmentVersionRemovalRequest) (*model.UpdatedSegment, error) {
	return db.removeSegmentVersion(ctx, segmentID, versionID, userID, request, SegmentEffortAttempts)
}

func (db *DB) removeSegmentVersion(ctx context.Context, segmentID, versionID, userID string, request model.SegmentVersionRemovalRequest, attempts int) (*model.UpdatedSegment, error) {
	return db.mutateSegmentTimeline(ctx, segmentID, userID, attempts, func(tx pgx.Tx) (*string, error) {
		return db.applySegmentVersionRemovalTx(ctx, tx, segmentID, versionID, userID, request)
	})
}

func (db *DB) applySegmentVersionRemovalTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, userID string, request model.SegmentVersionRemovalRequest) (*string, error) {
	current, editState, now, err := lockOwnerSegmentWithStateTx(ctx, tx, segmentID, userID, request.State)
	if err != nil {
		return nil, err
	}
	if err := checkSegmentVersionEditable(current, editState); err != nil {
		return nil, err
	}
	timeline, err := loadSegmentVersionTimelineTx(ctx, tx, segmentID, true)
	if err != nil {
		return nil, err
	}
	target, prev, err := evaluateSegmentVersionRemoval(timeline, versionID)
	if err != nil {
		return nil, err
	}
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return nil, err
	}
	if err := retireAndReopenSegmentVersionTx(ctx, tx, segmentID, target.ID, prev); err != nil {
		return nil, err
	}
	courseChanged := !prev.sameLine(target.segmentLineSummary)
	if courseChanged {
		if err := setSegmentCourseDistanceTx(ctx, tx, segmentID, prev.DistanceM); err != nil {
			return nil, err
		}
	}
	return db.finishSegmentTimelineChangeTx(ctx, tx, segmentTimelineChangeInput{
		CheckCourseZone: courseChanged, PrivacyZoneConfirmed: request.PrivacyZoneConfirmed,
		Now:              now,
		SegmentID:        segmentID,
		ActorUserID:      userID,
		OperationID:      uuid.NewString(),
		Operation:        "version_removal",
		Reason:           "version_removal",
		Before:           before,
		AffectedFromAt:   removalAffectedFromAt(prev, target),
		AffectedUntilAt:  nil,
		Recalculate:      true,
		RemovedVersionID: target.ID,
	})
}

func retireSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, targetID string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET validity_basis = 'rollback_retired',
		    change_note = NULL
		WHERE segment_id = $1 AND id = $2
	`, segmentID, targetID); err != nil {
		return segmentVersioningPgError("retire segment version", err)
	}
	return nil
}

func retireAndReopenSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, targetID string, prev segmentTimelineVersion) error {
	if err := retireSegmentVersionTx(ctx, tx, segmentID, targetID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET valid_until_at = NULL
		WHERE segment_id = $1 AND id = $2
	`, segmentID, prev.ID); err != nil {
		return segmentVersioningPgError("reopen previous segment version", err)
	}
	return restoreSegmentSettingsFromVersionTx(ctx, tx, segmentID, prev)
}

func supersedeRemovedVersionEffortsTx(ctx context.Context, tx pgx.Tx, segmentID, targetID string, runID *string) error {
	// Lock all active efforts of the segment once in ID order before
	// superseding the removed version's efforts and updating ranks.
	if err := lockCurrentEffortsTx(ctx, tx, "se.segment_id = $1", segmentID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_efforts
		SET superseded_at = NOW(),
		    superseded_reason = 'manual_rollback',
		    superseded_by_recalculation_run_id = $3,
		    superseded_by_effort_id = NULL
		WHERE segment_id = $1
		  AND segment_version_id = $2
		  AND superseded_at IS NULL
	`, segmentID, targetID, runID); err != nil {
		return fmt.Errorf("supersede efforts of removed segment version: %w", err)
	}
	return nil
}
