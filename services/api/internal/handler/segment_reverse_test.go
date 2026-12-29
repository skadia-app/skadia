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

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type ReverseResponse struct {
	EffortsUpdated int `json:"efforts_updated"`
}

func TestReverseSegmentRejectsLap_DB(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	id := insertTestSegment(t, pool, user, TestSegmentOpts{SegmentType: "lap", Track: "LINESTRING(0 0,1 1,0 0)", Bidirectional: new(false)})
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/segments/{id}/reverse", h.ReverseSegment)
	rec := performSegmentRequest(t, r, http.MethodPost, "/segments/"+id+"/reverse", reverseBody(t, h, id, user), user)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "lap segments") {
		t.Fatalf("lap: %d %s", rec.Code, rec.Body)
	}
}

func TestReverseSegmentFlipsGeometryAndEfforts_DB(t *testing.T) {
	pool := fusionTestPool(t)

	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(0 0, 1 1, 2 2)",
	})
	if _, err := pool.Exec(t.Context(), `
		WITH changed AS (
			UPDATE segments SET sport_group = 'bike' WHERE id = $1 RETURNING id
		)
		UPDATE segment_versions SET eligibility_sport_group = 'bike' FROM changed WHERE segment_id = changed.id`, segmentID); err != nil {
		t.Fatal(err)
	}
	effort1ID := insertTestEffort(t, pool, segmentID, userID, false)
	effort2ID := insertTestEffort(t, pool, segmentID, userID, true)

	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments/{id}/reverse", h.ReverseSegment)

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", strings.NewReader(reverseBody(t, h, segmentID, userID)))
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

	ctx := t.Context()
	at := time.Now().UTC()
	activity := insertTestActivityAt(t, pool, userID, at)
	var version string
	if err := pool.QueryRow(ctx, `SELECT id FROM segment_versions WHERE segment_id=$1 ORDER BY version_number DESC LIMIT 1`, segmentID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tracks(activity_id,track_full,point_count) VALUES($1,ST_GeomFromText($2,4326),3)`, activity, track); err != nil {
		t.Fatal(err)
	}
	scope := database.SegmentMatchScope{UserID: userID, ActivityID: activity, SegmentIDs: []string{segmentID}}
	for kind, want := range map[string]int{"cycling": 1, "running": 0} {
		if _, err := pool.Exec(ctx, "UPDATE activities SET sport_type=$1 WHERE id=$2", kind, activity); err != nil {
			t.Fatal(err)
		}
		basis, err := database.LoadSegmentMatchBasis(ctx, pool, scope)
		if err != nil || basis == nil || len(basis.Courses) != want || want == 1 && basis.Courses[0].VersionID != version {
			t.Fatalf("%s on reversed version %s: %+v, %v", kind, version, basis, err)
		}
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

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", strings.NewReader(reverseBody(t, h, segmentID, userID)))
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

func TestReverseSegmentRefusesFutureVersion_DB(t *testing.T) {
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

	req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", strings.NewReader(reverseBody(t, h, segmentID, userID)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "segment_versions_read_only") {
		t.Fatalf("future: %d %s", rec.Code, rec.Body)
	}
	var versions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM segment_versions WHERE segment_id=$1`, segmentID).Scan(&versions); err != nil || versions != 2 {
		t.Fatalf("versions=%d, %v", versions, err)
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

func TestReverseSegmentRefusesAdminOnForeignSegment_DB(t *testing.T) {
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

	if rec.Code != http.StatusForbidden {
		t.Errorf("Code = %d, want 403", rec.Code)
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

	body := reverseBody(t, h, segmentID, userID)
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for range 2 {
		wg.Go(func() {
			req := httptest.NewRequest("POST", "/api/v1/segments/"+segmentID+"/reverse", strings.NewReader(body))
			req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			results <- rec.Code
		})
	}
	wg.Wait()
	close(results)

	counts := map[int]int{}
	for code := range results {
		counts[code]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Errorf("results=%v, want one success and one conflict", counts)
	}

	var track string
	err := pool.QueryRow(context.Background(),
		`SELECT ST_AsText(sv.track) FROM segment_versions sv
         WHERE sv.segment_id = $1 ORDER BY sv.version_number DESC LIMIT 1`,
		segmentID).Scan(&track)
	if err != nil {
		t.Fatal(err)
	}
	if track != "LINESTRING(1 1,0 0)" {
		t.Errorf("track = %q, want LINESTRING(1 1,0 0)", track)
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
		req := httptest.NewRequest("POST", "/api/v1/segments/"+segID+"/reverse", strings.NewReader(reverseBody(t, h, segID, userID)))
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
