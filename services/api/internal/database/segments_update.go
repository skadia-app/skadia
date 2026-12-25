package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// UpdateSegment changes settings and access of a segment. Fields that already
// have the requested value are no change. Name, description, terrain and access
// change the segment only. What else changes is written to the version of today
// or, with VersionChange, to a new one; classifySegmentChange says when the user
// has to choose. Making a segment public goes through
// PublishSegmentAndSeedRecalculationRun. Sharing with more people may need
// PrivacyZoneConfirmed. The result is nil when the segment does not exist or may
// not be edited.
func (db *DB) UpdateSegment(ctx context.Context, segmentID, userID string, isAdmin bool, update *model.SegmentUpdate) (*model.UpdatedSegment, error) {
	newVersion, answered, err := segmentVersionChangeKind(update.VersionChange)
	if err != nil {
		return nil, err
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin segment update tx: %w", err)
	}
	defer tx.Rollback(ctx)

	current, err := lockSegmentForUpdateTx(ctx, tx, segmentID, userID, isAdmin)
	if err != nil || current == nil {
		return nil, err
	}
	if update.SegmentType != nil {
		if err := checkSegmentTypeChange(current.segmentType, *update.SegmentType); err != nil {
			return nil, err
		}
	}
	changes := segmentMetadataChanges(update)
	if current.segmentType == SegmentTypeLap {
		update = changes.fixLapFields(current, update)
	}
	unversioned := len(changes.set)
	next, err := changes.addVersionedFields(current, update)
	if err != nil {
		return nil, err
	}
	change, err := classifySegmentChange(current.segmentSettings, next)
	if err != nil {
		return nil, err
	}
	if err := current.checkSettingsUpdate(userID, update, change, newVersion || len(changes.set) > unversioned, newVersion); err != nil {
		return nil, err
	}
	if change.ambiguous && !answered && current.ownerID == userID {
		return nil, segmentChangeKindRequiredTx(ctx, tx, segmentID, change)
	}
	widened, err := current.applyAccessUpdateTx(ctx, tx, segmentID, userID, update)
	if err != nil {
		return nil, err
	}
	if len(changes.set) > 0 {
		if err := changes.updateTx(ctx, tx, segmentID); err != nil {
			return nil, err
		}
	}
	var runID *string
	if newVersion {
		err = db.addSegmentVersionTx(ctx, tx, segmentID, change.equivalenceDecision())
	} else if len(changes.set) > 0 {
		runID, err = db.updateVersionOfTodayTx(ctx, tx, segmentID, userID, change)
	}
	if err != nil {
		return nil, err
	}
	if widened {
		if err := confirmSegmentZoneOverlapTx(ctx, tx, segmentID, userID, update.PrivacyZoneConfirmed); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit segment update tx: %w", err)
	}

	segment, err := db.GetSegment(ctx, segmentID, userID, isAdmin, false)
	if err != nil || segment == nil {
		return nil, err
	}
	return &model.UpdatedSegment{Segment: *segment, RecalculationRunID: runID}, nil
}

func segmentVersionChangeKind(change *model.SegmentVersionChange) (newVersion, answered bool, err error) {
	switch {
	case change == nil:
		return false, false, nil
	case change.Kind == model.SegmentVersionChangeCorrection:
		return false, true, nil
	case change.Kind == model.SegmentVersionChangeNew:
		return true, true, nil
	default:
		return false, false, fmt.Errorf("%w: version_change.kind must be %q or %q", ErrSegmentValidation, model.SegmentVersionChangeCorrection, model.SegmentVersionChangeNew)
	}
}

// addSegmentVersionTx starts a version with the stored settings.
func (db *DB) addSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, equivalenceDecision string) error {
	if err := db.createNewSegmentVersionTx(ctx, tx, segmentID, equivalenceDecision); err != nil {
		return err
	}
	return db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID)
}

// updateVersionOfTodayTx gives the version of today the stored settings. When
// they decide about matching, it also creates a run over the activities in the
// period of the version and returns its ID.
func (db *DB) updateVersionOfTodayTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID string, change segmentChange) (*string, error) {
	period, err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return nil, err
	}
	if period == nil && len(change.fields) > 0 {
		return nil, errNoSegmentVersionToday
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil || !change.rules {
		return nil, err
	}
	return createSegmentRecalculationRunTx(ctx, tx, segmentID, actorUserID, uuid.NewString(), "segment corrected", period.from, period.until, true)
}

// segmentUpdateState is the stored state an update is compared with.
type segmentUpdateState struct {
	ownerID       string
	mapLift       bool
	zoneHidden    bool
	visibility    string
	accessScopeID *string
	checkpoint    bool
	terrainType   string
	climbType     string
	elevationKind string
	segmentSettings
}

// checkSettingsUpdate refuses changes that this segment or this user does not
// allow. touched is true when a setting other than name, description, terrain
// and access changes, also one without an effect.
func (s *segmentUpdateState) checkSettingsUpdate(userID string, update *model.SegmentUpdate, change segmentChange, touched, newVersion bool) error {
	if s.mapLift && (touched || differs(update.TerrainType, s.terrainType) || differs(update.ClimbType, s.climbType) || differs(update.ElevationKind, s.elevationKind)) {
		return ErrSegmentOSMLift
	}
	if s.checkpoint && touched {
		return fmt.Errorf("%w: type, details, sports, direction and versions of a checkpoint course cannot be changed", ErrSegmentValidation)
	}
	if s.ownerID != userID && (newVersion || change.rules) {
		return ErrSegmentSettingsOwnerOnly
	}
	return nil
}

func differs(requested *string, stored string) bool {
	return requested != nil && *requested != stored
}

// lockSegmentForUpdateTx locks the segment row. It returns nil when the
// segment does not exist or userID may not edit it.
func lockSegmentForUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool) (*segmentUpdateState, error) {
	var state segmentUpdateState
	var predicates []byte
	err := tx.QueryRow(ctx, `
		SELECT s.created_by, `+ImportedLiftSQL("s")+`, s.zone_hidden_at IS NOT NULL, COALESCE(s.visibility, 'public'), s.access_scope_id,
		       s.segment_type, s.segment_type_meta, s.allowed_predicates, s.bidirectional,
		       s.course_kind = 'checkpoint_sequence', COALESCE(s.terrain_type, 'standard'), COALESCE(s.climb_type, 'standard'), s.elevation_kind
		FROM segments s
		WHERE s.id = $1 AND ($3 OR s.created_by = $2)
		FOR UPDATE
	`, segmentID, userID, isAdmin).Scan(&state.ownerID, &state.mapLift, &state.zoneHidden, &state.visibility, &state.accessScopeID,
		&state.segmentType, &state.typeMeta, &predicates, &state.bidirectional,
		&state.checkpoint, &state.terrainType, &state.climbType, &state.elevationKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load segment for update: %w", err)
	}
	if state.predicates, err = decodeSegmentPredicates(predicates); err != nil {
		return nil, fmt.Errorf("decode segment predicates for update: %w", err)
	}
	return &state, nil
}

// applyAccessUpdateTx changes who may see the segment and tells whether that
// may now be more people than before.
func (s *segmentUpdateState) applyAccessUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, update *model.SegmentUpdate) (bool, error) {
	visibility, accessScopeID := s.visibility, s.accessScopeID
	if update.Visibility != nil {
		visibility = strings.TrimSpace(*update.Visibility)
	}
	if update.AccessScopeID != nil {
		accessScopeID = update.AccessScopeID
	} else if visibility != "shared" {
		// Leaving shared visibility clears the stored scope. An explicitly
		// supplied value is validated, including an empty string.
		accessScopeID = nil
	}
	if visibility == s.visibility && equalStringPtr(accessScopeID, s.accessScopeID) {
		// The owner keeps a segment private that a privacy zone made private.
		if s.zoneHidden && update.Visibility != nil && s.ownerID == actorID {
			return false, setSegmentAccessTx(ctx, tx, []string{segmentID}, visibility, accessScopeID)
		}
		return false, nil
	}
	if visibility != "private" && s.visibility != "public" && s.ownerID != actorID && !s.mapLift {
		return false, ErrSegmentNotAuthorized
	}
	if err := validateSegmentAccessScopeForOwner(ctx, tx, visibility, accessScopeID, s.ownerID); err != nil {
		return false, err
	}
	if visibility == "public" {
		return false, fmt.Errorf("%w: publish the segment to make it public", ErrSegmentValidation)
	}
	widened := visibility == "shared" && s.visibility != "public"
	return widened, setSegmentAccessTx(ctx, tx, []string{segmentID}, visibility, accessScopeID)
}

func equalStringPtr(a, b *string) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

type segmentChanges struct {
	set  []string
	args segmentQueryArgs
}

func (c *segmentChanges) assign(column string, value any) {
	c.set = append(c.set, column+" = "+c.args.bind(value))
}

// segmentMetadataChanges collects the fields that need no new version.
func segmentMetadataChanges(update *model.SegmentUpdate) segmentChanges {
	var changes segmentChanges
	if update.Name != nil {
		changes.assign("name", *update.Name)
	}
	if update.Description != nil {
		changes.assign("description", *update.Description)
	}
	if update.TerrainType != nil {
		changes.assign("terrain_type", *update.TerrainType)
	}
	if update.ClimbType != nil {
		changes.assign("climb_type", *update.ClimbType)
	}
	if update.ElevationKind != nil {
		changes.assign("elevation_kind", *update.ElevationKind)
	}
	return changes
}

// fixLapFields gives a lap course the values that every one has: it is ridden
// in either direction without a setting, and its finish is the start of its
// line. Matching uses neither field, so this needs no new version. The returned
// update leaves both alone.
func (c *segmentChanges) fixLapFields(current *segmentUpdateState, update *model.SegmentUpdate) *model.SegmentUpdate {
	fixed := *update
	fixed.Bidirectional = nil
	if current.bidirectional {
		c.assign("bidirectional", false)
	}
	stored := lapTypeMeta(current.typeMeta)
	if update.SegmentTypeMeta != nil {
		meta := lapTypeMeta(*update.SegmentTypeMeta)
		fixed.SegmentTypeMeta = &meta
	}
	if !sameSegmentTypeMeta(stored, current.typeMeta) {
		if fixed.SegmentTypeMeta == nil || sameSegmentTypeMeta(*fixed.SegmentTypeMeta, stored) {
			c.assign("segment_type_meta", stored)
		}
		current.typeMeta = stored
	}
	return &fixed
}

// addVersionedFields collects the changed fields that a version keeps or that
// describe its way, and returns the settings after the update.
func (c *segmentChanges) addVersionedFields(current *segmentUpdateState, update *model.SegmentUpdate) (segmentSettings, error) {
	next := current.segmentSettings
	if update.SegmentType != nil && *update.SegmentType != current.segmentType {
		next.segmentType = *update.SegmentType
		c.assign("segment_type", next.segmentType)
	}
	if update.SegmentTypeMeta != nil && !sameSegmentTypeMeta(*update.SegmentTypeMeta, current.typeMeta) {
		next.typeMeta = *update.SegmentTypeMeta
		c.assign("segment_type_meta", *update.SegmentTypeMeta)
	}
	if update.Bidirectional != nil && *update.Bidirectional != current.bidirectional {
		next.bidirectional = *update.Bidirectional
		c.assign("bidirectional", next.bidirectional)
	}
	if next.segmentType != current.segmentType || len(update.AllowedPredicates) > 0 {
		predicates, err := c.addPredicates(current.segmentSettings, next.segmentType, update.AllowedPredicates)
		if err != nil {
			return segmentSettings{}, err
		}
		next.predicates = predicates
	}
	return next, nil
}

// addPredicates returns the sports after the update. It distinguishes omission
// on a type change from an explicit JSON null.
func (c *segmentChanges) addPredicates(current segmentSettings, segmentType string, requested json.RawMessage) ([]sport.Predicate, error) {
	var predicates []sport.Predicate
	var err error
	if len(requested) == 0 {
		if current.predicates != nil || !segmentTypeUsesDerivedDefaultPredicates(segmentType) {
			return current.predicates, validateSegmentTypeChangePredicates(segmentType, current.predicates)
		}
		predicates, err = defaultSegmentPredicatesForType(segmentType)
	} else {
		predicates, _, err = segmentPredicatesForUpdate(segmentType, requested)
	}
	if err != nil {
		return nil, err
	}
	// An imported segment has a group and no list. The group belongs to the type,
	// so asking for all sports along with another type replaces it.
	allForNewType := predicates == nil && len(requested) > 0 && segmentType != current.segmentType
	if !allForNewType && sameSegmentPredicates(predicates, current.predicates) {
		return current.predicates, nil
	}
	raw, err := marshalSegmentPredicates(predicates)
	if err != nil {
		return nil, fmt.Errorf("marshal segment predicates: %w", err)
	}
	// Without a list the group decides, so it must not keep the former sports.
	c.assign("sport_group", segmentSportGroupFromPredicates(predicates))
	c.assign("allowed_predicates", raw)
	return predicates, nil
}

func (c segmentChanges) updateTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	query := "UPDATE segments SET " + strings.Join(c.set, ", ") + " WHERE id = " + c.args.bind(segmentID)
	if _, err := tx.Exec(ctx, query, c.args...); err != nil {
		return fmt.Errorf("update segment: %w", err)
	}
	return nil
}

// sameSegmentTypeMeta compares two objects by value; null and {} are the same.
func sameSegmentTypeMeta(a, b []byte) bool {
	var left, right map[string]any
	if len(a) > 0 && json.Unmarshal(a, &left) != nil {
		return false
	}
	if len(b) > 0 && json.Unmarshal(b, &right) != nil {
		return false
	}
	return len(left) == 0 && len(right) == 0 || reflect.DeepEqual(left, right)
}

// createNewSegmentVersion copies the latest segment_version into a new version row.
func (db *DB) createNewSegmentVersion(ctx context.Context, segmentID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin create new segment version tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := db.createNewSegmentVersionTx(ctx, tx, segmentID, "version_specific"); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit create new segment version tx: %w", err)
	}
	return nil
}

// createNewSegmentVersionTx copies the latest segment_version into a new version row.
func (db *DB) createNewSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, equivalenceDecision string) error {
	var actorUserID string
	if err := tx.QueryRow(ctx, `SELECT created_by FROM segments WHERE id = $1`, segmentID).Scan(&actorUserID); err != nil {
		return fmt.Errorf("select segment owner for new version: %w", err)
	}
	_, _, err := db.createNewSegmentVersionWithPolicyTx(ctx, tx, segmentID, actorUserID, "manual_new_version", equivalenceDecision)
	return err
}

// errNoSegmentVersionToday refuses a change of the version of today when there
// is none.
var errNoSegmentVersionToday = fmt.Errorf("%w: no version of the segment is valid today", ErrSegmentValidation)

func (db *DB) createNewSegmentVersionWithPolicyTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID, operation, equivalenceDecision string) (string, string, error) {
	operationID := stableOperationHash(segmentID, actorUserID, operation, time.Now().UTC().Format(time.RFC3339Nano))
	isCheckpoint, err := segmentIsCheckpointCourseTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	if isCheckpoint {
		return "", "", fmt.Errorf("%w: checkpoint course controls require a checkpoint version operation", ErrSegmentValidation)
	}
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	var versionID, previousVersionID string
	err = tx.QueryRow(ctx, `
		WITH boundary AS (
			SELECT NOW() AS at
		),
		next_version AS (
			SELECT COALESCE(MAX(version_number), 0) + 1 AS number
			FROM segment_versions
			WHERE segment_id = $1
		),
		active AS (
			SELECT id, segment_id, version_number, track, start_point, end_point, created_by
			FROM segment_versions
			WHERE segment_id = $1
			  AND matching_contract_key = 'course_gps_v1'
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND (valid_from_at IS NULL OR valid_from_at <= (SELECT at FROM boundary))
			  AND (valid_until_at IS NULL OR (SELECT at FROM boundary) < valid_until_at)
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		),
		next_future AS (
			SELECT MIN(valid_from_at) AS at
			FROM segment_versions
			WHERE segment_id = $1
			  AND matching_contract_key = 'course_gps_v1'
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND valid_from_at > (SELECT at FROM boundary)
		),
		closed AS (
			UPDATE segment_versions sv
			SET valid_until_at = boundary.at
			FROM active, boundary
			WHERE sv.id = active.id
			  AND (sv.valid_until_at IS NULL OR sv.valid_until_at > boundary.at)
			RETURNING sv.id
		)
		INSERT INTO segment_versions (
			segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, valid_until_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT segment_id,
		       next_version.number,
		       track,
		       start_point,
		       end_point,
		       CURRENT_DATE,
		       created_by,
		       boundary.at,
		       next_future.at,
		       'editor_asserted',
		       'course_gps_v1',
		       1,
		       boundary.at
		FROM active, next_version, next_future, boundary, closed
		RETURNING id, (SELECT id FROM active)`, segmentID).Scan(&versionID, &previousVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errNoSegmentVersionToday
	}
	if err != nil {
		return "", "", fmt.Errorf("create new segment version: %w", err)
	}
	var continueFrom string
	var evidence map[string]any
	if equivalenceDecision == "continue_group" {
		continueFrom = previousVersionID
		if evidence, err = trustedSegmentVersionCompatibilityEvidenceTx(ctx, tx, segmentID, continueFrom, versionID, actorUserID); err != nil {
			return "", "", err
		}
	}
	if err := applyEquivalenceDecisionTx(ctx, tx, segmentID, versionID, continueFrom, actorUserID, operationID, equivalenceDecision, operation, evidence); err != nil {
		return "", "", err
	}
	after, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	beforeHash, err := segmentVersionSnapshotHash(before)
	if err != nil {
		return "", "", err
	}
	inputHash, err := segmentVersionOperationInputHash(operation, map[string]any{
		"operation":            operation,
		"equivalence_decision": equivalenceDecision,
	})
	if err != nil {
		return "", "", err
	}
	if _, err := insertSegmentVersionRevisionTx(ctx, tx, segmentID, actorUserID, operation, operation, before, after, nil, nil, nil, operationID, inputHash, nil, beforeHash); err != nil {
		return "", "", err
	}
	groupID, err := activeLeaderboardEquivalenceGroupTx(ctx, tx, segmentID, versionID)
	if err != nil {
		return "", "", err
	}
	return versionID, groupID, nil
}
