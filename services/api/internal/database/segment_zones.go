package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Privacy zones and segments. A zone change locks the zones of the account and
// then, if they grow, all of its segments, places and regions, in this order. A
// step that shows an existing segment to more people or changes its course locks
// the row of that segment first and reads the zones after that. A step that
// creates one has no row to lock yet and shares the lock of the zones instead,
// before it writes anything (LockZonesForNewObjectsTx). So whichever comes
// second sees the result of the first.

func lockPrivacyZonesTx(ctx context.Context, tx pgx.Tx, userID string, exclusive bool) error {
	if _, err := tx.Exec(ctx, `SELECT skadia_lock_privacy_zones($1, $2)`, userID, exclusive); err != nil {
		return fmt.Errorf("lock privacy zones: %w", err)
	}
	return nil
}

// LockZonesForNewObjectsTx keeps the zones of the owner as they are until new
// segments, places or regions are stored and checked against them. Private ones
// need it too: a zone change that is still running would not see them, and they
// would not see its zone when they are shown right afterwards. It comes before
// the first write: creating a segment can also lock rows that all accounts
// share, and nobody may hold those while waiting for a zone.
func LockZonesForNewObjectsTx(ctx context.Context, tx pgx.Tx, ownerID string) error {
	return lockPrivacyZonesTx(ctx, tx, ownerID, false)
}

// LockZonesForEffortsTx keeps the zones of a rider as they are while a
// transaction replaces efforts. Every insert shares the lock anyway; it has to
// come before the first lock on an effort, or a zone change in between could
// block both.
func LockZonesForEffortsTx(ctx context.Context, tx pgx.Tx, riderID string) error {
	return lockPrivacyZonesTx(ctx, tx, riderID, false)
}

// PrivacyZoneChange describes the effects of a committed zone edit.
type PrivacyZoneChange struct {
	model.ZoneHidden
	ShapesChanged bool
}

// ChangePrivacyZonesTx runs change, which writes zones of the user. It is the
// only way to write them. A new, larger, moved or enabled zone takes
// precedence over earlier decisions: every visible segment, place and region
// that lies in the added area becomes private, and the owner is notified. The
// result names them and reports whether active zone shapes changed.
// Changed shapes queue both the track refresh and the check of all efforts.
// Nobody else sees those efforts until the check finishes if the zones grew.
func ChangePrivacyZonesTx(ctx context.Context, tx pgx.Tx, userID string, change func(pgx.Tx) error) (result PrivacyZoneChange, err error) {
	if err := lockPrivacyZonesTx(ctx, tx, userID, true); err != nil {
		return result, err
	}
	before, err := activePrivacyZoneShapesTx(ctx, tx, userID)
	if err != nil {
		return result, err
	}
	if err := change(tx); err != nil {
		return result, err
	}
	after, err := activePrivacyZoneShapesTx(ctx, tx, userID)
	if err != nil {
		return result, err
	}
	// Zones that stay as they are do not take part: overlaying them with
	// themselves would leave slivers along their borders.
	changed := make([][]byte, 0, len(after))
	for zoneID, shape := range after {
		if !bytes.Equal(before[zoneID], shape) {
			changed = append(changed, shape)
		}
	}
	if len(changed) == 0 && len(before) == len(after) {
		return result, nil
	}
	added, err := addedZoneAreaTx(ctx, tx, changed, slices.Collect(maps.Values(before)))
	if err != nil {
		return result, err
	}
	if err := enqueueEffortZoneChecksTx(ctx, tx, userID, added != nil); err != nil {
		return result, err
	}
	if err := enqueuePrivacyTrackRefreshTx(ctx, tx, userID); err != nil {
		return result, err
	}
	result.ShapesChanged = true
	if added == nil {
		return result, nil
	}
	if result.Segments, err = hideSegmentsInAreaTx(ctx, tx, userID, added, false, ""); err != nil {
		return PrivacyZoneChange{}, err
	}
	if result.Places, result.Regions, err = hideTargetObjectsInAreaTx(ctx, tx, userID, added); err != nil {
		return PrivacyZoneChange{}, err
	}
	return result, nil
}

// hideSegmentsInAreaTx makes the visible segments of the user that touch the
// area private and notifies the user. The caller holds the zones exclusively.
// With unconfirmedOnly, segments the owner showed despite a zone stay. With a
// segmentID, only that segment is looked at, and without an area, it counts as
// touching it.
func hideSegmentsInAreaTx(ctx context.Context, tx pgx.Tx, userID string, area []byte, unconfirmedOnly bool, segmentID string) ([]model.SegmentRef, error) {
	if area == nil && segmentID == "" {
		return nil, errors.New("hide segments: no area and no segment")
	}
	var only *string
	if segmentID != "" {
		only = &segmentID
	}
	// Private segments too: one of them may be about to become public.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM segments WHERE created_by = $1 AND ($2::uuid IS NULL OR id = $2::uuid)
		ORDER BY id FOR NO KEY UPDATE`, userID, only); err != nil {
		return nil, fmt.Errorf("lock segments of the zone owner: %w", err)
	}
	hidden, err := visibleSegmentsInAreaTx(ctx, tx, userID, area, unconfirmedOnly, only)
	if err != nil || len(hidden) == 0 {
		return nil, err
	}
	segmentIDs := make([]string, len(hidden))
	for i, segment := range hidden {
		segmentIDs[i] = segment.ID
	}
	if err := hideSegmentsForZoneTx(ctx, tx, segmentIDs); err != nil {
		return nil, err
	}
	if err := notifyHiddenByZoneTx(ctx, tx, userID, segmentsHiddenNotice, len(hidden)); err != nil {
		return nil, err
	}
	return hidden, nil
}

// zoneHiddenNotice is a notification about objects that became private because
// of a zone. The number of objects follows body.
type zoneHiddenNotice struct{ message, title, body string }

var (
	segmentsHiddenNotice = zoneHiddenNotice{
		message: "notifications.privacy.segmentsHidden",
		title:   "Segments are private now",
		body:    "Segments in a private zone that are no longer shown to others: ",
	}
	targetObjectsHiddenNotice = zoneHiddenNotice{
		message: "notifications.privacy.targetObjectsHidden",
		title:   "Places and areas are private now",
		body:    "Places and areas in a private zone that are no longer shown to others: ",
	}
)

// notifyHiddenByZoneTx tells the user that n more objects are private now.
// Until they read it, one notification of each kind adds them all up: checks in
// the background hide one segment at a time.
func notifyHiddenByZoneTx(ctx context.Context, tx pgx.Tx, userID string, notice zoneHiddenNotice, n int) error {
	tag, err := tx.Exec(ctx, `
		WITH unread AS (
			SELECT id, (data->'params'->>'count')::int + $2 AS count
			FROM notifications
			WHERE user_id = $1 AND NOT read AND data->>'message_key' = $3
			  AND jsonb_typeof(data->'params'->'count') = 'number'
			ORDER BY created_at DESC
			LIMIT 1
			FOR UPDATE
		)
		UPDATE notifications n
		SET data = jsonb_set(jsonb_set(n.data, '{params,count}', to_jsonb(unread.count)), '{message_params,count}', to_jsonb(unread.count)),
		    body = $4 || unread.count,
		    created_at = NOW()
		FROM unread
		WHERE n.id = unread.id`, userID, n, notice.message, notice.body)
	if err != nil {
		return fmt.Errorf("add to the notification about hidden objects: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	return NotifyUserKeyed(ctx, tx, userID, "privacy", notice.title,
		fmt.Sprintf("%s%d", notice.body, n), notice.message, map[string]any{"count": n})
}

// changePrivacyZones is ChangePrivacyZonesTx in a transaction of its own and
// starts both jobs once the new shapes are visible.
func (db *DB) changePrivacyZones(ctx context.Context, userID string, change func(pgx.Tx) error) (model.ZoneHidden, error) {
	var result PrivacyZoneChange
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var err error
		result, err = ChangePrivacyZonesTx(ctx, tx, userID, change)
		return err
	})
	if err != nil {
		return model.ZoneHidden{}, err
	}
	if result.ShapesChanged {
		db.startZoneJob(ctx, userID, JobTypeSegmentEffortZones, db.CountEffortZoneChecks, db.InsertEffortZoneJob)
		db.startZoneJob(ctx, userID, JobTypePrivacyTracks, db.CountPrivacyTrackRefreshes, db.InsertPrivacyTrackJob)
	}
	return result.ZoneHidden, nil
}

// A failed start after commit is harmless. The sweep finds the request.
func (db *DB) startZoneJob(ctx context.Context, userID, jobType string,
	count func(context.Context, string) (int64, error), insert func(context.Context, string) (bool, error)) {
	ctx = context.WithoutCancel(ctx)
	n, err := count(ctx, userID)
	if err == nil && n > 0 {
		var started bool
		if started, err = insert(ctx, userID); started {
			db.wakeLeaseJobRunner(userID)
		}
	}
	if err != nil {
		slog.Warn("zone job will start with the next sweep", "job_type", jobType, "user_id", userID, "error", err)
	}
}

func activePrivacyZoneShapesTx(ctx context.Context, tx pgx.Tx, userID string) (map[string][]byte, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, ST_AsEWKB(skadia_privacy_zone_shape(zone_type, polygon, center, radius_m))
		FROM user_privacy_zones
		WHERE user_id = $1
		  AND is_active
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("load privacy zone shapes: %w", err)
	}
	shapes := map[string][]byte{}
	var zoneID string
	var shape []byte
	if _, err := pgx.ForEachRow(rows, []any{&zoneID, &shape}, func() error {
		shapes[zoneID] = shape
		return nil
	}); err != nil {
		return nil, fmt.Errorf("load privacy zone shapes: %w", err)
	}
	return shapes, nil
}

// addedZoneAreaTx returns the part of the changed zones outside of all zones
// there were before, or nil if there is none.
func addedZoneAreaTx(ctx context.Context, tx pgx.Tx, changed, before [][]byte) ([]byte, error) {
	if len(changed) == 0 {
		return nil, nil
	}
	var added []byte
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN NOT ST_IsEmpty(area) THEN ST_AsEWKB(area) END
		FROM (
			SELECT ST_CollectionExtract(ST_Difference(
				(SELECT ST_Union(ST_GeomFromEWKB(zone)) FROM unnest($1::bytea[]) zone),
				COALESCE((SELECT ST_Union(ST_GeomFromEWKB(zone)) FROM unnest($2::bytea[]) zone), ST_GeomFromText('POLYGON EMPTY', 4326))
			), 3) AS area
		) added`, changed, before).Scan(&added); err != nil {
		return nil, fmt.Errorf("find the added zone area: %w", err)
	}
	return added, nil
}

// visibleSegmentsInAreaTx finds the segments of the user that others can see
// and that touch the area, all of them without an area. With only set, it
// looks at that segment alone.
func visibleSegmentsInAreaTx(ctx context.Context, tx pgx.Tx, userID string, area []byte, unconfirmedOnly bool, only *string) ([]model.SegmentRef, error) {
	rows, err := tx.Query(ctx, `
		WITH area AS MATERIALIZED (SELECT ST_GeomFromEWKB($2) AS geom)
		SELECT s.id::text, s.name
		FROM area
		JOIN segments s ON s.created_by = $1
		WHERE COALESCE(s.visibility, 'public') <> 'private'
		  AND NOT `+ImportedLiftSQL("s")+`
		  AND ($4::uuid IS NULL OR s.id = $4::uuid)
		  AND NOT ($3 AND EXISTS (SELECT 1 FROM segment_zone_confirmations c WHERE c.segment_id = s.id))
		  AND (area.geom IS NULL OR skadia_segment_touches(s.id, area.geom))
		ORDER BY s.name, s.id
	`, userID, area, unconfirmedOnly, only)
	if err != nil {
		return nil, fmt.Errorf("find segments in the zone area: %w", err)
	}
	segments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SegmentRef, error) {
		var segment model.SegmentRef
		err := row.Scan(&segment.ID, &segment.Name)
		return segment, err
	})
	if err != nil {
		return nil, fmt.Errorf("find segments in the zone area: %w", err)
	}
	return segments, nil
}

// authorizeSegmentExposureTx locks a segment for a step that shows it to more
// people or changes its course. Only the owner may do that. An admin gets the
// same answer for every segment of others: if it depended on the zones, moving
// a segment step by step would reveal their border.
func authorizeSegmentExposureTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, isAdmin bool) error {
	var ownerID string
	var mapLift bool
	if err := tx.QueryRow(ctx, `
		SELECT s.created_by::text, `+ImportedLiftSQL("s")+`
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
// the result is ErrPrivacyZoneConfirmationRequired. Earlier
// confirmations do not count: zones may have changed since.
func confirmSegmentZoneOverlapTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, confirmed bool) error {
	var overlap bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(s.visibility, 'public') <> 'private'
		   AND NOT `+ImportedLiftSQL("s")+`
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
		return ErrPrivacyZoneConfirmationRequired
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
// the versions. It asks nothing if others could see a course before and every
// version whose validity or course changed — together with any version that
// becomes visible now or later — shares the same line (forwards or backwards)
// and controls. Untouched already-visible versions do not trigger a prompt on
// their own. A segment without a valid version before showed no course, and no
// zone has checked it.
func confirmSegmentCourseChangeTx(ctx context.Context, tx pgx.Tx, before, after SegmentVersionSnapshot, at time.Time, actorID string, confirmed bool) error {
	visibleBefore := visibleSegmentVersions(before, at)
	if len(visibleBefore) > 0 {
		checked := changedSegmentVersions(before, after)
		if newlyVisible := newlyVisibleSegmentVersions(visibleBefore, visibleSegmentVersions(after, at)); len(newlyVisible) > 0 {
			checked = append(checked, visibleBefore...)
			checked = append(checked, newlyVisible...)
		}
		if sameSegmentCourse(checked) {
			return nil
		}
	}
	return confirmSegmentZoneOverlapTx(ctx, tx, after.SegmentID, actorID, confirmed)
}

func newlyVisibleSegmentVersions(visibleBefore, visibleAfter []SegmentVersionSnapshotRow) []SegmentVersionSnapshotRow {
	beforeIDs := make(map[string]struct{}, len(visibleBefore))
	for _, v := range visibleBefore {
		beforeIDs[v.ID] = struct{}{}
	}
	var added []SegmentVersionSnapshotRow
	for _, v := range visibleAfter {
		if _, existed := beforeIDs[v.ID]; !existed {
			added = append(added, v)
		}
	}
	return added
}

func visibleSegmentVersions(snapshot SegmentVersionSnapshot, at time.Time) []SegmentVersionSnapshotRow {
	var visible []SegmentVersionSnapshotRow
	for _, version := range snapshot.Versions {
		if version.ValidityBasis != "rollback_retired" && (version.ValidUntilAt == nil || version.ValidUntilAt.After(at)) {
			visible = append(visible, version)
		}
	}
	return visible
}

func changedSegmentVersions(before, after SegmentVersionSnapshot) []SegmentVersionSnapshotRow {
	beforeByID := make(map[string]SegmentVersionSnapshotRow, len(before.Versions))
	for _, v := range before.Versions {
		beforeByID[v.ID] = v
	}
	afterByID := make(map[string]SegmentVersionSnapshotRow, len(after.Versions))
	for _, v := range after.Versions {
		afterByID[v.ID] = v
	}
	var changed []SegmentVersionSnapshotRow
	for _, v := range before.Versions {
		other, ok := afterByID[v.ID]
		if !ok || !sameSegmentVersionCourseAndValidity(v, other) {
			changed = append(changed, v)
		}
	}
	for _, v := range after.Versions {
		other, ok := beforeByID[v.ID]
		if !ok || !sameSegmentVersionCourseAndValidity(other, v) {
			changed = append(changed, v)
		}
	}
	return changed
}

func sameSegmentVersionCourseAndValidity(a, b SegmentVersionSnapshotRow) bool {
	return equalTimePtr(a.ValidFromAt, b.ValidFromAt) &&
		equalTimePtr(a.ValidUntilAt, b.ValidUntilAt) &&
		a.ValidityBasis == b.ValidityBasis &&
		a.TrackSHA256 == b.TrackSHA256 &&
		slices.EqualFunc(a.Controls, b.Controls, sameCheckpointArea)
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameSegmentCourse(versions []SegmentVersionSnapshotRow) bool {
	for i := 1; i < len(versions); i++ {
		if !versions[0].sameLine(versions[i].segmentLineSummary) || !slices.EqualFunc(versions[i].Controls, versions[0].Controls, sameCheckpointArea) {
			return false
		}
	}
	return true
}

func (s SegmentVersionSnapshot) currentLine(at time.Time) *SegmentVersionSnapshotRow {
	for i := range s.Versions {
		v := &s.Versions[i]
		if v.MatchingContractKey == CourseGPSV1Key && v.MatchingContractVersion == CourseGPSV1Version && v.ValidityBasis != "rollback_retired" &&
			(v.ValidFromAt == nil || !v.ValidFromAt.After(at)) && (v.ValidUntilAt == nil || v.ValidUntilAt.After(at)) {
			return v
		}
	}
	return nil
}

// A private course can become visible later. Drop a stale confirmation even
// when this transaction does not have to ask about a zone.
func clearChangedCourseConfirmationTx(ctx context.Context, tx pgx.Tx, before, after SegmentVersionSnapshot, at time.Time) error {
	old, next := before.currentLine(at), after.currentLine(at)
	if old == nil && next == nil || old != nil && next != nil && old.sameLine(next.segmentLineSummary) {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM segment_zone_confirmations WHERE segment_id=$1`, after.SegmentID); err != nil {
		return fmt.Errorf("clear segment course confirmation: %w", err)
	}
	return nil
}

func sameCheckpointArea(a, b model.CheckpointControl) bool {
	return a.GeometryShape == b.GeometryShape && string(a.Geometry) == string(b.Geometry) &&
		reflect.DeepEqual(a.HitRadiusM, b.HitRadiusM) && reflect.DeepEqual(a.AreaRadiusM, b.AreaRadiusM)
}
