package handler

// Integration coverage is organized by responsibility in
// fusion_merge_integration_*_test.go. The suite helpers and legacy skipped
// smoke test remain here. Database-backed cases require TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── helpers ──────────────────────────────────────────────────────────────────

// hasPositions tells whether a stream carries positions.
func hasPositions(streams []model.StreamPoint) bool {
	return slices.ContainsFunc(streams, func(p model.StreamPoint) bool { return p.Lat != nil && p.Lng != nil })
}

// insertStreams inserts the given stream rows for activityID and, as an import
// does, marks an activity with positions.
func insertStreams(t *testing.T, db *database.DB, activityID string, streams []model.StreamPoint) {
	t.Helper()
	if err := db.InsertStreams(context.Background(), activityID, streams); err != nil {
		t.Fatalf("insertStreams(%s): %v", activityID, err)
	}
	if hasPositions(streams) {
		if _, err := db.Pool.Exec(context.Background(), `UPDATE activities SET has_gps = true WHERE id = $1`, activityID); err != nil {
			t.Fatalf("insertStreams(%s): %v", activityID, err)
		}
	}
}

// ptr* helpers — redeclaring locally so this file compiles independently of
// streams_copyfrom_test.go which lives in the database package, not handler.

// ─── Test 8: Production-data smoke test ───────────────────────────────────────

// TestFusionMerge_ProductionDataSmoke is the psql-equivalent smoke test
// that was used to verify the TEMP-TABLE refactor manually.  It requires
// the production-like UUIDs to be present in the test DB; if they are not,
// it skips gracefully.
//
// Expected results when the UUIDs are present:
//   - GPS stream rows in merged = 24722 (from Garmin source)
//   - Total stream rows in merged = 29000+ (Wahoo contributes power/cadence)
func TestFusionMerge_ProductionDataSmoke(t *testing.T) {
	t.Skip("requires production-like data: " +
		"e0e0e0e0-0004-4000-9000-000000000004 (Garmin 24722 GPS) + " +
		"e0e0e0e0-0005-4000-8000-000000000005 (Wahoo 28783 rows). " +
		"Remove t.Skip when the test DB is loaded with these activities.")

	pool := fusionTestPool(t)
	ctx := context.Background()

	garminID := "e0e0e0e0-0004-4000-9000-000000000004"
	wahooID := "e0e0e0e0-0005-4000-8000-000000000005"

	// Verify both activities exist.
	for _, id := range []string{garminID, wahooID} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil || !exists {
			t.Skipf("production activity %s not found in test DB — skipping smoke test", id)
		}
	}

	db := &database.DB{Pool: pool}

	garminAct, err := db.GetActivity(ctx, garminID)
	if err != nil || garminAct == nil {
		t.Fatalf("GetActivity garmin: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Intentional rollback — smoke test only, no persistence

	merged, err := createMergedActivity(ctx, tx, garminAct)
	if err != nil {
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, merged.ID, garminID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := fusionMergeStreamColumn(ctx, tx, tempName, wahooID, "power_w"); err != nil {
		t.Fatalf("fusionMergeStreamColumn power_w: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, merged.ID); err != nil {
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	var gpsRows, totalRows int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NOT NULL`,
		merged.ID,
	).Scan(&gpsRows); err != nil {
		t.Fatalf("count GPS rows: %v", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`,
		merged.ID,
	).Scan(&totalRows); err != nil {
		t.Fatalf("count total rows: %v", err)
	}

	t.Logf("smoke: GPS rows=%d (want 24722), total rows=%d (want ≥29000)", gpsRows, totalRows)

	const wantGPS = 24722
	if gpsRows != wantGPS {
		t.Errorf("GPS rows: want %d, got %d", wantGPS, gpsRows)
	}
	if totalRows < 29000 {
		t.Errorf("total rows: want ≥29000, got %d", totalRows)
	}
}

func TestFusionMerge_WorkshopUsesEarliestStart(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: fusionTestPool(t)}
	owner := insertTestUser(t, db.Pool)
	early := insertMinimalActivity(t, db, owner)
	late := insertMinimalActivity(t, db, owner)
	var gear string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike') RETURNING id`, owner).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if err := db.AssignManualActivityGear(ctx, owner, late, gear); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []database.WorkshopChange{
		{Kind: "takeover", At: at, Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, request); err != nil {
		t.Fatal(err)
	}
	// The recording that carries the gear starts with the first confirmed
	// status. The other one, and so the merged activity, starts a second before.
	start := at.Add(-time.Second)
	setFusionTestWindows(t, db, start, early)
	setFusionTestWindows(t, db, at, late)
	insertStreams(t, db, early, []model.StreamPoint{{Time: start, HeartRate: new(int16(115))}, {Time: at, HeartRate: new(int16(116))}})
	insertStreams(t, db, late, []model.StreamPoint{{Time: at, PowerW: new(int16(135))}, {Time: at.Add(time.Second), PowerW: new(int16(140))}})
	body, _ := json.Marshal(FusionMergeRequest{GroupID: mergeTestGroup(t, db, owner, []string{early, late}), Sources: []string{early, late}, FieldMap: map[string]string{"hr": early, "power": late}, GearSource: &late})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, owner))
	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, r)
	var response fusionMergeResponse
	if rr.Code != http.StatusCreated || json.Unmarshal(rr.Body.Bytes(), &response) != nil || len(response.Warnings) == 0 {
		t.Fatalf("merge response %d: %s", rr.Code, rr.Body)
	}
	var proposed bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_assignment_reviews
 WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 AND started_at=$4 AND source='fusion')
 AND NOT EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2)`, owner, response.ID, gear, start).Scan(&proposed); err != nil || !proposed {
		t.Fatalf("proposed at final start %t: %v", proposed, err)
	}
}

// Align the synthetic activities with their fixed-date streams.
func setFusionTestWindows(t *testing.T, db *database.DB, start time.Time, ids ...string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET started_at=$1, ended_at=$2 WHERE id=ANY($3::uuid[])`, start, start.Add(30*time.Minute), ids); err != nil {
		t.Fatal(err)
	}
}
