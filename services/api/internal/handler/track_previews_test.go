package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func trackPreviewsTestHandler(t *testing.T) (*Handler, string, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "tp-"+userID[:8], "tp-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	return &Handler{DB: &database.DB{Pool: pool}}, userID, pool
}

func doTrackPreviewsRequest(t *testing.T, h *Handler, userID string, rawBody []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/track-previews", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	if userID != "" {
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	}
	rr := httptest.NewRecorder()
	h.GetTrackPreviews(rr, req)
	return rr
}

func doTrackPreviewsJSON(t *testing.T, h *Handler, userID string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return doTrackPreviewsRequest(t, h, userID, body)
}

func TestGetTrackPreviews_Validation(t *testing.T) {
	h, userID, _ := trackPreviewsTestHandler(t)

	t.Run("unauthenticated returns 401", func(t *testing.T) {
		rr := doTrackPreviewsJSON(t, h, "", model.TrackPreviewsRequest{
			ActivityIDs: []string{uuid.NewString()},
		})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("empty array returns 200 empty", func(t *testing.T) {
		rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
			ActivityIDs: []string{},
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		var resp model.TrackPreviewsResponse
		if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.Total != 0 || resp.Items == nil || len(resp.Items) != 0 {
			t.Fatalf("expected empty non-nil items with total 0, got %+v", resp)
		}
	})

	t.Run("invalid UUID returns 400", func(t *testing.T) {
		rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
			ActivityIDs: []string{uuid.NewString(), "not-a-uuid"},
		})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("more than 500 IDs returns 400", func(t *testing.T) {
		ids := make([]string, 501)
		for i := range ids {
			ids[i] = uuid.NewString()
		}
		rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
			ActivityIDs: ids,
		})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("oversized body over 64 KiB returns 413", func(t *testing.T) {
		oversized := `{"activity_ids":["` + strings.Repeat("a", 70*1024) + `"]}`
		rr := doTrackPreviewsRequest(t, h, userID, []byte(oversized))
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("literal JSON null body returns 400", func(t *testing.T) {
		rr := doTrackPreviewsRequest(t, h, userID, []byte(`null`))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for null body, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("malformed JSON returns 400", func(t *testing.T) {
		rr := doTrackPreviewsRequest(t, h, userID, []byte(`{"activity_ids":[`))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("trailing JSON garbage returns 400", func(t *testing.T) {
		rr := doTrackPreviewsRequest(t, h, userID, []byte(`{"activity_ids":[]}garbage`))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("more than 500 raw IDs that deduplicate to <= 500 succeeds", func(t *testing.T) {
		dup := uuid.NewString()
		ids := make([]string, 550)
		for i := range ids {
			ids[i] = dup
		}
		rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
			ActivityIDs: ids,
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
	})
}

func TestGetTrackPreviews_LimitClampingAndDeduplication(t *testing.T) {
	h, userID, pool := trackPreviewsTestHandler(t)
	ctx := context.Background()

	ids := make([]string, 101)
	baseTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	for i := range 101 {
		id := uuid.NewString()
		ids[i] = id
		if _, err := pool.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at)
			 VALUES ($1, $2, 'running', $3)`,
			id, userID, baseTime.Add(time.Duration(i)*time.Minute),
		); err != nil {
			t.Fatalf("insert activity %d: %v", i, err)
		}
	}

	// Default limit (0 -> 50) and negative offset (-10 -> 0), plus duplicate uppercase UUID.
	reqIDs := append([]string{strings.ToUpper(ids[0])}, ids...)
	rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
		ActivityIDs: reqIDs[:55], // includes 1 duplicate -> 54 unique
		Limit:       0,
		Offset:      -10,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var respDefault model.TrackPreviewsResponse
	if err := json.NewDecoder(rr.Body).Decode(&respDefault); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if respDefault.Total != 54 {
		t.Fatalf("expected total 54 after dedupe, got %d", respDefault.Total)
	}
	if len(respDefault.Items) != 50 {
		t.Fatalf("expected default limit 50 items, got %d", len(respDefault.Items))
	}

	// Max limit clamping (limit=200 -> 100).
	rrMax := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
		ActivityIDs: ids,
		Limit:       200,
		Offset:      0,
	})
	if rrMax.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rrMax.Code, rrMax.Body.String())
	}
	var respMax model.TrackPreviewsResponse
	if err := json.NewDecoder(rrMax.Body).Decode(&respMax); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if respMax.Total != 101 {
		t.Fatalf("expected total 101, got %d", respMax.Total)
	}
	if len(respMax.Items) != 100 {
		t.Fatalf("expected clamped limit 100 items, got %d", len(respMax.Items))
	}
}

func TestGetTrackPreviews_OrderingPaginationAndNullableFields(t *testing.T) {
	h, userID, pool := trackPreviewsTestHandler(t)
	ctx := context.Background()

	// Create two activities with identical started_at to verify id DESC tie-breaker,
	// plus an older activity with title=NULL and title_is_manual=NULL.
	idLow := "00000000-0000-4000-8000-000000000001"
	idHigh := "00000000-0000-4000-8000-000000000002"
	idOld := "00000000-0000-4000-8000-000000000003"

	tNew := time.Date(2026, 7, 10, 8, 30, 0, 0, time.UTC)
	tOld := time.Date(2026, 7, 9, 8, 30, 0, 0, time.UTC)

	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (
			id, user_id, title, title_auto, title_is_manual, started_at, timezone,
			sport_type, sub_type, is_electric, start_city, end_city, start_state, start_country,
			distance_m, elevation_gain_m, moving_time_s, elapsed_time_s, avg_speed_ms, avg_heart_rate, avg_power_w
		) VALUES
			($1, $4, 'High Tie', NULL, true, $5, 'Europe/Berlin', 'cycling', 'road', true, 'Alpha', 'Beta', 'StateA', 'CountryA', 25000, 320, 3600, 3800, 6.94, 145.5, 210.0),
			($2, $4, 'Low Tie', NULL, false, $5, NULL, 'running', NULL, false, NULL, NULL, NULL, NULL, 10000, 100, 2700, 2800, 3.70, NULL, NULL),
			($3, $4, NULL, 'Auto Morning Loop', NULL, $6, 'UTC', 'hiking', NULL, false, 'Gamma', NULL, NULL, 'CountryB', 8000, 450, 5400, 6000, 1.48, 128.0, NULL)`,
		idHigh, idLow, idOld, userID, tNew, tOld,
	); err != nil {
		t.Fatalf("insert activities: %v", err)
	}

	// Page 1: limit=2, offset=0 -> [idHigh, idLow], total=3
	rr1 := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
		ActivityIDs: []string{idOld, idLow, idHigh},
		Limit:       2,
		Offset:      0,
	})
	if rr1.Code != http.StatusOK {
		t.Fatalf("page 1 expected 200, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var p1 model.TrackPreviewsResponse
	if err := json.NewDecoder(rr1.Body).Decode(&p1); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if p1.Total != 3 || len(p1.Items) != 2 {
		t.Fatalf("expected total=3 len=2, got total=%d len=%d", p1.Total, len(p1.Items))
	}
	if p1.Items[0].ID != idHigh || p1.Items[1].ID != idLow {
		t.Fatalf("unexpected ordering: got [%s, %s], want [%s, %s]", p1.Items[0].ID, p1.Items[1].ID, idHigh, idLow)
	}
	if !p1.Items[0].IsElectric || !p1.Items[0].TitleIsManual {
		t.Fatalf("expected is_electric=true and title_is_manual=true on first item, got %+v", p1.Items[0])
	}

	// Page 2: limit=2, offset=2 -> [idOld], total=3
	rr2 := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
		ActivityIDs: []string{idOld, idLow, idHigh},
		Limit:       2,
		Offset:      2,
	})
	if rr2.Code != http.StatusOK {
		t.Fatalf("page 2 expected 200, got %d: %s", rr2.Code, rr2.Body.String())
	}
	rawP2 := rr2.Body.Bytes()
	var p2 model.TrackPreviewsResponse
	if err := json.Unmarshal(rawP2, &p2); err != nil {
		t.Fatalf("decode page 2: %v", err)
	}
	if p2.Total != 3 || len(p2.Items) != 1 || p2.Items[0].ID != idOld {
		t.Fatalf("expected total=3 and item %s, got %+v", idOld, p2)
	}
	if p2.Items[0].Title != nil {
		t.Fatalf("expected nil title, got %v", *p2.Items[0].Title)
	}
	if p2.Items[0].DisplayTitle == nil || *p2.Items[0].DisplayTitle != "Auto Morning Loop" {
		t.Fatalf("expected display_title 'Auto Morning Loop', got %v", p2.Items[0].DisplayTitle)
	}
	if p2.Items[0].TitleIsManual || p2.Items[0].IsElectric {
		t.Fatalf("expected false for NULL booleans, got title_is_manual=%v is_electric=%v",
			p2.Items[0].TitleIsManual, p2.Items[0].IsElectric)
	}
	// Verify JSON emits explicit "title": null (no omitempty).
	var rawMap struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rawP2, &rawMap); err != nil {
		t.Fatalf("unmarshal raw map: %v", err)
	}
	val, exists := rawMap.Items[0]["title"]
	if !exists || val != nil {
		t.Fatalf("expected explicit JSON key \"title\": null, got exists=%v val=%v", exists, val)
	}

	// Page 3 beyond end: limit=2, offset=10 -> items=[], total=3 (fallback count)
	rr3 := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{
		ActivityIDs: []string{idOld, idLow, idHigh},
		Limit:       2,
		Offset:      10,
	})
	if rr3.Code != http.StatusOK {
		t.Fatalf("page 3 expected 200, got %d: %s", rr3.Code, rr3.Body.String())
	}
	var p3 model.TrackPreviewsResponse
	if err := json.NewDecoder(rr3.Body).Decode(&p3); err != nil {
		t.Fatalf("decode page 3: %v", err)
	}
	if p3.Total != 3 || len(p3.Items) != 0 {
		t.Fatalf("expected total=3 and 0 items beyond offset, got total=%d len=%d", p3.Total, len(p3.Items))
	}
}

func TestGetTrackPreviews_UserIsolationTagsPhotosAndBBox(t *testing.T) {
	h, userA, pool := trackPreviewsTestHandler(t)
	ctx := context.Background()

	userB := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userB, "tpb-"+userB[:8], "tpb-"+userB[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert userB: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userB)
	})

	actStillAndVideo := uuid.NewString()
	actVideoOnly := uuid.NewString()
	actNoMedia := uuid.NewString()
	actForeign := uuid.NewString()

	t1 := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 8, 1, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)

	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, title, sport_type, started_at) VALUES
			($1, $5, 'Still and Video', 'cycling', $6),
			($2, $5, 'Video Only', 'running', $7),
			($3, $5, 'No Media', 'hiking', $8),
			($4, $9, 'Foreign Activity', 'cycling', $6)`,
		actStillAndVideo, actVideoOnly, actNoMedia, actForeign, userA, t1, t2, t3, userB,
	); err != nil {
		t.Fatalf("insert activities: %v", err)
	}

	// Tags for userA (inserted out of alphabetical order) and userB.
	tagZ := uuid.NewString()
	tagA := uuid.NewString()
	tagB := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO tags (id, user_id, name, color) VALUES
			($1, $4, 'Zulu', '#111111'),
			($2, $4, 'Alpha', '#222222'),
			($3, $5, 'ForeignTag', '#333333')`,
		tagZ, tagA, tagB, userA, userB,
	); err != nil {
		t.Fatalf("insert tags: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id) VALUES
			($1, $3), ($1, $4), ($2, $5)`,
		actStillAndVideo, actForeign, tagZ, tagA, tagB,
	); err != nil {
		t.Fatalf("insert activity_tags: %v", err)
	}

	// Photos:
	// actStillAndVideo: video at 09:00, still2 at 10:00, still1 at 09:30 -> still1 wins!
	earlyVideoID := uuid.NewString()
	stillEarlyID := uuid.NewString()
	stillLateID := uuid.NewString()
	onlyVideoID := uuid.NewString()
	foreignPhotoID := uuid.NewString()

	pTime1 := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	pTime2 := time.Date(2026, 8, 1, 9, 30, 0, 0, time.UTC)
	pTime3 := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)

	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_photos (id, user_id, activity_id, original_filename, content_type, file_size_bytes, is_video, taken_at) VALUES
			($1, $6, $8, 'clip.mp4', 'video/mp4', 1024, true, $11),
			($2, $6, $8, 'late.jpg', 'image/jpeg', 512, false, $13),
			($3, $6, $8, 'early.jpg', 'image/jpeg', 512, false, $12),
			($4, $6, $9, 'only.mp4', 'video/mp4', 2048, true, $11),
			($5, $7, $10, 'foreign.jpg', 'image/jpeg', 512, false, $11)`,
		earlyVideoID, stillLateID, stillEarlyID, onlyVideoID, foreignPhotoID,
		userA, userB,
		actStillAndVideo, actVideoOnly, actForeign,
		pTime1, pTime2, pTime3,
	); err != nil {
		t.Fatalf("insert activity_photos: %v", err)
	}

	// Privacy-safe heatmap_lines across 2 segments for actStillAndVideo + foreign line for actForeign.
	if _, err := pool.Exec(ctx,
		`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, activity_date) VALUES
			($1, $3, 'cycling', ST_GeomFromText('LINESTRING(10.10 47.20, 10.25 47.30)', 4326), '2026-08-01'),
			($1, $3, 'cycling', ST_GeomFromText('LINESTRING(10.30 47.15, 10.45 47.40)', 4326), '2026-08-01'),
			($2, $4, 'cycling', ST_GeomFromText('LINESTRING(12.00 48.00, 12.50 48.50)', 4326), '2026-08-01')`,
		userA, userB, actStillAndVideo, actForeign,
	); err != nil {
		t.Fatalf("insert heatmap_lines: %v", err)
	}

	// Request all 4 IDs (including foreign) as userA.
	rr := doTrackPreviewsJSON(t, h, userA, model.TrackPreviewsRequest{
		ActivityIDs: []string{actForeign, actNoMedia, actVideoOnly, actStillAndVideo},
		Limit:       10,
		Offset:      0,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp model.TrackPreviewsResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Total != 3 || len(resp.Items) != 3 {
		t.Fatalf("expected 3 owned items (excluding foreign), got total=%d len=%d", resp.Total, len(resp.Items))
	}

	// Item 0: actStillAndVideo
	item0 := resp.Items[0]
	if item0.ID != actStillAndVideo {
		t.Fatalf("expected first item %s, got %s", actStillAndVideo, item0.ID)
	}
	if len(item0.Tags) != 2 || item0.Tags[0].Name != "Alpha" || item0.Tags[1].Name != "Zulu" {
		t.Fatalf("expected tags sorted [Alpha, Zulu], got %+v", item0.Tags)
	}
	if item0.PhotoCount != 3 || item0.FirstPhoto == nil {
		t.Fatalf("expected photo_count=3 and non-nil first_photo, got count=%d photo=%+v", item0.PhotoCount, item0.FirstPhoto)
	}
	if item0.FirstPhoto.ID != stillEarlyID || item0.FirstPhoto.IsVideo {
		t.Fatalf("expected earliest still photo %s (is_video=false), got %+v", stillEarlyID, item0.FirstPhoto)
	}
	if item0.FirstPhoto.ThumbURL != "/photos/"+stillEarlyID+"/thumb" ||
		item0.FirstPhoto.PreviewURL != "/photos/"+stillEarlyID+"/preview" {
		t.Fatalf("unexpected photo URLs: %+v", item0.FirstPhoto)
	}
	if item0.BBox == nil {
		t.Fatalf("expected non-nil bbox for actStillAndVideo")
	}
	wantBBox := [4]float64{10.10, 47.15, 10.45, 47.40}
	for i := range 4 {
		if math.Abs(item0.BBox[i]-wantBBox[i]) > 1e-6 {
			t.Fatalf("bbox[%d] = %v, want %v (full=%v)", i, item0.BBox[i], wantBBox[i], *item0.BBox)
		}
	}

	// Item 1: actVideoOnly (falls back to video when no still photo exists)
	item1 := resp.Items[1]
	if item1.ID != actVideoOnly {
		t.Fatalf("expected second item %s, got %s", actVideoOnly, item1.ID)
	}
	if item1.PhotoCount != 1 || item1.FirstPhoto == nil || item1.FirstPhoto.ID != onlyVideoID || !item1.FirstPhoto.IsVideo {
		t.Fatalf("expected video fallback %s, got count=%d photo=%+v", onlyVideoID, item1.PhotoCount, item1.FirstPhoto)
	}
	if len(item1.Tags) != 0 || item1.BBox != nil {
		t.Fatalf("expected empty tags and nil bbox, got tags=%+v bbox=%v", item1.Tags, item1.BBox)
	}

	// Item 2: actNoMedia
	item2 := resp.Items[2]
	if item2.ID != actNoMedia {
		t.Fatalf("expected third item %s, got %s", actNoMedia, item2.ID)
	}
	if item2.PhotoCount != 0 || item2.FirstPhoto != nil || len(item2.Tags) != 0 || item2.BBox != nil {
		t.Fatalf("expected empty media/tags/bbox for actNoMedia, got %+v", item2)
	}
}

// A recording group is one entry of the selection, represented by its primary
// recording, whichever of its tracks were hit. The entry names the hit tracks
// and covers their extent, because the primary may have no line on the map.
func TestGetTrackPreviews_RecordingGroupIsOneItem(t *testing.T) {
	h, userID, pool := trackPreviewsTestHandler(t)
	ctx := context.Background()
	stranger := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $2)`, stranger, "tp-"+stranger[:8]); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, stranger) })

	started := time.Date(2026, 5, 3, 7, 0, 0, 0, time.UTC)
	insert := func(owner string, parent any, offset time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, parent_id)
			 VALUES ($1, $2, 'cycling', $3, $4)`,
			id, owner, started.Add(offset), parent,
		); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return id
	}
	primary := insert(userID, nil, 0)
	primaryLeg := insert(userID, primary, 0)
	secondary := insert(userID, nil, time.Minute)
	secondaryLeg := insert(userID, secondary, 2*time.Minute)
	other := insert(userID, nil, time.Hour)
	otherLeg := insert(userID, other, 2*time.Hour)
	foreign := insert(stranger, nil, 0)
	if _, err := h.DB.CreateRecordingGroup(ctx, userID, []string{primary, secondary}, primary, ""); err != nil {
		t.Fatalf("create recording group: %v", err)
	}
	for id, line := range map[string]string{
		secondary:    "LINESTRING(10 50, 10.1 50.1)",
		secondaryLeg: "LINESTRING(10.1 50.1, 10.3 50.2)",
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			 SELECT $1, $2, 'cycling', g, ST_Transform(g, 3857), '2026-05-03' FROM (SELECT ST_GeomFromText($3, 4326) AS g) s`,
			userID, id, line,
		); err != nil {
			t.Fatalf("insert line: %v", err)
		}
	}

	type item struct {
		id     string
		tracks []string
	}
	sorted := func(ids ...string) []string { return slices.Sorted(slices.Values(ids)) }
	both := []float64{10, 50, 10.3, 50.2}
	for name, tc := range map[string]struct {
		hit  []string
		want []item
		bbox []float64
	}{
		"both recordings":          {[]string{primary, secondary, other}, []item{{other, sorted(other)}, {primary, sorted(primary, secondary)}}, []float64{10, 50, 10.1, 50.1}},
		"legs without a group":     {[]string{otherLeg, other}, []item{{otherLeg, sorted(otherLeg)}, {other, sorted(other)}}, nil},
		"only the secondary":       {[]string{secondary}, []item{{primary, sorted(secondary)}}, []float64{10, 50, 10.1, 50.1}},
		"secondary and its leg":    {[]string{secondaryLeg, secondary}, []item{{primary, sorted(secondaryLeg, secondary)}}, both},
		"legs of both recordings":  {[]string{primaryLeg, secondaryLeg, secondary}, []item{{primary, sorted(primaryLeg, secondaryLeg, secondary)}}, both},
		"only the primary":         {[]string{primary}, []item{{primary, sorted(primary)}}, nil},
		"activity of another user": {[]string{secondary, foreign}, []item{{primary, sorted(secondary)}}, []float64{10, 50, 10.1, 50.1}},
	} {
		t.Run(name, func(t *testing.T) {
			// One entry per page, then an offset past the end.
			for offset := range len(tc.want) + 1 {
				rr := doTrackPreviewsJSON(t, h, userID, model.TrackPreviewsRequest{ActivityIDs: tc.hit, Limit: 1, Offset: offset})
				if rr.Code != http.StatusOK {
					t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
				}
				var resp model.TrackPreviewsResponse
				if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if resp.Total != len(tc.want) {
					t.Fatalf("offset %d: total = %d, want %d", offset, resp.Total, len(tc.want))
				}
				if offset == len(tc.want) {
					if len(resp.Items) != 0 {
						t.Fatalf("items past the end = %+v", resp.Items)
					}
					continue
				}
				if len(resp.Items) != 1 || resp.Items[0].ID != tc.want[offset].id || !slices.Equal(resp.Items[0].TrackIDs, tc.want[offset].tracks) {
					t.Fatalf("offset %d: items = %+v, want %+v", offset, resp.Items, tc.want[offset])
				}
				var bbox []float64
				if got := resp.Items[0].BBox; got != nil {
					bbox = got[:]
				}
				if tc.want[offset].id == primary && !slices.Equal(bbox, tc.bbox) {
					t.Fatalf("bbox = %v, want %v", bbox, tc.bbox)
				}
			}
		})
	}
}
