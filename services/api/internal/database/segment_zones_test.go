package database

import (
	"context"
	"encoding/json"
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

func (f *segmentZoneFixture) changeCourse(t *testing.T, segmentID, actorID string, isAdmin bool, track string, confirmed bool) (*model.SegmentVersionRevision, error) {
	t.Helper()
	return f.db.UpdateSegmentVersionGeometry(t.Context(), segmentID, latestSegmentVersionID(t, f.db, segmentID), actorID, isAdmin, model.SegmentGeometryUpdate{
		OperationID: uuid.NewString(), TrackGeoJSON: json.RawMessage(track), EquivalenceDecision: "new_group",
		Recalculate: true, PrivacyZoneConfirmed: confirmed,
	})
}

// movedCourse is a visible segment that led through the zone until its course
// was changed.
func (f *segmentZoneFixture) movedCourse(t *testing.T) (segmentID, firstVersionID, revisionID string) {
	t.Helper()
	segmentID = f.create(t, "public", segmentZoneInside)
	firstVersionID = latestSegmentVersionID(t, f.db, segmentID)
	revision, err := f.changeCourse(t, segmentID, f.ownerID, false, segmentZoneOutside, false)
	if err != nil {
		t.Fatalf("move the course out of the zone: %v", err)
	}
	return segmentID, firstVersionID, revision.ID
}

// expiredCourse is a public segment in the zone whose only version has ended.
// A zone does not hide it: nobody sees a course.
func (f *segmentZoneFixture) expiredCourse(t *testing.T) (segmentID, versionID, revisionID string) {
	t.Helper()
	segmentID = f.create(t, "public", segmentZoneInside)
	dropSegmentZoneConfirmation(t, f.db, segmentID)
	versionID = latestSegmentVersionID(t, f.db, segmentID)
	from, until := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
	revision, err := f.db.UpdateSegmentVersionValidity(t.Context(), segmentID, versionID, f.ownerID, false, model.SegmentVersionValidityUpdate{
		OperationID: uuid.NewString(), ValidFromAt: &from, ValidUntilAt: &until, Recalculate: true,
	})
	if err != nil {
		t.Fatalf("end the only version: %v", err)
	}
	return segmentID, versionID, revision.ID
}

func (f *segmentZoneFixture) setValidity(t *testing.T, segmentID, versionID, actorID string, isAdmin bool, from, until *time.Time, confirmed bool) error {
	t.Helper()
	_, err := f.db.UpdateSegmentVersionValidity(t.Context(), segmentID, versionID, actorID, isAdmin, model.SegmentVersionValidityUpdate{
		OperationID: uuid.NewString(), ValidFromAt: from, ValidUntilAt: until, Recalculate: true, PrivacyZoneConfirmed: confirmed,
	})
	return err
}

func (f *segmentZoneFixture) publishRoute(t *testing.T, target *model.RouteCoursePublication, visibility string, confirmed bool) (*model.RouteCoursePublication, error) {
	t.Helper()
	input := f.routeCourse(t, visibility)
	input.PrivacyZoneConfirmed = confirmed
	if target != nil {
		input.PublishPolicy = "new_version_same_course"
		input.TargetPublicationID = &target.ID
		input.TargetCourseSegmentID = &target.CourseSegmentID
		input.TargetCourseSegmentVersionID = &target.CourseSegmentVersionID
	}
	return f.db.PublishRouteSnapshotAsCourse(t.Context(), input)
}

// routeCourse is a reviewed route, ready to be published as a new course.
func (f *segmentZoneFixture) routeCourse(t *testing.T, visibility string) model.PublishRouteSnapshotInput {
	t.Helper()
	_, snapshot := createRoutePublicationTestSnapshot(t, f.db, f.ownerID, "zone route")
	if err := insertRoutePublicationReviewStates(t, f.db, snapshot.ID, snapshot.SnapshotHash, "public", "safe", true); err != nil {
		t.Fatalf("review route: %v", err)
	}
	return model.PublishRouteSnapshotInput{
		RouteSnapshotID: snapshot.ID, ActorUserID: f.ownerID, SourceRouteVersion: snapshot.SourceRouteVersion,
		PublishPolicy: "new_course", EquivalenceDecision: "version_specific", Visibility: visibility,
		CompatibilityPreset: "standard", OperationID: uuid.NewString(),
	}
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

// Every step that shows a segment to more people or changes a visible course
// asks for a confirmation in a zone, and only there.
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
		{"new course", func(t *testing.T) func(bool) (string, error) {
			segmentID := f.create(t, "public", segmentZoneOutside)
			return existing(segmentID, func(confirmed bool) error {
				_, err := f.changeCourse(t, segmentID, ownerID, false, segmentZoneInside, confirmed)
				return err
			})
		}},
		{"one point moved", func(t *testing.T) func(bool) (string, error) {
			segmentID := f.create(t, "public", `{"type":"LineString","coordinates":[[7,47],[7.001,47.0011]]}`)
			dropSegmentZoneConfirmation(t, db, segmentID)
			return existing(segmentID, func(confirmed bool) error {
				_, err := f.changeCourse(t, segmentID, ownerID, false, segmentZoneInside, confirmed)
				return err
			})
		}},
		{"earlier course applies again", func(t *testing.T) func(bool) (string, error) {
			segmentID, firstVersionID, _ := f.movedCourse(t)
			dropSegmentZoneConfirmation(t, db, segmentID)
			later := time.Now().Add(48 * time.Hour)
			if err := f.setValidity(t, segmentID, latestSegmentVersionID(t, db, segmentID), ownerID, false, &later, nil, false); err != nil {
				t.Fatalf("start the new course later: %v", err)
			}
			return existing(segmentID, func(confirmed bool) error {
				return f.setValidity(t, segmentID, firstVersionID, ownerID, false, nil, &later, confirmed)
			})
		}},
		{"expired course applies again", func(t *testing.T) func(bool) (string, error) {
			segmentID, versionID, _ := f.expiredCourse(t)
			return existing(segmentID, func(confirmed bool) error {
				from := time.Now().Add(-72 * time.Hour)
				return f.setValidity(t, segmentID, versionID, ownerID, false, &from, nil, confirmed)
			})
		}},
		{"undo of the expiry", func(t *testing.T) func(bool) (string, error) {
			segmentID, _, revisionID := f.expiredCourse(t)
			return existing(segmentID, func(confirmed bool) error {
				_, err := db.RollbackSegmentVersionRevision(t.Context(), segmentID, revisionID, ownerID, false, "undo", confirmed)
				return err
			})
		}},
		{"undo", func(t *testing.T) func(bool) (string, error) {
			segmentID, _, revisionID := f.movedCourse(t)
			dropSegmentZoneConfirmation(t, db, segmentID)
			return existing(segmentID, func(confirmed bool) error {
				_, err := db.RollbackSegmentVersionRevision(t.Context(), segmentID, revisionID, ownerID, false, "undo", confirmed)
				return err
			})
		}},
		{"course from a route", func(t *testing.T) func(bool) (string, error) {
			return func(confirmed bool) (string, error) {
				publication, err := f.publishRoute(t, nil, "public", confirmed)
				if err != nil {
					return "", err
				}
				return publication.CourseSegmentID, nil
			}
		}},
		{"new version from a route", func(t *testing.T) func(bool) (string, error) {
			first, err := f.publishRoute(t, nil, "private", false)
			if err != nil {
				t.Fatalf("publish the first version: %v", err)
			}
			return existing(first.CourseSegmentID, func(confirmed bool) error {
				_, err := f.publishRoute(t, first, "public", confirmed)
				return err
			})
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

// Changes that show nothing new are not asked about, and an earlier
// confirmation stays.
func TestSegmentChangesWithoutNewCourseDoNotAsk(t *testing.T) {
	f := newSegmentZoneFixture(t)
	f.setZone(t, true)
	segmentID := f.create(t, "public", segmentZoneInside)
	confirmed := f.confirmedVersion(t, segmentID)
	if confirmed == nil {
		t.Fatal("confirmation is not stored")
	}
	from := time.Now().Add(-48 * time.Hour)
	steps := map[string]func() error{
		"date": func() error {
			return f.setValidity(t, segmentID, *confirmed, f.ownerID, false, &from, nil, false)
		},
		"surface": func() error {
			_, err := f.db.UpdateSegment(t.Context(), segmentID, f.ownerID, false, &model.SegmentUpdate{NewVersion: true, Bidirectional: new(true)})
			return err
		},
		"description": func() error {
			_, err := f.db.UpdateSegment(t.Context(), segmentID, f.ownerID, false, &model.SegmentUpdate{Description: new("flat")})
			return err
		},
		"withdraw": func() error {
			_, err := f.db.UpdateSegment(t.Context(), segmentID, f.ownerID, false, &model.SegmentUpdate{Visibility: new("private")})
			return err
		},
		"course of a private segment": func() error {
			_, err := f.changeCourse(t, segmentID, f.ownerID, false, `{"type":"LineString","coordinates":[[7,47],[7.002,47.002]]}`, false)
			return err
		},
	}
	for _, name := range []string{"date", "surface", "description", "withdraw", "course of a private segment"} {
		if err := steps[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := f.confirmedVersion(t, segmentID); got == nil || *got != *confirmed {
			t.Fatalf("%s: confirmed version = %v, want %s", name, got, *confirmed)
		}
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
			versionID := latestSegmentVersionID(t, db, public)
			from := time.Now().Add(-48 * time.Hour)
			revision, err := db.UpdateSegmentVersionValidity(t.Context(), public, versionID, f.ownerID, false, model.SegmentVersionValidityUpdate{
				OperationID: uuid.NewString(), ValidFromAt: &from, Recalculate: true,
			})
			if err != nil {
				t.Fatalf("UpdateSegmentVersionValidity: %v", err)
			}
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
				"course": func() error {
					_, err := f.changeCourse(t, public, adminID, true, `{"type":"LineString","coordinates":[[7,47],[7.002,47.002]]}`, true)
					return err
				},
				"validity": func() error { return f.setValidity(t, public, versionID, adminID, true, nil, nil, true) },
				"undo": func() error {
					_, err := db.RollbackSegmentVersionRevision(t.Context(), public, revision.ID, adminID, true, "undo", true)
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
