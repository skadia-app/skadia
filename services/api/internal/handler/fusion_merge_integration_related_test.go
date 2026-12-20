package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── Related-Tables Union-Copy ─────────────────────────────────

// TestRelatedTablesUnionCopy verifies related-tables copy semantics.
//
// Setup:
//
//	Activity A: 1 photo (hash="hash-a"), 2 geo_tags (osm_id=100 + osm_id=200), 1 privacy_section
//	Activity B: 1 photo (hash="hash-b"), 2 geo_tags (osm_id=200 + osm_id=300), 1 privacy_section
//
// Fuse A+B → merged M. Assertions:
//
//	M.photos              == 2  (hash-a from A, hash-b from B; no collision by file_hash)
//	M.geo_tags            == 3  (osm_id 100 + 200 + 300; dedup by osm_id — 200 appears in both but counts once)
//	M.privacy_sections    == 2  (no dedup — one per source, duplicates harmless)
//	A.photos, B.photos    == 1 each (sources not cannibalized)
//	A.geo_tags, B.geo_tags== 2 each (sources not cannibalized)
func TestRelatedTablesUnionCopy(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	// We need a privacy_zone to insert privacy_sections (FK constraint).
	// center is a PostGIS Point geometry (SRID 4326).
	var privacyZoneID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO user_privacy_zones (user_id, name, center, radius_m)
		 VALUES ($1, 'test-zone', ST_SetSRID(ST_MakePoint(11.0, 47.0), 4326), 200)
		 RETURNING id`,
		userID,
	).Scan(&privacyZoneID); err != nil {
		t.Fatalf("insert privacy_zone: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM user_privacy_zones WHERE id = $1`, privacyZoneID) //nolint:errcheck
	})

	// Insert 1 photo per source with distinct file_hashes.
	insertTestPhoto := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 1024, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo for %s: %v", activityID, err)
		}
	}

	insertTestPhoto(t, actA, "hash-a")
	insertTestPhoto(t, actB, "hash-b")

	// Insert geo_tags: A gets node 100 + node 200, B gets node 200 + way 200.
	// Node 200 overlaps and is dedup'd; way 200 is a different OSM object with
	// the same number and must be kept.
	insertTestGeoTag := func(t *testing.T, activityID, osmType string, osmID int64) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
			 VALUES ($1, 'summit', 'Test Peak', $2, $3)`,
			activityID, osmType, osmID,
		); err != nil {
			t.Fatalf("insert geo_tag (%s%d) for %s: %v", osmType, osmID, activityID, err)
		}
	}

	insertTestGeoTag(t, actA, "N", 100)
	insertTestGeoTag(t, actA, "N", 200)
	insertTestGeoTag(t, actB, "N", 200) // overlapping OSM object — should be dedup'd
	insertTestGeoTag(t, actB, "W", 200) // same number, different OSM object — kept

	// Insert 1 privacy_section per source.
	insertTestPrivacySection := func(t *testing.T, activityID string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_privacy_sections (activity_id, privacy_zone_id)
			 VALUES ($1, $2)`,
			activityID, privacyZoneID,
		); err != nil {
			t.Fatalf("insert privacy_section for %s: %v", activityID, err)
		}
	}

	insertTestPrivacySection(t, actA)
	insertTestPrivacySection(t, actB)

	// Create the merged activity (mimics createMergedActivity's INSERT-SELECT).
	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true
		 FROM activities WHERE id = $2`,
		mergedID, actA,
	); err != nil {
		t.Fatalf("insert merged activity: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, mergedID) //nolint:errcheck
	})

	// Run the related-tables union-copy inside a transaction (mirrors the real merge TX).
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	sources := []string{actA, actB}
	if err := copyRelatedTablesUnion(ctx, tx, mergedID, sources, actA /*metadataSourceID*/, userID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyRelatedTablesUnion: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// ── Assertions ────────────────────────────────────────────────────────────

	countRows := func(t *testing.T, table, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE activity_id = $1`, table), activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count %s for %s: %v", table, activityID, err)
		}
		return n
	}

	// Merged activity assertions.
	if got := countRows(t, "activity_photos", mergedID); got != 2 {
		t.Errorf("merged photos: want 2, got %d", got)
	}
	if got := countRows(t, "activity_geo_tags", mergedID); got != 3 {
		t.Errorf("merged geo_tags: want 3 (dedup by osm_type+osm_id — node 200 counted once, way 200 kept), got %d", got)
	}
	if got := countRows(t, "activity_privacy_sections", mergedID); got != 2 {
		t.Errorf("merged privacy_sections: want 2 (no dedup), got %d", got)
	}

	// Photos are reassigned (UPDATE activity_id) from sources to merged.
	// Sources lose their direct photo link — they are hidden after merge anyway (parent_id set).
	if got := countRows(t, "activity_photos", actA); got != 0 {
		t.Errorf("source A photos after merge: want 0 (reassigned to merged), got %d", got)
	}
	if got := countRows(t, "activity_photos", actB); got != 0 {
		t.Errorf("source B photos after merge: want 0 (reassigned to merged), got %d", got)
	}

	// geo_tags and privacy_sections are INSERT-copied (not reassigned), so sources retain originals.
	if got := countRows(t, "activity_geo_tags", actA); got != 2 {
		t.Errorf("source A geo_tags after merge: want 2 (union-copied, not cannibalized), got %d", got)
	}
	if got := countRows(t, "activity_geo_tags", actB); got != 2 {
		t.Errorf("source B geo_tags after merge: want 2 (union-copied, not cannibalized), got %d", got)
	}

	t.Logf("related-tables union-copy: photos=2 (reassigned) geo_tags=3 (dedup) privacy_sections=2 — OK")
}

// ─── copyRelatedTablesUnion partial-failure rollback ─────────────────────────

// TestCopyRelatedTablesUnionPartialFailureRollsBack covers rollback when
// copyRelatedTablesUnion errors are fatal (return err instead of
// slog.Warn), so the caller (applyFusionTxExtras) rolls back the TX on failure.
//
// Strategy: inject a TxFactory that wraps the real pgx.Tx with a mockTx that
// returns an error when the SQL touches "activity_photos" — the first Exec inside
// copyRelatedTablesUnion (UPDATE activity_photos …).  This simulates a partial
// failure mid-union and verifies the TX is fully rolled back.
//
// Three assertions:
//  1. No merged activity row exists after the failed merge (TX rolled back).
//  2. Source photos and geo_tags are intact — sources not partially modified.
//  3. A clean retry without the injected error succeeds (201).
func TestCopyRelatedTablesUnionPartialFailureRollsBack(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 1, 9, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, db, base, actA, actB)
	lat, lng := new(47.5), new(11.0)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(130))},
		{Time: base.Add(time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(132))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(200))},
		{Time: base.Add(time.Second), Lat: lat, Lng: lng, PowerW: new(int16(205))},
	})

	// Insert 1 photo per source.
	insertP := func(activityID, hash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'pf-test.jpg', 'image/jpeg', 512, $3)`,
			userID, activityID, hash,
		); err != nil {
			t.Fatalf("insertP %s: %v", hash, err)
		}
	}
	insertP(actA, "pf-hash-a")
	insertP(actB, "pf-hash-b")

	// Insert 1 geo_tag per source.
	insertG := func(activityID string, osmID int64) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_geo_tags (activity_id, category, name, osm_id)
			 VALUES ($1, 'peak', 'PF Test Peak', $2)`,
			activityID, osmID,
		); err != nil {
			t.Fatalf("insertG osm=%d: %v", osmID, err)
		}
	}
	insertG(actA, 9901)
	insertG(actB, 9902)

	countPhotos := func(activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("countPhotos %s: %v", activityID, err)
		}
		return n
	}
	countGeoTags := func(activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_geo_tags WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("countGeoTags %s: %v", activityID, err)
		}
		return n
	}
	activityExists := func(id string) bool {
		t.Helper()
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil {
			t.Fatalf("activityExists %s: %v", id, err)
		}
		return exists
	}

	// Pre-condition checks.
	if n := countPhotos(actA); n != 1 {
		t.Fatalf("pre: actA photos want 1 got %d", n)
	}
	if n := countPhotos(actB); n != 1 {
		t.Fatalf("pre: actB photos want 1 got %d", n)
	}
	if n := countGeoTags(actA); n != 1 {
		t.Fatalf("pre: actA geo_tags want 1 got %d", n)
	}
	if n := countGeoTags(actB); n != 1 {
		t.Fatalf("pre: actB geo_tags want 1 got %d", n)
	}

	// Build the request body used for both the failing and the clean attempt.
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	doFusion := func(h *Handler) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
			strings.NewReader(reqBodyStr))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, r)
		return rr
	}

	// ── Attempt 1: injection enabled ─────────────────────────────────────────

	// TxFactory injects a mockTx that fails when SQL touches "activity_photos".
	// This is the first Exec inside copyRelatedTablesUnion (UPDATE activity_photos …).
	injectedErr := fmt.Errorf("injected: activity_photos update failure")
	hFailing := &Handler{
		DB: db,
		TxFactory: func(txCtx context.Context) (pgx.Tx, error) {
			realTx, err := db.Pool.Begin(txCtx)
			if err != nil {
				return nil, err
			}
			return &mockTx{
				Tx:          realTx,
				shouldFail:  sqlContains("activity_photos"),
				injectedErr: injectedErr,
			}, nil
		},
	}

	rr1 := doFusion(hFailing)

	// The merge must have failed (500 — injection hit before any commit).
	if rr1.Code == http.StatusCreated {
		t.Fatalf("attempt-1: expected failure (5xx), got 201 — injection did not fire")
	}
	if rr1.Code < 500 {
		t.Fatalf("attempt-1: expected 5xx status, got %d — body: %s", rr1.Code, rr1.Body.String())
	}

	// ── Assertion 1: no merged activity row ───────────────────────────────────
	// Extract the merged ID from the body if it was accidentally written, or scan
	// for any activity created after the test started that is not actA or actB.
	var unexpectedMergedID string
	rows, err := pool.Query(ctx,
		`SELECT id FROM activities WHERE user_id = $1 AND id NOT IN ($2, $3)`,
		userID, actA, actB,
	)
	if err != nil {
		t.Fatalf("query for unexpected merged activities: %v", err)
	}
	for rows.Next() {
		if err := rows.Scan(&unexpectedMergedID); err != nil {
			t.Fatalf("scan merged id: %v", err)
		}
		t.Errorf("assertion 1 FAILED: unexpected activity %s exists after failed merge", unexpectedMergedID)
	}
	rows.Close()
	if unexpectedMergedID != "" {
		t.FailNow()
	}

	// ── Assertion 2: source photo + geo_tag references intact ─────────────────
	if n := countPhotos(actA); n != 1 {
		t.Errorf("assertion 2 FAILED: actA photos: want 1 got %d (TX rollback missing)", n)
	}
	if n := countPhotos(actB); n != 1 {
		t.Errorf("assertion 2 FAILED: actB photos: want 1 got %d (TX rollback missing)", n)
	}
	if n := countGeoTags(actA); n != 1 {
		t.Errorf("assertion 2 FAILED: actA geo_tags: want 1 got %d", n)
	}
	if n := countGeoTags(actB); n != 1 {
		t.Errorf("assertion 2 FAILED: actB geo_tags: want 1 got %d", n)
	}
	// Verify photos still point to their original activities (not reassigned to any merged ID).
	var photoActA, photoActB string
	if err := pool.QueryRow(ctx,
		`SELECT activity_id FROM activity_photos WHERE file_hash = 'pf-hash-a'`,
	).Scan(&photoActA); err != nil {
		t.Fatalf("read photo activity_id for actA: %v", err)
	}
	if photoActA != actA {
		t.Errorf("assertion 2 FAILED: actA photo reassigned to %s (expected %s)", photoActA, actA)
	}
	if err := pool.QueryRow(ctx,
		`SELECT activity_id FROM activity_photos WHERE file_hash = 'pf-hash-b'`,
	).Scan(&photoActB); err != nil {
		t.Fatalf("read photo activity_id for actB: %v", err)
	}
	if photoActB != actB {
		t.Errorf("assertion 2 FAILED: actB photo reassigned to %s (expected %s)", photoActB, actB)
	}

	// ── Assertion 3: clean retry succeeds ─────────────────────────────────────
	hClean := &Handler{DB: db} // no TxFactory — uses real Pool.Begin
	rr2 := doFusion(hClean)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("assertion 3 FAILED: clean retry got %d — body: %s", rr2.Code, rr2.Body.String())
	}

	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr2.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode clean merge response: %v", err)
	}
	if !activityExists(mergeResp.ID) {
		t.Errorf("assertion 3 FAILED: merged activity %s not found after clean retry", mergeResp.ID)
	}

	t.Logf("TestCopyRelatedTablesUnionPartialFailureRollsBack: "+
		"injection fired (5xx=%d), rollback verified (no leaked activity), "+
		"clean retry succeeded (201, merged=%s)", rr1.Code, mergeResp.ID)
}
