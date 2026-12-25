package database

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var (
	ErrRoutePublicationValidation = errors.New("route publication validation failed")
	ErrRoutePublicationConflict   = errors.New("route publication operation conflict")
)

type routePublicationSnapshot struct {
	ID                 string
	RouteID            *string
	UserID             *string
	SourceRouteVersion int64
	RouteName          string
	RouteDescription   *string
	SportType          string
	SubType            *string
	IsElectric         bool
	IsIndoor           bool
	IsVirtual          bool
	IsCommute          bool
	GeometryGeoJSON    string
	GeometryHash       string
	SnapshotHash       string
	Waypoints          json.RawMessage
	Enrichment         json.RawMessage
	TotalDistanceM     *float64
	TotalElevationGain *float64
	TotalElevationLoss *float64
}

type RouteDerivedCourseInput struct {
	Snapshot            *routePublicationSnapshot
	ActorUserID         string
	Visibility          string
	AccessScopeID       *string
	CompatibilityPreset string
	EquivalenceDecision string
	OperationID         string
}

type routePublicationTarget struct {
	PublicationID          string
	CourseSegmentID        string
	CourseSegmentVersionID string
	CreatedBy              string
	SegmentType            string
}

func (db *DB) PublishRouteSnapshotAsCourse(ctx context.Context, input model.PublishRouteSnapshotInput) (*model.RouteCoursePublication, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin route publication: %w", err)
	}
	defer tx.Rollback(ctx)

	publication, err := db.publishRouteSnapshotAsCourseTx(ctx, tx, input)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit route publication: %w", err)
	}
	return publication, nil
}

func (db *DB) publishRouteSnapshotAsCourseTx(ctx context.Context, tx pgx.Tx, input model.PublishRouteSnapshotInput) (*model.RouteCoursePublication, error) {
	if strings.TrimSpace(input.OperationID) == "" {
		return nil, fmt.Errorf("%w: operation_id is required", ErrRoutePublicationValidation)
	}
	inputHash, err := routePublicationInputHash(input)
	if err != nil {
		return nil, err
	}
	existing, err := loadRoutePublicationByOperationTx(ctx, tx, input.ActorUserID, input.OperationID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.OperationInputHash != inputHash {
			return nil, ErrRoutePublicationConflict
		}
		return existing, nil
	}

	snapshot, err := loadRoutePublicationSnapshotTx(ctx, tx, input.RouteSnapshotID)
	if err != nil {
		return nil, err
	}
	if snapshot.UserID == nil || *snapshot.UserID != input.ActorUserID {
		return nil, fmt.Errorf("%w: snapshot is not owned by actor", ErrRoutePublicationValidation)
	}
	if snapshot.SourceRouteVersion != input.SourceRouteVersion {
		return nil, ErrVersionMismatch
	}
	if snapshot.SportType == sport.UnknownSportType {
		return nil, fmt.Errorf("%w: route has no sport yet", ErrRoutePublicationValidation)
	}

	publishPolicy := strings.TrimSpace(input.PublishPolicy)
	if publishPolicy == "" {
		publishPolicy = "new_course"
	}
	equivalenceDecision := strings.TrimSpace(input.EquivalenceDecision)
	if equivalenceDecision == "" {
		equivalenceDecision = "version_specific"
	}
	visibility := strings.TrimSpace(input.Visibility)
	if visibility == "" {
		visibility = "private"
	}
	compatibilityPreset := strings.TrimSpace(input.CompatibilityPreset)
	if compatibilityPreset == "" {
		compatibilityPreset = "standard"
	}
	publishPolicy, equivalenceDecision, err = normalizeRoutePublicationPolicy(input, publishPolicy, equivalenceDecision)
	if err != nil {
		return nil, err
	}
	if err := db.validateSegmentAccessScopeForOwner(ctx, visibility, input.AccessScopeID, input.ActorUserID); err != nil {
		return nil, err
	}
	if err := validateRoutePublicationPrivacyGateTx(ctx, tx, snapshot.ID, snapshot.SnapshotHash, visibility); err != nil {
		return nil, err
	}

	var target *routePublicationTarget
	if publishPolicy != "new_course" {
		target, err = loadRoutePublicationTargetForUpdateTx(ctx, tx, input, input.ActorUserID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(input.CompatibilityPreset) == "" {
			compatibilityPreset = target.SegmentType
		}
		if err := checkSegmentTypeChange(target.SegmentType, compatibilityPreset); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRoutePublicationValidation, err)
		}
	}

	var segmentID, versionID string
	trustedCompatibilityEvidence := map[string]any(nil)
	switch publishPolicy {
	case "new_course":
		if err := lockZonesForNewSegmentTx(ctx, tx, input.ActorUserID, visibility); err != nil {
			return nil, err
		}
		segmentID, versionID, err = db.CreateRouteDerivedCourseTx(ctx, tx, RouteDerivedCourseInput{
			Snapshot:            snapshot,
			ActorUserID:         input.ActorUserID,
			Visibility:          visibility,
			AccessScopeID:       input.AccessScopeID,
			CompatibilityPreset: compatibilityPreset,
			EquivalenceDecision: equivalenceDecision,
			OperationID:         input.OperationID,
		})
		if err == nil {
			err = confirmSegmentZoneOverlapTx(ctx, tx, segmentID, input.ActorUserID, input.PrivacyZoneConfirmed)
		}
	default:
		continueFromVersionID := ""
		if equivalenceDecision == "continue_group" {
			continueFromVersionID = target.CourseSegmentVersionID
		}
		versionID, trustedCompatibilityEvidence, err = db.CreateRouteDerivedCourseVersionTx(ctx, tx, RouteDerivedCourseInput{
			Snapshot:            snapshot,
			ActorUserID:         input.ActorUserID,
			Visibility:          visibility,
			AccessScopeID:       input.AccessScopeID,
			CompatibilityPreset: compatibilityPreset,
			EquivalenceDecision: equivalenceDecision,
			OperationID:         input.OperationID,
		}, target.CourseSegmentID, continueFromVersionID)
		segmentID = target.CourseSegmentID
		if err == nil {
			err = confirmSegmentZoneOverlapTx(ctx, tx, segmentID, input.ActorUserID, input.PrivacyZoneConfirmed)
		}
	}
	if err != nil {
		return nil, err
	}
	compatibilityEvidence, err := json.Marshal(trustedCompatibilityEvidence)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal compatibility evidence: %v", ErrRoutePublicationValidation, err)
	}
	if len(compatibilityEvidence) == 0 || string(compatibilityEvidence) == "null" {
		compatibilityEvidence = []byte("{}")
	}

	var targetPublicationID, targetCourseSegmentID, targetCourseSegmentVersionID *string
	if target != nil {
		targetPublicationID = &target.PublicationID
		targetCourseSegmentID = &target.CourseSegmentID
		targetCourseSegmentVersionID = &target.CourseSegmentVersionID
	}

	var publicationID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO route_course_publications (
			route_id, route_snapshot_id, course_segment_id, course_segment_version_id,
			publication_state, publish_policy, equivalence_decision,
			visibility_snapshot, access_scope_id_snapshot,
			target_publication_id, target_course_segment_id, target_course_segment_version_id,
			compatibility_evidence, actor_user_id, operation_id, operation_input_hash,
			observed_route_version
		)
		VALUES (
			$1, $2, $3, $4,
			'published', $5, $6,
			$7, $8,
			$9, $10, $11,
			$12, $13, $14, $15,
			$16
		)
		RETURNING id
	`, snapshot.RouteID, snapshot.ID, segmentID, versionID,
		publishPolicy, equivalenceDecision, visibility, input.AccessScopeID,
		targetPublicationID, targetCourseSegmentID, targetCourseSegmentVersionID,
		compatibilityEvidence, input.ActorUserID, input.OperationID, inputHash, input.SourceRouteVersion,
	).Scan(&publicationID); err != nil {
		return nil, fmt.Errorf("insert route course publication: %w", err)
	}

	profile, err := db.CreateRouteProfileSnapshotTx(ctx, tx, snapshot.ID)
	if err != nil {
		return nil, err
	}
	if err := insertPublishedCourseProfileProjectionTx(ctx, tx, snapshot, profile, publicationID, segmentID, versionID, visibility, input.AccessScopeID); err != nil {
		return nil, err
	}
	eventOperation := "publish_course"
	var beforeSnapshotHash *string
	if target != nil {
		eventOperation = "republish_course"
		before := stableHashBytes([]byte(target.CourseSegmentVersionID))
		beforeSnapshotHash = &before
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO route_publication_events (
			actor_user_id, operation, operation_id, operation_input_hash,
			subject_kind, subject_id, before_snapshot_hash, after_snapshot_hash, metadata
		)
		VALUES ($1, $2, $3, $4, 'route_course_publication', $5, $6, $7, jsonb_build_object('course_segment_id', $8::text, 'course_segment_version_id', $9::text, 'publish_policy', $10::text))
		ON CONFLICT (actor_user_id, operation_id, operation) DO NOTHING
	`, input.ActorUserID, eventOperation, input.OperationID, inputHash, publicationID, beforeSnapshotHash, snapshot.SnapshotHash, segmentID, versionID, publishPolicy); err != nil {
		return nil, fmt.Errorf("insert route publication event: %w", err)
	}
	return loadRoutePublicationByIDTx(ctx, tx, publicationID)
}

func loadRoutePublicationTargetForUpdateTx(ctx context.Context, tx pgx.Tx, input model.PublishRouteSnapshotInput, actorUserID string) (*routePublicationTarget, error) {
	if input.TargetPublicationID == nil || strings.TrimSpace(*input.TargetPublicationID) == "" ||
		input.TargetCourseSegmentID == nil || strings.TrimSpace(*input.TargetCourseSegmentID) == "" {
		return nil, fmt.Errorf("%w: existing-course publish policies require target publication and course", ErrRoutePublicationValidation)
	}
	target := &routePublicationTarget{}
	if err := tx.QueryRow(ctx, `
		SELECT rcp.id, rcp.course_segment_id, rcp.course_segment_version_id, s.created_by, s.segment_type
		FROM route_course_publications rcp
		JOIN segments s ON s.id = rcp.course_segment_id
		WHERE rcp.id = $1
		  AND rcp.course_segment_id = $2
		  AND rcp.publication_state = 'published'
		FOR UPDATE OF s
	`, *input.TargetPublicationID, *input.TargetCourseSegmentID).Scan(
		&target.PublicationID, &target.CourseSegmentID, &target.CourseSegmentVersionID, &target.CreatedBy, &target.SegmentType,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: target publication/course not found", ErrRoutePublicationValidation)
		}
		return nil, fmt.Errorf("load target route course publication: %w", err)
	}
	if target.CreatedBy != actorUserID {
		return nil, fmt.Errorf("%w: target course is not owned by actor", ErrRoutePublicationValidation)
	}
	if input.TargetCourseSegmentVersionID != nil && strings.TrimSpace(*input.TargetCourseSegmentVersionID) != "" {
		target.CourseSegmentVersionID = *input.TargetCourseSegmentVersionID
	}
	var versionBelongs bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM segment_versions
			WHERE id = $1
			  AND segment_id = $2
		)
	`, target.CourseSegmentVersionID, target.CourseSegmentID).Scan(&versionBelongs); err != nil {
		return nil, fmt.Errorf("validate target course version: %w", err)
	}
	if !versionBelongs {
		return nil, fmt.Errorf("%w: target course version does not belong to target course", ErrRoutePublicationValidation)
	}
	return target, nil
}

// routeCoursePredicates returns the sports of a course published from a route.
// A route can have a sport that no course of the type accepts, for example a
// generic activity.
func routeCoursePredicates(segmentType string, snapshot *routePublicationSnapshot) ([]sport.Predicate, any, error) {
	predicates := []sport.Predicate{{Sport: snapshot.SportType, SubType: snapshot.SubType}}
	if err := validateSegmentPredicatesForType(segmentType, predicates); err != nil {
		return nil, nil, err
	}
	raw, err := marshalSegmentPredicates(predicates)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal route course predicates: %w", err)
	}
	return predicates, raw, nil
}

func (db *DB) CreateRouteDerivedCourseTx(ctx context.Context, tx pgx.Tx, input RouteDerivedCourseInput) (string, string, error) {
	if input.Snapshot == nil {
		return "", "", fmt.Errorf("%w: snapshot is required", ErrRoutePublicationValidation)
	}
	segmentType := input.CompatibilityPreset
	if segmentType == "" {
		segmentType = "standard"
	}
	if segmentType != "standard" && segmentType != "trail" && segmentType != SegmentTypeLap {
		return "", "", fmt.Errorf("%w: unsupported compatibility preset %q", ErrRoutePublicationValidation, segmentType)
	}
	predicates, predicatesJSON, err := routeCoursePredicates(segmentType, input.Snapshot)
	if err != nil {
		return "", "", err
	}
	sportGroup := segmentSportGroupFromPredicates(predicates)

	var segmentID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO segments (
			created_by, name, description, sport_group, segment_type, visibility,
			access_scope_id, route_hash, allowed_predicates, bidirectional, elevation_kind
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $5 <> 'lap', 'hilly')
		RETURNING id
	`, input.ActorUserID, input.Snapshot.RouteName, input.Snapshot.RouteDescription,
		sportGroup, segmentType, input.Visibility, input.AccessScopeID, input.Snapshot.GeometryHash, predicatesJSON,
	).Scan(&segmentID); err != nil {
		return "", "", fmt.Errorf("insert route-derived course segment: %w", err)
	}

	trackGeoJSON, err := normalizeSegmentTrackForType(ctx, tx, segmentType, input.Snapshot.GeometryGeoJSON)
	if err != nil {
		return "", "", err
	}
	var versionID string
	if err := tx.QueryRow(ctx, `
		WITH g AS (
			SELECT ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) AS geom
		)
		INSERT INTO segment_versions (
			segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, valid_until_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT $1, 1, g.geom, ST_StartPoint(g.geom), ST_EndPoint(g.geom), CURRENT_DATE, $3,
		       NULL, NULL, 'editor_asserted', 'course_gps_v1', 1, NOW()
		FROM g
		RETURNING id
	`, segmentID, trackGeoJSON, input.ActorUserID).Scan(&versionID); err != nil {
		return "", "", fmt.Errorf("insert route-derived course version: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET distance_m = $2,
		    elevation_gain_m = $3
		WHERE id = $1
	`, segmentID, input.Snapshot.TotalDistanceM, input.Snapshot.TotalElevationGain); err != nil {
		return "", "", fmt.Errorf("update route-derived course metrics: %w", err)
	}
	if err := applyEquivalenceDecisionTx(ctx, tx, segmentID, versionID, "", input.ActorUserID, input.OperationID, input.EquivalenceDecision, "route_publication", nil); err != nil {
		return "", "", err
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return "", "", err
	}
	return segmentID, versionID, nil
}

func (db *DB) CreateRouteDerivedCourseVersionTx(ctx context.Context, tx pgx.Tx, input RouteDerivedCourseInput, segmentID, continueFromVersionID string) (string, map[string]any, error) {
	if input.Snapshot == nil {
		return "", nil, fmt.Errorf("%w: snapshot is required", ErrRoutePublicationValidation)
	}
	segmentType := input.CompatibilityPreset
	if segmentType == "" {
		segmentType = "standard"
	}
	if segmentType != "standard" && segmentType != "trail" && segmentType != SegmentTypeLap {
		return "", nil, fmt.Errorf("%w: unsupported compatibility preset %q", ErrRoutePublicationValidation, segmentType)
	}
	predicates, predicatesJSON, err := routeCoursePredicates(segmentType, input.Snapshot)
	if err != nil {
		return "", nil, err
	}
	trackGeoJSON, err := normalizeSegmentTrackForType(ctx, tx, segmentType, input.Snapshot.GeometryGeoJSON)
	if err != nil {
		return "", nil, err
	}

	var versionID string
	if err := tx.QueryRow(ctx, `
		WITH boundary AS (
			SELECT NOW() AS at
		),
		next_version AS (
			SELECT COALESCE(MAX(version_number), 0) + 1 AS number
			FROM segment_versions
			WHERE segment_id = $1
		),
		active AS (
			SELECT id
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
		),
		g AS (
			SELECT ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) AS geom
		)
		INSERT INTO segment_versions (
			segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, valid_until_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT $1,
		       next_version.number,
		       g.geom,
		       ST_StartPoint(g.geom),
		       ST_EndPoint(g.geom),
		       CURRENT_DATE,
		       $3,
		       boundary.at,
		       next_future.at,
		       'editor_asserted',
		       'course_gps_v1',
		       1,
		       boundary.at
		FROM g, next_version, next_future, boundary, closed
		RETURNING id
	`, segmentID, trackGeoJSON, input.ActorUserID).Scan(&versionID); err != nil {
		return "", nil, fmt.Errorf("insert route-derived course version: %w", err)
	}
	if err := setSegmentAccessTx(ctx, tx, []string{segmentID}, input.Visibility, input.AccessScopeID); err != nil {
		return "", nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET name = $2,
		    description = $3,
		    segment_type = $4,
		    route_hash = $5,
		    distance_m = $6,
		    elevation_gain_m = $7,
		    sport_group = $8,
		    allowed_predicates = $9
		WHERE id = $1
	`, segmentID, input.Snapshot.RouteName, input.Snapshot.RouteDescription, segmentType,
		input.Snapshot.GeometryHash, input.Snapshot.TotalDistanceM, input.Snapshot.TotalElevationGain,
		segmentSportGroupFromPredicates(predicates), predicatesJSON); err != nil {
		return "", nil, fmt.Errorf("update route-derived course segment: %w", err)
	}
	if _, err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID); err != nil {
		return "", nil, err
	}
	trustedEvidence := map[string]any(nil)
	if strings.TrimSpace(continueFromVersionID) != "" {
		trustedEvidence, err = trustedSegmentVersionCompatibilityEvidenceTx(ctx, tx, segmentID, continueFromVersionID, versionID, input.ActorUserID)
		if err != nil {
			return "", nil, err
		}
	}
	if err := applyEquivalenceDecisionTx(ctx, tx, segmentID, versionID, continueFromVersionID, input.ActorUserID, input.OperationID, input.EquivalenceDecision, "route_publication", trustedEvidence); err != nil {
		return "", nil, err
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return "", nil, err
	}
	return versionID, trustedEvidence, nil
}

func loadRoutePublicationSnapshotTx(ctx context.Context, tx pgx.Tx, snapshotID string) (*routePublicationSnapshot, error) {
	var snapshot routePublicationSnapshot
	if err := tx.QueryRow(ctx, `
		SELECT id, route_id, user_id, source_route_version, route_name, route_description,
		       sport_type, sub_type, is_electric, is_indoor, is_virtual, is_commute,
		       ST_AsGeoJSON(geometry), geometry_hash, snapshot_hash,
		       waypoints, enrichment,
		       total_distance_m, total_elevation_gain, total_elevation_loss
		FROM planned_route_snapshots
		WHERE id = $1
	`, snapshotID).Scan(
		&snapshot.ID, &snapshot.RouteID, &snapshot.UserID, &snapshot.SourceRouteVersion,
		&snapshot.RouteName, &snapshot.RouteDescription,
		&snapshot.SportType, &snapshot.SubType,
		&snapshot.IsElectric, &snapshot.IsIndoor, &snapshot.IsVirtual, &snapshot.IsCommute,
		&snapshot.GeometryGeoJSON, &snapshot.GeometryHash, &snapshot.SnapshotHash,
		&snapshot.Waypoints, &snapshot.Enrichment,
		&snapshot.TotalDistanceM, &snapshot.TotalElevationGain, &snapshot.TotalElevationLoss,
	); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func loadRoutePublicationByOperationTx(ctx context.Context, tx pgx.Tx, actorUserID, operationID string) (*model.RouteCoursePublication, error) {
	var id string
	err := tx.QueryRow(ctx, `
		SELECT id
		FROM route_course_publications
		WHERE actor_user_id = $1
		  AND operation_id = $2
	`, actorUserID, operationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load route publication operation: %w", err)
	}
	return loadRoutePublicationByIDTx(ctx, tx, id)
}

func loadRoutePublicationByIDTx(ctx context.Context, tx pgx.Tx, id string) (*model.RouteCoursePublication, error) {
	var publication model.RouteCoursePublication
	if err := tx.QueryRow(ctx, `
		SELECT id, route_id, route_snapshot_id, course_segment_id, course_segment_version_id,
		       publication_state, publish_policy, equivalence_decision,
		       visibility_snapshot, access_scope_id_snapshot,
		       target_publication_id, target_course_segment_id, target_course_segment_version_id,
		       compatibility_evidence, actor_user_id, operation_id, operation_input_hash,
		       observed_route_version, created_at, retired_at, metadata
		FROM route_course_publications
		WHERE id = $1
	`, id).Scan(
		&publication.ID, &publication.RouteID, &publication.RouteSnapshotID,
		&publication.CourseSegmentID, &publication.CourseSegmentVersionID,
		&publication.PublicationState, &publication.PublishPolicy, &publication.EquivalenceDecision,
		&publication.VisibilitySnapshot, &publication.AccessScopeIDSnapshot,
		&publication.TargetPublicationID, &publication.TargetCourseSegmentID, &publication.TargetCourseSegmentVersionID,
		&publication.CompatibilityEvidence, &publication.ActorUserID, &publication.OperationID, &publication.OperationInputHash,
		&publication.ObservedRouteVersion, &publication.CreatedAt, &publication.RetiredAt, &publication.Metadata,
	); err != nil {
		return nil, err
	}
	return &publication, nil
}

func normalizeRoutePublicationPolicy(input model.PublishRouteSnapshotInput, publishPolicy, equivalenceDecision string) (string, string, error) {
	if equivalenceDecision == "" {
		equivalenceDecision = "version_specific"
	}
	switch publishPolicy {
	case "new_course":
		if input.TargetPublicationID != nil || input.TargetCourseSegmentID != nil || input.TargetCourseSegmentVersionID != nil {
			return "", "", fmt.Errorf("%w: new_course forbids target publication/course ids", ErrRoutePublicationValidation)
		}
		if equivalenceDecision == "continue_group" {
			return "", "", fmt.Errorf("%w: new_course cannot continue an existing equivalence group", ErrRoutePublicationValidation)
		}
		if equivalenceDecision != "version_specific" && equivalenceDecision != "new_group" {
			return "", "", fmt.Errorf("%w: unsupported equivalence decision %q", ErrRoutePublicationValidation, equivalenceDecision)
		}
	case "new_version_same_course":
		if input.TargetPublicationID == nil || input.TargetCourseSegmentID == nil {
			return "", "", fmt.Errorf("%w: existing-course publish policies require target publication and course", ErrRoutePublicationValidation)
		}
		equivalenceDecision = "version_specific"
	case "continue_equivalence_group":
		if input.TargetPublicationID == nil || input.TargetCourseSegmentID == nil {
			return "", "", fmt.Errorf("%w: existing-course publish policies require target publication and course", ErrRoutePublicationValidation)
		}
		equivalenceDecision = "continue_group"
	case "new_equivalence_group":
		if input.TargetPublicationID == nil || input.TargetCourseSegmentID == nil {
			return "", "", fmt.Errorf("%w: existing-course publish policies require target publication and course", ErrRoutePublicationValidation)
		}
		equivalenceDecision = "new_group"
	default:
		return "", "", fmt.Errorf("%w: unsupported publish policy %q", ErrRoutePublicationValidation, publishPolicy)
	}
	return publishPolicy, equivalenceDecision, nil
}

func (db *DB) CreateRoutePublicationPrivacyReview(ctx context.Context, routeID, snapshotID, actorUserID string, sourceRouteVersion int64, audienceClass string, ownerConfirmed bool) (string, error) {
	audienceClass = strings.TrimSpace(audienceClass)
	if audienceClass != "public" && audienceClass != "shared" {
		return "", fmt.Errorf("%w: audience_class must be public or shared", ErrRoutePublicationValidation)
	}
	if strings.TrimSpace(routeID) == "" || strings.TrimSpace(snapshotID) == "" || strings.TrimSpace(actorUserID) == "" || sourceRouteVersion == 0 {
		return "", fmt.Errorf("%w: route id, snapshot id, actor, and source version are required", ErrRoutePublicationValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin route publication privacy review: %w", err)
	}
	defer tx.Rollback(ctx)

	snapshot, err := loadRoutePublicationSnapshotTx(ctx, tx, snapshotID)
	if err != nil {
		return "", err
	}
	if snapshot.RouteID == nil || *snapshot.RouteID != routeID {
		return "", fmt.Errorf("%w: snapshot does not belong to route", ErrRoutePublicationValidation)
	}
	if snapshot.UserID == nil || *snapshot.UserID != actorUserID {
		return "", fmt.Errorf("%w: snapshot is not owned by actor", ErrRoutePublicationValidation)
	}
	if snapshot.SourceRouteVersion != sourceRouteVersion {
		return "", ErrVersionMismatch
	}

	states := classifyRoutePublicationPrivacySnapshot(snapshot, ownerConfirmed)
	hashInput, err := json.Marshal(struct {
		SnapshotID     string `json:"snapshot_id"`
		SnapshotHash   string `json:"snapshot_hash"`
		AudienceClass  string `json:"audience_class"`
		ActorUserID    string `json:"actor_user_id"`
		OwnerConfirmed bool   `json:"owner_confirmed"`
		States         any    `json:"states"`
	}{
		SnapshotID:     snapshot.ID,
		SnapshotHash:   snapshot.SnapshotHash,
		AudienceClass:  audienceClass,
		ActorUserID:    actorUserID,
		OwnerConfirmed: ownerConfirmed,
		States:         states,
	})
	if err != nil {
		return "", fmt.Errorf("marshal route publication privacy review hash: %w", err)
	}
	hash := sha256.Sum256(hashInput)
	reviewHash := fmt.Sprintf("sha256:%x", hash[:])
	ownerApprovedExpr := "NULL"
	if states.OwnerApproved {
		ownerApprovedExpr = "NOW()"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO route_publication_privacy_reviews (
			route_snapshot_id, snapshot_hash, audience_class,
			route_name_state, description_state, waypoints_state,
			source_metadata_state, geometry_state, enrichment_state, media_pointer_state,
			overall_state, owner_approved_at, reviewer_user_id, review_hash
		)
		VALUES (
			$1, $2, $3,
			$4, $5, $6,
			$7, $8, $9, $10,
			$11, `+ownerApprovedExpr+`, $12, $13
		)
		ON CONFLICT (route_snapshot_id, snapshot_hash, audience_class) DO UPDATE SET
			route_name_state = EXCLUDED.route_name_state,
			description_state = EXCLUDED.description_state,
			waypoints_state = EXCLUDED.waypoints_state,
			source_metadata_state = EXCLUDED.source_metadata_state,
			geometry_state = EXCLUDED.geometry_state,
			enrichment_state = EXCLUDED.enrichment_state,
			media_pointer_state = EXCLUDED.media_pointer_state,
			overall_state = EXCLUDED.overall_state,
			owner_approved_at = EXCLUDED.owner_approved_at,
			reviewer_user_id = EXCLUDED.reviewer_user_id,
			review_hash = EXCLUDED.review_hash,
			updated_at = NOW()
	`, snapshot.ID, snapshot.SnapshotHash, audienceClass,
		states.RouteName, states.Description, states.Waypoints,
		states.SourceMetadata, states.Geometry, states.Enrichment, states.MediaPointer,
		states.Overall, actorUserID, reviewHash); err != nil {
		return "", fmt.Errorf("insert route publication privacy review: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit route publication privacy review: %w", err)
	}
	return reviewHash, nil
}

type routePublicationPrivacyComponentStates struct {
	RouteName      string
	Description    string
	Waypoints      string
	SourceMetadata string
	Geometry       string
	Enrichment     string
	MediaPointer   string
	Overall        string
	OwnerApproved  bool
}

func classifyRoutePublicationPrivacySnapshot(snapshot *routePublicationSnapshot, ownerConfirmed bool) routePublicationPrivacyComponentStates {
	warningState := "requires_confirmation"
	if ownerConfirmed {
		warningState = "confirmed"
	}
	states := routePublicationPrivacyComponentStates{
		RouteName:      warningState,
		Description:    "safe",
		Waypoints:      "safe",
		SourceMetadata: "unknown",
		Geometry:       "unknown",
		Enrichment:     "safe",
		MediaPointer:   "safe",
	}
	if strings.TrimSpace(snapshot.RouteName) == "" {
		states.RouteName = "unknown"
	}
	if snapshot.RouteDescription != nil && strings.TrimSpace(*snapshot.RouteDescription) != "" {
		states.Description = warningState
	}
	if jsonValuePresent(snapshot.Waypoints) {
		states.Waypoints = warningState
	}
	if strings.TrimSpace(snapshot.SportType) != "" {
		states.SourceMetadata = "safe"
	}
	if strings.TrimSpace(snapshot.GeometryGeoJSON) != "" && strings.TrimSpace(snapshot.GeometryHash) != "" {
		states.Geometry = warningState
	}
	if jsonValuePresent(snapshot.Enrichment) {
		states.Enrichment = warningState
	}
	states.Overall = routePublicationOverallPrivacyState([]string{
		states.RouteName,
		states.Description,
		states.Waypoints,
		states.SourceMetadata,
		states.Geometry,
		states.Enrichment,
		states.MediaPointer,
	})
	states.OwnerApproved = ownerConfirmed && states.Overall == "confirmed"
	return states
}

func jsonValuePresent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "{}" && trimmed != "[]"
}

func routePublicationOverallPrivacyState(states []string) string {
	hasConfirmed := false
	hasWarning := false
	for _, state := range states {
		switch state {
		case "blocked":
			return "blocked"
		case "unknown":
			return "unknown"
		case "confirmed":
			hasConfirmed = true
		case "requires_confirmation":
			hasWarning = true
		}
	}
	if hasWarning {
		return "requires_confirmation"
	}
	if hasConfirmed {
		return "confirmed"
	}
	return "safe"
}

func validateRoutePublicationPrivacyGateTx(ctx context.Context, tx pgx.Tx, snapshotID, snapshotHash, visibility string) error {
	if visibility != "public" && visibility != "shared" {
		return nil
	}
	states := make([]string, 8)
	var ownerApprovedAt *string
	err := tx.QueryRow(ctx, `
		SELECT route_name_state, description_state, waypoints_state, source_metadata_state,
		       geometry_state, enrichment_state, media_pointer_state, overall_state,
		       owner_approved_at::text
		FROM route_publication_privacy_reviews
		WHERE route_snapshot_id = $1
		  AND snapshot_hash = $2
		  AND audience_class = $3
	`, snapshotID, snapshotHash, visibility).Scan(
		&states[0], &states[1], &states[2], &states[3],
		&states[4], &states[5], &states[6], &states[7],
		&ownerApprovedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: publication privacy review is required", ErrRoutePublicationValidation)
	}
	if err != nil {
		return fmt.Errorf("load route publication privacy review: %w", err)
	}
	needsOwnerConfirmation := false
	for _, state := range states {
		switch state {
		case "safe", "confirmed":
		case "requires_confirmation":
			needsOwnerConfirmation = true
		default:
			return fmt.Errorf("%w: %s privacy review is not publishable", ErrRoutePublicationValidation, visibility)
		}
	}
	if needsOwnerConfirmation && ownerApprovedAt == nil {
		return fmt.Errorf("%w: %s privacy review requires owner confirmation", ErrRoutePublicationValidation, visibility)
	}
	return nil
}

func insertPublishedCourseProfileProjectionTx(ctx context.Context, tx pgx.Tx, snapshot *routePublicationSnapshot, profile *model.RouteProfileSnapshot, publicationID, segmentID, versionID, visibility string, accessScopeID *string) error {
	var scales map[string]routeProfileScaleSummary
	if err := json.Unmarshal(profile.DifficultyScales, &scales); err != nil {
		return fmt.Errorf("unmarshal route profile scales for course projection: %w", err)
	}
	primarySurface := routeProfilePrimaryKeyFromRaw(profile.SurfaceDistribution)
	primaryWayType := routeProfilePrimaryKeyFromRaw(profile.WayDistribution)
	_, err := tx.Exec(ctx, `
		INSERT INTO route_course_profile_projection (
			subject_kind, subject_id, subject_version_id, subject_version_key,
			publication_id, route_snapshot_id, profile_snapshot_id,
			visibility, access_scope_id,
			sport_type, sub_type, is_electric, is_indoor, is_virtual, is_commute,
			distance_m, elevation_gain_m, elevation_loss_m,
			sac_max_rank, sac_dominant_rank, sac_weighted_mean_rank,
			mtb_max_rank, mtb_dominant_rank, mtb_weighted_mean_rank,
			via_ferrata_max_rank, via_ferrata_dominant_rank, via_ferrata_weighted_mean_rank,
			forest_pct, protected_pct, primary_surface, primary_way_type, source_hash
		)
		VALUES (
			'published_course', $1, $2, $2,
			$3, $4, $5,
			$6, $7,
			$8, $9, $10, $11, $12, $13,
			$14, $15, $16,
			$17, $18, $19,
			$20, $21, $22,
			$23, $24, $25,
			$26, $27, $28, $29, $30
		)
		ON CONFLICT (subject_kind, subject_id, subject_version_key) DO UPDATE SET
			publication_id = EXCLUDED.publication_id,
			route_snapshot_id = EXCLUDED.route_snapshot_id,
			profile_snapshot_id = EXCLUDED.profile_snapshot_id,
			visibility = EXCLUDED.visibility,
			access_scope_id = EXCLUDED.access_scope_id,
			source_hash = EXCLUDED.source_hash,
			generated_at = NOW()
	`, segmentID, versionID, publicationID, snapshot.ID, profile.ID,
		visibility, accessScopeID, snapshot.SportType, snapshot.SubType,
		snapshot.IsElectric, snapshot.IsIndoor, snapshot.IsVirtual, snapshot.IsCommute,
		snapshot.TotalDistanceM, snapshot.TotalElevationGain, snapshot.TotalElevationLoss,
		routeProfileRankPtr(scales["sac"].MaxLevelRank), routeProfileRankPtr(scales["sac"].DominantLevelRank), scales["sac"].WeightedMeanRank,
		routeProfileRankPtr(scales["mtb"].MaxLevelRank), routeProfileRankPtr(scales["mtb"].DominantLevelRank), scales["mtb"].WeightedMeanRank,
		routeProfileRankPtr(scales["via_ferrata"].MaxLevelRank), routeProfileRankPtr(scales["via_ferrata"].DominantLevelRank), scales["via_ferrata"].WeightedMeanRank,
		profile.ForestPct, profile.ProtectedPct, primarySurface, primaryWayType, profile.SourceHash)
	if err != nil {
		return fmt.Errorf("insert published course profile projection: %w", err)
	}
	return nil
}

func routeProfilePrimaryKeyFromRaw(raw json.RawMessage) *string {
	var distribution map[string]routeProfileDistributionEntry
	if err := json.Unmarshal(raw, &distribution); err != nil {
		return nil
	}
	distances := make(map[string]float64, len(distribution))
	for key, entry := range distribution {
		distances[key] = entry.DistanceM
	}
	return routeProfilePrimaryKey(distances)
}

func routePublicationInputHash(input model.PublishRouteSnapshotInput) (string, error) {
	payload := struct {
		RouteSnapshotID              string  `json:"route_snapshot_id"`
		ActorUserID                  string  `json:"actor_user_id"`
		SourceRouteVersion           int64   `json:"source_route_version"`
		PublishPolicy                string  `json:"publish_policy"`
		EquivalenceDecision          string  `json:"equivalence_decision"`
		Visibility                   string  `json:"visibility"`
		AccessScopeID                *string `json:"access_scope_id,omitempty"`
		CompatibilityPreset          string  `json:"compatibility_preset"`
		TargetPublicationID          *string `json:"target_publication_id,omitempty"`
		TargetCourseSegmentID        *string `json:"target_course_segment_id,omitempty"`
		TargetCourseSegmentVersionID *string `json:"target_course_segment_version_id,omitempty"`
	}{
		RouteSnapshotID:              input.RouteSnapshotID,
		ActorUserID:                  input.ActorUserID,
		SourceRouteVersion:           input.SourceRouteVersion,
		PublishPolicy:                input.PublishPolicy,
		EquivalenceDecision:          input.EquivalenceDecision,
		Visibility:                   input.Visibility,
		AccessScopeID:                input.AccessScopeID,
		CompatibilityPreset:          input.CompatibilityPreset,
		TargetPublicationID:          input.TargetPublicationID,
		TargetCourseSegmentID:        input.TargetCourseSegmentID,
		TargetCourseSegmentVersionID: input.TargetCourseSegmentVersionID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal route publication input hash: %w", err)
	}
	return stableHashBytes(raw), nil
}
