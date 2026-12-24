package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

func (f *segmentZoneFixture) visibility(t *testing.T, segmentID string) (visibility string, marked bool) {
	t.Helper()
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT visibility, zone_hidden_at IS NOT NULL FROM segments WHERE id = $1`,
		segmentID).Scan(&visibility, &marked); err != nil {
		t.Fatalf("load visibility: %v", err)
	}
	return visibility, marked
}

func (f *segmentZoneFixture) addZone(t *testing.T, lng, lat float64, radiusM int) (zoneID string, hidden []model.SegmentRef) {
	t.Helper()
	zone, hidden, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", lat, lng, radiusM, model.DefaultPrivacyZoneColor, "circle", nil)
	if err != nil {
		t.Fatalf("CreatePrivacyZone: %v", err)
	}
	return zone.ID, hidden
}

func (f *segmentZoneFixture) updateZone(t *testing.T, zoneID string, update model.PrivacyZoneUpdate) []model.SegmentRef {
	t.Helper()
	zone, hidden, err := f.db.UpdatePrivacyZone(t.Context(), zoneID, f.ownerID, &update)
	if err != nil || zone == nil {
		t.Fatalf("UpdatePrivacyZone: %v, %v", zone, err)
	}
	return hidden
}

func segmentRefIDs(segments []model.SegmentRef) []string {
	ids := make([]string, len(segments))
	for i, segment := range segments {
		ids[i] = segment.ID
	}
	slices.Sort(ids)
	return ids
}

// Every way a zone can grow makes the segments in the added area private.
func TestGrowingPrivacyZoneHidesSegments(t *testing.T) {
	polygon := `{"type":"Polygon","coordinates":[[[6.999,46.999],[7.0005,46.999],[7.0005,47.0005],[6.999,47.0005],[6.999,46.999]]]}`
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, f *segmentZoneFixture) string
		grow   func(t *testing.T, f *segmentZoneFixture, zoneID string) []model.SegmentRef
	}{
		{"create", nil, func(t *testing.T, f *segmentZoneFixture, _ string) []model.SegmentRef {
			_, hidden := f.addZone(t, 7, 47, 50)
			return hidden
		}},
		{"create polygon", nil, func(t *testing.T, f *segmentZoneFixture, _ string) []model.SegmentRef {
			_, hidden, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Polygon", 47, 7, 200, model.DefaultPrivacyZoneColor, "polygon", &polygon)
			if err != nil {
				t.Fatalf("CreatePrivacyZone: %v", err)
			}
			return hidden
		}},
		{"enlarge", func(t *testing.T, f *segmentZoneFixture) string {
			zoneID, _ := f.addZone(t, 6.99, 47, 50)
			return zoneID
		}, func(t *testing.T, f *segmentZoneFixture, zoneID string) []model.SegmentRef {
			return f.updateZone(t, zoneID, model.PrivacyZoneUpdate{RadiusM: new(900)})
		}},
		{"move", func(t *testing.T, f *segmentZoneFixture) string {
			zoneID, _ := f.addZone(t, 6.9, 47, 50)
			return zoneID
		}, func(t *testing.T, f *segmentZoneFixture, zoneID string) []model.SegmentRef {
			return f.updateZone(t, zoneID, model.PrivacyZoneUpdate{Lat: new(47.0), Lng: new(7.0)})
		}},
		{"enable", func(t *testing.T, f *segmentZoneFixture) string {
			f.setZone(t, false)
			zones, err := f.db.ListPrivacyZones(t.Context(), f.ownerID)
			if err != nil || len(zones) != 1 {
				t.Fatalf("zones: %v, %v", zones, err)
			}
			return zones[0].ID
		}, func(t *testing.T, f *segmentZoneFixture, zoneID string) []model.SegmentRef {
			return f.updateZone(t, zoneID, model.PrivacyZoneUpdate{IsActive: new(true)})
		}},
		{"import", nil, func(t *testing.T, f *segmentZoneFixture, _ string) []model.SegmentRef {
			created, err := f.db.ImportPrivacyZones(t.Context(), f.ownerID, []model.PrivacyZone{{Name: "Imported", Lat: 47, Lng: 7, RadiusM: 50}})
			if err != nil || created != 1 {
				t.Fatalf("ImportPrivacyZones = %d, %v", created, err)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSegmentZoneFixture(t)
			zoneID := ""
			if tc.before != nil {
				zoneID = tc.before(t, f)
			}
			public := f.create(t, "public", segmentZoneInside)
			shared := f.create(t, "shared", segmentZoneInside)
			private := f.create(t, "private", segmentZoneInside)
			outside := f.create(t, "public", segmentZoneOutside)
			lift := f.create(t, "public", segmentZoneInside)
			if _, err := f.db.Pool.Exec(t.Context(), `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`, lift, time.Now().UnixNano()); err != nil {
				t.Fatalf("make a lift: %v", err)
			}

			hidden := segmentRefIDs(tc.grow(t, f, zoneID))
			want := []string{public, shared}
			slices.Sort(want)
			if tc.name != "import" && !slices.Equal(hidden, want) {
				t.Errorf("hidden segments = %v, want %v", hidden, want)
			}
			for segmentID, state := range map[string]struct {
				visibility string
				marked     bool
			}{
				public: {"private", true}, shared: {"private", true}, private: {"private", false},
				outside: {"public", false}, lift: {"public", false},
			} {
				if visibility, marked := f.visibility(t, segmentID); visibility != state.visibility || marked != state.marked {
					t.Errorf("segment is %s (marked %t), want %s (marked %t)", visibility, marked, state.visibility, state.marked)
				}
			}
			assertSegmentVersionVisibility(t, f.db, public, "private", 1)
			var key string
			var count int
			if err := f.db.Pool.QueryRow(t.Context(), `
				SELECT data->>'message_key', (data->'message_params'->>'count')::int FROM notifications WHERE user_id = $1
			`, f.ownerID).Scan(&key, &count); err != nil {
				t.Fatalf("load the only notification: %v", err)
			}
			if key != "notifications.privacy.segmentsHidden" || count != 2 {
				t.Errorf("notification = %s with %d, want 2 hidden segments", key, count)
			}
		})
	}
}

// Decisions about earlier zones stay valid when other zones change.
func TestZoneChangeKeepsConfirmedSegments(t *testing.T) {
	f := newSegmentZoneFixture(t)
	zoneA, _ := f.addZone(t, 7, 47, 100)
	crossing := f.create(t, "public", segmentZoneInside)
	public := func(step string) {
		t.Helper()
		if visibility, marked := f.visibility(t, crossing); visibility != "public" || marked {
			t.Fatalf("%s: segment is %s (marked %t)", step, visibility, marked)
		}
	}
	f.addZone(t, 7.2, 47.2, 100)
	public("zone elsewhere")
	f.updateZone(t, zoneA, model.PrivacyZoneUpdate{Name: new("Home"), Color: new("#112233")})
	public("zone renamed")
	f.addZone(t, 6.999, 47, 100)
	public("zone that overlaps the earlier one")
	f.addZone(t, 7.00263, 47, 100)
	public("zone next to the earlier one")
	inner, _ := f.addZone(t, 7, 47, 20)
	public("zone inside of the earlier one")
	f.updateZone(t, zoneA, model.PrivacyZoneUpdate{RadiusM: new(60)})
	public("smaller zone")
	if err := f.db.DeletePrivacyZone(t.Context(), inner, f.ownerID); err != nil {
		t.Fatalf("DeletePrivacyZone: %v", err)
	}
	public("zone deleted")

	// Growing again shows the difference to a confirmation for good.
	if hidden := f.updateZone(t, zoneA, model.PrivacyZoneUpdate{RadiusM: new(100)}); len(hidden) != 1 {
		t.Fatalf("hidden segments = %v, want one", hidden)
	}
	if err := f.db.DeletePrivacyZone(t.Context(), zoneA, f.ownerID); err != nil {
		t.Fatalf("DeletePrivacyZone: %v", err)
	}
	if visibility, marked := f.visibility(t, crossing); visibility != "private" || !marked {
		t.Fatalf("after deleting the zone the segment is %s (marked %t), want private and marked", visibility, marked)
	}
}

// A control that reaches into the zone counts, even if the line stays outside.
func TestGrowingPrivacyZoneHidesByControlArea(t *testing.T) {
	f := newSegmentZoneFixture(t)
	course, err := f.db.CreateCheckpointCourse(t.Context(), f.ownerID, &model.CheckpointCourseCreate{
		Name: "areas", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 7.02, 47.02, 30),
			checkpointPolygon(1, model.CheckpointControlFinish, [][][]float64{{{7, 47}, {7.01, 47}, {7.01, 47.01}, {7, 47.01}, {7, 47}}}),
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	if _, hidden := f.addZone(t, 7, 47, 50); len(hidden) != 1 || hidden[0].ID != course.ID {
		t.Fatalf("hidden segments = %v, want the course", hidden)
	}
	assertSegmentVersionVisibility(t, f.db, course.ID, "private", 1)
}

// The browser gets the corners of a polygon rounded and sends them back with
// every change. What is left between the two shapes is no added area.
func TestRenamingPolygonZoneKeepsConfirmedCourse(t *testing.T) {
	f := newSegmentZoneFixture(t)
	polygon := `{"type":"Polygon","coordinates":[[[6.9990000004,46.9990000004],[7.0010000003,46.9990000004],[7.0010000003,47.0010000003],[6.9990000004,47.0010000003],[6.9990000004,46.9990000004]]]}`
	zone, _, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Polygon", 47, 7, 200, model.DefaultPrivacyZoneColor, "polygon", &polygon)
	if err != nil {
		t.Fatalf("CreatePrivacyZone: %v", err)
	}
	course, err := f.db.CreateCheckpointCourse(t.Context(), f.ownerID, &model.CheckpointCourseCreate{
		Name: "border", SportGroup: "bike", Visibility: "public", PrivacyZoneConfirmed: true,
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 6.9989, 47, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 6.98, 47.02, 30),
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	if f.confirmedVersion(t, course.ID) == nil {
		t.Fatal("the course does not reach into the zone")
	}
	zones, err := f.db.ListPrivacyZones(t.Context(), f.ownerID)
	if err != nil || len(zones) != 1 || zones[0].Polygon == nil || *zones[0].Polygon == polygon {
		t.Fatalf("zones = %+v, %v; want the rounded polygon", zones, err)
	}
	if hidden := f.updateZone(t, zone.ID, model.PrivacyZoneUpdate{Name: new("Home"), ZoneType: new("polygon"), Polygon: zones[0].Polygon}); len(hidden) != 0 {
		t.Fatalf("renaming the zone hid %v", hidden)
	}
	assertSegmentVersionVisibility(t, f.db, course.ID, "public", 1)
}

// A course from a route goes through the same steps as any other segment.
func TestZoneHiddenRouteCourse(t *testing.T) {
	for _, tc := range []struct {
		name string
		show func(t *testing.T, f *segmentZoneFixture, publication *model.RouteCoursePublication, confirmed bool) error
	}{
		{"new version", func(t *testing.T, f *segmentZoneFixture, publication *model.RouteCoursePublication, confirmed bool) error {
			_, err := f.publishRoute(t, publication, "public", confirmed)
			return err
		}},
		{"kept private, published later", func(t *testing.T, f *segmentZoneFixture, publication *model.RouteCoursePublication, confirmed bool) error {
			if _, err := f.db.UpdateSegment(t.Context(), publication.CourseSegmentID, f.ownerID, false, &model.SegmentUpdate{Visibility: new("private")}); err != nil {
				t.Fatalf("keep private: %v", err)
			}
			_, _, _, err := f.db.PublishSegmentAndSeedRecalculationRun(t.Context(), publication.CourseSegmentID, f.ownerID, false, uuid.NewString(), confirmed, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSegmentZoneFixture(t)
			publication, err := f.publishRoute(t, nil, "public", false)
			if err != nil {
				t.Fatalf("publish the route: %v", err)
			}
			if _, hidden := f.addZone(t, 7, 47, 50); len(hidden) != 1 || hidden[0].ID != publication.CourseSegmentID {
				t.Fatalf("hidden segments = %v, want the course", hidden)
			}
			if err := tc.show(t, f, publication, false); !errors.Is(err, ErrSegmentPublishPrivacyConfirmationRequired) {
				t.Fatalf("without confirmation: %v", err)
			}
			if err := tc.show(t, f, publication, true); err != nil {
				t.Fatalf("with confirmation: %v", err)
			}
			if visibility, marked := f.visibility(t, publication.CourseSegmentID); visibility != "public" || marked {
				t.Fatalf("course is %s (marked %t)", visibility, marked)
			}
		})
	}
}

// Collections and the course search follow at once.
func TestZoneHiddenSegmentsLeaveCollections(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	strangerID := insertObjectAccessTestUser(t, db)
	line := f.create(t, "public", segmentZoneInside)
	publication, err := f.publishRoute(t, nil, "public", false)
	if err != nil {
		t.Fatalf("publish the route: %v", err)
	}
	sportType := "test_zone_" + publication.ID[:8]
	if _, err := db.Pool.Exec(t.Context(), `UPDATE route_course_profile_projection SET sport_type = $2 WHERE publication_id = $1`, publication.ID, sportType); err != nil {
		t.Fatalf("tag the course: %v", err)
	}
	collection := createTargetCollectionFixture(t, db, f.ownerID, "zone", "public", nil)
	addTargetCollectionMemberFixture(t, db, f.ownerID, collection.ID, "course", line, "trail")
	addTargetCollectionMemberFixture(t, db, f.ownerID, collection.ID, "route_publication", publication.ID, "variant")

	check := func(step string, members, found int) {
		t.Helper()
		summaries, err := db.ListTargetCollections(t.Context(), model.ListTargetCollectionsParams{UserID: strangerID, Limit: 100})
		if err != nil {
			t.Fatalf("ListTargetCollections: %v", err)
		}
		detail, err := db.GetTargetCollection(t.Context(), strangerID, collection.ID, nil, true)
		if err != nil {
			t.Fatalf("GetTargetCollection: %v", err)
		}
		if count := findTargetCollectionSummary(t, summaries, collection.ID).PublicMemberCount; count != members || len(detail.Members) != members {
			t.Errorf("%s: %d members counted, %d listed, want %d", step, count, len(detail.Members), members)
		}
		courses, err := db.ListPublishedRouteCourses(t.Context(), strangerID, 20, 0, PublishedCourseFilters{VisibilityMode: "public_only", SportType: sportType})
		if err != nil || len(courses) != found {
			t.Errorf("%s: search finds %d courses, %v; want %d", step, len(courses), err, found)
		}
	}
	check("public", 2, 1)
	if _, hidden := f.addZone(t, 7, 47, 50); len(hidden) != 2 {
		t.Fatalf("hidden segments = %v, want both", hidden)
	}
	check("in a zone", 0, 0)
}

func TestZoneHiddenMark(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	adminID := insertObjectAccessTestUser(t, db)
	governorID := insertObjectAccessTestUser(t, db)
	segmentID := f.create(t, "public", segmentZoneInside)
	createTargetObjectGovernanceGrant(t, db, f.ownerID, governorID, "course", segmentID, []string{"edit_metadata"}, "metadata")
	if _, err := db.CreateCheckpointCourse(t.Context(), f.ownerID, &model.CheckpointCourseCreate{
		Name: "checkpoints", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 7, 47, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 7.02, 47.02, 30),
		},
	}); err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	zoneID, _ := f.addZone(t, 7, 47, 50)

	marks := func(userID string, isAdmin bool) (detail bool, list int) {
		t.Helper()
		segment, err := db.GetSegment(t.Context(), segmentID, userID, isAdmin, false)
		if err != nil || segment == nil {
			t.Fatalf("GetSegment: %v, %v", segment, err)
		}
		result, err := db.ListSegments(t.Context(), model.ListSegmentsParams{UserID: userID, IsAdmin: isAdmin, ZoneHidden: true, Limit: 10})
		if err != nil {
			t.Fatalf("ListSegments: %v", err)
		}
		for _, listed := range result.Segments {
			if listed.ZoneHiddenAt == nil {
				t.Fatal("listed segment is not marked")
			}
		}
		return segment.ZoneHiddenAt != nil, len(result.Segments)
	}
	if detail, list := marks(f.ownerID, false); !detail || list != 2 {
		t.Fatalf("owner sees mark %t and %d segments, want the mark, the line and the checkpoints", detail, list)
	}
	if detail, list := marks(governorID, false); detail || list != 0 {
		t.Fatalf("account that may edit the segment sees mark %t and %d segments, want none", detail, list)
	}
	if detail, list := marks(adminID, true); detail || list != 0 {
		t.Fatalf("admin sees mark %t and %d segments, want none", detail, list)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE segments SET visibility = 'public' WHERE id = $1`, segmentID); err == nil {
		t.Fatal("a public segment keeps the mark")
	}

	update := func(actorID string, isAdmin bool, change model.SegmentUpdate) {
		t.Helper()
		if _, err := db.UpdateSegment(t.Context(), segmentID, actorID, isAdmin, &change); err != nil {
			t.Fatalf("UpdateSegment: %v", err)
		}
	}
	update(f.ownerID, false, model.SegmentUpdate{Name: new("renamed")})
	update(adminID, true, model.SegmentUpdate{Visibility: new("private")})
	if _, marked := f.visibility(t, segmentID); !marked {
		t.Fatal("the mark is gone without a decision of the owner")
	}
	update(f.ownerID, false, model.SegmentUpdate{Visibility: new("private")})
	if visibility, marked := f.visibility(t, segmentID); visibility != "private" || marked {
		t.Fatalf("kept private: segment is %s (marked %t)", visibility, marked)
	}

	// Showing it again removes the mark as well.
	f.updateZone(t, zoneID, model.PrivacyZoneUpdate{IsActive: new(false)})
	publishTestSegment(t, db, segmentID, f.ownerID)
	f.updateZone(t, zoneID, model.PrivacyZoneUpdate{IsActive: new(true)})
	if _, marked := f.visibility(t, segmentID); !marked {
		t.Fatal("enabling the zone again does not count as a new zone")
	}
	update(f.ownerID, false, model.SegmentUpdate{Visibility: new("shared"), AccessScopeID: &f.scopeID, PrivacyZoneConfirmed: true})
	if visibility, marked := f.visibility(t, segmentID); visibility != "shared" || marked {
		t.Fatalf("shared again: segment is %s (marked %t)", visibility, marked)
	}
}

// If the segments cannot be hidden, the zone is not saved either.
func TestZoneIsNotSavedWithoutHidingSegments(t *testing.T) {
	f := newSegmentZoneFixture(t)
	segmentID := f.create(t, "public", segmentZoneInside)
	other, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background()) //nolint:errcheck
	if _, err := other.Exec(t.Context(), `SELECT 1 FROM segments WHERE id = $1 FOR UPDATE`, segmentID); err != nil {
		t.Fatalf("lock the segment: %v", err)
	}
	_, err = f.db.changePrivacyZones(t.Context(), f.ownerID, func(tx pgx.Tx) error {
		if _, err := createPrivacyZoneOn(t.Context(), tx, f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout = '100ms'`)
		return err
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
		t.Fatalf("changePrivacyZones = %v, want a lock timeout", err)
	}
	if visibility, marked := f.visibility(t, segmentID); visibility != "public" || marked {
		t.Fatalf("segment is %s (marked %t), want public", visibility, marked)
	}
	zones, err := f.db.ListPrivacyZones(t.Context(), f.ownerID)
	if err != nil || len(zones) != 0 {
		t.Fatalf("zones = %v, %v; want none", zones, err)
	}
}

// openZoneChange creates a zone at the start of segmentZoneInside in a
// transaction that is still open.
func (f *segmentZoneFixture) openZoneChange(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := ChangePrivacyZonesTx(t.Context(), tx, f.ownerID, func(tx pgx.Tx) error {
		_, err := createPrivacyZoneOn(t.Context(), tx, f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
		return err
	}); err != nil {
		t.Fatalf("ChangePrivacyZonesTx: %v", err)
	}
	return tx
}

// Whichever of a zone change and a segment step comes second sees the first.
func TestZoneChangeAndSegmentStepAtTheSameTime(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	private := f.create(t, "private", segmentZoneInside)
	route := f.routeCourse(t, "public")
	steps := map[string]func(ctx context.Context, tx pgx.Tx) (string, error){
		"publish": func(ctx context.Context, tx pgx.Tx) (string, error) {
			_, _, _, err := db.publishSegmentTx(ctx, tx, private, f.ownerID, false, false)
			return private, err
		},
		"create": func(ctx context.Context, tx pgx.Tx) (string, error) {
			segment, err := db.createSegmentTx(ctx, tx, f.ownerID, objectAccessSegmentCreate("concurrent", "public", nil))
			if err != nil {
				return "", err
			}
			return segment.ID, nil
		},
		"create checkpoints": func(ctx context.Context, tx pgx.Tx) (string, error) {
			course, err := createCheckpointCourseTx(ctx, tx, f.ownerID, &model.CheckpointCourseCreate{
				Name: "concurrent checkpoints", SportGroup: "bike",
				Controls: []model.CheckpointControl{
					checkpointPoint(0, model.CheckpointControlStart, 7, 47, 30),
					checkpointPoint(1, model.CheckpointControlFinish, 7.02, 47.02, 30),
				},
			}, "public")
			if err != nil {
				return "", err
			}
			return course.ID, nil
		},
		"publish a route": func(ctx context.Context, tx pgx.Tx) (string, error) {
			publication, err := db.publishRouteSnapshotAsCourseTx(ctx, tx, route)
			if err != nil {
				return "", err
			}
			return publication.CourseSegmentID, nil
		},
	}
	waitsForZone := func(t *testing.T, step func(ctx context.Context) error) {
		t.Helper()
		f.clearZones(t)
		tx := f.openZoneChange(t)
		done := make(chan error, 1)
		go func() { done <- step(t.Context()) }()
		waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrSegmentPublishPrivacyConfirmationRequired) {
			t.Fatalf("step after the zone = %v, want a question", err)
		}
	}
	for name, step := range steps {
		t.Run(name+" waits for the zone", func(t *testing.T) {
			waitsForZone(t, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
					_, err := step(ctx, tx)
					return err
				})
			})
		})
		t.Run("zone waits for "+name, func(t *testing.T) {
			f.clearZones(t)
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
			segmentID, err := step(t.Context(), tx)
			if err != nil {
				t.Fatalf("step before the zone: %v", err)
			}
			done := make(chan []model.SegmentRef, 1)
			go func() {
				_, hidden, err := db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
				if err != nil {
					t.Errorf("CreatePrivacyZone: %v", err)
				}
				done <- hidden
			}()
			waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if hidden := segmentRefIDs(<-done); !slices.Equal(hidden, []string{segmentID}) {
				t.Fatalf("hidden segments = %v, want %s", hidden, segmentID)
			}
		})
	}
	t.Run("new course waits for the zone", func(t *testing.T) {
		segmentID := f.create(t, "public", segmentZoneOutside)
		versionID := latestSegmentVersionID(t, db, segmentID)
		waitsForZone(t, func(ctx context.Context) error {
			_, err := db.UpdateSegmentVersionGeometry(ctx, segmentID, versionID, f.ownerID, false, model.SegmentGeometryUpdate{
				OperationID: uuid.NewString(), TrackGeoJSON: json.RawMessage(segmentZoneInside), EquivalenceDecision: "new_group", Recalculate: true,
			})
			return err
		})
	})
	t.Run("zone waits for new course", func(t *testing.T) {
		f.clearZones(t)
		segmentID := f.create(t, "public", segmentZoneOutside)
		versionID := latestSegmentVersionID(t, db, segmentID)
		// Rows that a new course needs halfway hold it up until the zone waits.
		holder, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background()) //nolint:errcheck
		if _, err := holder.Exec(t.Context(), `SELECT 1 FROM activity_trait_projection FOR UPDATE`); err != nil {
			t.Fatalf("hold up the new course: %v", err)
		}
		changed := make(chan error, 1)
		go func() {
			_, err := db.UpdateSegmentVersionGeometry(t.Context(), segmentID, versionID, f.ownerID, false, model.SegmentGeometryUpdate{
				OperationID: uuid.NewString(), TrackGeoJSON: json.RawMessage(segmentZoneInside), EquivalenceDecision: "new_group", Recalculate: true,
			})
			changed <- err
		}()
		change := waitForBlockedBackend(t, db, holder.Conn().PgConn().PID())
		done := make(chan []model.SegmentRef, 1)
		go func() {
			_, hidden, err := db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
			if err != nil {
				t.Errorf("CreatePrivacyZone: %v", err)
			}
			done <- hidden
		}()
		waitForBlockedBackend(t, db, change)
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-changed; err != nil {
			t.Errorf("new course before the zone: %v", err)
		}
		if hidden := segmentRefIDs(<-done); !slices.Equal(hidden, []string{segmentID}) {
			t.Fatalf("hidden segments = %v, want %s", hidden, segmentID)
		}
	})
	t.Run("second zone waits for the first", func(t *testing.T) {
		f.clearZones(t)
		segmentID := f.create(t, "public", segmentZoneInside)
		tx := f.openZoneChange(t)
		done := make(chan []model.SegmentRef, 1)
		go func() {
			_, hidden, err := db.CreatePrivacyZone(t.Context(), f.ownerID, "Inner", 47, 7, 20, model.DefaultPrivacyZoneColor, "circle", nil)
			if err != nil {
				t.Errorf("CreatePrivacyZone: %v", err)
			}
			done <- hidden
		}()
		waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if hidden := <-done; len(hidden) != 0 {
			t.Fatalf("the second zone hid %v again", hidden)
		}
		if visibility, marked := f.visibility(t, segmentID); visibility != "private" || !marked {
			t.Fatalf("segment is %s (marked %t), want private and marked", visibility, marked)
		}
	})
}

// A zone change holds up its owner only.
func TestZoneChangeDoesNotHoldUpOtherAccounts(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	otherID := insertObjectAccessTestUser(t, db)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, otherID)
	})
	segmentID := f.create(t, "public", segmentZoneInside)
	collection := createTargetCollectionFixture(t, db, otherID, "of another account", "public", nil)
	addTargetCollectionMemberFixture(t, db, otherID, collection.ID, "course", segmentID, "trail")
	route := f.routeCourse(t, "public")

	for name, create := range map[string]func(ctx context.Context) error{
		"line": func(ctx context.Context) error {
			_, err := db.CreateSegment(ctx, f.ownerID, objectAccessSegmentCreate("waiting", "public", nil))
			return err
		},
		"route": func(ctx context.Context) error {
			_, err := db.PublishRouteSnapshotAsCourse(ctx, route)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.clearZones(t)
			tx := f.openZoneChange(t)
			created := make(chan error, 1)
			go func() { created <- create(t.Context()) }()
			waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := db.CreateSegment(ctx, otherID, objectAccessSegmentCreate("elsewhere", "public", nil)); err != nil {
				t.Errorf("another account cannot create a segment: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-created; !errors.Is(err, ErrSegmentPublishPrivacyConfirmationRequired) {
				t.Errorf("segment of the zone owner = %v, want a question", err)
			}
		})
	}

	t.Run("collection with a hidden segment", func(t *testing.T) {
		f.clearZones(t)
		publishTestSegment(t, db, segmentID, f.ownerID)
		own, err := db.CreateSegment(t.Context(), otherID, objectAccessSegmentCreate("own", "public", nil))
		if err != nil {
			t.Fatalf("CreateSegment: %v", err)
		}
		tx := f.openZoneChange(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := db.AddTargetCollectionMember(ctx, otherID, collection.ID, model.TargetCollectionMemberCreate{
			MemberKind: "course", MemberID: &own.ID, OriginKey: "manual", Role: "trail",
		}); err != nil {
			t.Errorf("another account cannot change its collection: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		summaries, err := db.ListTargetCollections(t.Context(), model.ListTargetCollectionsParams{UserID: otherID, Limit: 100})
		if err != nil {
			t.Fatalf("ListTargetCollections: %v", err)
		}
		if count := findTargetCollectionSummary(t, summaries, collection.ID).PublicMemberCount; count != 1 {
			t.Fatalf("public members = %d, want the segment that is still public", count)
		}
	})
}

func (f *segmentZoneFixture) clearZones(t *testing.T) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), `DELETE FROM user_privacy_zones WHERE user_id = $1`, f.ownerID); err != nil {
		t.Fatalf("clear zones: %v", err)
	}
}

// Segments that were visible before zones hid them are checked once. Those the
// owner showed despite a zone stay.
func TestExistingSegmentsAreCheckedOnce(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db, ctx := f.db, t.Context()
	inside, outside := f.create(t, "public", segmentZoneInside), f.create(t, "public", segmentZoneOutside)
	confirmed, shared := f.create(t, "public", segmentZoneInside), f.create(t, "shared", segmentZoneInside)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(7, 47), 4326), 50, true)`, f.ownerID)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return confirmSegmentZoneOverlapTx(ctx, tx, confirmed, f.ownerID, true)
	}); err != nil {
		t.Fatal(err)
	}
	queue := func() {
		t.Helper()
		exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold, check_segments)
			SELECT $1, unnest($2::uuid[]), false, true`, f.ownerID, []string{inside, outside, confirmed, shared})
	}
	run := func() {
		t.Helper()
		checks, err := db.ClaimEffortZoneChecks(ctx, f.ownerID, 10, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, check := range checks {
			if err := db.RunEffortZoneCheck(ctx, check); err != nil {
				t.Fatal(err)
			}
		}
	}
	visibilities := func() (out []string) {
		for _, id := range []string{inside, outside, confirmed, shared} {
			visibility, _ := f.visibility(t, id)
			out = append(out, visibility)
		}
		return out
	}
	// The segments are checked one by one; the owner gets one notification.
	notified := func() []int {
		t.Helper()
		var counts []int
		var consistent bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT COALESCE(array_agg((data->'params'->>'count')::int ORDER BY created_at), '{}'),
			       COALESCE(bool_and(data->'params' = data->'message_params'
			           AND body = 'Segments in a private zone that are no longer shown to others: ' || (data->'params'->>'count')), true)
			FROM notifications WHERE user_id = $1`, f.ownerID).Scan(&counts, &consistent); err != nil {
			t.Fatal(err)
		}
		if !consistent {
			t.Errorf("notifications %v do not say the same count everywhere", counts)
		}
		return counts
	}

	queue()
	run()
	want := []string{"private", "public", "public", "private"}
	if got := visibilities(); !slices.Equal(got, want) {
		t.Fatalf("visibilities %v, want %v", got, want)
	}
	if _, marked := f.visibility(t, inside); !marked {
		t.Error("the owner is not told why the segment is private")
	}
	if got := notified(); !slices.Equal(got, []int{2}) {
		t.Errorf("notifications with %v segments, want one with 2", got)
	}

	// Only once: what the owner shows from now on is their decision. Later
	// checks of the efforts leave the segments alone.
	exec(`DELETE FROM segment_zone_confirmations WHERE segment_id = $1`, confirmed)
	exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold) VALUES ($1, $2, false)`, f.ownerID, confirmed)
	run()
	if got := visibilities(); !slices.Equal(got, want) {
		t.Errorf("second run: visibilities %v, want %v", got, want)
	}

	// A check that keeps failing must not hold back the others. As nobody knows
	// whether its segment lies in a zone, it becomes private. The owner has
	// read about the others already and gets a new notification.
	exec(`UPDATE notifications SET read = true WHERE user_id = $1`, f.ownerID)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return confirmSegmentZoneOverlapTx(ctx, tx, confirmed, f.ownerID, true)
	}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold, check_segments)
		SELECT $1, unnest($2::uuid[]), false, true`, f.ownerID, []string{outside, confirmed})
	check, err := db.GetEffortZoneCheck(ctx, f.ownerID, outside)
	if err != nil || check == nil || !check.CheckSegments {
		t.Fatalf("check %+v, error %v", check, err)
	}
	for range effortZoneCheckMaxAttempts {
		if err := db.FailEffortZoneCheck(ctx, *check, errors.New("broken")); err != nil {
			t.Fatal(err)
		}
	}
	run()
	want = []string{"private", "private", "public", "private"}
	if got := visibilities(); !slices.Equal(got, want) {
		t.Errorf("after giving up: visibilities %v, want %v", got, want)
	}
	if got := notified(); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("after giving up: notifications with %v segments, want 2 and 1", got)
	}

	// Without any zone left, there is nothing to keep the segment from.
	exec(`UPDATE segments SET visibility = 'public', zone_hidden_at = NULL WHERE id = $1`, outside)
	exec(`DELETE FROM user_privacy_zones WHERE user_id = $1`, f.ownerID)
	exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold, check_segments) VALUES ($1, $2, false, true)`, f.ownerID, outside)
	if check, err = db.GetEffortZoneCheck(ctx, f.ownerID, outside); err != nil || check == nil {
		t.Fatalf("check %+v, error %v", check, err)
	}
	for range effortZoneCheckMaxAttempts {
		if err := db.FailEffortZoneCheck(ctx, *check, errors.New("broken")); err != nil {
			t.Fatal(err)
		}
	}
	var left int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM segment_effort_zone_checks WHERE user_id = $1`, f.ownerID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if visibility, _ := f.visibility(t, outside); visibility != "public" || left != 0 {
		t.Errorf("without a zone: segment %s, %d checks left; want public and none", visibility, left)
	}
}
