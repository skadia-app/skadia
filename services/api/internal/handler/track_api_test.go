package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type decodedTrackResponse struct {
	PointCount  int          `json:"point_count"`
	Coordinates [][2]float64 `json:"coordinates"`
}

func decodeTrackJSON(t *testing.T, body []byte) decodedTrackResponse {
	t.Helper()
	var resp decodedTrackResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal track response: %v (body=%s)", err, string(body))
	}
	return resp
}

func TestGetActivityTrack_OwnerIsolationNullPointCountAndEmptyFallback(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	// Keep fixture writes on a separate pool and let the real handler bind
	// each account and switch roles on one reused login connection.
	cfg := pool.Config()
	cfg.MaxConns = 1
	requestPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requestPool.Close)
	h := &Handler{DB: &database.DB{Pool: requestPool}}

	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}/track", h.GetActivityTrack)

	ownerID := insertDedupTestUser(t, ctx, pool)
	otherUserID := insertDedupTestUser(t, ctx, pool)
	base := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

	actWithTrack := insertDedupTestActivity(t, ctx, pool, ownerID, base, 500, 5.0, 145)
	actNoTrack := insertDedupTestActivity(t, ctx, pool, ownerID, base.Add(time.Hour), 0, 0, 130)

	pts := []model.TrackPoint{
		{Lat: 47.0000, Lng: 11.0000},
		{Lat: 47.0002, Lng: 11.0001},
		{Lat: 47.0004, Lng: 11.0002},
		{Lat: 47.0006, Lng: 11.0003},
		{Lat: 47.0008, Lng: 11.0004},
	}
	if err := db.InsertTrack(ctx, actWithTrack, pts); err != nil {
		t.Fatalf("InsertTrack: %v", err)
	}

	// Verify GetActivity exposes track_point_count == 5 for actWithTrack and 0 for actNoTrack.
	gotAct, err := db.GetActivity(ctx, actWithTrack)
	if err != nil || gotAct == nil {
		t.Fatalf("GetActivity(actWithTrack): %v", err)
	}
	if gotAct.TrackPointCount != 5 {
		t.Fatalf("TrackPointCount = %d, want 5", gotAct.TrackPointCount)
	}
	gotEmptyAct, err := db.GetActivity(ctx, actNoTrack)
	if err != nil || gotEmptyAct == nil {
		t.Fatalf("GetActivity(actNoTrack): %v", err)
	}
	if gotEmptyAct.TrackPointCount != 0 {
		t.Fatalf("empty TrackPointCount = %d, want 0", gotEmptyAct.TrackPointCount)
	}

	// 1. Owner fetches track -> 200 OK with 5 [lng, lat] coordinates.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+actWithTrack+"/track", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, ownerID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner GET /track status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	resp := decodeTrackJSON(t, rec.Body.Bytes())
	if resp.PointCount != 5 || len(resp.Coordinates) != 5 {
		t.Fatalf("track response = point_count:%d coords:%d, want 5 and 5", resp.PointCount, len(resp.Coordinates))
	}
	if math.Abs(resp.Coordinates[0][0]-11.0000) > 1e-6 || math.Abs(resp.Coordinates[0][1]-47.0000) > 1e-6 {
		t.Fatalf("first coord = %v, want [11.0000, 47.0000]", resp.Coordinates[0])
	}

	// 2. Regression for nullable point_count (legacy DB row with point_count IS NULL) -> still 200 OK with count 5!
	if _, err := pool.Exec(ctx, `UPDATE activity_tracks SET point_count = NULL WHERE activity_id = $1`, actWithTrack); err != nil {
		t.Fatalf("null point_count: %v", err)
	}
	recNull := httptest.NewRecorder()
	r.ServeHTTP(recNull, req)
	if recNull.Code != http.StatusOK {
		t.Fatalf("GET /track with NULL point_count status = %d, want 200 (body=%s)", recNull.Code, recNull.Body.String())
	}
	nullResp := decodeTrackJSON(t, recNull.Body.Bytes())
	if nullResp.PointCount != 5 || len(nullResp.Coordinates) != 5 {
		t.Fatalf("NULL point_count track = %+v, want 5 points", nullResp)
	}

	// 3. Different user -> 404 Not Found (user_id boundary enforced).
	reqOther := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+actWithTrack+"/track", nil)
	reqOther = reqOther.WithContext(context.WithValue(reqOther.Context(), middleware.UserIDKey, otherUserID))
	recOther := httptest.NewRecorder()
	r.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusNotFound {
		t.Fatalf("other user GET /track status = %d, want 404", recOther.Code)
	}

	// 4. Activity without track row -> 200 OK with empty coordinates slice.
	reqEmpty := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+actNoTrack+"/track", nil)
	reqEmpty = reqEmpty.WithContext(context.WithValue(reqEmpty.Context(), middleware.UserIDKey, ownerID))
	recEmpty := httptest.NewRecorder()
	r.ServeHTTP(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty GET /track status = %d, want 200", recEmpty.Code)
	}
	emptyResp := decodeTrackJSON(t, recEmpty.Body.Bytes())
	if emptyResp.PointCount != 0 || emptyResp.Coordinates == nil || len(emptyResp.Coordinates) != 0 {
		t.Fatalf("empty track response = %+v, want {0, []}", emptyResp)
	}

	// An existing track row with NULL geometry is also an empty owner track.
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tracks (activity_id) VALUES ($1)`, actNoTrack); err != nil {
		t.Fatal(err)
	}
	recEmpty = httptest.NewRecorder()
	r.ServeHTTP(recEmpty, reqEmpty)
	nullTrack := decodeTrackJSON(t, recEmpty.Body.Bytes())
	if recEmpty.Code != http.StatusOK || nullTrack.PointCount != 0 || nullTrack.Coordinates == nil || len(nullTrack.Coordinates) != 0 {
		t.Fatalf("NULL geometry: status=%d track=%+v", recEmpty.Code, nullTrack)
	}

	// Reuse the same handler connection for B's track, then A's track again.
	otherActivity := insertDedupTestActivity(t, ctx, pool, otherUserID, base, 0, 0, 0)
	if err := db.InsertTrack(ctx, otherActivity, []model.TrackPoint{{Lng: 12, Lat: 46}, {Lng: 12.001, Lat: 46.001}}); err != nil {
		t.Fatal(err)
	}
	reqB := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+otherActivity+"/track", nil)
	reqB = reqB.WithContext(context.WithValue(reqB.Context(), middleware.UserIDKey, otherUserID))
	recB := httptest.NewRecorder()
	r.ServeHTTP(recB, reqB)
	gotB := decodeTrackJSON(t, recB.Body.Bytes())
	if recB.Code != http.StatusOK || gotB.PointCount != 2 || len(gotB.Coordinates) != 2 || gotB.Coordinates[0] != [2]float64{12, 46} {
		t.Fatalf("B's own track: status=%d track=%+v", recB.Code, gotB)
	}
	reqA := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+strings.ReplaceAll(actWithTrack, "-", "")+"/track", nil)
	reqA = reqA.WithContext(context.WithValue(reqA.Context(), middleware.UserIDKey, strings.ToUpper(ownerID)))
	recA := httptest.NewRecorder()
	r.ServeHTTP(recA, reqA)
	gotA := decodeTrackJSON(t, recA.Body.Bytes())
	if recA.Code != http.StatusOK || gotA.PointCount != 5 || len(gotA.Coordinates) != 5 || gotA.Coordinates[0] != resp.Coordinates[0] {
		t.Fatalf("A after B: status=%d track=%+v", recA.Code, gotA)
	}
}

func TestGetActivityTrack_RequestErrors(t *testing.T) {
	pool := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	userID := insertDedupTestUser(t, t.Context(), pool)
	for _, tc := range []struct {
		name       string
		activityID string
		userID     string
		canceled   bool
		status     int
	}{
		{"missing ID", "", userID, false, http.StatusBadRequest},
		{"invalid ID", "not-a-uuid", userID, false, http.StatusNotFound},
		{"invalid wrapped ID", "x" + uuid.NewString() + "y", userID, false, http.StatusNotFound},
		{"unknown ID", uuid.NewString(), userID, false, http.StatusNotFound},
		{"unauthenticated", uuid.NewString(), "", false, http.StatusUnauthorized},
		{"database failure", uuid.NewString(), userID, true, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+tc.activityID+"/track", nil)
			route := chi.NewRouteContext()
			route.URLParams.Add("id", tc.activityID)
			ctx := context.WithValue(req.Context(), chi.RouteCtxKey, route)
			ctx = context.WithValue(ctx, middleware.UserIDKey, tc.userID)
			if tc.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			rec := httptest.NewRecorder()
			h.GetActivityTrack(rec, req.WithContext(ctx))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}

func TestGetActivityTrack_DeniedRequestRoleFailsClosed(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertDedupTestUser(t, t.Context(), pool)
	activityID := insertDedupTestActivity(t, t.Context(), pool, userID, time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC), 0, 0, 0)
	h := &Handler{DB: &database.DB{Pool: testdb.OpenReadonly(t)}}
	router := chi.NewRouter()
	router.Get("/api/v1/activities/{id}/track", h.GetActivityTrack)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+activityID+"/track", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("denied role status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}

func TestEditorGPSEdit_RebuildsTrackPrivacyZoneNoOpAndRemoveAll(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertDedupTestUser(t, ctx, pool)
	base := time.Date(2026, 6, 2, 11, 0, 0, 0, time.UTC)

	var activityID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, has_gps, started_at, ended_at, elapsed_time_s)
		VALUES ($1, 'cycling', true, $2, $3, 3)
		RETURNING id`, userID, base, base.Add(2*time.Second)).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	// Stage 3 1 Hz stream points with a GPS outlier at t+1s.
	lat0, lng0 := 47.0000, 11.0000
	latSpike, lngSpike := 47.5000, 11.5000
	lat2, lng2 := 47.0020, 11.0020
	streams := []model.StreamPoint{
		{Time: base, Lat: &lat0, Lng: &lng0},
		{Time: base.Add(time.Second), Lat: &latSpike, Lng: &lngSpike},
		{Time: base.Add(2 * time.Second), Lat: &lat2, Lng: &lng2},
	}
	if err := db.InsertStreams(ctx, activityID, streams); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	// Stage a 5-point high-rate track (including the spike) AND an active privacy zone covering t0.
	if err := db.InsertTrackWithRate(ctx, activityID, []model.TrackPoint{
		{Lat: lat0, Lng: lng0},
		{Lat: 47.0005, Lng: 11.0005},
		{Lat: latSpike, Lng: lngSpike},
		{Lat: 47.0015, Lng: 11.0015},
		{Lat: lat2, Lng: lng2},
	}, true); err != nil {
		t.Fatalf("InsertTrackWithRate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Synthetic Start Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), 100, true)
	`, userID, lng0, lat0); err != nil {
		t.Fatalf("insert privacy zone: %v", err)
	}
	// Pre-compute stale track_public containing the unedited spike.
	if err := db.ComputeTrackPublic(ctx, activityID, userID); err != nil {
		t.Fatalf("ComputeTrackPublic initial: %v", err)
	}

	// 1. No-op GPS sidecar (non-matching timestamp) must NOT destroy the 5-point high-rate track!
	noopSidecar := &editor.EditSidecar{
		Version:    1,
		ActivityID: activityID,
		Edits: []editor.Edit{
			{
				Type:       editor.EditTypeGPSOutlierSmooth,
				Timestamps: []string{base.Add(99 * time.Second).Format(time.RFC3339)},
				Method:     "interpolate",
			},
		},
	}
	if err := h.applySidecarEdits(ctx, activityID, userID, noopSidecar); err != nil {
		t.Fatalf("applySidecarEdits noop: %v", err)
	}
	trackAfterNoop, err := db.GetActivityTrack(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivityTrack after noop: %v", err)
	}
	if trackAfterNoop.PointCount != 5 {
		t.Fatalf("no-op GPS edit destroyed 5 Hz track: point_count = %d, want 5", trackAfterNoop.PointCount)
	}

	// 2. Real GPS outlier interpolation edit on t+1s -> rebuilds track_full (3 pts),
	// recomputes track_public (masking start privacy zone without the 47.5 spike!), and rebuilds heatmap.
	sidecar := &editor.EditSidecar{
		Version:    1,
		ActivityID: activityID,
		Edits: []editor.Edit{
			{
				Type:       editor.EditTypeGPSOutlierSmooth,
				Timestamps: []string{base.Add(time.Second).Format(time.RFC3339)},
				Method:     "interpolate",
			},
		},
	}
	if err := h.applySidecarEdits(ctx, activityID, userID, sidecar); err != nil {
		t.Fatalf("applySidecarEdits: %v", err)
	}

	track, err := db.GetActivityTrack(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivityTrack: %v", err)
	}
	var coords [][2]float64
	if err := json.Unmarshal(track.Coordinates, &coords); err != nil {
		t.Fatalf("unmarshal coords: %v", err)
	}
	if track.PointCount != 3 || len(coords) != 3 {
		t.Fatalf("after GPS edit: track point_count=%d len=%d, want 3 and 3", track.PointCount, len(coords))
	}
	if math.Abs(coords[1][1]-47.001) > 0.001 || math.Abs(coords[1][0]-11.001) > 0.001 {
		t.Fatalf("edited track midpoint = %v, want ~[11.001, 47.001] (spike still present)", coords[1])
	}

	// Verify track_public was recomputed (non-NULL and does NOT contain the 47.5 spike or start point inside privacy zone).
	var maxPublicLat float64
	var startInsidePublic, highRate bool
	if err := pool.QueryRow(ctx, `
		SELECT is_high_rate, ST_YMax(track_public),
		       ST_DWithin(track_public::geography, ST_SetSRID(ST_MakePoint($2, $3), 4326)::geography, 50)
		FROM activity_tracks
		WHERE activity_id = $1 AND track_public IS NOT NULL
	`, activityID, lng0, lat0).Scan(&highRate, &maxPublicLat, &startInsidePublic); err != nil {
		t.Fatalf("query track_public after GPS edit: %v", err)
	}
	if highRate {
		t.Fatal("track still marked high-rate after editing both bursts")
	}
	if maxPublicLat > 47.01 {
		t.Fatalf("stale spike leaked into track_public: ST_YMax=%.4f", maxPublicLat)
	}
	if startInsidePublic {
		t.Fatalf("privacy zone leaked into track_public after Editor GPS edit")
	}

	// 3. Removing >=2 of 3 GPS points leaves <2 points -> removes activity_tracks row & clears activities.has_gps.
	removeSidecar := &editor.EditSidecar{
		Version:    1,
		ActivityID: activityID,
		Edits: []editor.Edit{
			{
				Type: editor.EditTypeGPSOutlierSmooth,
				Timestamps: []string{
					base.Format(time.RFC3339),
					base.Add(time.Second).Format(time.RFC3339),
				},
				Method: "remove",
			},
		},
	}
	if err := h.applySidecarEdits(ctx, activityID, userID, removeSidecar); err != nil {
		t.Fatalf("applySidecarEdits remove: %v", err)
	}
	var trackRows int
	var hasGPS bool
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_tracks WHERE activity_id = $1`, activityID).Scan(&trackRows)
	_ = pool.QueryRow(ctx, `SELECT has_gps FROM activities WHERE id = $1`, activityID).Scan(&hasGPS)
	if trackRows != 0 || hasGPS {
		t.Fatalf("after removing GPS to <2 points: trackRows=%d has_gps=%v, want 0 and false", trackRows, hasGPS)
	}
}

func TestGetActivityTrack_ReturnsErrorOnCanceledContext(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := db.GetActivityTrack(canceledCtx, uuid.NewString()); err == nil {
		t.Fatal("GetActivityTrack swallowed canceled-context DB error and returned nil")
	}
}

func TestHighRateTrackFlagAndPrivacyRebuildAndRecomputeAll(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}

	userID := insertDedupTestUser(t, ctx, pool)
	base := time.Date(2026, 4, 14, 9, 0, 0, 0, time.UTC)
	actHighRate := insertDedupTestActivity(t, ctx, pool, userID, base, 2000, 6.0, 150)
	actStandard := insertDedupTestActivity(t, ctx, pool, userID, base.Add(time.Hour), 2000, 6.0, 150)

	// 1. Explicit is_high_rate flag distinguishes true 5 Hz tracks from 1 Hz tracks.
	pts := []model.TrackPoint{
		{Lat: 47.000, Lng: 11.000},
		{Lat: 47.005, Lng: 11.000},
		{Lat: 47.010, Lng: 11.000},
		{Lat: 47.020, Lng: 11.000},
	}
	if err := db.InsertTrackWithRate(ctx, actHighRate, pts, true); err != nil {
		t.Fatalf("InsertTrackWithRate true: %v", err)
	}
	if err := db.InsertTrack(ctx, actStandard, pts); err != nil {
		t.Fatalf("InsertTrack standard: %v", err)
	}

	gotHR, err := db.GetActivity(ctx, actHighRate)
	if err != nil || !gotHR.HasHighRateTrack {
		t.Fatalf("expected HasHighRateTrack=true for high-rate track, got %+v err=%v", gotHR, err)
	}
	gotStd, err := db.GetActivity(ctx, actStandard)
	if err != nil || gotStd.HasHighRateTrack {
		t.Fatalf("expected HasHighRateTrack=false for standard track, got %+v err=%v", gotStd, err)
	}

	// 2. Insert streams + mid-track privacy zone -> RebuildActivityTrackAndPublic resets
	// is_high_rate=false and computes track_public atomically without failing on MultiLineString.
	lat0, lng0 := 47.000, 11.000
	lat1, lng1 := 47.010, 11.000
	lat2, lng2 := 47.020, 11.000
	if err := db.InsertStreams(ctx, actHighRate, []model.StreamPoint{
		{Time: base, Lat: &lat0, Lng: &lng0},
		{Time: base.Add(time.Second), Lat: &lat1, Lng: &lng1},
		{Time: base.Add(2 * time.Second), Lat: &lat2, Lng: &lng2},
	}); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Synthetic Mid Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), 150, true)
	`, userID, lng1, lat1); err != nil {
		t.Fatalf("insert mid privacy zone: %v", err)
	}
	hasGPS, err := db.RebuildActivityTrackAndPublic(ctx, actHighRate, userID)
	if err != nil || !hasGPS {
		t.Fatalf("RebuildActivityTrackAndPublic = (%v, %v), want (true, nil)", hasGPS, err)
	}
	gotAfterRebuild, err := db.GetActivity(ctx, actHighRate)
	if err != nil || gotAfterRebuild.HasHighRateTrack {
		t.Fatalf("expected HasHighRateTrack=false after 1 Hz rebuild, got %v err=%v", gotAfterRebuild.HasHighRateTrack, err)
	}
	var trackPublicNonNull bool
	_ = pool.QueryRow(ctx, `SELECT track_public IS NOT NULL FROM activity_tracks WHERE activity_id = $1`, actHighRate).Scan(&trackPublicNonNull)
	if !trackPublicNonNull {
		t.Fatal("RebuildActivityTrackAndPublic left track_public NULL despite active privacy zone")
	}

	// 3. Large privacy zone covering the entire track -> RecomputeAllTrackPublic stores
	// LINESTRING EMPTY and removes heatmap_lines (incl. geom_3857) & heatmap_points.
	if err := db.RebuildHeatmapData(ctx, actHighRate); err != nil {
		t.Fatalf("RebuildHeatmapData initial: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Synthetic Full Cover Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), 5000, true)
	`, userID, lng1, lat1); err != nil {
		t.Fatalf("insert full cover zone: %v", err)
	}
	if err := db.RecomputeAllTrackPublic(ctx, userID); err != nil {
		t.Fatalf("RecomputeAllTrackPublic: %v", err)
	}
	var isEmpty bool
	var hmLines, hmPoints int
	_ = pool.QueryRow(ctx, `SELECT ST_IsEmpty(track_public) FROM activity_tracks WHERE activity_id = $1`, actHighRate).Scan(&isEmpty)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM heatmap_lines WHERE activity_id = $1`, actHighRate).Scan(&hmLines)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM heatmap_points WHERE activity_id = $1`, actHighRate).Scan(&hmPoints)
	if !isEmpty || hmLines != 0 || hmPoints != 0 {
		t.Fatalf("fully masked track: isEmpty=%v hmLines=%d hmPoints=%d, want true, 0, 0", isEmpty, hmLines, hmPoints)
	}
}

func TestEditorGPSEdit_PreservesHighRateOutsideEditedIntervals(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	user := insertDedupTestUser(t, ctx, pool)
	base := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	// The first and last bursts carry more precision than the map response.
	track := []model.TrackPoint{
		{Lat: 40, Lng: 10}, {Lat: 40.0000912345, Lng: 10.0000034567},
		{Lat: 40.0002, Lng: 10}, {Lat: 40.0003, Lng: 10.0001},
		{Lat: 40.0004, Lng: 10.0002}, {Lat: 40.0005, Lng: 10.0001},
		{Lat: 40.0006, Lng: 10}, {Lat: 40.0007111111, Lng: 10.0000001234},
		{Lat: 40.0008, Lng: 10},
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Synthetic zone', 'circle', ST_SetSRID(ST_MakePoint(10, 40), 4326), 25, true)`, user); err != nil {
		t.Fatal(err)
	}
	for i, method := range []string{"remove", "interpolate"} {
		t.Run(method, func(t *testing.T) {
			start := base.Add(time.Duration(i) * time.Hour)
			var id string
			if err := pool.QueryRow(ctx, `
				INSERT INTO activities (user_id, sport_type, has_gps, started_at, ended_at, elapsed_time_s)
				VALUES ($1, 'cycling', true, $2, $3, 4) RETURNING id`,
				user, start, start.Add(4*time.Second)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			var streams []model.StreamPoint
			for i := 0; i < len(track); i += 2 {
				streams = append(streams, model.StreamPoint{Time: start.Add(time.Duration(i/2) * time.Second), Lat: &track[i].Lat, Lng: &track[i].Lng})
			}
			if err := db.InsertStreams(ctx, id, streams); err != nil {
				t.Fatal(err)
			}
			if err := db.InsertTrackWithRate(ctx, id, track, true); err != nil {
				t.Fatal(err)
			}
			if err := db.ComputeTrackPublic(ctx, id, user); err != nil {
				t.Fatal(err)
			}
			edit := editor.Edit{Type: editor.EditTypeGPSOutlierSmooth, Method: method, Timestamps: []string{streams[2].Time.Format(time.RFC3339)}}
			draft := &editor.EditSidecar{Edits: []editor.Edit{edit}}
			// Failure to resolve the track owner for masking must also roll
			// back the stream edit, leaving it available for a valid retry.
			if err := h.applySidecarEdits(ctx, id, uuid.NewString(), draft); err == nil {
				t.Fatal("GPS edit accepted a foreign owner")
			}
			if err := h.applySidecarEdits(ctx, id, user, draft); err != nil {
				t.Fatal(err)
			}
			want := append([]model.TrackPoint{}, track[:3]...)
			if method == "interpolate" {
				want = append(want, model.TrackPoint{Lat: (track[2].Lat + track[6].Lat) / 2, Lng: 10})
			}
			want = append(want, track[6:]...)
			wkb, err := geo.MarshalEWKB(geo.LineStringFromLatLng(want, func(p model.TrackPoint) (float64, float64) {
				return p.Lat, p.Lng
			}), 4326)
			if err != nil {
				t.Fatal(err)
			}
			var highRate, exact, masked, heatmapOK bool
			var count int
			if err := pool.QueryRow(ctx, `
				SELECT is_high_rate, point_count, ST_AsEWKB(track_full) = $2,
					track_public IS NOT NULL AND NOT ST_IsEmpty(track_public)
					AND ST_YMin(track_public) > 40.0001 AND ST_XMax(track_public) < 10.00001,
					(SELECT count(*) > 0 AND bool_and(ST_YMin(geom) > 40.0001 AND ST_XMax(geom) < 10.00001)
					 FROM heatmap_lines WHERE activity_id = $1)
				FROM activity_tracks WHERE activity_id = $1`, id, wkb).Scan(&highRate, &count, &exact, &masked, &heatmapOK); err != nil {
				t.Fatal(err)
			}
			if !highRate || count != len(want) || !exact || !masked || !heatmapOK {
				t.Fatalf("highRate=%t count=%d (want %d) exact=%t masked=%t heatmapOK=%t", highRate, count, len(want), exact, masked, heatmapOK)
			}
		})
	}
}
