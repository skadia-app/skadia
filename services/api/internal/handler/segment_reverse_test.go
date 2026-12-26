package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type ReverseResponse struct {
	EffortsUpdated int `json:"efforts_updated"`
}

// TestAdvisoryLockKeyForSegmentReverse derives a stable int64 from the segment UUID,
// namespaced with "segment.reverse." so it cannot collide with advisory-locks
// used elsewhere.
func TestAdvisoryLockKeyForSegmentReverse(t *testing.T) {
	k1 := advisoryLockKeyForSegmentReverse("00000000-0000-0000-0000-000000000001")
	k2 := advisoryLockKeyForSegmentReverse("00000000-0000-0000-0000-000000000001")
	if k1 != k2 {
		t.Fatal("lock-key should be deterministic for same input")
	}
}

func TestErrLapSegmentCannotBeReversed(t *testing.T) {
	err := errLapSegmentCannotBeReversed
	if err == nil {
		t.Fatal("errLapSegmentCannotBeReversed must not be nil")
	}
}

// --- DB-integration tests ---

func TestReverseSegmentFlipsGeometryAndEfforts_DB(t *testing.T) {
	pool := fusionTestPool(t)

	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(0 0, 1 1, 2 2)",
	})
	effort1ID := insertTestEffort(t, pool, segmentID, userID, false)
	effort2ID := insertTestEffort(t, pool, segmentID, userID, true)

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Code = %d, want 200", rec.Code)
	}
	var resp ReverseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.EffortsUpdated != 0 {
		t.Errorf("EffortsUpdated = %d, want 0", resp.EffortsUpdated)
	}

	// Verify track is reversed
	var track string
	err := pool.QueryRow(context.Background(),
		`SELECT ST_AsText(sv.track) FROM segment_versions sv
         WHERE sv.segment_id = $1 ORDER BY sv.version_number DESC LIMIT 1`,
		segmentID).Scan(&track)
	if err != nil {
		t.Fatal(err)
	}
	if track != "LINESTRING(2 2,1 1,0 0)" {
		t.Errorf("track = %q, want LINESTRING(2 2,1 1,0 0)", track)
	}

	// Historical efforts stay attached to the version that matched them. Reversing
	// a segment creates a new current version, but it must not rewrite frozen
	// effort direction metadata from older versions.
	var e1Rev, e2Rev bool
	if err := pool.QueryRow(context.Background(), "SELECT is_reverse FROM segment_efforts WHERE id = $1", effort1ID).Scan(&e1Rev); err != nil {
		t.Fatalf("read e1Rev: %v", err)
	}
	if err := pool.QueryRow(context.Background(), "SELECT is_reverse FROM segment_efforts WHERE id = $1", effort2ID).Scan(&e2Rev); err != nil {
		t.Fatalf("read e2Rev: %v", err)
	}
	if e1Rev {
		t.Error("effort 1 should remain forward")
	}
	if !e2Rev {
		t.Error("effort 2 should remain reverse")
	}
	var e1Direction, e1Identity, e2Direction, e2Identity string
	if err := pool.QueryRow(context.Background(),
		`SELECT leaderboard_direction, match_identity_key FROM segment_efforts WHERE id = $1`, effort1ID).Scan(&e1Direction, &e1Identity); err != nil {
		t.Fatalf("query effort 1 metadata: %v", err)
	}
	if err := pool.QueryRow(context.Background(),
		`SELECT leaderboard_direction, match_identity_key FROM segment_efforts WHERE id = $1`, effort2ID).Scan(&e2Direction, &e2Identity); err != nil {
		t.Fatalf("query effort 2 metadata: %v", err)
	}
	if e1Direction != "forward" || !strings.Contains(e1Identity, ":direction:forward:") {
		t.Fatalf("effort 1 metadata = %s/%s, want frozen forward direction", e1Direction, e1Identity)
	}
	if e2Direction != "reverse" || !strings.Contains(e2Identity, ":direction:reverse:") {
		t.Fatalf("effort 2 metadata = %s/%s, want frozen reverse direction", e2Direction, e2Identity)
	}

	var projectedRows int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM target_course_eligibility_projection cep
		JOIN segment_versions sv ON sv.id = cep.target_version_id
		WHERE cep.target_kind = 'segment'
		  AND cep.target_id = $1
		  AND sv.segment_id = $1
		  AND sv.version_number = (
			SELECT MAX(version_number) FROM segment_versions WHERE segment_id = $1
		  )
	`, segmentID).Scan(&projectedRows); err != nil {
		t.Fatalf("query reversed-version projection rows: %v", err)
	}
	if projectedRows == 0 {
		t.Fatalf("reverse did not rebuild course eligibility projection for the new version")
	}
}

func TestReverseSegmentPreservesSameActivityOppositeDirectionEfforts_DB(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(0 0, 1 1, 2 2)",
	})
	versionID := lookupLatestTestSegmentVersion(t, pool, segmentID)
	activityID := insertTestActivityAt(t, pool, userID, time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC))

	for _, isReverse := range []bool{false, true} {
		insertTestEffortForActivity(t, pool, segmentID, versionID, activityID, userID, isReverse)
	}

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Code = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	var forward, reverse int
	if err := pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE leaderboard_direction = 'forward'),
			COUNT(*) FILTER (WHERE leaderboard_direction = 'reverse')
		FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND segment_version_id = $3`,
		segmentID, activityID, versionID).Scan(&forward, &reverse); err != nil {
		t.Fatalf("count directions: %v", err)
	}
	if forward != 1 || reverse != 1 {
		t.Fatalf("directions after reverse = forward:%d reverse:%d, want 1/1", forward, reverse)
	}
}

func TestReverseSegmentUsesActiveVersionBeforeFutureVersion_DB(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(0 0, 1 1, 2 2)",
	})
	futureAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `
		INSERT INTO segment_versions (
			id, segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT gen_random_uuid(), $1, 2,
		       ST_GeomFromText('LINESTRING(9 9, 10 10)', 4326),
		       ST_StartPoint(ST_GeomFromText('LINESTRING(9 9, 10 10)', 4326)),
		       ST_EndPoint(ST_GeomFromText('LINESTRING(9 9, 10 10)', 4326)),
		       CURRENT_DATE, $2, $3, 'editor_asserted', 'course_gps_v1', 1, NOW()`,
		segmentID, userID, futureAt); err != nil {
		t.Fatalf("insert future version: %v", err)
	}

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Code = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	var versionNumber int
	var validUntil time.Time
	var track string
	var reversed bool
	err := pool.QueryRow(ctx, `
		SELECT version_number, valid_until_at, ST_AsText(track), reversed
		FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number DESC
		LIMIT 1`, segmentID).Scan(&versionNumber, &validUntil, &track, &reversed)
	if err != nil {
		t.Fatal(err)
	}
	if versionNumber != 3 {
		t.Fatalf("new version_number = %d, want 3", versionNumber)
	}
	if !validUntil.Equal(futureAt) {
		t.Fatalf("new valid_until_at = %v, want future boundary %v", validUntil, futureAt)
	}
	if track != "LINESTRING(2 2,1 1,0 0)" {
		t.Fatalf("new track = %q, want reversed currently active v1 track", track)
	}
	if !reversed {
		t.Fatal("new version is not marked as reversed against v1")
	}
}

func TestReverseSegmentForbiddenForNonOwner_DB(t *testing.T) {
	pool := fusionTestPool(t)

	ownerID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	// Bidirectional/Track irrelevant für Permission-Test — Default-Segment reicht.
	segmentID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{})

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), otherID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Code = %d, want 403", rec.Code)
	}
}

func TestReverseSegmentAllowsAdminOnForeignSegment_DB(t *testing.T) {
	pool := fusionTestPool(t)

	ownerID := insertTestUser(t, pool)
	adminID := insertTestUser(t, pool, WithIsAdmin(true))
	// Bidirectional/Track irrelevant für Permission-Test — Default-Segment reicht.
	segmentID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{})

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), adminID, true))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Code = %d, want 200", rec.Code)
	}
}

func TestReverseSegmentConcurrentCallsSerialize_DB(t *testing.T) {
	pool := fusionTestPool(t)

	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(0 0, 1 1)",
	})

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	// 2 concurrent requests
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for range 2 {
		wg.Go(func() {
			req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", nil)
			req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			results <- rec.Code
		})
	}
	wg.Wait()
	close(results)

	for code := range results {
		if code != http.StatusOK {
			t.Errorf("Concurrent reverse code = %d, want 200", code)
		}
	}

	// Net effect of 2 reverses = original track
	var track string
	err := pool.QueryRow(context.Background(),
		`SELECT ST_AsText(sv.track) FROM segment_versions sv
         WHERE sv.segment_id = $1 ORDER BY sv.version_number DESC LIMIT 1`,
		segmentID).Scan(&track)
	if err != nil {
		t.Fatal(err)
	}
	if track != "LINESTRING(0 0,1 1)" {
		t.Errorf("track = %q, want LINESTRING(0 0,1 1)", track)
	}
}

func TestReverseSegmentSwapsClimbTypeAndRecordsRevision_DB(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	userID := insertTestUser(t, pool)

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	reverseOnce := func(segID string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/segments/"+segID+"/reverse", nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST reverse status = %d, want 200; body: %s", rec.Code, rec.Body.String())
		}
	}

	readProfile := func(segID string) (climbType, elevationKind, versionElevKind string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE(s.climb_type, ''), s.elevation_kind, sv.eligibility_elevation_kind
			FROM segments s
			JOIN segment_versions sv ON sv.segment_id = s.id
			WHERE s.id = $1
			ORDER BY sv.version_number DESC
			LIMIT 1
		`, segID).Scan(&climbType, &elevationKind, &versionElevKind); err != nil {
			t.Fatalf("read segment profile: %v", err)
		}
		return climbType, elevationKind, versionElevKind
	}

	cases := []struct {
		name              string
		segmentType       string
		initialClimbType  string
		wantFirstClimb    string
		wantFirstElevKind string
		wantSecondClimb   string
		wantSecondElev    string
	}{
		{
			name:              "uphill swaps to downhill and back",
			segmentType:       "standard",
			initialClimbType:  "bergauf",
			wantFirstClimb:    "bergab",
			wantFirstElevKind: "downhill",
			wantSecondClimb:   "bergauf",
			wantSecondElev:    "uphill",
		},
		{
			name:              "downhill swaps to uphill and back",
			segmentType:       "trail",
			initialClimbType:  "bergab",
			wantFirstClimb:    "bergauf",
			wantFirstElevKind: "uphill",
			wantSecondClimb:   "bergab",
			wantSecondElev:    "downhill",
		},
		{
			name:              "flat/mixed stays unchanged",
			segmentType:       "standard",
			initialClimbType:  "standard",
			wantFirstClimb:    "standard",
			wantFirstElevKind: "flat",
			wantSecondClimb:   "standard",
			wantSecondElev:    "flat",
		},
		{
			name:              "drawn lift stays unchanged",
			segmentType:       "lift",
			initialClimbType:  "bergfahrt",
			wantFirstClimb:    "bergfahrt",
			wantFirstElevKind: "uphill",
			wantSecondClimb:   "bergfahrt",
			wantSecondElev:    "uphill",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segID := insertTestSegment(t, pool, userID, TestSegmentOpts{
				SegmentType: tc.segmentType,
				Track:       "LINESTRING(8.0 49.0, 8.01 49.01)",
			})
			if _, err := pool.Exec(ctx, `UPDATE segments SET climb_type = $2 WHERE id = $1`, segID, tc.initialClimbType); err != nil {
				t.Fatalf("set initial climb_type: %v", err)
			}
			// Sync v1's eligibility_elevation_kind to the initial profile.
			if _, err := pool.Exec(ctx, `
				UPDATE segment_versions sv
				SET eligibility_elevation_kind = s.elevation_kind
				FROM segments s
				WHERE sv.segment_id = s.id AND s.id = $1
			`, segID); err != nil {
				t.Fatalf("sync initial version elevation_kind: %v", err)
			}

			reverseOnce(segID)
			gotClimb, gotElev, gotVerElev := readProfile(segID)
			if gotClimb != tc.wantFirstClimb || gotElev != tc.wantFirstElevKind || gotVerElev != tc.wantFirstElevKind {
				t.Fatalf("after 1st reverse = (%q, %q, ver=%q), want (%q, %q, ver=%q)",
					gotClimb, gotElev, gotVerElev, tc.wantFirstClimb, tc.wantFirstElevKind, tc.wantFirstElevKind)
			}

			// Verify revision log records before and after snapshots accurately.
			var beforeRaw, afterRaw []byte
			if err := pool.QueryRow(ctx, `
				SELECT before_snapshot, after_snapshot
				FROM segment_version_revisions
				WHERE segment_id = $1 AND operation = 'reverse'
				ORDER BY created_at DESC
				LIMIT 1
			`, segID).Scan(&beforeRaw, &afterRaw); err != nil {
				t.Fatalf("load reverse revision: %v", err)
			}
			var beforeSnap, afterSnap struct {
				Segment struct {
					ClimbType     string `json:"climb_type"`
					ElevationKind string `json:"elevation_kind"`
				} `json:"segment"`
				Versions []struct {
					VersionNumber            int    `json:"version_number"`
					EligibilityElevationKind string `json:"eligibility_elevation_kind"`
				} `json:"versions"`
			}
			if err := json.Unmarshal(beforeRaw, &beforeSnap); err != nil {
				t.Fatalf("unmarshal before_snapshot: %v", err)
			}
			if err := json.Unmarshal(afterRaw, &afterSnap); err != nil {
				t.Fatalf("unmarshal after_snapshot: %v", err)
			}
			if beforeSnap.Segment.ClimbType != tc.initialClimbType {
				t.Errorf("before_snapshot climb_type = %q, want %q", beforeSnap.Segment.ClimbType, tc.initialClimbType)
			}
			if afterSnap.Segment.ClimbType != tc.wantFirstClimb || afterSnap.Segment.ElevationKind != tc.wantFirstElevKind {
				t.Errorf("after_snapshot segment = (%q, %q), want (%q, %q)",
					afterSnap.Segment.ClimbType, afterSnap.Segment.ElevationKind, tc.wantFirstClimb, tc.wantFirstElevKind)
			}
			if len(afterSnap.Versions) < 2 {
				t.Fatalf("after_snapshot versions len = %d, want >= 2", len(afterSnap.Versions))
			}
			latestVer := afterSnap.Versions[len(afterSnap.Versions)-1]
			if latestVer.EligibilityElevationKind != tc.wantFirstElevKind {
				t.Errorf("after_snapshot latest version eligibility_elevation_kind = %q, want %q",
					latestVer.EligibilityElevationKind, tc.wantFirstElevKind)
			}

			reverseOnce(segID)
			gotClimb2, gotElev2, gotVerElev2 := readProfile(segID)
			if gotClimb2 != tc.wantSecondClimb || gotElev2 != tc.wantSecondElev || gotVerElev2 != tc.wantSecondElev {
				t.Fatalf("after 2nd reverse = (%q, %q, ver=%q), want (%q, %q, ver=%q)",
					gotClimb2, gotElev2, gotVerElev2, tc.wantSecondClimb, tc.wantSecondElev, tc.wantSecondElev)
			}
		})
	}
}
