package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Privacy zones and segments. A zone change locks the zones of the account and
// then, if they grow, all of its segments. A step that shows an existing
// segment to more people or changes its course locks the row of that segment
// first and reads the zones after that. A step that creates a visible segment
// has no row to lock yet and shares the lock of the zones instead, before it
// writes anything (lockZonesForNewSegmentTx). So whichever comes second sees
// the result of the first.

func lockPrivacyZonesTx(ctx context.Context, tx pgx.Tx, userID string, exclusive bool) error {
	lock := "pg_advisory_xact_lock_shared"
	if exclusive {
		lock = "pg_advisory_xact_lock"
	}
	if _, err := tx.Exec(ctx, `SELECT `+lock+`($1)`, dbutil.AdvisoryLockKey("privacy_zones:"+userID)); err != nil {
		return fmt.Errorf("lock privacy zones: %w", err)
	}
	return nil
}

// lockZonesForNewSegmentTx keeps the zones of the owner as they are until a
// new segment is stored and checked by confirmSegmentZoneOverlapTx. It comes
// before the first write: creating a segment also locks rows that all accounts
// share, and nobody may hold those while waiting for a zone.
func lockZonesForNewSegmentTx(ctx context.Context, tx pgx.Tx, ownerID, visibility string) error {
	if visibility == "private" {
		return nil
	}
	return lockPrivacyZonesTx(ctx, tx, ownerID, false)
}

// authorizeSegmentExposureTx locks a segment for a step that shows it to more
// people or changes its course. Only the owner may do that. An admin gets the
// same answer for every segment of others: if it depended on the zones, moving
// a segment step by step would reveal their border.
func authorizeSegmentExposureTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, isAdmin bool) error {
	var ownerID string
	var mapLift bool
	if err := tx.QueryRow(ctx, `
		SELECT s.created_by::text, `+importedLiftSQL("s")+`
		FROM segments s
		WHERE s.id = $1
		FOR UPDATE
	`, segmentID).Scan(&ownerID, &mapLift); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSegmentNotFound
		}
		return fmt.Errorf("lock segment: %w", err)
	}
	if ownerID != actorID && (!isAdmin || !mapLift) {
		return ErrSegmentNotAuthorized
	}
	return nil
}

// confirmSegmentZoneOverlapTx guards every step that shows a segment to more
// people or changes the course of a visible one. It runs as the last step of
// the transaction, when the new state is stored. If the segment lies in an
// active privacy zone of its owner, this request has to confirm it; otherwise
// the result is ErrSegmentPublishPrivacyConfirmationRequired. Earlier
// confirmations do not count: zones may have changed since.
func confirmSegmentZoneOverlapTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, confirmed bool) error {
	var overlap bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(s.visibility, 'public') <> 'private'
		   AND NOT `+importedLiftSQL("s")+`
		   AND skadia_segment_touches(s.id, skadia_privacy_zones_geom(s.created_by))
		FROM segments s
		WHERE s.id = $1
	`, segmentID).Scan(&overlap); err != nil {
		return fmt.Errorf("check segment against privacy zones: %w", err)
	}
	if !overlap {
		return nil
	}
	if !confirmed {
		return ErrSegmentPublishPrivacyConfirmationRequired
	}
	// Stored for the version people see now, or the latest one if the segment
	// only applies later. The table is visible to the API only.
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_zone_confirmations (segment_id, segment_version_id, confirmed_by)
		SELECT s.id,
		       COALESCE(sv.id, (SELECT id FROM segment_versions WHERE segment_id = s.id ORDER BY version_number DESC LIMIT 1)),
		       $2
		FROM segments s
		`+activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "clock_timestamp()", "id")+`
		WHERE s.id = $1
		ON CONFLICT (segment_id) DO UPDATE SET
			segment_version_id = EXCLUDED.segment_version_id,
			confirmed_by = EXCLUDED.confirmed_by,
			confirmed_at = NOW()
	`, segmentID, actorID); err != nil {
		return fmt.Errorf("store segment privacy zone confirmation: %w", err)
	}
	return nil
}

// confirmSegmentCourseChangeTx is confirmSegmentZoneOverlapTx for a change of
// the versions. It asks nothing if others could see a course before and all
// versions that applied then or apply now or later share it: then nothing new
// becomes visible. A segment without a valid version showed no course, and no
// zone has checked it.
func confirmSegmentCourseChangeTx(ctx context.Context, tx pgx.Tx, before, after SegmentVersionSnapshot, actorID string, confirmed bool) error {
	if visible := visibleSegmentVersions(before); len(visible) > 0 {
		unchanged, err := sameSegmentCourse(append(visible, visibleSegmentVersions(after)...))
		if err != nil || unchanged {
			return err
		}
	}
	return confirmSegmentZoneOverlapTx(ctx, tx, after.SegmentID, actorID, confirmed)
}

func visibleSegmentVersions(snapshot SegmentVersionSnapshot) []SegmentVersionSnapshotRow {
	now := time.Now()
	var visible []SegmentVersionSnapshotRow
	for _, version := range snapshot.Versions {
		if version.ValidityBasis != "rollback_retired" && (version.ValidUntilAt == nil || version.ValidUntilAt.After(now)) {
			visible = append(visible, version)
		}
	}
	return visible
}

// sameSegmentCourse reports whether all versions have the same line, forwards
// or backwards, and the same controls.
func sameSegmentCourse(versions []SegmentVersionSnapshotRow) (bool, error) {
	var first [][]float64
	for i, version := range versions {
		var line struct {
			Coordinates [][]float64 `json:"coordinates"`
		}
		if err := json.Unmarshal([]byte(version.TrackGeoJSON), &line); err != nil {
			return false, fmt.Errorf("decode segment version track: %w", err)
		}
		if i == 0 {
			first = line.Coordinates
			continue
		}
		reversed := slices.Clone(line.Coordinates)
		slices.Reverse(reversed)
		if !reflect.DeepEqual(line.Coordinates, first) && !reflect.DeepEqual(reversed, first) {
			return false, nil
		}
		if !slices.EqualFunc(version.Controls, versions[0].Controls, sameCheckpointArea) {
			return false, nil
		}
	}
	return true, nil
}

func sameCheckpointArea(a, b model.CheckpointControl) bool {
	return a.GeometryShape == b.GeometryShape && string(a.Geometry) == string(b.Geometry) &&
		reflect.DeepEqual(a.HitRadiusM, b.HitRadiusM) && reflect.DeepEqual(a.AreaRadiusM, b.AreaRadiusM)
}
