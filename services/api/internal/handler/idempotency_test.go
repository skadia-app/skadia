package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func newIdempotencyTestHandler(t *testing.T) (*Handler, *database.DB) {
	t.Helper()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	st := settings.NewStoreForTest(map[string]string{
		"limits.max_upload_bytes": "52428800",
	})
	dir := t.TempDir()
	sfs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	imp := importer.NewService(db, sfs, nil)
	h := &Handler{
		DB:            db,
		Settings:      st,
		ShadowFS:      sfs,
		ImportService: imp,
	}
	return h, db
}

func insertIdempotencyTestUser(t *testing.T, db *database.DB) string {
	t.Helper()
	id := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_active)
		VALUES ($1, $2, $3, true, 'test', true)`,
		id, "idemp_"+id[:8], "idemp_"+id[:8]+"@example.test",
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func withUserCtx(r *http.Request, userID string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
}

func buildMultipartUploadReq(t *testing.T, userID, key, filename string, content []byte, boundary string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if boundary != "" {
		if err := mw.SetBoundary(boundary); err != nil {
			t.Fatalf("set boundary: %v", err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return withUserCtx(req, userID)
}

const minimalValidGPX = `<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1">
  <trk><name>Test Ride</name><type>cycling</type><trkseg>
    <trkpt lat="47.0000" lon="11.0000"><ele>500</ele><time>2026-01-10T10:00:00Z</time></trkpt>
    <trkpt lat="47.0010" lon="11.0010"><ele>505</ele><time>2026-01-10T10:01:00Z</time></trkpt>
    <trkpt lat="47.0020" lon="11.0020"><ele>510</ele><time>2026-01-10T10:02:00Z</time></trkpt>
  </trkseg></trk>
</gpx>`

func TestIdempotency_AllFiveEndpointsReplayAndIsolation(t *testing.T) {
	h, db := newIdempotencyTestHandler(t)
	userA := insertIdempotencyTestUser(t, db)
	userB := insertIdempotencyTestUser(t, db)

	// 1. POST /api/v1/activities/upload (multipart with different boundaries, mismatch on filename/content)
	t.Run("upload multipart boundary-independent replay and mismatch", func(t *testing.T) {
		key := "upload-" + uuid.NewString()
		gpxBytes := []byte(minimalValidGPX)

		req1 := buildMultipartUploadReq(t, userA, key, "ride.gpx", gpxBytes, "BOUNDARY-ONE-111")
		rr1 := httptest.NewRecorder()
		h.Upload(rr1, req1)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("first upload status=%d, want 201; body=%s", rr1.Code, rr1.Body.String())
		}
		if rr1.Header().Get("Idempotency-Replayed") != "" {
			t.Fatal("first response must not set Idempotency-Replayed")
		}

		// Retry with a completely different MIME boundary replays exact 201 response!
		req2 := buildMultipartUploadReq(t, userA, key, "ride.gpx", gpxBytes, "BOUNDARY-TWO-999")
		rr2 := httptest.NewRecorder()
		h.Upload(rr2, req2)
		if rr2.Code != http.StatusCreated {
			t.Fatalf("replayed upload status=%d, want 201; body=%s", rr2.Code, rr2.Body.String())
		}
		if rr2.Header().Get("Idempotency-Replayed") != "true" {
			t.Fatalf("expected Idempotency-Replayed: true, got %q", rr2.Header().Get("Idempotency-Replayed"))
		}
		if rr2.Header().Get("Content-Type") != rr1.Header().Get("Content-Type") {
			t.Fatalf("Content-Type=%q, want %q", rr2.Header().Get("Content-Type"), rr1.Header().Get("Content-Type"))
		}
		if !bytes.Equal(rr2.Body.Bytes(), rr1.Body.Bytes()) {
			t.Fatalf("replayed body mismatch:\ngot:  %s\nwant: %s", rr2.Body.String(), rr1.Body.String())
		}

		// Same key + different filename -> 422 payload mismatch.
		reqDiffName := buildMultipartUploadReq(t, userA, key, "other.gpx", gpxBytes, "BOUNDARY-THREE")
		rrDiffName := httptest.NewRecorder()
		h.Upload(rrDiffName, reqDiffName)
		if rrDiffName.Code != http.StatusUnprocessableEntity {
			t.Fatalf("diff filename status=%d, want 422", rrDiffName.Code)
		}

		// Same key + different content -> 422 payload mismatch.
		reqDiffBody := buildMultipartUploadReq(t, userA, key, "ride.gpx", append(gpxBytes, ' '), "BOUNDARY-FOUR")
		rrDiffBody := httptest.NewRecorder()
		h.Upload(rrDiffBody, reqDiffBody)
		if rrDiffBody.Code != http.StatusUnprocessableEntity {
			t.Fatalf("diff content status=%d, want 422", rrDiffBody.Code)
		}

		// Cross-user isolation: User B using the same key succeeds independently (201, not replayed).
		reqB := buildMultipartUploadReq(t, userB, key, "ride.gpx", gpxBytes, "BOUNDARY-USERB")
		rrB := httptest.NewRecorder()
		h.Upload(rrB, reqB)
		if rrB.Code != http.StatusCreated || rrB.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("userB same key status=%d replayed=%q, want 201 non-replayed", rrB.Code, rrB.Header().Get("Idempotency-Replayed"))
		}
	})

	// 2. POST /api/v1/activities/manual (201 + 400 problem+json replay + \u0000 raw bytes)
	t.Run("manual activity replay 201 and 400 problem+json", func(t *testing.T) {
		key := "manual-" + uuid.NewString()
		payload := `{"sport_type":"running","title":"Run\u0000Title","started_at":"2026-02-01T08:00:00Z","elapsed_time_s":1800,"distance_m":5000}`

		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", strings.NewReader(payload)), userA)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.CreateManualActivity(rr1, req1)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("manual 1st status=%d, want 201; body=%s", rr1.Code, rr1.Body.String())
		}

		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", strings.NewReader(payload)), userA)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.CreateManualActivity(rr2, req2)
		if rr2.Code != http.StatusCreated || rr2.Header().Get("Idempotency-Replayed") != "true" {
			t.Fatalf("manual replay status=%d replayed=%q", rr2.Code, rr2.Header().Get("Idempotency-Replayed"))
		}
		if !bytes.Equal(rr1.Body.Bytes(), rr2.Body.Bytes()) {
			t.Fatal("manual replay body mismatch")
		}

		// Deterministic 400 RFC 7807 problem+json is cached and replayed with exact Content-Type!
		errKey := "manual-err-" + uuid.NewString()
		badPayload := `{"sport_type":"","started_at":"2026-02-01T08:00:00Z","elapsed_time_s":100}`
		reqErr1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", strings.NewReader(badPayload)), userA)
		reqErr1.Header.Set("Idempotency-Key", errKey)
		rrErr1 := httptest.NewRecorder()
		h.CreateManualActivity(rrErr1, reqErr1)
		if rrErr1.Code != http.StatusBadRequest || rrErr1.Header().Get("Content-Type") != "application/problem+json" {
			t.Fatalf("err1 status=%d ct=%q", rrErr1.Code, rrErr1.Header().Get("Content-Type"))
		}

		reqErr2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", strings.NewReader(badPayload)), userA)
		reqErr2.Header.Set("Idempotency-Key", errKey)
		rrErr2 := httptest.NewRecorder()
		h.CreateManualActivity(rrErr2, reqErr2)
		if rrErr2.Code != http.StatusBadRequest || rrErr2.Header().Get("Idempotency-Replayed") != "true" || rrErr2.Header().Get("Content-Type") != "application/problem+json" {
			t.Fatalf("err2 status=%d ct=%q replayed=%q", rrErr2.Code, rrErr2.Header().Get("Content-Type"), rrErr2.Header().Get("Idempotency-Replayed"))
		}
		if !bytes.Equal(rrErr1.Body.Bytes(), rrErr2.Body.Bytes()) {
			t.Fatal("400 problem+json replay body mismatch")
		}
	})

	// 3. POST /api/v1/import/health-data
	t.Run("import health-data replay", func(t *testing.T) {
		key := "health-import-" + uuid.NewString()
		payload := `{"type":"weight","date":"2026-02-01T07:00:00Z","data":{"weight_g":75200}}`
		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/import/health-data", strings.NewReader(payload)), userA)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.IngestHealthData(rr1, req1)
		if rr1.Code != http.StatusOK {
			t.Fatalf("health-data 1st status=%d, want 200; body=%s", rr1.Code, rr1.Body.String())
		}
		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/import/health-data", strings.NewReader(payload)), userA)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.IngestHealthData(rr2, req2)
		if rr2.Code != http.StatusOK || rr2.Header().Get("Idempotency-Replayed") != "true" || !bytes.Equal(rr1.Body.Bytes(), rr2.Body.Bytes()) {
			t.Fatalf("health-data replay failed: status=%d replayed=%q", rr2.Code, rr2.Header().Get("Idempotency-Replayed"))
		}
	})

	// 4. POST /api/v1/health/weight
	t.Run("health weight replay", func(t *testing.T) {
		key := "weight-" + uuid.NewString()
		payload := `{"measured_at_utc":"2026-02-02T07:00:00Z","weight_g":74800}`
		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(payload)), userA)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.CreateHealthWeightEntry(rr1, req1)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("weight 1st status=%d, want 201; body=%s", rr1.Code, rr1.Body.String())
		}
		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(payload)), userA)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.CreateHealthWeightEntry(rr2, req2)
		if rr2.Code != http.StatusCreated || rr2.Header().Get("Idempotency-Replayed") != "true" || !bytes.Equal(rr1.Body.Bytes(), rr2.Body.Bytes()) {
			t.Fatalf("weight replay failed: status=%d replayed=%q", rr2.Code, rr2.Header().Get("Idempotency-Replayed"))
		}
	})

	// 5. POST /api/v1/health/blood-pressure
	t.Run("health blood-pressure replay", func(t *testing.T) {
		key := "bp-" + uuid.NewString()
		payload := `{"measured_at":"2026-02-03T07:00:00Z","systolic":120,"diastolic":78}`
		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/blood-pressure", strings.NewReader(payload)), userA)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.CreateHealthBloodPressure(rr1, req1)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("bp 1st status=%d, want 201; body=%s", rr1.Code, rr1.Body.String())
		}
		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/blood-pressure", strings.NewReader(payload)), userA)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.CreateHealthBloodPressure(rr2, req2)
		if rr2.Code != http.StatusCreated || rr2.Header().Get("Idempotency-Replayed") != "true" || !bytes.Equal(rr1.Body.Bytes(), rr2.Body.Bytes()) {
			t.Fatalf("bp replay failed: status=%d replayed=%q", rr2.Code, rr2.Header().Get("Idempotency-Replayed"))
		}
	})
}

func TestIdempotency_StateMachineEdgeCases(t *testing.T) {
	h, db := newIdempotencyTestHandler(t)
	userID := insertIdempotencyTestUser(t, db)

	// 1. Header validation: duplicate, >128 chars, whitespace/control chars -> 400.
	t.Run("invalid and duplicate headers", func(t *testing.T) {
		cases := []http.Header{
			{"Idempotency-Key": {"k1", "k2"}},
			{"Idempotency-Key": {strings.Repeat("a", 129)}},
			{"Idempotency-Key": {"bad space"}},
			{"Idempotency-Key": {"bad\tctrl"}},
		}
		for _, hdr := range cases {
			req := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{}`)), userID)
			req.Header = hdr
			rr := httptest.NewRecorder()
			h.CreateHealthWeightEntry(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("hdr=%v status=%d, want 400", hdr, rr.Code)
			}
		}
	})

	// 2. JSON >1 MiB returns 413 pre-claim (no row in DB).
	t.Run("json over 1MiB returns 413 pre-claim", func(t *testing.T) {
		key := "too-large-" + uuid.NewString()
		big := `{"pad":"` + strings.Repeat("x", (1<<20)+100) + `"}`
		req := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(big)), userID)
		req.Header.Set("Idempotency-Key", key)
		rr := httptest.NewRecorder()
		h.CreateHealthWeightEntry(rr, req)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status=%d, want 413", rr.Code)
		}
		var cnt int
		_ = db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM api_idempotency_keys WHERE user_id=$1 AND key=$2`, userID, key).Scan(&cnt)
		if cnt != 0 {
			t.Fatalf("expected 0 idempotency rows for 413 pre-claim rejection, got %d", cnt)
		}
	})

	// 3. in_progress + same payload -> 409 Retry-After: 2; in_progress + different payload -> 422 immediately.
	t.Run("in_progress conflict 409 and mismatch 422", func(t *testing.T) {
		key := "inprog-" + uuid.NewString()
		started := make(chan struct{})
		release := make(chan struct{})

		done := make(chan struct{})
		go func() {
			defer close(done)
			req := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"a":1}`)), userID)
			req.Header.Set("Idempotency-Key", key)
			rr := httptest.NewRecorder()
			h.withJSONIdempotency(rr, req, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-release
				httputil.WriteJSON(w, http.StatusCreated, map[string]string{"ok": "1"})
			})
		}()

		<-started

		// Same payload while in_progress -> 409 + Retry-After: 2.
		reqSame := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"a":1}`)), userID)
		reqSame.Header.Set("Idempotency-Key", key)
		rrSame := httptest.NewRecorder()
		h.withJSONIdempotency(rrSame, reqSame, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
			t.Error("handler must not execute while in_progress")
		})
		if rrSame.Code != http.StatusConflict || rrSame.Header().Get("Retry-After") != "2" {
			t.Fatalf("in_progress same payload: status=%d Retry-After=%q, want 409 / 2", rrSame.Code, rrSame.Header().Get("Retry-After"))
		}

		// Different payload while in_progress -> 422 immediately!
		reqDiff := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"a":2}`)), userID)
		reqDiff.Header.Set("Idempotency-Key", key)
		rrDiff := httptest.NewRecorder()
		h.withJSONIdempotency(rrDiff, reqDiff, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
			t.Error("handler must not execute on mismatch")
		})
		if rrDiff.Code != http.StatusUnprocessableEntity {
			t.Fatalf("in_progress diff payload: status=%d, want 422", rrDiff.Code)
		}

		close(release)
		<-done
	})

	// 4. claim_token fencing prevents ABA overwrite/delete when stale (>11m) lock is reclaimed.
	t.Run("claim_token fencing prevents ABA corruption", func(t *testing.T) {
		key := "aba-" + uuid.NewString()
		hash := computeUploadRequestHash("f.fit", []byte("abc"))

		claim1, err := db.ClaimAPIIdempotencyKey(context.Background(), userID, routeActivitiesUpload, key, hash)
		if err != nil || !claim1.Claimed {
			t.Fatalf("claim1 failed: %v %+v", err, claim1)
		}
		// Age claim1 past 11m stale timeout.
		if _, err := db.Pool.Exec(context.Background(),
			`UPDATE api_idempotency_keys SET updated_at = NOW() - INTERVAL '12 minutes' WHERE user_id=$1 AND route=$2 AND key=$3`,
			userID, routeActivitiesUpload, key); err != nil {
			t.Fatalf("age lock: %v", err)
		}

		// claim2 reclaims the stale lock with a new claim_token.
		claim2, err := db.ClaimAPIIdempotencyKey(context.Background(), userID, routeActivitiesUpload, key, hash)
		if err != nil || !claim2.Claimed || claim2.ClaimToken == claim1.ClaimToken {
			t.Fatalf("claim2 reclaim failed: %v %+v", err, claim2)
		}

		// Stale claim1 tries to complete OR delete -> fenced out!
		ok, err := db.CompleteAPIIdempotencyKey(context.Background(), userID, routeActivitiesUpload, key, claim1.ClaimToken, http.StatusCreated, "application/json", []byte(`{"stale":true}`))
		if err != nil || ok {
			t.Fatalf("stale claim1 complete should be fenced out: ok=%v err=%v", ok, err)
		}
		if err := db.DeleteAPIIdempotencyKey(context.Background(), userID, routeActivitiesUpload, key, claim1.ClaimToken); err != nil {
			t.Fatalf("stale delete err: %v", err)
		}

		// claim2 still owns the lock and completes cleanly.
		ok, err = db.CompleteAPIIdempotencyKey(context.Background(), userID, routeActivitiesUpload, key, claim2.ClaimToken, http.StatusCreated, "application/json", []byte(`{"winner":2}`))
		if err != nil || !ok {
			t.Fatalf("claim2 complete failed: ok=%v err=%v", ok, err)
		}
	})

	// 5. Transient 5xx releases lock cleanly so immediate retry succeeds.
	t.Run("transient 5xx releases lock", func(t *testing.T) {
		key := "err500-" + uuid.NewString()
		var calls atomic.Int32
		fn := func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "transient", r.URL.Path)
				return
			}
			httputil.WriteJSON(w, http.StatusCreated, map[string]int32{"attempt": n})
		}

		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"x":1}`)), userID)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.withJSONIdempotency(rr1, req1, userID, routeHealthWeight, fn)
		if rr1.Code != http.StatusInternalServerError {
			t.Fatalf("1st call status=%d, want 500", rr1.Code)
		}

		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"x":1}`)), userID)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.withJSONIdempotency(rr2, req2, userID, routeHealthWeight, fn)
		if rr2.Code != http.StatusCreated || calls.Load() != 2 {
			t.Fatalf("retry after 5xx failed: status=%d calls=%d", rr2.Code, calls.Load())
		}
	})

	// 6. 2xx response >2 MiB never releases lock and replays compact sentinel JSON.
	t.Run("2xx over 2MiB stores sentinel and preserves lock", func(t *testing.T) {
		key := "huge2xx-" + uuid.NewString()
		var calls atomic.Int32
		huge := bytes.Repeat([]byte("A"), maxCachedResponseBytes+128)
		fn := func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(huge)
		}

		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"h":1}`)), userID)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.withJSONIdempotency(rr1, req1, userID, routeHealthWeight, fn)
		if rr1.Code != http.StatusCreated || rr1.Body.Len() != len(huge) {
			t.Fatalf("1st huge response status=%d len=%d", rr1.Code, rr1.Body.Len())
		}

		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"h":1}`)), userID)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.withJSONIdempotency(rr2, req2, userID, routeHealthWeight, fn)
		if rr2.Code != http.StatusCreated || calls.Load() != 1 || rr2.Header().Get("Idempotency-Replayed") != "true" {
			t.Fatalf("huge replay failed: status=%d calls=%d replayed=%q", rr2.Code, calls.Load(), rr2.Header().Get("Idempotency-Replayed"))
		}
		var sentinel map[string]any
		if err := json.Unmarshal(rr2.Body.Bytes(), &sentinel); err != nil || sentinel["idempotency_replay_truncated"] != true {
			t.Fatalf("unexpected sentinel body: %s", rr2.Body.String())
		}
	})

	// 7. Client disconnect mid-execution completes cleanly via detached context and caches 201!
	t.Run("client disconnect finishes via detached context", func(t *testing.T) {
		key := "disconnect-" + uuid.NewString()
		reqCtx, reqCancel := context.WithCancel(context.Background())
		req1 := httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"d":1}`)).WithContext(reqCtx)
		req1 = withUserCtx(req1, userID)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()

		var sawCtxErr error
		h.withJSONIdempotency(rr1, req1, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
			reqCancel() // simulate client disconnect mid-flight
			time.Sleep(15 * time.Millisecond)
			sawCtxErr = r.Context().Err()
			_, _ = io.ReadAll(r.Body)
			httputil.WriteJSON(w, http.StatusCreated, map[string]string{"detached": "ok"})
		})
		if sawCtxErr != nil {
			t.Fatalf("expected detached execCtx to ignore client disconnect, got %v", sawCtxErr)
		}

		// Subsequent retry immediately receives cached 201!
		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"d":1}`)), userID)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.withJSONIdempotency(rr2, req2, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
			t.Error("retry after detached completion must replay cached 201")
		})
		if rr2.Code != http.StatusCreated || rr2.Header().Get("Idempotency-Replayed") != "true" {
			t.Fatalf("retry after disconnect status=%d replayed=%q", rr2.Code, rr2.Header().Get("Idempotency-Replayed"))
		}
	})

	// 8. Raw BYTEA response storage preserves literal \u0000 JSON escape sequences without Postgres JSONB error.
	t.Run("raw bytea preserves escaped null bytes", func(t *testing.T) {
		key := "nullbyte-" + uuid.NewString()
		rawJSON := []byte(`{"detail":"bad\u0000escape"}`)
		fn := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(rawJSON)
		}

		req1 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"n":1}`)), userID)
		req1.Header.Set("Idempotency-Key", key)
		rr1 := httptest.NewRecorder()
		h.withJSONIdempotency(rr1, req1, userID, routeHealthWeight, fn)
		if rr1.Code != http.StatusBadRequest {
			t.Fatalf("1st status=%d, want 400", rr1.Code)
		}

		req2 := withUserCtx(httptest.NewRequest(http.MethodPost, "/api/v1/health/weight", strings.NewReader(`{"n":1}`)), userID)
		req2.Header.Set("Idempotency-Key", key)
		rr2 := httptest.NewRecorder()
		h.withJSONIdempotency(rr2, req2, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
			t.Error("expected cached replay")
		})
		if rr2.Code != http.StatusBadRequest || rr2.Header().Get("Idempotency-Replayed") != "true" || rr2.Header().Get("Content-Type") != "application/problem+json" {
			t.Fatalf("replay failed: status=%d ct=%q replayed=%q", rr2.Code, rr2.Header().Get("Content-Type"), rr2.Header().Get("Idempotency-Replayed"))
		}
		if !bytes.Equal(rr2.Body.Bytes(), rawJSON) {
			t.Fatalf("raw bytes mismatch: got %q, want %q", rr2.Body.Bytes(), rawJSON)
		}
	})

	// 9. DeleteAPIIdempotencyKey never deletes an already-completed row even with matching claim_token.
	t.Run("delete ignores completed rows", func(t *testing.T) {
		key := "completed-guard-" + uuid.NewString()
		reqHash := strings.Repeat("a", 64)
		claim, err := db.ClaimAPIIdempotencyKey(context.Background(), userID, routeHealthWeight, key, reqHash)
		if err != nil || !claim.Claimed {
			t.Fatalf("claim failed: %v %+v", err, claim)
		}
		ok, err := db.CompleteAPIIdempotencyKey(context.Background(), userID, routeHealthWeight, key, claim.ClaimToken, http.StatusBadRequest, "application/json", []byte(`{"error":"bad"}`))
		if err != nil || !ok {
			t.Fatalf("complete failed: ok=%v err=%v", ok, err)
		}
		if err := db.DeleteAPIIdempotencyKey(context.Background(), userID, routeHealthWeight, key, claim.ClaimToken); err != nil {
			t.Fatalf("delete returned error: %v", err)
		}
		again, err := db.ClaimAPIIdempotencyKey(context.Background(), userID, routeHealthWeight, key, reqHash)
		if err != nil || again.Claimed || again.Status != "completed" {
			t.Fatalf("expected completed row preserved for replay, got claim=%+v err=%v", again, err)
		}
	})
}
