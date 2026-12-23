package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	segmentZoneInside  = `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`
	segmentZoneOutside = `{"type":"LineString","coordinates":[[7.1,47.1],[7.101,47.101]]}`
)

type segmentZoneFixture struct {
	db      *DB
	ownerID string
	scopeID string
}

func newSegmentZoneFixture(t *testing.T) *segmentZoneFixture {
	t.Helper()
	db, ownerID := routeSubTypeTestDB(t)
	scope := createTargetObjectAccessScope(t, db, ownerID, insertObjectAccessTestUser(t, db))
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_privacy_zones WHERE user_id = $1`, ownerID)
	})
	return &segmentZoneFixture{db: db, ownerID: ownerID, scopeID: scope.ID}
}

// setZone replaces the zones of the owner by one around the start of
// segmentZoneInside.
func (f *segmentZoneFixture) setZone(t *testing.T, active bool) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), `
		WITH gone AS (DELETE FROM user_privacy_zones WHERE user_id = $1)
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(7, 47), 4326), 50, $2)
	`, f.ownerID, active); err != nil {
		t.Fatalf("set zone: %v", err)
	}
}

func (f *segmentZoneFixture) create(t *testing.T, visibility, track string) string {
	t.Helper()
	create := objectAccessSegmentCreate("zone "+uuid.NewString()[:8], visibility, nil)
	if visibility == "shared" {
		create.AccessScopeID = &f.scopeID
	}
	create.GeoJSONTrack = track
	create.PrivacyZoneConfirmed = true
	segment, err := f.db.CreateSegment(t.Context(), f.ownerID, create)
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	return segment.ID
}

// state covers everything a refused request must leave alone.
func (f *segmentZoneFixture) state(t *testing.T) string {
	t.Helper()
	var state string
	if err := f.db.Pool.QueryRow(t.Context(), `
		WITH own AS (SELECT * FROM segments WHERE created_by = $1)
		SELECT concat_ws('/',
			(SELECT md5(string_agg(own::text, ',' ORDER BY id)) FROM own),
			(SELECT md5(string_agg(sv::text, ',' ORDER BY id)) FROM segment_versions sv WHERE segment_id IN (SELECT id FROM own)),
			(SELECT count(*) FROM segment_version_revisions WHERE segment_id IN (SELECT id FROM own)),
			(SELECT count(*) FROM segment_recalculation_runs WHERE segment_id IN (SELECT id FROM own)),
			(SELECT count(*) FROM segment_zone_confirmations WHERE segment_id IN (SELECT id FROM own)),
			(SELECT count(*) FROM route_course_publications WHERE course_segment_id IN (SELECT id FROM own)))
	`, f.ownerID).Scan(&state); err != nil {
		t.Fatalf("load state: %v", err)
	}
	return state
}

func (f *segmentZoneFixture) confirmedVersion(t *testing.T, segmentID string) *string {
	t.Helper()
	var versionID *string
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT (SELECT segment_version_id::text FROM segment_zone_confirmations WHERE segment_id = $1 AND confirmed_by = $2)
	`, segmentID, f.ownerID).Scan(&versionID); err != nil {
		t.Fatalf("load confirmation: %v", err)
	}
	return versionID
}

// Every step that shows a segment to more people asks for a confirmation in a
// zone, and only there.
func TestSegmentExposureAsksInPrivacyZone(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db, ownerID := f.db, f.ownerID
	existing := func(segmentID string, step func(confirmed bool) error) func(bool) (string, error) {
		return func(confirmed bool) (string, error) { return segmentID, step(confirmed) }
	}
	publish := func(segmentID string) func(bool) (string, error) {
		return existing(segmentID, func(confirmed bool) error {
			ok, _, _, err := db.PublishSegmentAndSeedRecalculationRun(t.Context(), segmentID, ownerID, false, uuid.NewString(), confirmed, nil)
			if err == nil && !ok {
				err = errors.New("not published")
			}
			return err
		})
	}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T) func(confirmed bool) (string, error)
	}{
		{"create public line", func(t *testing.T) func(bool) (string, error) {
			return func(confirmed bool) (string, error) {
				create := objectAccessSegmentCreate("line", "public", nil)
				create.PrivacyZoneConfirmed = confirmed
				segment, err := db.CreateSegment(t.Context(), ownerID, create)
				if err != nil {
					return "", err
				}
				return segment.ID, nil
			}
		}},
		{"create shared checkpoints", func(t *testing.T) func(bool) (string, error) {
			return func(confirmed bool) (string, error) {
				course, err := db.CreateCheckpointCourse(t.Context(), ownerID, &model.CheckpointCourseCreate{
					Name: "checkpoints", SportGroup: "bike", Visibility: "shared", AccessScopeID: &f.scopeID, PrivacyZoneConfirmed: confirmed,
					Controls: []model.CheckpointControl{
						// Only the circle reaches into the zone, not its centre.
						checkpointCircle(0, model.CheckpointControlStart, 7.001, 47, 50),
						checkpointPoint(1, model.CheckpointControlFinish, 7.02, 47.02, 30),
					},
				})
				if err != nil {
					return "", err
				}
				return course.ID, nil
			}
		}},
		{"share", func(t *testing.T) func(bool) (string, error) {
			segmentID := f.create(t, "private", segmentZoneInside)
			return existing(segmentID, func(confirmed bool) error {
				_, err := db.UpdateSegment(t.Context(), segmentID, ownerID, false, &model.SegmentUpdate{
					Visibility: new("shared"), AccessScopeID: &f.scopeID, PrivacyZoneConfirmed: confirmed,
				})
				return err
			})
		}},
		{"publish a private segment", func(t *testing.T) func(bool) (string, error) {
			return publish(f.create(t, "private", segmentZoneInside))
		}},
		{"publish a shared segment", func(t *testing.T) func(bool) (string, error) {
			segmentID := f.create(t, "shared", segmentZoneInside)
			dropSegmentZoneConfirmation(t, db, segmentID)
			return publish(segmentID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.setZone(t, true)
			step := tc.prepare(t)
			before := f.state(t)
			if _, err := step(false); !errors.Is(err, ErrSegmentPublishPrivacyConfirmationRequired) {
				t.Fatalf("without confirmation: %v, want ErrSegmentPublishPrivacyConfirmationRequired", err)
			}
			if after := f.state(t); after != before {
				t.Fatalf("a refused step changed the segments: %s, before %s", after, before)
			}
			segmentID, err := step(true)
			if err != nil {
				t.Fatalf("with confirmation: %v", err)
			}
			if f.confirmedVersion(t, segmentID) == nil {
				t.Fatal("confirmation is not stored")
			}

			step = tc.prepare(t)
			f.setZone(t, false)
			if segmentID, err = step(false); err != nil {
				t.Fatalf("without an active zone: %v", err)
			}
			if got := f.confirmedVersion(t, segmentID); got != nil {
				t.Fatalf("confirmation stored without a zone: %s", *got)
			}
		})
	}
}

func dropSegmentZoneConfirmation(t *testing.T, db *DB, segmentID string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `DELETE FROM segment_zone_confirmations WHERE segment_id = $1`, segmentID); err != nil {
		t.Fatalf("drop confirmation: %v", err)
	}
}

// An admin gets the same answer in and outside of a zone.
func TestAdminMayNotExposeSegmentsOfOthers(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	f.setZone(t, true)
	adminID := insertObjectAccessTestUser(t, db)
	for name, track := range map[string]string{"in the zone": segmentZoneInside, "outside": segmentZoneOutside} {
		t.Run(name, func(t *testing.T) {
			private := f.create(t, "private", track)
			public := f.create(t, "public", track)
			steps := map[string]func() error{
				"publish": func() error {
					_, _, _, err := db.PublishSegmentAndSeedRecalculationRun(t.Context(), private, adminID, true, uuid.NewString(), true, nil)
					return err
				},
				"share": func() error {
					_, err := db.UpdateSegment(t.Context(), private, adminID, true, &model.SegmentUpdate{
						Visibility: new("shared"), AccessScopeID: &f.scopeID, PrivacyZoneConfirmed: true,
					})
					return err
				},
			}
			before := f.state(t)
			for step, run := range steps {
				if err := run(); !errors.Is(err, ErrSegmentNotAuthorized) {
					t.Errorf("%s: %v, want ErrSegmentNotAuthorized", step, err)
				}
			}
			if after := f.state(t); after != before {
				t.Fatalf("a refused step changed the segments: %s, before %s", after, before)
			}
			if segment, err := db.UpdateSegment(t.Context(), public, adminID, true, &model.SegmentUpdate{Description: new("checked")}); err != nil || segment == nil {
				t.Fatalf("edit the description: %v, %v", segment, err)
			}
			if segment, err := db.UpdateSegment(t.Context(), public, adminID, true, &model.SegmentUpdate{Visibility: new("private")}); err != nil || segment == nil {
				t.Fatalf("withdraw: %v, %v", segment, err)
			}
		})
	}
}

// Lifts from map data are public knowledge; admins manage them.
func TestMapLiftsIgnorePrivacyZones(t *testing.T) {
	f := newSegmentZoneFixture(t)
	f.setZone(t, true)
	adminID := insertObjectAccessTestUser(t, f.db)
	segmentID := f.create(t, "private", segmentZoneInside)
	if _, err := f.db.Pool.Exec(t.Context(), `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`,
		segmentID, time.Now().UnixNano()); err != nil {
		t.Fatalf("make a lift: %v", err)
	}
	ok, _, _, err := f.db.PublishSegmentAndSeedRecalculationRun(t.Context(), segmentID, adminID, true, uuid.NewString(), false, nil)
	if err != nil || !ok {
		t.Fatalf("publish a map lift = %t, %v", ok, err)
	}
	if got := f.confirmedVersion(t, segmentID); got != nil {
		t.Fatalf("confirmation stored for a map lift: %s", *got)
	}
}
