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
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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
// write: queue recalculation over the affected interval, capture the
// after-snapshot and record the revision.
func (db *DB) finishSegmentTimelineChangeTx(ctx context.Context, tx pgx.Tx, input segmentTimelineChangeInput) (*string, error) {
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
		// The version goes for everybody, with the efforts of all accounts.
		if err := dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
			return supersedeRemovedVersionEffortsTx(part, tx, input.SegmentID, input.RemovedVersionID, recalcRunID)
		}); err != nil {
			return nil, err
		}
	}
	if err := UpdateSegmentCountsTx(ctx, tx, input.SegmentID); err != nil {
		return nil, err
	}
	if input.RemovedVersionID != "" {
		// A run can be empty. Retire stale observations even then.
		if err := dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
			if err := lockSegmentEffortObservationsTx(part, tx, input.SegmentID); err != nil {
				return err
			}
			return retireStaleSegmentEffortObservations(part, tx, input.SegmentID)
		}); err != nil {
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

func stableUUID(parts ...string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join(parts, "\x00")))
}

func stableOperationHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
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
