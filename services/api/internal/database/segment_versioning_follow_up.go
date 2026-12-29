package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type segmentFollowUpVersionInput struct {
	// CourseOnly preserves the active version's orientation and settings.
	CourseOnly           bool
	Correction           bool
	PrivacyZoneConfirmed bool
	SegmentID            string
	ActorUserID          string
	Operation            string
	Reason               string
	// Now is the database clock read after locking the segment. It selects the
	// version valid today and sets published_at.
	Now time.Time
	// ValidFromAt is the start of the new version (and end of its predecessor).
	ValidFromAt           time.Time
	ChangeNote            *string
	Before                SegmentVersionSnapshot
	TrackGeoJSON          string
	ReverseTrack          bool
	EquivalenceDecision   string
	ContinueFromVersionID string
	Recalculate           bool
}

type segmentFollowUpVersionResult struct {
	VersionID             string
	RecalculationRunID    *string
	CompatibilityEvidence map[string]any
}

// createSegmentFollowUpVersionTx is the single write path for follow-up
// versions of a line segment, including replacement of a mistaken course.
// The caller must hold a FOR UPDATE lock on the segment row and must have
// captured Before before the first modification to segments or segment_versions.
func (db *DB) createSegmentFollowUpVersionTx(ctx context.Context, tx pgx.Tx, input segmentFollowUpVersionInput) (segmentFollowUpVersionResult, error) {
	var res segmentFollowUpVersionResult
	before, now := input.Before, input.Now
	if before.Segment.CourseKind == string(model.CourseKindCheckpointSequence) {
		return res, fmt.Errorf("%w: checkpoint course controls require a checkpoint version operation", ErrSegmentValidation)
	}
	active := before.currentLine(now)
	if active == nil {
		return res, errNoSegmentVersionToday
	}
	timeline := segmentTimelineChangeInput{
		Now: now, SegmentID: input.SegmentID, ActorUserID: input.ActorUserID, OperationID: uuid.NewString(),
		Operation: input.Operation, Reason: input.Reason, Before: before, Recalculate: input.Recalculate,
		AffectedFromAt: &input.ValidFromAt, CheckCourseZone: input.CourseOnly, PrivacyZoneConfirmed: input.PrivacyZoneConfirmed,
	}
	if input.Correction {
		timeline.RemovedVersionID = active.ID
		timeline.AffectedFromAt = active.ValidFromAt
		input.ChangeNote = active.changeNote
		if err := retireSegmentVersionTx(ctx, tx, input.SegmentID, active.ID); err != nil {
			return res, err
		}
	}
	var err error
	res.VersionID, timeline.AffectedUntilAt, err = insertSegmentVersionTx(ctx, tx, input, active)
	if err != nil {
		return res, err
	}
	if input.Correction {
		err = replaceSegmentGroupMemberTx(ctx, tx, before, active.ID, res.VersionID)
	} else {
		res.CompatibilityEvidence, err = decideFollowUpGroupTx(ctx, tx, input, active.ID, res.VersionID, timeline.OperationID)
	}
	if err != nil {
		return res, err
	}
	res.RecalculationRunID, err = db.finishSegmentTimelineChangeTx(ctx, tx, timeline)
	return res, err
}

// For corrections the original row is already retired. Read its immutable
// fields by ID, and use the period and note captured before retirement.
func insertSegmentVersionTx(ctx context.Context, tx pgx.Tx, input segmentFollowUpVersionInput, active *SegmentVersionSnapshotRow) (string, *time.Time, error) {
	var id string
	var until *time.Time
	err := tx.QueryRow(ctx, `
		WITH source AS (
		 SELECT sv.*, ST_SetSRID(ST_GeomFromGeoJSON(NULLIF($5::text, '')), 4326) AS replacement
		 FROM segment_versions sv WHERE sv.segment_id = $1 AND sv.id = $2
		), closed AS (
		 UPDATE segment_versions SET valid_until_at = $4
		 WHERE segment_id = $1 AND id = $2 AND NOT $8
		  AND (valid_until_at IS NULL OR valid_until_at > $4)
		 RETURNING id
		)
		INSERT INTO segment_versions (
		 segment_id, version_number, track, start_point, end_point,
		 valid_from, created_by, valid_from_at, valid_until_at, validity_basis,
		 matching_contract_key, matching_contract_version, published_at, change_note,
		 reversed, eligibility_segment_type, eligibility_sport_group, eligibility_allowed_predicates,
		 eligibility_allowed_predicates_set, eligibility_bidirectional, eligibility_visibility,
		 eligibility_elevation_kind, climb_type, terrain_type, segment_type_meta
		)
		SELECT segment_id,
		  (SELECT MAX(version_number)+1 FROM segment_versions WHERE segment_id = $1),
		  CASE WHEN $6 THEN ST_Reverse(track) ELSE COALESCE(replacement, track) END,
		  CASE WHEN $6 THEN end_point ELSE COALESCE(ST_StartPoint(replacement), start_point) END,
		  CASE WHEN $6 THEN start_point ELSE COALESCE(ST_EndPoint(replacement), end_point) END,
		  CASE WHEN $8 THEN valid_from ELSE ($4::timestamptz AT TIME ZONE 'UTC')::date END,
		  CASE WHEN $8 THEN created_by ELSE $9 END,
		  CASE WHEN $8 THEN valid_from_at ELSE $4 END,
		  CASE WHEN $8 THEN valid_until_at ELSE (
		   SELECT MIN(valid_from_at) FROM segment_versions
		   WHERE segment_id = $1 AND matching_contract_key = 'course_gps_v1'
		    AND matching_contract_version = 1 AND validity_basis <> 'rollback_retired' AND valid_from_at > $3
		  ) END,
		  CASE WHEN $8 THEN $10 ELSE 'editor_asserted' END,
		  matching_contract_key, matching_contract_version, $3, $7,
		  CASE WHEN $11 THEN reversed END,
		  CASE WHEN $11 THEN eligibility_segment_type END,
		  CASE WHEN $11 THEN eligibility_sport_group END,
		  CASE WHEN $11 THEN eligibility_allowed_predicates END,
		  CASE WHEN $11 THEN eligibility_allowed_predicates_set END,
		  CASE WHEN $11 THEN eligibility_bidirectional END,
		  CASE WHEN $11 THEN eligibility_visibility END,
		  CASE WHEN $11 THEN eligibility_elevation_kind END,
		  CASE WHEN $11 THEN climb_type END,
		  CASE WHEN $11 THEN terrain_type END,
		  CASE WHEN $11 THEN segment_type_meta END
		FROM source WHERE $8 OR EXISTS(SELECT FROM closed)
		RETURNING id, valid_until_at`, input.SegmentID, active.ID, input.Now, input.ValidFromAt, input.TrackGeoJSON, input.ReverseTrack,
		input.ChangeNote, input.Correction, input.Before.Segment.CreatedBy, active.ValidityBasis, input.CourseOnly).Scan(&id, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, errNoSegmentVersionToday
	}
	if err != nil {
		return "", nil, segmentVersioningPgError("create follow-up segment version", err)
	}
	return id, until, nil
}

func replaceSegmentGroupMemberTx(ctx context.Context, tx pgx.Tx, before SegmentVersionSnapshot, oldID, newID string) error {
	for _, membership := range before.EquivalenceGroups {
		if membership.SegmentVersionID == oldID && membership.LeaderboardSurface == "default" && membership.RetiredAt == nil {
			return setSegmentGroupTx(ctx, tx, membership.GroupID, "course_correction", []string{oldID, newID}, []string{newID})
		}
	}
	return fmt.Errorf("current segment version has no leaderboard group")
}

func decideFollowUpGroupTx(ctx context.Context, tx pgx.Tx, input segmentFollowUpVersionInput, previousVersionID, versionID, operationID string) (map[string]any, error) {
	var err error
	decision := strings.TrimSpace(input.EquivalenceDecision)
	continueFrom := strings.TrimSpace(input.ContinueFromVersionID)
	var evidence map[string]any
	if decision == "continue_group" {
		if continueFrom == "" {
			continueFrom = previousVersionID
		}
		evidence, err = trustedSegmentVersionCompatibilityEvidenceTx(ctx, tx, input.SegmentID, continueFrom, versionID, input.ActorUserID)
		if err != nil {
			return nil, err
		}
	}
	if err := applyEquivalenceDecisionTx(ctx, tx, input.SegmentID, versionID, continueFrom, input.ActorUserID, operationID, decision, input.Reason, evidence); err != nil {
		return nil, err
	}
	return evidence, nil
}
