package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const segmentVersionRevisionSchemaKey = "segment_version_revision_v1"

type SegmentVersionSnapshot struct {
	SegmentID         string                          `json:"segment_id"`
	Segment           SegmentMetadataSnapshotRow      `json:"segment"`
	Versions          []SegmentVersionSnapshotRow     `json:"versions"`
	EquivalenceGroups []SegmentEquivalenceSnapshotRow `json:"equivalence_groups"`
}

type SegmentMetadataSnapshotRow struct {
	ID                string          `json:"id"`
	CreatedBy         string          `json:"created_by"`
	Name              string          `json:"name"`
	SegmentType       string          `json:"segment_type"`
	CourseKind        string          `json:"course_kind"`
	SportGroup        string          `json:"sport_group"`
	AllowedPredicates json.RawMessage `json:"allowed_predicates,omitempty"`
	Bidirectional     bool            `json:"bidirectional"`
	Visibility        string          `json:"visibility"`
	ElevationKind     string          `json:"elevation_kind"`
	TerrainType       *string         `json:"terrain_type,omitempty"`
	ClimbType         *string         `json:"climb_type,omitempty"`
	SegmentTypeMeta   json.RawMessage `json:"segment_type_meta"`
}

// Use the precision of the public line. The reverse digest is needed only
// to distinguish a new course from a direction change during the transaction.
type segmentLineSummary struct {
	DistanceM     float64 `json:"distance_m"`
	TrackSHA256   string  `json:"track_sha256"`
	reverseSHA256 string
	pointCount    int
}

// Use the precision exposed by the detail response for both requests and snapshots.
func segmentTrackHashSQL(expr string) string {
	return `encode(sha256(convert_to(ST_AsGeoJSON(ST_Force2D(` + expr + `)), 'UTF8')), 'hex')`
}

var segmentLineSummarySQL = `ST_Length(sv.track::geography), ` +
	segmentTrackHashSQL("sv.track") + ", " + segmentTrackHashSQL("ST_Reverse(sv.track)")

func (line segmentLineSummary) sameLine(other segmentLineSummary) bool {
	return line.TrackSHA256 == other.TrackSHA256 || line.TrackSHA256 == other.reverseSHA256
}

type SegmentVersionSnapshotRow struct {
	changeNote              *string
	ID                      string     `json:"id"`
	VersionNumber           int        `json:"version_number"`
	ValidFromAt             *time.Time `json:"valid_from_at,omitempty"`
	ValidUntilAt            *time.Time `json:"valid_until_at,omitempty"`
	ValidityBasis           string     `json:"validity_basis"`
	MatchingContractKey     string     `json:"matching_contract_key"`
	MatchingContractVersion int        `json:"matching_contract_version"`
	segmentLineSummary
	EligibilitySegmentType          string                    `json:"eligibility_segment_type"`
	EligibilitySportGroup           string                    `json:"eligibility_sport_group"`
	EligibilityAllowedPredicates    json.RawMessage           `json:"eligibility_allowed_predicates,omitempty"`
	EligibilityAllowedPredicatesSet bool                      `json:"eligibility_allowed_predicates_set"`
	EligibilityBidirectional        bool                      `json:"eligibility_bidirectional"`
	EligibilityVisibility           string                    `json:"eligibility_visibility"`
	EligibilityElevationKind        string                    `json:"eligibility_elevation_kind"`
	ClimbType                       string                    `json:"climb_type"`
	TerrainType                     string                    `json:"terrain_type"`
	Controls                        []model.CheckpointControl `json:"controls,omitempty"`
}

type SegmentEquivalenceSnapshotRow struct {
	GroupID            string          `json:"group_id"`
	SegmentVersionID   string          `json:"segment_version_id"`
	LeaderboardSurface string          `json:"leaderboard_surface"`
	RetiredAt          *time.Time      `json:"retired_at,omitempty"`
	JoinReason         string          `json:"join_reason"`
	ChangeKey          string          `json:"change_key"`
	PolicyKey          string          `json:"policy_key"`
	PolicyVersion      int             `json:"policy_version"`
	EquivalenceKind    string          `json:"equivalence_kind"`
	Metadata           json.RawMessage `json:"metadata"`
}

func LoadSegmentVersionSnapshotTx(ctx context.Context, tx pgx.Tx, segmentID string) (SegmentVersionSnapshot, error) {
	var snapshot SegmentVersionSnapshot
	snapshot.SegmentID = segmentID

	var allowedPredicates, segmentTypeMeta []byte
	if err := tx.QueryRow(ctx, `
		SELECT id, created_by, name, segment_type, course_kind, sport_group,
		       COALESCE(allowed_predicates, 'null'::jsonb),
		       bidirectional, COALESCE(visibility, 'public'), elevation_kind,
		       terrain_type, climb_type, COALESCE(segment_type_meta, '{}'::jsonb)
		FROM segments
		WHERE id = $1
	`, segmentID).Scan(
		&snapshot.Segment.ID,
		&snapshot.Segment.CreatedBy,
		&snapshot.Segment.Name,
		&snapshot.Segment.SegmentType,
		&snapshot.Segment.CourseKind,
		&snapshot.Segment.SportGroup,
		&allowedPredicates,
		&snapshot.Segment.Bidirectional,
		&snapshot.Segment.Visibility,
		&snapshot.Segment.ElevationKind,
		&snapshot.Segment.TerrainType,
		&snapshot.Segment.ClimbType,
		&segmentTypeMeta,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return snapshot, ErrSegmentNotFound
		}
		return snapshot, fmt.Errorf("load segment snapshot metadata: %w", err)
	}
	snapshot.Segment.AllowedPredicates = cloneRawMessage(allowedPredicates)
	snapshot.Segment.SegmentTypeMeta = cloneRawMessage(segmentTypeMeta)

	rows, err := tx.Query(ctx, `
		SELECT id, version_number, valid_from_at, valid_until_at, validity_basis,
		       matching_contract_key, matching_contract_version, change_note, ST_NPoints(sv.track),
		       `+segmentLineSummarySQL+`,
		       eligibility_segment_type, eligibility_sport_group,
		       COALESCE(eligibility_allowed_predicates, 'null'::jsonb),
		       eligibility_allowed_predicates_set, eligibility_bidirectional,
		       eligibility_visibility, eligibility_elevation_kind,
		       climb_type, terrain_type
		FROM segment_versions sv
		WHERE segment_id = $1
		ORDER BY version_number, id
	`, segmentID)
	if err != nil {
		return snapshot, fmt.Errorf("load segment version snapshot rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row SegmentVersionSnapshotRow
		var predicates []byte
		if err := rows.Scan(
			&row.ID,
			&row.VersionNumber,
			&row.ValidFromAt,
			&row.ValidUntilAt,
			&row.ValidityBasis,
			&row.MatchingContractKey,
			&row.MatchingContractVersion, &row.changeNote, &row.pointCount,
			&row.DistanceM, &row.TrackSHA256, &row.reverseSHA256,
			&row.EligibilitySegmentType,
			&row.EligibilitySportGroup,
			&predicates,
			&row.EligibilityAllowedPredicatesSet,
			&row.EligibilityBidirectional,
			&row.EligibilityVisibility,
			&row.EligibilityElevationKind,
			&row.ClimbType,
			&row.TerrainType,
		); err != nil {
			return snapshot, fmt.Errorf("scan segment version snapshot row: %w", err)
		}
		row.EligibilityAllowedPredicates = cloneRawMessage(predicates)
		snapshot.Versions = append(snapshot.Versions, row)
	}
	if err := rows.Err(); err != nil {
		return snapshot, fmt.Errorf("segment version snapshot rows: %w", err)
	}
	for i := range snapshot.Versions {
		if snapshot.Versions[i].MatchingContractKey != CheckpointSequenceV1Key {
			continue
		}
		controls, err := getCheckpointControlsTx(ctx, tx, snapshot.Versions[i].ID)
		if err != nil {
			return snapshot, err
		}
		snapshot.Versions[i].Controls = controls
	}

	groupRows, err := tx.Query(ctx, `
		SELECT gv.group_id, gv.segment_version_id, gv.leaderboard_surface,
		       gv.retired_at, gv.join_reason,
		       g.change_key, g.policy_key, g.policy_version, g.equivalence_kind,
		       COALESCE(g.metadata, '{}'::jsonb)
		FROM segment_leaderboard_equivalence_group_versions gv
		JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
		WHERE g.segment_id = $1
		ORDER BY gv.segment_version_id, gv.leaderboard_surface, gv.retired_at NULLS FIRST, gv.group_id
	`, segmentID)
	if err != nil {
		return snapshot, fmt.Errorf("load segment equivalence snapshot rows: %w", err)
	}
	defer groupRows.Close()
	for groupRows.Next() {
		var row SegmentEquivalenceSnapshotRow
		var metadata []byte
		if err := groupRows.Scan(
			&row.GroupID,
			&row.SegmentVersionID,
			&row.LeaderboardSurface,
			&row.RetiredAt,
			&row.JoinReason,
			&row.ChangeKey,
			&row.PolicyKey,
			&row.PolicyVersion,
			&row.EquivalenceKind,
			&metadata,
		); err != nil {
			return snapshot, fmt.Errorf("scan segment equivalence snapshot row: %w", err)
		}
		row.Metadata = cloneRawMessage(metadata)
		snapshot.EquivalenceGroups = append(snapshot.EquivalenceGroups, row)
	}
	if err := groupRows.Err(); err != nil {
		return snapshot, fmt.Errorf("segment equivalence snapshot rows: %w", err)
	}
	return snapshot, nil
}

// currentDBTimeTx reads PostgreSQL's live wall clock inside an already-locked
// transaction so concurrent writers order their version boundaries by lock
// acquisition rather than transaction start (NOW()).
func currentDBTimeTx(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read database clock: %w", err)
	}
	return now.UTC(), nil
}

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

type segmentTimelineChangeInput struct {
	CheckCourseZone      bool
	PrivacyZoneConfirmed bool
	Now                  time.Time
	SegmentID            string
	ActorUserID          string
	OperationID          string
	Operation            string
	Reason               string
	Before               SegmentVersionSnapshot
	AffectedFromAt       *time.Time
	AffectedUntilAt      *time.Time
	Recalculate          bool
	RemovedVersionID     string
}

// finishSegmentTimelineChangeTx runs the shared tail of every segment timeline
// write: rebuild the course eligibility projection, queue recalculation over
// the affected interval, capture the after-snapshot and record the revision.
func (db *DB) finishSegmentTimelineChangeTx(ctx context.Context, tx pgx.Tx, input segmentTimelineChangeInput) (*string, error) {
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, input.SegmentID); err != nil {
		return nil, fmt.Errorf("rebuild course eligibility projection: %w", err)
	}
	var recalcRunID *string
	if input.Recalculate {
		var err error
		recalcRunID, err = createSegmentRecalculationRunTx(ctx, tx, input.SegmentID, input.ActorUserID, input.OperationID, input.Reason, input.AffectedFromAt, input.AffectedUntilAt, input.RemovedVersionID)
		if err != nil {
			return nil, err
		}
	}
	after, err := LoadSegmentVersionSnapshotTx(ctx, tx, input.SegmentID)
	if err != nil {
		return nil, err
	}
	if err := insertSegmentVersionRevisionTx(ctx, tx, input.SegmentID, input.ActorUserID, input.Operation, input.Reason, input.Before, after, input.AffectedFromAt, input.AffectedUntilAt, recalcRunID, input.OperationID); err != nil {
		return nil, err
	}
	if err := clearChangedCourseConfirmationTx(ctx, tx, input.Before, after, input.Now); err != nil {
		return nil, err
	}
	if input.RemovedVersionID != "" {
		if err := supersedeRemovedVersionEffortsTx(ctx, tx, input.SegmentID, input.RemovedVersionID, recalcRunID); err != nil {
			return nil, err
		}
	}
	if err := UpdateSegmentEffortRanksTx(ctx, tx, input.SegmentID); err != nil {
		return nil, err
	}
	if input.RemovedVersionID != "" {
		// A run can be empty. Retire stale observations even then.
		if err := lockSegmentEffortObservationsTx(ctx, tx, input.SegmentID); err != nil {
			return nil, err
		}
		if err := retireStaleSegmentEffortObservations(ctx, tx, input.SegmentID); err != nil {
			return nil, err
		}
	}
	if input.CheckCourseZone {
		if err := confirmSegmentCourseChangeTx(ctx, tx, input.Before, after, input.Now, input.ActorUserID, input.PrivacyZoneConfirmed); err != nil {
			return nil, err
		}
	}
	return recalcRunID, nil
}

func segmentVersionBelongs(ctx context.Context, q dbQueryer, segmentID, versionID string) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM segment_versions
			WHERE segment_id = $1 AND id = $2 AND validity_basis <> 'rollback_retired'
		)
	`, segmentID, versionID).Scan(&exists)
	return exists, err
}

type segmentTimelineVersion struct {
	ID           string
	ValidFromAt  *time.Time
	ValidUntilAt *time.Time
	ChangeNote   *string
	segmentLineSummary
	Reversed                        bool
	EligibilitySegmentType          string
	EligibilitySportGroup           string
	EligibilityAllowedPredicates    []byte
	EligibilityAllowedPredicatesSet bool
	EligibilityBidirectional        bool
	EligibilityElevationKind        string
	ClimbType                       string
	TerrainType                     string
	SegmentTypeMeta                 []byte
	FromRoutePublication            bool
}

func loadSegmentVersionTimelineTx(ctx context.Context, q dbQueryer, segmentID string, forRemoval bool) ([]segmentTimelineVersion, error) {
	summary := "0::float8, ''::text, ''::text"
	if forRemoval {
		summary = segmentLineSummarySQL
	}
	rows, err := q.Query(ctx, `
		SELECT sv.id, sv.valid_from_at, sv.valid_until_at, sv.change_note,
		       `+summary+`, sv.reversed,
		       sv.eligibility_segment_type, sv.eligibility_sport_group,
		       sv.eligibility_allowed_predicates, sv.eligibility_allowed_predicates_set,
		       sv.eligibility_bidirectional, sv.eligibility_elevation_kind,
		       sv.climb_type, sv.terrain_type, COALESCE(sv.segment_type_meta, '{}'::jsonb),
		       $2 AND EXISTS (
		           SELECT 1
		           FROM route_course_publications rcp
		           WHERE rcp.course_segment_id = s.id
		             AND rcp.course_segment_version_id = sv.id
		       ) AS from_route_publication
		FROM segments s
		JOIN segment_versions sv ON sv.segment_id = s.id
		WHERE s.id = $1
		  AND `+segmentTimelineFilterSQL()+`
		ORDER BY sv.valid_from_at NULLS FIRST, sv.version_number
	`, segmentID, forRemoval)
	if err != nil {
		return nil, fmt.Errorf("load segment version timeline: %w", err)
	}
	defer rows.Close()
	var timeline []segmentTimelineVersion
	for rows.Next() {
		var row segmentTimelineVersion
		if err := rows.Scan(
			&row.ID, &row.ValidFromAt, &row.ValidUntilAt, &row.ChangeNote, &row.DistanceM, &row.TrackSHA256, &row.reverseSHA256, &row.Reversed,
			&row.EligibilitySegmentType, &row.EligibilitySportGroup,
			&row.EligibilityAllowedPredicates, &row.EligibilityAllowedPredicatesSet,
			&row.EligibilityBidirectional, &row.EligibilityElevationKind,
			&row.ClimbType, &row.TerrainType, &row.SegmentTypeMeta,
			&row.FromRoutePublication,
		); err != nil {
			return nil, fmt.Errorf("scan segment version row: %w", err)
		}
		timeline = append(timeline, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("segment version timeline rows: %w", err)
	}
	return timeline, nil
}

type parsedSegmentVersionUpdate struct {
	hasStart  bool
	startAt   time.Time
	noteSet   bool
	noteValue *string
}

func parseSegmentVersionUpdate(update *model.SegmentVersionUpdate) (parsedSegmentVersionUpdate, error) {
	if update == nil {
		return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: update body is required", ErrSegmentValidation)
	}
	var parsed parsedSegmentVersionUpdate
	if update.ValidFromDay.Set || update.TimeZone.Set {
		if !update.ValidFromDay.Set || !update.TimeZone.Set || update.ValidFromDay.Value == nil || update.TimeZone.Value == nil {
			return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: valid_from_day and time_zone must be provided together", ErrSegmentValidation)
		}
		startAt, err := parseSegmentVersionDay(*update.ValidFromDay.Value, *update.TimeZone.Value)
		if err != nil {
			return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: %w", ErrSegmentValidation, err)
		}
		parsed.hasStart = true
		parsed.startAt = startAt
	}
	if update.Note.Set {
		note, err := normalizeSegmentVersionNote(update.Note.Value, "note")
		if err != nil {
			return parsedSegmentVersionUpdate{}, err
		}
		parsed.noteSet = true
		parsed.noteValue = note
	}
	if !parsed.hasStart && !parsed.noteSet {
		return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: valid_from_day or note is required", ErrSegmentValidation)
	}
	return parsed, nil
}

func validateSegmentVersionStartMove(target segmentTimelineVersion, prev *segmentTimelineVersion, newStart, now time.Time) error {
	if target.ValidFromAt == nil {
		return fmt.Errorf("%w: start date of the first version without a start date cannot be changed", ErrSegmentValidation)
	}
	if newStart.After(now) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartFuture}
	}
	if prev != nil && prev.ValidFromAt != nil && !newStart.After(*prev.ValidFromAt) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartNotAfterPrevious}
	}
	if target.ValidUntilAt != nil && !newStart.Before(*target.ValidUntilAt) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartNotBeforeEnd}
	}
	return nil
}

func affectedVersionStartChangeInterval(oldStart, newStart time.Time, prev *segmentTimelineVersion) (time.Time, time.Time) {
	from := oldStart
	if newStart.Before(from) {
		from = newStart
	}
	if prev != nil && prev.ValidUntilAt != nil && prev.ValidUntilAt.Before(from) {
		from = *prev.ValidUntilAt
	}
	until := oldStart
	if newStart.After(until) {
		until = newStart
	}
	return from, until
}

func updatePreviousSegmentVersionEndTx(ctx context.Context, tx pgx.Tx, segmentID string, prev *segmentTimelineVersion, newStart time.Time) error {
	if prev == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET valid_until_at = $3
		WHERE segment_id = $1 AND id = $2
	`, segmentID, prev.ID, newStart); err != nil {
		return segmentVersioningPgError("update previous segment version end", err)
	}
	return nil
}

func updateTargetSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, targetID string, newStart time.Time, startChanged, noteSet bool, noteValue *string) error {
	if startChanged && noteSet {
		if _, err := tx.Exec(ctx, `
			UPDATE segment_versions
			SET valid_from_at = $3,
			    valid_from = ($3 AT TIME ZONE 'UTC')::date,
			    validity_basis = 'editor_asserted',
			    change_note = $4
			WHERE segment_id = $1 AND id = $2
		`, segmentID, targetID, newStart, noteValue); err != nil {
			return segmentVersioningPgError("update segment version start and note", err)
		}
		return nil
	}
	if startChanged {
		if _, err := tx.Exec(ctx, `
			UPDATE segment_versions
			SET valid_from_at = $3,
			    valid_from = ($3 AT TIME ZONE 'UTC')::date,
			    validity_basis = 'editor_asserted'
			WHERE segment_id = $1 AND id = $2
		`, segmentID, targetID, newStart); err != nil {
			return segmentVersioningPgError("update segment version start", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET change_note = $3
		WHERE segment_id = $1 AND id = $2
	`, segmentID, targetID, noteValue); err != nil {
		return fmt.Errorf("update segment version note: %w", err)
	}
	return nil
}

func applySegmentVersionStartAndNoteTx(ctx context.Context, tx pgx.Tx, segmentID string, target segmentTimelineVersion, prev *segmentTimelineVersion, newStart time.Time, startChanged, noteSet bool, noteValue *string) error {
	if !startChanged {
		return updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, false, noteSet, noteValue)
	}
	// Preserve the non-overlap exclusion constraint: moving earlier shortens
	// the predecessor first (or extends it inside a gap before oldStart), then
	// extends the target; moving later shortens the target first, then extends
	// the predecessor.
	if newStart.Before(*target.ValidFromAt) {
		if err := updatePreviousSegmentVersionEndTx(ctx, tx, segmentID, prev, newStart); err != nil {
			return err
		}
		return updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, true, noteSet, noteValue)
	}
	if err := updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, true, noteSet, noteValue); err != nil {
		return err
	}
	return updatePreviousSegmentVersionEndTx(ctx, tx, segmentID, prev, newStart)
}

func findSegmentVersionInTimeline(timeline []segmentTimelineVersion, versionID string) (segmentTimelineVersion, *segmentTimelineVersion, bool) {
	for i := range timeline {
		if timeline[i].ID == versionID {
			var prev *segmentTimelineVersion
			if i > 0 {
				prev = &timeline[i-1]
			}
			return timeline[i], prev, true
		}
	}
	return segmentTimelineVersion{}, nil, false
}

func checkSegmentVersionEditable(current *segmentUpdateState, editState segmentEditState) error {
	switch {
	case current.mapLift:
		return ErrSegmentOSMLift
	case current.checkpoint:
		return fmt.Errorf("%w: versions of a checkpoint course cannot be changed", ErrSegmentValidation)
	case editState.readOnly:
		return ErrSegmentVersionsReadOnly
	default:
		return nil
	}
}

func (db *DB) applySegmentVersionStartChangeTx(
	ctx context.Context,
	tx pgx.Tx,
	segmentID, userID string,
	target segmentTimelineVersion,
	prev *segmentTimelineVersion,
	parsed parsedSegmentVersionUpdate,
	noteChanged bool,
	now time.Time,
	privacyZoneConfirmed bool,
) (*string, error) {
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return nil, err
	}
	if err := applySegmentVersionStartAndNoteTx(ctx, tx, segmentID, target, prev, parsed.startAt, true, noteChanged, parsed.noteValue); err != nil {
		return nil, err
	}
	affectedFrom, affectedUntil := affectedVersionStartChangeInterval(*target.ValidFromAt, parsed.startAt, prev)
	return db.finishSegmentTimelineChangeTx(ctx, tx, segmentTimelineChangeInput{
		CheckCourseZone: true, PrivacyZoneConfirmed: privacyZoneConfirmed,
		Now:             now,
		SegmentID:       segmentID,
		ActorUserID:     userID,
		OperationID:     uuid.NewString(),
		Operation:       "validity_update",
		Reason:          "validity_update",
		Before:          before,
		AffectedFromAt:  &affectedFrom,
		AffectedUntilAt: &affectedUntil,
		Recalculate:     true,
	})
}

// lockOwnerSegmentWithStateTx locks a segment row for an owner-only timeline
// mutation, verifies ownership, reads the transaction clock, and validates the
// required edit state token in a fixed order.
func lockOwnerSegmentWithStateTx(ctx context.Context, tx pgx.Tx, segmentID, userID, expectedState string) (*segmentUpdateState, segmentEditState, time.Time, error) {
	current, err := lockSegmentForUpdateTx(ctx, tx, segmentID, userID, true)
	if err != nil {
		return nil, segmentEditState{}, time.Time{}, err
	}
	if current == nil {
		return nil, segmentEditState{}, time.Time{}, ErrSegmentNotFound
	}
	if current.ownerID != userID {
		return nil, segmentEditState{}, time.Time{}, ErrSegmentNotAuthorized
	}
	now, err := currentDBTimeTx(ctx, tx)
	if err != nil {
		return nil, segmentEditState{}, time.Time{}, err
	}
	editState, err := verifySegmentEditStateTx(ctx, tx, segmentID, userID, false, now, true, expectedState)
	if err != nil {
		return nil, segmentEditState{}, time.Time{}, err
	}
	return current, editState, now, nil
}

func lockEditableSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, userID, requestedState string) (segmentTimelineVersion, *segmentTimelineVersion, time.Time, error) {
	current, editState, now, err := lockOwnerSegmentWithStateTx(ctx, tx, segmentID, userID, requestedState)
	if err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	if err := checkSegmentVersionEditable(current, editState); err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	timeline, err := loadSegmentVersionTimelineTx(ctx, tx, segmentID, false)
	if err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	target, prev, found := findSegmentVersionInTimeline(timeline, versionID)
	if !found {
		return segmentTimelineVersion{}, nil, time.Time{}, ErrSegmentNotFound
	}
	return target, prev, now, nil
}

// UpdateSegmentVersion changes the start day and/or note of one version of a
// segment owned by userID. Changing the start also adjusts the previous
// version's end (closing any gap), recalculates affected efforts, records a
// revision and runs the privacy zone course check.
func (db *DB) UpdateSegmentVersion(ctx context.Context, segmentID, versionID, userID string, update *model.SegmentVersionUpdate) (*model.UpdatedSegment, error) {
	return db.updateSegmentVersion(ctx, segmentID, versionID, userID, update, SegmentEffortAttempts)
}

func (db *DB) updateSegmentVersion(ctx context.Context, segmentID, versionID, userID string, update *model.SegmentVersionUpdate, attempts int) (*model.UpdatedSegment, error) {
	if update == nil {
		return nil, fmt.Errorf("%w: update body is required", ErrSegmentValidation)
	}
	return db.mutateSegmentTimeline(ctx, segmentID, userID, attempts, func(tx pgx.Tx) (*string, error) {
		target, prev, now, err := lockEditableSegmentVersionTx(ctx, tx, segmentID, versionID, userID, update.State)
		if err != nil {
			return nil, err
		}

		parsed, err := parseSegmentVersionUpdate(update)
		if err != nil {
			return nil, err
		}
		if parsed.hasStart {
			if err := validateSegmentVersionStartMove(target, prev, parsed.startAt, now); err != nil {
				return nil, err
			}
		}

		startChanged := parsed.hasStart && !parsed.startAt.Equal(*target.ValidFromAt)
		noteChanged := parsed.noteSet && !equalStringPtr(target.ChangeNote, parsed.noteValue)

		if startChanged {
			return db.applySegmentVersionStartChangeTx(ctx, tx, segmentID, userID, target, prev, parsed, noteChanged, now, update.PrivacyZoneConfirmed)
		}
		if noteChanged {
			return nil, applySegmentVersionStartAndNoteTx(ctx, tx, segmentID, target, prev, time.Time{}, false, true, parsed.noteValue)
		}
		return nil, nil
	})
}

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

func attachSegmentVersionRemovalTx(ctx context.Context, q dbQueryer, segmentID, viewerID string, editState segmentEditState, versions []model.SegmentVersionPeriod) error {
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
	timeline, err := loadSegmentVersionTimelineTx(ctx, q, segmentID, true)
	if err != nil {
		return err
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

func (db *DB) mutateSegmentTimeline(ctx context.Context, segmentID, userID string, attempts int, apply func(pgx.Tx) (*string, error)) (*model.UpdatedSegment, error) {
	var updated *model.UpdatedSegment
	err := db.beginWithDeadlockRetry(ctx, pgx.TxOptions{}, attempts, func(tx pgx.Tx) error {
		runID, err := apply(tx)
		if err != nil {
			return err
		}
		// Prepare the response under the segment lock. A failed read must not
		// hide a committed change from the caller that starts the worker.
		segment, err := readSegment(ctx, tx, segmentID, userID, false, GetSegmentOptions{IncludeState: true})
		if err != nil {
			return err
		}
		if segment == nil {
			return ErrSegmentNotFound
		}
		updated = &model.UpdatedSegment{Segment: *segment, RecalculationRunID: runID}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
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

func (db *DB) ListSegmentVersionRevisions(ctx context.Context, segmentID, actorUserID string, isAdmin bool, limit, offset int) ([]model.SegmentVersionRevision, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin list segment revisions: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := authorizeSegmentOwnerTx(ctx, tx, segmentID, actorUserID, isAdmin); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, segment_id, operation, reason,
		       snapshot_schema_key, snapshot_schema_version,
		       affected_from_at, affected_until_at,
		       recalculation_run_id, rollback_of_revision_id,
		       before_snapshot, after_snapshot,
		       before_snapshot_sha256, after_snapshot_sha256, created_at
		FROM segment_version_revisions
		WHERE segment_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT $2 OFFSET $3
	`, segmentID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list segment revisions: %w", err)
	}
	defer rows.Close()
	revisions, err := scanSegmentVersionRevisions(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit list segment revisions: %w", err)
	}
	return revisions, nil
}

func (db *DB) GetSegmentVersionRevision(ctx context.Context, segmentID, revisionID, actorUserID string, isAdmin bool) (*model.SegmentVersionRevision, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin get segment revision: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := authorizeSegmentOwnerTx(ctx, tx, segmentID, actorUserID, isAdmin); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, segment_id, operation, reason,
		       snapshot_schema_key, snapshot_schema_version,
		       affected_from_at, affected_until_at,
		       recalculation_run_id, rollback_of_revision_id,
		       before_snapshot, after_snapshot,
		       before_snapshot_sha256, after_snapshot_sha256, created_at
		FROM segment_version_revisions
		WHERE segment_id = $1 AND id = $2
	`, segmentID, revisionID)
	if err != nil {
		return nil, fmt.Errorf("get segment revision: %w", err)
	}
	defer rows.Close()
	revisions, err := scanSegmentVersionRevisions(rows)
	if err != nil {
		return nil, err
	}
	if len(revisions) == 0 {
		return nil, ErrSegmentNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit get segment revision: %w", err)
	}
	return &revisions[0], nil
}

func scanSegmentVersionRevisions(rows pgx.Rows) ([]model.SegmentVersionRevision, error) {
	var revisions []model.SegmentVersionRevision
	for rows.Next() {
		var revision model.SegmentVersionRevision
		var beforeRaw, afterRaw []byte
		if err := rows.Scan(
			&revision.ID, &revision.SegmentID, &revision.Operation, &revision.Reason,
			&revision.SnapshotSchemaKey, &revision.SnapshotSchemaVersion,
			&revision.AffectedFromAt, &revision.AffectedUntilAt,
			&revision.RecalculationRunID, &revision.RollbackOfRevisionID,
			&beforeRaw, &afterRaw,
			&revision.BeforeSnapshotSHA256, &revision.AfterSnapshotSHA256, &revision.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan segment revision: %w", err)
		}
		revision.BeforeSnapshot = cloneRawMessage(beforeRaw)
		revision.AfterSnapshot = cloneRawMessage(afterRaw)
		revisions = append(revisions, revision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("segment revision rows: %w", err)
	}
	if revisions == nil {
		revisions = []model.SegmentVersionRevision{}
	}
	return revisions, nil
}

// ReverseSegment compares the editor's state only once the row lock is held.
// A waiting request sees any version committed by the previous writer.
func (db *DB) ReverseSegment(ctx context.Context, segmentID, actorUserID, expected string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		current, state, at, err := lockOwnerSegmentWithStateTx(ctx, tx, segmentID, actorUserID, expected)
		if err != nil {
			return err
		}
		switch {
		case current.mapLift:
			return ErrSegmentOSMLift
		case current.segmentType == SegmentTypeLap:
			return ErrLapSegmentCannotBeReversed
		case current.checkpoint:
			return fmt.Errorf("%w: checkpoint courses cannot be reversed", ErrSegmentValidation)
		case state.readOnly:
			return ErrSegmentVersionsReadOnly
		}
		if _, err := db.reverseActiveSegmentVersionAtTx(ctx, tx, segmentID, actorUserID, at); err != nil {
			return err
		}
		return nil
	})
}

func (db *DB) reverseActiveSegmentVersionAtTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID string, at time.Time) (string, error) {
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", err
	}
	// Swap uphill and downhill after capturing the before-snapshot and before
	// inserting the reversed version, so both the revision log and the new
	// version's eligibility_elevation_kind reflect the flipped course. Lifts
	// keep their default climb_type because users never chose it.
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET climb_type = CASE climb_type
			WHEN 'bergauf' THEN 'bergab'
			WHEN 'bergab' THEN 'bergauf'
		END
		WHERE id = $1
		  AND segment_type <> 'lift'
		  AND climb_type IN ('bergauf', 'bergab')
	`, segmentID); err != nil {
		return "", fmt.Errorf("swap segment climb type on reverse: %w", err)
	}
	res, err := db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
		SegmentID:           segmentID,
		ActorUserID:         actorUserID,
		Operation:           "reverse",
		Reason:              "reverse",
		Now:                 at,
		ValidFromAt:         at,
		Before:              before,
		ReverseTrack:        true,
		EquivalenceDecision: "new_group",
		Recalculate:         true,
	})
	if err != nil {
		return "", err
	}
	return res.VersionID, nil
}

func authorizeSegmentOwnerTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID string, isAdmin bool) error {
	var ownerID string
	if err := tx.QueryRow(ctx, `SELECT created_by FROM segments WHERE id = $1 FOR UPDATE`, segmentID).Scan(&ownerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSegmentNotFound
		}
		return fmt.Errorf("lock segment: %w", err)
	}
	if !isAdmin && ownerID != actorUserID {
		return ErrSegmentNotAuthorized
	}
	return nil
}

func applyEquivalenceDecisionTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, continueFromVersionID, actorUserID, operationID, decision, reason string, evidence map[string]any) error {
	decision = strings.TrimSpace(decision)
	if decision == "" {
		decision = "continue_group"
	}
	var groupID string
	var joinSourceVersionID string
	if decision == "continue_group" {
		if strings.TrimSpace(continueFromVersionID) != "" {
			if err := validateTrustedSegmentVersionCompatibilityEvidence(segmentID, continueFromVersionID, versionID, actorUserID, evidence); err != nil {
				return err
			}
		}
		var currentGroupID string
		err := tx.QueryRow(ctx, `
			SELECT group_id
			FROM segment_leaderboard_equivalence_group_versions
			WHERE segment_version_id = $1
			  AND leaderboard_surface = 'default'
			  AND retired_at IS NULL
			LIMIT 1
		`, versionID).Scan(&currentGroupID)
		if err == nil && currentGroupID != "" && strings.TrimSpace(continueFromVersionID) == "" {
			return nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load current equivalence group: %w", err)
		}
		if strings.TrimSpace(continueFromVersionID) != "" {
			var sourceGroupKind string
			err = tx.QueryRow(ctx, `
				SELECT gv.group_id, g.equivalence_kind
				FROM segment_leaderboard_equivalence_group_versions gv
				JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
				WHERE gv.segment_version_id = $1
				  AND gv.leaderboard_surface = 'default'
				  AND gv.retired_at IS NULL
				LIMIT 1
			`, continueFromVersionID).Scan(&groupID, &sourceGroupKind)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("%w: source version has no active equivalence group to continue", ErrSegmentValidation)
				}
				return fmt.Errorf("load source equivalence group: %w", err)
			}
			if sourceGroupKind == "version_specific" {
				joinSourceVersionID = continueFromVersionID
				groupID = ""
			}
		} else {
			decision = "version_specific"
		}
	}
	if decision != "continue_group" && decision != "new_group" && decision != "version_specific" {
		return fmt.Errorf("%w: unsupported equivalence decision %q", ErrSegmentValidation, decision)
	}
	if groupID == "" {
		equivalenceKind := "same_course"
		if decision == "version_specific" {
			equivalenceKind = "version_specific"
		}
		changeKey := "operation:" + stableOperationHash(operationID, decision) + ":" + decision
		metadata, err := json.Marshal(map[string]any{
			"operation_id_hash": stableOperationHash(operationID, "metadata"),
			"decision":          decision,
			"evidence":          evidence,
		})
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO segment_leaderboard_equivalence_groups (
				segment_id, change_key, policy_key, policy_version, equivalence_kind,
				created_by, reason, metadata
			)
			VALUES ($1, $2, 'segment_leaderboard_equivalence', 1, $3, $4, NULLIF($5, ''), $6)
			ON CONFLICT (segment_id, policy_key, policy_version, change_key) DO UPDATE
				SET reason = COALESCE(EXCLUDED.reason, segment_leaderboard_equivalence_groups.reason),
				    metadata = EXCLUDED.metadata
			RETURNING id
		`, segmentID, changeKey, equivalenceKind, actorUserID, reason, metadata).Scan(&groupID); err != nil {
			return fmt.Errorf("upsert segment leaderboard equivalence group: %w", err)
		}
	}
	members := equivalenceRetireVersionIDs(versionID, joinSourceVersionID)
	return setSegmentGroupTx(ctx, tx, groupID, decision, members, members)
}

// Release all previous memberships before joining a version-specific group.
func setSegmentGroupTx(ctx context.Context, tx pgx.Tx, groupID, decision string, retireIDs, joinIDs []string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE segment_leaderboard_equivalence_group_versions
		SET retired_at = GREATEST(NOW(), joined_at + interval '1 microsecond')
		WHERE segment_version_id = ANY($1::uuid[])
		  AND leaderboard_surface = 'default'
		  AND retired_at IS NULL
	`, retireIDs); err != nil {
		return fmt.Errorf("retire previous equivalence membership: %w", err)
	}
	for _, versionID := range joinIDs {
		if _, err := tx.Exec(ctx, `
		INSERT INTO segment_leaderboard_equivalence_group_versions (
			group_id, segment_version_id, leaderboard_surface, join_reason
		)
		VALUES ($1, $2, 'default', $3)
		ON CONFLICT (group_id, segment_version_id, leaderboard_surface) DO UPDATE
			SET retired_at = NULL,
			    join_reason = EXCLUDED.join_reason
	`, groupID, versionID, decision); err != nil {
			return fmt.Errorf("insert equivalence membership: %w", err)
		}
	}
	return nil
}

func trustedSegmentVersionCompatibilityEvidenceTx(ctx context.Context, tx pgx.Tx, segmentID, targetVersionID, newVersionID, actorUserID string) (map[string]any, error) {
	var targetVersionNumber, newVersionNumber int
	var targetContractKey, newContractKey string
	var targetContractVersion, newContractVersion int
	var targetLengthM, lengthM, startDistanceM, endDistanceM, reverseStartDistanceM, reverseEndDistanceM float64
	if err := tx.QueryRow(ctx, `
		WITH target AS (
			SELECT id, segment_id, version_number, track, start_point, end_point,
			       matching_contract_key, matching_contract_version
			FROM segment_versions
			WHERE id = $2 AND segment_id = $1 AND validity_basis <> 'rollback_retired'
		),
		candidate AS (
			SELECT id, segment_id, version_number, track, start_point, end_point,
			       matching_contract_key, matching_contract_version
			FROM segment_versions
			WHERE id = $3 AND segment_id = $1 AND validity_basis <> 'rollback_retired'
		)
		SELECT target.version_number,
		       candidate.version_number,
		       target.matching_contract_key,
		       target.matching_contract_version,
		       candidate.matching_contract_key,
		       candidate.matching_contract_version,
		       ST_Length(target.track::geography),
		       ST_Length(candidate.track::geography),
		       ST_Distance(ST_StartPoint(target.track)::geography, ST_StartPoint(candidate.track)::geography),
		       ST_Distance(ST_EndPoint(target.track)::geography, ST_EndPoint(candidate.track)::geography),
		       ST_Distance(ST_StartPoint(target.track)::geography, ST_EndPoint(candidate.track)::geography),
		       ST_Distance(ST_EndPoint(target.track)::geography, ST_StartPoint(candidate.track)::geography)
		FROM target, candidate
	`, segmentID, targetVersionID, newVersionID).Scan(
		&targetVersionNumber, &newVersionNumber,
		&targetContractKey, &targetContractVersion,
		&newContractKey, &newContractVersion,
		&targetLengthM, &lengthM,
		&startDistanceM, &endDistanceM,
		&reverseStartDistanceM, &reverseEndDistanceM,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: compatibility versions must belong to the segment", ErrSegmentValidation)
		}
		return nil, fmt.Errorf("build segment version compatibility evidence: %w", err)
	}
	if targetContractKey != newContractKey || targetContractVersion != newContractVersion {
		return nil, fmt.Errorf("%w: cannot continue equivalence group across matching contracts", ErrSegmentValidation)
	}
	direction := "forward"
	if reverseStartDistanceM+reverseEndDistanceM < startDistanceM+endDistanceM {
		direction = "reverse"
	}
	lengthDeltaM := lengthM - targetLengthM
	lengthDeltaRatio := 0.0
	if targetLengthM > 0 {
		lengthDeltaRatio = lengthDeltaM / targetLengthM
	}
	return map[string]any{
		"source":                    "server",
		"policy_key":                "segment_version_compatibility",
		"policy_version":            1,
		"actor_user_id":             actorUserID,
		"target_version_id":         targetVersionID,
		"new_version_id":            newVersionID,
		"target_version_number":     targetVersionNumber,
		"new_version_number":        newVersionNumber,
		"matching_contract_key":     newContractKey,
		"matching_contract_version": newContractVersion,
		"target_length_m":           targetLengthM,
		"length_m":                  lengthM,
		"length_delta_m":            lengthDeltaM,
		"length_delta_ratio":        lengthDeltaRatio,
		"start_distance_m":          startDistanceM,
		"end_distance_m":            endDistanceM,
		"reverse_start_distance_m":  reverseStartDistanceM,
		"reverse_end_distance_m":    reverseEndDistanceM,
		"direction":                 direction,
		"compatible":                true,
	}, nil
}

func validateTrustedSegmentVersionCompatibilityEvidence(segmentID, targetVersionID, newVersionID, actorUserID string, evidence map[string]any) error {
	if len(evidence) == 0 {
		return fmt.Errorf("%w: trusted server compatibility evidence is required when a new geometry continues an existing leaderboard group", ErrSegmentValidation)
	}
	required := []string{
		"source", "actor_user_id", "target_version_id", "new_version_id",
		"matching_contract_key", "matching_contract_version", "target_length_m",
		"length_m", "length_delta_ratio", "start_distance_m", "end_distance_m",
		"direction", "compatible",
	}
	for _, key := range required {
		if _, ok := evidence[key]; !ok {
			return fmt.Errorf("%w: trusted compatibility evidence missing %s", ErrSegmentValidation, key)
		}
	}
	if fmt.Sprint(evidence["source"]) != "server" ||
		fmt.Sprint(evidence["actor_user_id"]) != actorUserID ||
		fmt.Sprint(evidence["target_version_id"]) != targetVersionID ||
		fmt.Sprint(evidence["new_version_id"]) != newVersionID {
		return fmt.Errorf("%w: compatibility evidence is not trusted for this equivalence operation", ErrSegmentValidation)
	}
	if fmt.Sprint(evidence["matching_contract_key"]) == "" || fmt.Sprint(evidence["direction"]) == "" {
		return fmt.Errorf("%w: trusted compatibility evidence is incomplete", ErrSegmentValidation)
	}
	_ = segmentID
	return nil
}

func equivalenceRetireVersionIDs(versionID, sourceVersionID string) []string {
	if sourceVersionID == "" {
		return []string{versionID}
	}
	return []string{versionID, sourceVersionID}
}

func createSegmentRecalculationRunTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID, operationID, reason string, fromAt, untilAt *time.Time, extraVersionID string) (*string, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "segment version changed"
	}
	var segmentName string
	if err := tx.QueryRow(ctx, `
		SELECT name
		FROM segments
		WHERE id = $1
		FOR UPDATE
	`, segmentID).Scan(&segmentName); err != nil {
		return nil, fmt.Errorf("load segment recalculation scope: %w", err)
	}
	scope := SegmentRecalculationScope{
		SegmentID:      segmentID,
		Audience:       SegmentViewers,
		OperationID:    operationID,
		FromAt:         fromAt,
		UntilAt:        untilAt,
		ExtraVersionID: extraVersionID,
	}
	metadata, err := json.Marshal(map[string]any{
		"source":      "segment_version_workflow",
		"visibility":  "user_visible",
		"entity_name": segmentName,
	})
	if err != nil {
		return nil, err
	}
	idempotencyKey := segmentRecalculationOperationKey(scope, "")
	runID, _, err := seedSegmentRecalculationRunTx(ctx, tx, actorUserID, scope, reason, idempotencyKey, metadata)
	if err != nil {
		return nil, err
	}
	return &runID, nil
}

func insertSegmentVersionRevisionTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID, operation, reason string, before, after SegmentVersionSnapshot, affectedFrom, affectedUntil *time.Time, recalcRunID *string, operationID string) error {
	beforeRaw, beforeHash, err := canonicalSnapshotJSON(before)
	if err != nil {
		return err
	}
	afterRaw, afterHash, err := canonicalSnapshotJSON(after)
	if err != nil {
		return err
	}
	revisionID := stableUUID("segment-version-revision", segmentID, operation, operationID).String()
	_, err = tx.Exec(ctx, `
		INSERT INTO segment_version_revisions (
			id, segment_id, actor_user_id, operation, reason,
			snapshot_schema_key, snapshot_schema_version,
			before_snapshot, after_snapshot, before_snapshot_sha256, after_snapshot_sha256,
			affected_from_at, affected_until_at, recalculation_run_id
		)
		VALUES (
			$1, $2, $3, $4, NULLIF($5, ''),
			$6, 2,
			$7, $8, $9, $10,
			$11, $12, $13
		)
	`, revisionID, segmentID, actorUserID, operation, reason, segmentVersionRevisionSchemaKey,
		beforeRaw, afterRaw, beforeHash, afterHash, affectedFrom, affectedUntil, recalcRunID)
	if err != nil {
		return fmt.Errorf("insert segment version revision: %w", err)
	}
	return nil
}

func canonicalSnapshotJSON(snapshot SegmentVersionSnapshot) ([]byte, string, error) {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

func stableUUID(parts ...string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join(parts, "\x00")))
}

func stableOperationHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func cloneRawMessage(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return json.RawMessage(out)
}

func segmentVersioningPgError(action string, err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "23P01", "23514":
			return fmt.Errorf("%w: %s: %s", ErrSegmentValidation, action, pgErr.Message)
		}
	}
	return fmt.Errorf("%s: %w", action, err)
}
