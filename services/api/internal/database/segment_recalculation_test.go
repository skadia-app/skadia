package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSeedSegmentRecalculationRunUsesActivityTimeVersion(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Seed Activity-Time Version")
	cutover := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, `
		UPDATE segment_versions
		SET valid_until_at = $2
		WHERE id = $1
	`, versionID, cutover); err != nil {
		t.Fatalf("bound v1: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (
			segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		VALUES (
			$1, 2,
			ST_GeomFromText('LINESTRING(20 50, 20.01 50.01)', 4326),
			ST_StartPoint(ST_GeomFromText('LINESTRING(20 50, 20.01 50.01)', 4326)),
			ST_EndPoint(ST_GeomFromText('LINESTRING(20 50, 20.01 50.01)', 4326)),
			CURRENT_DATE, $2, $3, 'editor_asserted', 'course_gps_v1', 1, NOW()
		)
	`, segmentID, userID, cutover); err != nil {
		t.Fatalf("insert v2: %v", err)
	}
	if err := db.RebuildSegmentCourseEligibilityProjection(ctx, segmentID); err != nil {
		t.Fatalf("rebuild eligibility projection: %v", err)
	}
	activityAt := time.Date(2025, 1, 15, 8, 0, 0, 0, time.UTC)
	insertSegmentRecalculationActivityTrack(t, db, userID, activityAt)

	runID, total, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentUser(userID),
		OperationID: "activity-time-version-" + uuid.NewString(),
	}, "test activity-time active version", nil)
	if err != nil {
		t.Fatalf("SeedSegmentRecalculationRun: %v", err)
	}
	if runID == "" || total != 1 {
		t.Fatalf("runID/total = %q/%d, want one queued activity", runID, total)
	}
}

// After a change of the segment, a run covers exactly those whose activities are
// matched against it. A single user gets a run with only the own activities.
func TestSegmentRecalculationAudience(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	guestID, strangerID := insertObjectAccessTestUser(t, db), insertObjectAccessTestUser(t, db)
	segmentID, versionID := insertVersioningTestSegment(t, db, ownerID, "Audience")
	if err := db.RebuildSegmentCourseEligibilityProjection(t.Context(), segmentID); err != nil {
		t.Fatalf("rebuild eligibility projection: %v", err)
	}
	startedAt := time.Date(2025, 4, 1, 8, 0, 0, 0, time.UTC)
	names := map[string]string{ownerID: "owner", guestID: "guest", strangerID: "stranger"}
	for userID := range names {
		activityID := insertVersioningTestActivity(t, db, userID, startedAt)
		insertSegmentRecalculationEffort(t, db, segmentID, versionID, activityID, userID, startedAt, "audience-"+userID, 60)
	}
	scope, err := db.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		Grants:      []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guestID, Permission: "view"}},
	})
	if err != nil {
		t.Fatalf("share: %v", err)
	}
	withdrawn, err := db.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		Grants:      []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guestID, Permission: "view"}},
	})
	if err != nil {
		t.Fatalf("share: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE object_access_grants SET revoked_at = NOW() WHERE access_scope_id = $1`, withdrawn.ID); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	for name, tc := range map[string]struct {
		visibility string
		scopeID    *string
		audience   SegmentRecalculationAudience
		want       string
	}{
		"private":              {visibility: "private", audience: SegmentViewers, want: "[owner]"},
		"shared":               {visibility: "shared", scopeID: &scope.ID, audience: SegmentViewers, want: "[guest owner]"},
		"no longer shared":     {visibility: "shared", scopeID: &withdrawn.ID, audience: SegmentViewers, want: "[owner]"},
		"public":               {visibility: "public", audience: SegmentViewers, want: "[guest owner stranger]"},
		"one user of a public": {visibility: "public", audience: SegmentUser(guestID), want: "[guest]"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := db.Pool.Exec(t.Context(), `UPDATE segments SET visibility = $2, access_scope_id = $3 WHERE id = $1`, segmentID, tc.visibility, tc.scopeID); err != nil {
				t.Fatal(err)
			}
			runID, total, err := db.SeedSegmentRecalculationRun(t.Context(), ownerID, SegmentRecalculationScope{
				SegmentID: segmentID, Audience: tc.audience, OperationID: uuid.NewString(),
			}, name, nil)
			if err != nil {
				t.Fatalf("SeedSegmentRecalculationRun: %v", err)
			}
			rows, err := db.Pool.Query(t.Context(), `SELECT user_id::text FROM segment_recalculation_run_activities WHERE run_id = $1`, runID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var userID string
				err := row.Scan(&userID)
				return names[userID], err
			})
			if err != nil {
				t.Fatal(err)
			}
			if total != len(got) {
				t.Errorf("total of %d for %d activities", total, len(got))
			}
			// Rides that other tests left near the course belong to a public run.
			got = slices.DeleteFunc(got, func(name string) bool { return name == "" })
			slices.Sort(got)
			if fmt.Sprint(got) != tc.want {
				t.Errorf("run of %v, want %s", got, tc.want)
			}
		})
	}
	if _, _, err := db.SeedSegmentRecalculationRun(t.Context(), ownerID, SegmentRecalculationScope{
		SegmentID: segmentID, OperationID: uuid.NewString(),
	}, "no audience", nil); !errors.Is(err, ErrSegmentValidation) {
		t.Errorf("run without an audience: %v, want ErrSegmentValidation", err)
	}
}

// Server processes of an earlier version give up a run whose generation is not
// the one of its segment.
func TestSegmentRecalculationRunCarriesGeneration(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	for name, want := range map[string]int64{"without state": 0, "with state": 7} {
		t.Run(name, func(t *testing.T) {
			segmentID, _ := insertVersioningTestSegment(t, db, userID, "Generation "+name)
			if want > 0 {
				if _, err := db.Pool.Exec(t.Context(), `INSERT INTO segment_recalculation_segment_state (segment_id, generation) VALUES ($1, $2)`, segmentID, want); err != nil {
					t.Fatal(err)
				}
			}
			runID, _, err := db.SeedSegmentRecalculationRun(t.Context(), userID, SegmentRecalculationScope{
				SegmentID: segmentID, Audience: SegmentUser(userID), OperationID: uuid.NewString(),
			}, name, nil)
			if err != nil {
				t.Fatalf("SeedSegmentRecalculationRun: %v", err)
			}
			var got int64
			if err := db.Pool.QueryRow(t.Context(), `SELECT generation FROM segment_recalculation_runs WHERE id = $1`, runID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("generation %d, want %d", got, want)
			}
		})
	}
}

// Runs over own activities only show numbers and are processed first. All others
// show none.
func TestRunOverActivitiesOfOthersShowsNoNumbers(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	guestID := insertObjectAccessTestUser(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, ownerID, "Numbers")
	if err := db.RebuildSegmentCourseEligibilityProjection(t.Context(), segmentID); err != nil {
		t.Fatalf("rebuild eligibility projection: %v", err)
	}
	insertVersioningTestActivity(t, db, guestID, time.Date(2025, 4, 1, 8, 0, 0, 0, time.UTC))
	scope, err := db.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		Grants:      []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guestID, Permission: "view"}},
	})
	if err != nil {
		t.Fatalf("share: %v", err)
	}
	for _, tc := range []struct {
		name, visibility string
		scopeID          *string
		actorID          string
		audience         SegmentRecalculationAudience
		ownRide          bool
		shown            int64
	}{
		{name: "shared, only a ride of the guest", visibility: "shared", scopeID: &scope.ID, actorID: ownerID, audience: SegmentViewers},
		{name: "public, only a ride of the guest", visibility: "public", actorID: ownerID, audience: SegmentViewers},
		{name: "request of the guest", visibility: "public", actorID: guestID, audience: SegmentUser(guestID), shown: 1},
		{name: "private, changed by an admin", visibility: "private", actorID: guestID, audience: SegmentViewers, ownRide: true},
		{name: "private", visibility: "private", actorID: ownerID, audience: SegmentViewers, ownRide: true, shown: 1},
		{name: "public, also an own ride", visibility: "public", actorID: ownerID, audience: SegmentViewers, ownRide: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ownRide {
				activityID := insertVersioningTestActivity(t, db, ownerID, time.Date(2025, 4, 2, 8, 0, 0, 0, time.UTC))
				t.Cleanup(func() {
					if err := db.DeleteActivity(context.Background(), ownerID, activityID); err != nil {
						t.Errorf("DeleteActivity: %v", err)
					}
				})
			}
			if _, err := db.Pool.Exec(t.Context(), `UPDATE segments SET visibility = $2, access_scope_id = $3 WHERE id = $1`, segmentID, tc.visibility, tc.scopeID); err != nil {
				t.Fatal(err)
			}
			runID, total, err := db.SeedSegmentRecalculationRun(t.Context(), tc.actorID, SegmentRecalculationScope{
				SegmentID: segmentID, Audience: tc.audience, OperationID: uuid.NewString(),
			}, tc.name, map[string]any{"visibility": "user_visible"})
			if err != nil || total == 0 {
				t.Fatalf("run with %d activities, %v", total, err)
			}
			jobs, err := db.ListActiveSegmentRecalculationJobs(t.Context(), tc.actorID)
			if err != nil {
				t.Fatalf("ListActiveSegmentRecalculationJobs: %v", err)
			}
			i := slices.IndexFunc(jobs, func(job BackgroundJob) bool { return job.ID == runID })
			if i < 0 {
				t.Fatal("the run is not listed")
			}
			if jobs[i].ProgressTotal != tc.shown || jobs[i].ProgressCurrent != 0 {
				t.Errorf("progress %d of %d, want 0 of %d", jobs[i].ProgressCurrent, jobs[i].ProgressTotal, tc.shown)
			}
		})
	}
	// The first run is over the activities of all viewers, the third is not.
	claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), "test-worker", time.Minute)
	if err != nil || claim == nil {
		t.Fatalf("claim = %v, %v", claim, err)
	}
	var reason string
	if err := db.Pool.QueryRow(t.Context(), `SELECT reason FROM segment_recalculation_runs WHERE id = $1`, claim.RunID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != "request of the guest" {
		t.Errorf("claimed an activity of %q first, want the run of a single user", reason)
	}
}

// Runs on segments of others stay when an account is deleted. Nothing in them
// names the account.
func TestRecalculationRunDoesNotNameDeletedUser(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	guestID := insertObjectAccessTestUser(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, ownerID, "Deleted Account")
	runID, _, err := db.SeedSegmentRecalculationRun(t.Context(), guestID, SegmentRecalculationScope{
		SegmentID: segmentID, Audience: SegmentUser(guestID), OperationID: uuid.NewString(),
	}, "manual segment recompute", nil)
	if err != nil {
		t.Fatalf("SeedSegmentRecalculationRun: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, guestID); err != nil {
		t.Fatalf("delete the account: %v", err)
	}
	var run string
	if err := db.Pool.QueryRow(t.Context(), `SELECT row_to_json(r)::text FROM segment_recalculation_runs r WHERE id = $1`, runID).Scan(&run); err != nil {
		t.Fatalf("load the run: %v", err)
	}
	if strings.Contains(run, guestID) {
		t.Errorf("the run still names the account: %s", run)
	}
}

// A request on its own and a step that changes the segment first and asks for
// the recalculation at its end wait for each other, one after the other.
func TestSeedSegmentRecalculationRunWaitsForSegmentChange(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Seed Lock Order")
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	scope := SegmentRecalculationScope{SegmentID: segmentID, Audience: SegmentUser(userID), OperationID: uuid.NewString(), FromAt: &from}
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM segments WHERE id = $1 FOR UPDATE`, segmentID); err != nil {
		t.Fatalf("lock the segment: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := db.SeedSegmentRecalculationRun(t.Context(), userID, scope, "on its own", nil)
		done <- err
	}()
	waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
	if _, _, err := seedSegmentRecalculationRunTx(t.Context(), tx, userID, scope, "after a change", uuid.NewString(), []byte("{}")); err != nil {
		t.Fatalf("seed at the end of a change: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("SeedSegmentRecalculationRun: %v", err)
	}
}

// waitForBlockedBackend returns once a transaction waits for the one of the
// connection blocker, and names the connection that waits.
func waitForBlockedBackend(t *testing.T, db *DB, blocker uint32) uint32 {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var blocked uint32
		if err := db.Pool.QueryRow(t.Context(), `
			SELECT COALESCE((SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) LIMIT 1), 0)
		`, int32(blocker)).Scan(&blocked); err != nil { //nolint:gosec // a process ID
			t.Fatalf("look for a waiting transaction: %v", err)
		}
		if blocked != 0 {
			return blocked
		}
	}
	t.Fatal("nothing waits for the first transaction")
	return 0
}

func TestSeedSegmentRecalculationRunCoalescesEquivalentReasonAcrossOperations(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Seed Coalesce Operation")
	from := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	until := from.Add(24 * time.Hour)
	// A run without activities is finished at once and would not be shared.
	insertVersioningTestActivity(t, db, userID, from.Add(time.Hour))
	if err := db.RebuildSegmentCourseEligibilityProjection(ctx, segmentID); err != nil {
		t.Fatalf("rebuild eligibility projection: %v", err)
	}

	firstID, firstTotal, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentUser(userID),
		OperationID: "coalesce-first-" + uuid.NewString(),
		FromAt:      &from,
		UntilAt:     &until,
	}, "geometry_update", nil)
	if err != nil {
		t.Fatalf("SeedSegmentRecalculationRun first: %v", err)
	}
	secondID, secondTotal, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentUser(userID),
		OperationID: "coalesce-second-" + uuid.NewString(),
		FromAt:      &from,
		UntilAt:     &until,
	}, "geometry_update", nil)
	if err != nil {
		t.Fatalf("SeedSegmentRecalculationRun second: %v", err)
	}
	if firstTotal != 1 || secondID != firstID || secondTotal != firstTotal {
		t.Fatalf("second run = %s/%d, want coalesced %s/%d", secondID, secondTotal, firstID, firstTotal)
	}
	var runCount int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*)::int
		FROM segment_recalculation_runs
		WHERE segment_id = $1
		  AND reason = 'geometry_update'
		  AND requested_from_at = $2
		  AND requested_until_at = $3
	`, segmentID, from, until).Scan(&runCount); err != nil {
		t.Fatalf("count coalesced runs: %v", err)
	}
	if runCount != 1 {
		t.Fatalf("coalesced run count = %d, want 1", runCount)
	}
}

func TestRecomputeSegmentActivitySupersedesInsteadOfDeletes(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Supersede Replace")
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 1, 9, 0, 0, 0, time.UTC))
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	startedAt := time.Date(2025, 5, 1, 9, 10, 0, 0, time.UTC)
	oldIdentity := "test-replacement-" + uuid.NewString()
	oldID := insertSegmentRecalculationEffort(t, db, segmentID, versionID, activityID, userID, startedAt, oldIdentity, 60)

	newEffort := testSegmentRecalculationEffort(segmentID, versionID, activityID, userID, startedAt, oldIdentity, 55)
	result, err := replaceTestEfforts(ctx, db, activityID, userID, segmentID, &runID, newEffort)
	if err != nil {
		t.Fatalf("replace the effort: %v", err)
	}
	if result.Superseded != 1 || result.Inserted != 1 {
		t.Fatalf("result = %#v, want one superseded and one inserted", result)
	}

	var activeCount int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*)
		FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL
	`, segmentID, activityID).Scan(&activeCount); err != nil {
		t.Fatalf("count active efforts: %v", err)
	}
	if activeCount != 1 {
		t.Fatalf("active efforts = %d, want 1", activeCount)
	}

	var reason string
	var replacementID string
	var supersededRunID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT superseded_reason, superseded_by_effort_id::text, superseded_by_recalculation_run_id::text
		FROM segment_efforts
		WHERE id = $1
	`, oldID).Scan(&reason, &replacementID, &supersededRunID); err != nil {
		t.Fatalf("load superseded effort: %v", err)
	}
	if reason != "recalculated_replaced" || replacementID == "" || supersededRunID != runID {
		t.Fatalf("old effort reason/replacement/run = %q/%q/%q", reason, replacementID, supersededRunID)
	}
}

func TestRecomputeSegmentActivityCanSupersedeToNoReplacement(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Supersede Removed")
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 2, 9, 0, 0, 0, time.UTC))
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	oldID := insertSegmentRecalculationEffort(t, db, segmentID, versionID, activityID, userID, time.Date(2025, 5, 2, 9, 10, 0, 0, time.UTC), "test-removed-"+uuid.NewString(), 60)

	result, err := replaceTestEfforts(ctx, db, activityID, userID, segmentID, &runID)
	if err != nil {
		t.Fatalf("replace the effort: %v", err)
	}
	if result.Superseded != 1 || result.Inserted != 0 {
		t.Fatalf("result = %#v, want one superseded and zero inserted", result)
	}

	var activeCount int
	var reason string
	var replacementID *string
	if err := db.Pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM segment_efforts WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL),
			superseded_reason,
			superseded_by_effort_id::text
		FROM segment_efforts
		WHERE id = $3
	`, segmentID, activityID, oldID).Scan(&activeCount, &reason, &replacementID); err != nil {
		t.Fatalf("load removed effort: %v", err)
	}
	if activeCount != 0 || reason != "recalculated_removed" || replacementID != nil {
		t.Fatalf("active/reason/replacement = %d/%q/%v", activeCount, reason, replacementID)
	}
}

func TestSegmentRecalculationRunFailureLeavesOldEffortsActive(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Supersede Rollback")
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 3, 9, 0, 0, 0, time.UTC))
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	startedAt := time.Date(2025, 5, 3, 9, 10, 0, 0, time.UTC)
	identity := "test-rollback-" + uuid.NewString()
	oldID := insertSegmentRecalculationEffort(t, db, segmentID, versionID, activityID, userID, startedAt, identity, 60)

	badEffort := testSegmentRecalculationEffort(segmentID, uuid.NewString(), activityID, userID, startedAt, identity, 55)
	if _, err := replaceTestEfforts(ctx, db, activityID, userID, segmentID, &runID, badEffort); err == nil {
		t.Fatal("replacing the effort succeeded with invalid segment version, want error")
	}

	var active bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT superseded_at IS NULL
		FROM segment_efforts
		WHERE id = $1
	`, oldID).Scan(&active); err != nil {
		t.Fatalf("load old effort active state: %v", err)
	}
	if !active {
		t.Fatal("old effort was superseded despite failed replacement insert")
	}
}

func TestSegmentRecalculationRunResumeSkipsCompletedActivities(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Claim Skip Completed")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	completedActivityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 4, 9, 0, 0, 0, time.UTC))
	queuedActivityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 4, 10, 0, 0, 0, time.UTC))
	insertSegmentRecalculationRunActivity(t, db, runID, completedActivityID, userID, "completed", nil)
	insertSegmentRecalculationRunActivity(t, db, runID, queuedActivityID, userID, "queued", nil)

	claim, err := db.ClaimNextSegmentRecalculationActivity(ctx, "test-worker", time.Minute)
	if err != nil {
		t.Fatalf("ClaimNextSegmentRecalculationActivity: %v", err)
	}
	if claim == nil || claim.ActivityID != queuedActivityID {
		t.Fatalf("claim = %#v, want queued activity %s", claim, queuedActivityID)
	}
}

func TestSegmentRecalculationRunClaimsOnlyQueuedOrStaleRunning(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Claim Stale Running")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	freshActivityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 5, 9, 0, 0, 0, time.UTC))
	staleActivityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 5, 10, 0, 0, 0, time.UTC))
	futureClaimUntil := time.Now().UTC().Add(time.Hour)
	pastClaimUntil := time.Now().UTC().Add(-time.Hour)
	insertSegmentRecalculationRunActivity(t, db, runID, freshActivityID, userID, "running", &futureClaimUntil)
	insertSegmentRecalculationRunActivity(t, db, runID, staleActivityID, userID, "running", &pastClaimUntil)

	claim, err := db.ClaimNextSegmentRecalculationActivity(ctx, "test-worker", time.Minute)
	if err != nil {
		t.Fatalf("ClaimNextSegmentRecalculationActivity: %v", err)
	}
	if claim == nil || claim.ActivityID != staleActivityID {
		t.Fatalf("claim = %#v, want stale running activity %s", claim, staleActivityID)
	}
}

func TestReleasedSegmentRecalculationActivityIsClaimedAgain(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Release Claim")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 5, 9, 0, 0, 0, time.UTC))
	insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)

	claim := func() *SegmentRecalculationActivityClaim {
		t.Helper()
		c, err := db.ClaimNextSegmentRecalculationActivity(ctx, "test-worker", time.Hour)
		if err != nil {
			t.Fatalf("ClaimNextSegmentRecalculationActivity: %v", err)
		}
		return c
	}
	first := claim()
	if first == nil || claim() != nil {
		t.Fatalf("first claim = %#v, want the activity claimed once", first)
	}
	if err := db.ReleaseSegmentRecalculationActivity(ctx, *first); err != nil {
		t.Fatal(err)
	}
	second := claim()
	if second == nil || second.ActivityID != activityID {
		t.Fatalf("claim after release = %#v, want %s", second, activityID)
	}
	var attempts int
	if err := db.Pool.QueryRow(ctx, `SELECT attempt_count FROM segment_recalculation_run_activities WHERE run_id = $1`, runID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Errorf("%d attempts, want the released one not to count", attempts)
	}
	// A late release of the first claim must not take the second one away.
	if err := db.ReleaseSegmentRecalculationActivity(ctx, *first); err != nil {
		t.Fatal(err)
	}
	if again := claim(); again != nil {
		t.Fatalf("claim after a stale release = %#v, want none", again)
	}
}

func TestSegmentRecalculationRunsOfImportsWaitForOthers(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 5, 9, 0, 0, 0, time.UTC))

	importedID, _ := insertVersioningTestSegment(t, db, userID, "Imported First")
	importRunID := insertSegmentRecalculationRun(t, db, importedID, userID)
	insertSegmentRecalculationRunActivity(t, db, importRunID, activityID, userID, "queued", nil)
	if _, err := db.Pool.Exec(ctx, `
		UPDATE segment_recalculation_runs
		SET metadata = jsonb_build_object('source', $2::text, $3::text, true), created_at = NOW() - INTERVAL '1 hour'
		WHERE id = $1`, importRunID, SegmentImportRunSource, segmentRunOwnActivitiesKey); err != nil {
		t.Fatalf("mark import run: %v", err)
	}
	editedID, _ := insertVersioningTestSegment(t, db, userID, "Edited Later")
	editRunID := insertSegmentRecalculationRun(t, db, editedID, userID)
	insertSegmentRecalculationRunActivity(t, db, editRunID, activityID, userID, "queued", nil)

	for _, want := range []string{editRunID, importRunID} {
		claim, err := db.ClaimNextSegmentRecalculationActivity(ctx, "test-worker", time.Minute)
		if err != nil {
			t.Fatalf("ClaimNextSegmentRecalculationActivity: %v", err)
		}
		if claim == nil || claim.RunID != want {
			t.Fatalf("claim = %#v, want run %s", claim, want)
		}
	}
}

func TestSegmentRecalculationRefreshDue(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := t.Context()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Refresh Due")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
	insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
	t.Cleanup(func() { clearPendingSegmentRecalculationRuns(t, db) })

	for _, tc := range []struct {
		status            string
		open              bool
		processed, failed int
		want              bool
	}{
		{"running", true, 1, 0, false},
		{"running", true, 0, 1, false},
		{"running", true, segmentRecalculationRefreshEvery, 0, true},
		{"running", true, segmentRecalculationRefreshEvery - 1, 1, true},
		{"running", true, segmentRecalculationRefreshEvery, 1, false},
		// Finishing the run refreshes the segment.
		{"running", false, segmentRecalculationRefreshEvery, 0, false},
		// Ended by a process of an earlier version.
		{"completed", false, segmentRecalculationRefreshEvery + 1, 0, true},
		{"obsolete", true, 1, 0, true},
	} {
		if _, err := db.Pool.Exec(ctx, `
			UPDATE segment_recalculation_runs
			SET status = $2, processed_activities = $3, failed_activities = $4, total_activities = $3::int + $4::int
			WHERE id = $1`, runID, tc.status, tc.processed, tc.failed); err != nil {
			t.Fatalf("set run progress: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `
			UPDATE segment_recalculation_run_activities SET status = CASE WHEN $2 THEN 'queued' ELSE 'completed' END
			WHERE run_id = $1`, runID, tc.open); err != nil {
			t.Fatalf("set activity: %v", err)
		}
		due, err := db.SegmentRecalculationRefreshDue(ctx, runID)
		if err != nil {
			t.Fatalf("SegmentRecalculationRefreshDue: %v", err)
		}
		if due != tc.want {
			t.Errorf("%s (open: %t) after %d processed and %d failed activities: due = %v, want %v", tc.status, tc.open, tc.processed, tc.failed, due, tc.want)
		}
	}
}

func TestFailSegmentRecalculationActivity(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Fail Finalize")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
	insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)

	claim, err := db.ClaimNextSegmentRecalculationActivity(ctx, "test-worker", time.Minute)
	if err != nil {
		t.Fatalf("ClaimNextSegmentRecalculationActivity: %v", err)
	}
	if claim == nil {
		t.Fatal("claim = nil, want queued activity")
	}
	if err := db.FailSegmentRecalculationActivity(ctx, *claim); err != nil {
		t.Fatalf("FailSegmentRecalculationActivity: %v", err)
	}

	var runStatus, errorCode, errorMessage string
	var failedActivities int
	if err := db.Pool.QueryRow(ctx, `
		SELECT r.status, r.failed_activities, ra.error_code, ra.error_message
		FROM segment_recalculation_runs r
		JOIN segment_recalculation_run_activities ra ON ra.run_id = r.id
		WHERE r.id = $1 AND ra.activity_id = $2
	`, runID, activityID).Scan(&runStatus, &failedActivities, &errorCode, &errorMessage); err != nil {
		t.Fatalf("load failed run: %v", err)
	}
	if runStatus != "running" || failedActivities != 1 || errorCode != "activity_failed" {
		t.Fatalf("run status/failed/code = %q/%d/%q", runStatus, failedActivities, errorCode)
	}
	if errorMessage != "activity recalculation failed" {
		t.Fatalf("error message = %q, want redacted generic message", errorMessage)
	}
}

// A step that changes the segment adds a run while an earlier one stores the
// efforts of an activity: one waits for the other.
func TestSegmentChangeWaitsForRecalculatedActivity(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Claim Lock Order")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	startedAt := time.Date(2025, 5, 7, 9, 0, 0, 0, time.UTC)
	activityID := insertVersioningTestActivity(t, db, userID, startedAt)
	insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
	claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), "test-worker", time.Minute)
	if err != nil || claim == nil {
		t.Fatalf("ClaimNextSegmentRecalculationActivity = %v, %v", claim, err)
	}
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := LockSegmentEffortReplacementTx(t.Context(), tx, activityID, userID); err != nil {
		t.Fatalf("LockSegmentEffortReplacementTx: %v", err)
	}
	if _, err := lockSegmentRecalculationActivityTx(t.Context(), tx, *claim); err != nil {
		t.Fatalf("lockSegmentRecalculationActivityTx: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := db.SeedSegmentRecalculationRun(t.Context(), userID, SegmentRecalculationScope{
			SegmentID: segmentID, Audience: SegmentUser(userID), OperationID: uuid.NewString(),
		}, "after a change", nil)
		done <- err
	}()
	waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
	effort := testSegmentRecalculationEffort(segmentID, versionID, activityID, userID, startedAt, "lock-order", 60)
	result, err := SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(t.Context(), tx, activityID, userID, []string{segmentID},
		[]*model.SegmentEffort{effort}, nil, &claim.RunID)
	if err != nil {
		t.Fatalf("store the effort: %v", err)
	}
	if err := endSegmentRecalculationActivityTx(t.Context(), tx, *claim, segmentRecalculationOutcome{status: "completed", efforts: result}); err != nil {
		t.Fatalf("endSegmentRecalculationActivityTx: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("SeedSegmentRecalculationRun: %v", err)
	}
}

func TestListActiveSegmentRecalculationJobsOnlyShowsUserVisibleRuns(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Visible Recalc Job")
	visibleID, _, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentUser(userID),
		OperationID: "visible-job-" + uuid.NewString(),
	}, "visible job", map[string]any{"visibility": "user_visible", "entity_name": "Visible Recalc Job"})
	if err != nil {
		t.Fatalf("SeedSegmentRecalculationRun visible: %v", err)
	}
	if _, _, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentUser(userID),
		OperationID: "hidden-job-" + uuid.NewString(),
	}, "hidden job", nil); err != nil {
		t.Fatalf("SeedSegmentRecalculationRun hidden: %v", err)
	}

	jobs, err := db.ListActiveSegmentRecalculationJobs(ctx, userID)
	if err != nil {
		t.Fatalf("ListActiveSegmentRecalculationJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != visibleID || jobs[0].JobType != "segment_recalculation" {
		t.Fatalf("jobs = %#v, want exactly visible segment recalculation job %s", jobs, visibleID)
	}
}

// Runs that may cover the activities of others are listed with rounded times, runs
// over own activities with their own ones.
func TestListedSegmentRecalculationTimes(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	otherID := insertTestUser(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Listed times")
	activityOf := map[string]string{}
	for i, owner := range []string{userID, otherID} {
		activityOf[owner] = insertVersioningTestActivity(t, db, owner, time.Date(2025, 5, 6, 9+i, 0, 0, 0, time.UTC))
	}
	everyone, own, older := new(false), new(true), (*bool)(nil)
	for _, tc := range []struct {
		name                   string
		own                    *bool // as marked in the metadata
		created, started, done int   // seconds ago, 0 for never
		status                 string
		failedFor              string // owner of the failed activity
		wantStatus             string // empty if not listed
		wantStarted, wantDone  int
	}{
		{"new", everyone, 1, 0, 0, "queued", "", "running", 1, 0},
		{"just ended", everyone, 2, 1, 1, "completed", "", "running", 2, 0},
		{"just failed", everyone, 2, 1, 1, "failed", "", "running", 2, 0},
		{"still working", everyone, 60, 50, 0, "running", "", "running", 60, 0},
		{"ended in the first step", everyone, 60, 59, 58, "completed", "", "completed", 60, 50},
		{"ended in the third step", everyone, 60, 50, 37, "completed", "", "completed", 60, 30},
		{"ended in the running step", everyone, 57, 50, 3, "completed", "", "running", 57, 0},
		{"without a mark", older, 60, 50, 37, "completed", "", "completed", 60, 30},
		{"refresh failed", everyone, 60, 50, 37, "failed", "", "failed", 60, 30},
		{"own activity failed", everyone, 60, 50, 37, "failed", userID, "failed", 60, 30},
		{"other activity failed", everyone, 60, 50, 37, "failed", otherID, "completed", 60, 30},
		{"listed until the rounded end is old", everyone, 306, 305, 305, "completed", "", "completed", 306, 296},
		{"no longer listed", everyone, 320, 319, 319, "completed", "", "", 0, 0},
		{"own activities", own, 5, 4, 3, "completed", "", "completed", 4, 3},
		{"own activities, failed", own, 60, 50, 37, "failed", userID, "failed", 50, 37},
		{"no own activities", own, 5, 0, 5, "completed", "", "completed", 5, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
			failed := 0
			if tc.failedFor != "" {
				failed = 1
				insertSegmentRecalculationRunActivity(t, db, runID, activityOf[tc.failedFor], tc.failedFor, "failed", nil)
			}
			var now time.Time
			if err := db.Pool.QueryRow(t.Context(), `
				UPDATE segment_recalculation_runs
				SET status = $2, created_at = NOW() - make_interval(secs => $3),
				    started_at = NOW() - make_interval(secs => NULLIF($4, 0)), completed_at = NOW() - make_interval(secs => NULLIF($5, 0)),
				    failed_activities = $6,
				    metadata = jsonb_strip_nulls(jsonb_build_object('visibility', 'user_visible', $7::text, $8::boolean))
				WHERE id = $1 RETURNING NOW()`,
				runID, tc.status, tc.created, tc.started, tc.done, failed, segmentRunOwnActivitiesKey, tc.own).Scan(&now); err != nil {
				t.Fatal(err)
			}
			jobs, err := db.ListActiveSegmentRecalculationJobs(t.Context(), userID)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(jobs, func(job BackgroundJob) bool { return job.ID == runID })
			if i < 0 {
				if tc.wantStatus != "" {
					t.Error("the run is not listed")
				}
				return
			}
			job := jobs[i]
			done := 0
			if job.FinishedAt != nil {
				done = int(now.Sub(*job.FinishedAt).Seconds())
			}
			if started := int(now.Sub(job.StartedAt).Seconds()); job.Status != tc.wantStatus || started != tc.wantStarted || done != tc.wantDone {
				t.Errorf("listed as %s, started %d s and ended %d s ago; want %q, %d and %d", job.Status, started, done, tc.wantStatus, tc.wantStarted, tc.wantDone)
			}
		})
	}
}

// The worker that ends the last activity finishes the run, whatever happened to
// the other activities, and the progress reaches the total.
func TestSegmentRecalculationRunIsFinishedAfterItsLastActivity(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	completed := segmentRecalculationOutcome{status: "completed", efforts: SegmentEffortSupersedeResult{Superseded: 1, Inserted: 2}}
	skipped := segmentRecalculationOutcome{status: "skipped", errorCode: segmentRecalculationSkipNotVisible}
	failed := segmentRecalculationOutcome{status: "failed", errorCode: "activity_failed"}
	for _, tc := range []struct {
		name                 string
		endedByOther         bool
		outcomes             []segmentRecalculationOutcome
		status               string
		processed, failedNum int
	}{
		{"skipped first", false, []segmentRecalculationOutcome{skipped, completed}, "completed", 2, 0},
		{"skipped last", false, []segmentRecalculationOutcome{completed, skipped}, "completed", 2, 0},
		{"failed first", false, []segmentRecalculationOutcome{failed, completed}, "failed", 1, 1},
		{"failed first, then skipped", false, []segmentRecalculationOutcome{failed, skipped}, "failed", 1, 1},
		{"replaced meanwhile", true, []segmentRecalculationOutcome{failed}, "obsolete", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segmentID, _ := insertVersioningTestSegment(t, db, userID, "Run "+tc.name)
			runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
			for i := range tc.outcomes {
				activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9+i, 0, 0, 0, time.UTC))
				insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
			}
			for i, outcome := range tc.outcomes {
				claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), fmt.Sprintf("worker-%d", i+1), time.Minute)
				if err != nil || claim == nil || claim.RunID != runID {
					t.Fatalf("claim %d = %#v, %v", i, claim, err)
				}
				if tc.endedByOther {
					if _, err := db.Pool.Exec(t.Context(), `UPDATE segment_recalculation_runs SET status = 'obsolete', completed_at = NOW() WHERE id = $1`, runID); err != nil {
						t.Fatal(err)
					}
				}
				end := func() error {
					return pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
						if _, err := lockSegmentRecalculationActivityTx(t.Context(), tx, *claim); err != nil {
							return err
						}
						return endSegmentRecalculationActivityTx(t.Context(), tx, *claim, outcome)
					})
				}
				if err := end(); err != nil {
					t.Fatalf("end activity %d: %v", i, err)
				}
				// The run cannot be finished before its last activity.
				if i+1 < len(tc.outcomes) {
					if err := db.FinishSegmentRecalculation(t.Context(), runID, true); err != nil {
						t.Fatal(err)
					}
				}
				// A second end of the same activity must not count again.
				if err := end(); !errors.Is(err, ErrSegmentValidation) {
					t.Fatalf("end activity %d again: %v, want ErrSegmentValidation", i, err)
				}
			}
			finishing := func(workerID string, want bool) {
				t.Helper()
				finish, err := db.ClaimProcessedSegmentRecalculation(t.Context(), runID, workerID)
				if err != nil || (finish != nil) != want || (want && *finish != SegmentRecalculationFinish{RunID: runID, SegmentID: segmentID}) {
					t.Errorf("claim of %s for finishing = %+v, %v; want one: %t", workerID, finish, err, want)
				}
			}
			finishing("worker-0", false)
			finishing(fmt.Sprintf("worker-%d", len(tc.outcomes)), !tc.endedByOther)
			if err := db.FinishSegmentRecalculation(t.Context(), runID, false); err != nil {
				t.Fatal(err)
			}
			finishing(fmt.Sprintf("worker-%d", len(tc.outcomes)), false)
			// An ended run stays as it is.
			if err := db.FinishSegmentRecalculation(t.Context(), runID, true); err != nil {
				t.Fatal(err)
			}
			var status string
			var processed, failedNum, open int
			if err := db.Pool.QueryRow(t.Context(), `
				SELECT status, processed_activities, failed_activities,
				       (SELECT count(*) FROM segment_recalculation_run_activities WHERE run_id = r.id AND status IN ('queued', 'running'))
				FROM segment_recalculation_runs r WHERE id = $1`, runID).Scan(&status, &processed, &failedNum, &open); err != nil {
				t.Fatal(err)
			}
			if status != tc.status || processed != tc.processed || failedNum != tc.failedNum || open != 0 {
				t.Errorf("run = %s, %d processed, %d failed, %d open; want %s, %d, %d, 0", status, processed, failedNum, open, tc.status, tc.processed, tc.failedNum)
			}
		})
	}
}

// While one worker stores the efforts of an activity, another one claims the
// next activity of the same run.
func TestClaimDoesNotWaitForStoredActivityOfTheSameRun(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Claim Beside Writer")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	for hour := 9; hour < 11; hour++ {
		activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, hour, 0, 0, 0, time.UTC))
		insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
	}
	first, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), "first", time.Minute)
	if err != nil || first == nil {
		t.Fatalf("first claim = %v, %v", first, err)
	}
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := lockSegmentRecalculationActivityTx(t.Context(), tx, *first); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	second, err := db.ClaimNextSegmentRecalculationActivity(ctx, "second", time.Minute)
	if err != nil || second == nil || second.RunID != runID || second.ActivityID == first.ActivityID {
		t.Fatalf("claim beside the first = %#v, %v; want the other activity of the run", second, err)
	}
}

// Processes of an earlier version lock the whole run while they store efforts.
// What is left of it then counts as waiting and not as done.
func TestLockedRunIsWaiting(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	waits := func(want bool) {
		t.Helper()
		if waiting, err := db.SegmentRecalculationActivityWaiting(t.Context()); err != nil || waiting != want {
			t.Fatalf("waiting = %t, %v; want %t", waiting, err, want)
		}
	}
	waits(false)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Locked Run")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
	insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM segment_recalculation_runs WHERE id = $1 FOR UPDATE`, runID); err != nil {
		t.Fatal(err)
	}
	if claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), "test-worker", time.Minute); err != nil || claim != nil {
		t.Fatalf("claim in a locked run = %#v, %v", claim, err)
	}
	waits(true)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), "test-worker", time.Minute); err != nil || claim == nil {
		t.Fatalf("claim after the lock = %#v, %v", claim, err)
	}
	waits(false)
}

func insertSegmentRecalculationRun(t *testing.T, db *DB, segmentID, userID string) string {
	t.Helper()
	runID := uuid.NewString()
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO segment_recalculation_segment_state (segment_id, generation)
		VALUES ($1, 1)
		ON CONFLICT (segment_id) DO UPDATE
			SET generation = 1,
			    updated_at = NOW()
	`, segmentID); err != nil {
		t.Fatalf("insert recalculation state: %v", err)
	}
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO segment_recalculation_runs (
			id, segment_id, actor_user_id, operation_key_hash, idempotency_key,
			generation, reason
		)
		VALUES ($1, $2, $3, $4, $5, 1, 'test recalculation')
	`, runID, segmentID, userID, "test-operation-"+runID, "test-idempotency-"+runID); err != nil {
		t.Fatalf("insert recalculation run: %v", err)
	}
	return runID
}

func clearPendingSegmentRecalculationRuns(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `
		UPDATE segment_recalculation_run_activities
		SET status = 'completed'
		WHERE status IN ('queued', 'running')
	`); err != nil {
		t.Fatalf("clear pending recalculation activities: %v", err)
	}
	if _, err := db.Pool.Exec(context.Background(), `
		UPDATE segment_recalculation_runs
		SET status = 'completed',
		    completed_at = NOW()
		WHERE status IN ('queued', 'running')
	`); err != nil {
		t.Fatalf("clear pending recalculation runs: %v", err)
	}
}

func insertSegmentRecalculationRunActivity(t *testing.T, db *DB, runID, activityID, userID, status string, claimedUntil *time.Time) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO segment_recalculation_run_activities (
			run_id, activity_id, user_id, status, claim_token, claimed_until
		)
		VALUES ($1, $2, $3, $4, CASE WHEN $5::timestamptz IS NULL THEN NULL ELSE gen_random_uuid() END, $5)
	`, runID, activityID, userID, status, claimedUntil); err != nil {
		t.Fatalf("insert recalculation run activity: %v", err)
	}
}

// replaceTestEfforts replaces the current efforts of an activity on a segment.
func replaceTestEfforts(ctx context.Context, db *DB, activityID, userID, segmentID string, runID *string, efforts ...*model.SegmentEffort) (result SegmentEffortSupersedeResult, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID); err != nil {
			return err
		}
		result, err = SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx, tx, activityID, userID, []string{segmentID}, efforts, nil, runID)
		return err
	})
	return result, err
}

func insertSegmentRecalculationEffort(t *testing.T, db *DB, segmentID, versionID, activityID, userID string, startedAt time.Time, identity string, elapsed int) string {
	t.Helper()
	effort := testSegmentRecalculationEffort(segmentID, versionID, activityID, userID, startedAt, identity, elapsed)
	if err := db.InsertSegmentEffort(context.Background(), effort); err != nil {
		t.Fatalf("insert segment effort: %v", err)
	}
	var id string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT id
		FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND match_identity_key = $3 AND superseded_at IS NULL
	`, segmentID, activityID, identity).Scan(&id); err != nil {
		t.Fatalf("lookup segment effort: %v", err)
	}
	return id
}

func insertSegmentRecalculationActivityTrack(t *testing.T, db *DB, userID string, startedAt time.Time) string {
	t.Helper()
	ctx := context.Background()
	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, sub_type, is_electric, is_indoor, is_virtual, title, started_at, file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'cycling', '', false, false, false, 'Segment Recalculation Activity', $3, $4, 'private', 'complete')
	`, activityID, userID, startedAt, "segment-recalculation-track-"+activityID); err != nil {
		t.Fatalf("insert recalculation activity: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES (
			$1,
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			ST_Envelope(ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326)),
			2
		)
	`, activityID); err != nil {
		t.Fatalf("insert recalculation activity track: %v", err)
	}
	return activityID
}

func testSegmentRecalculationEffort(segmentID, versionID, activityID, userID string, startedAt time.Time, identity string, elapsed int) *model.SegmentEffort {
	return &model.SegmentEffort{
		SegmentID:                      segmentID,
		SegmentVersionID:               versionID,
		ActivityID:                     activityID,
		UserID:                         userID,
		StartedAt:                      startedAt,
		ElapsedTimeS:                   elapsed,
		SportType:                      "cycling",
		SubType:                        "mountain",
		MatchingContractKey:            "course_gps_v1",
		MatchingContractVersion:        1,
		MatchSourceType:                "platform_activity",
		MatchSourceID:                  activityID,
		MatchIdentityKey:               identity,
		LeaderboardSportType:           "cycling",
		LeaderboardSubType:             "mountain",
		LeaderboardEquipmentClass:      "unspecified",
		LeaderboardAssistClass:         "none",
		LeaderboardIndoorPolicyState:   "outdoor",
		LeaderboardVirtualPolicyState:  "real",
		LeaderboardElectricPolicyState: "none",
		LeaderboardDirection:           "forward",
		LeaderboardVersionPolicyKey:    "legacy_segment_wide",
		LeaderboardContractKey:         "course_gps_v1",
		LeaderboardContractVersion:     1,
		ActivityTraitBucketKey:         "cycling:mountain",
		EligibilityPolicyKey:           courseEligibilityPolicyKey,
		EligibilityPolicyVersion:       courseEligibilityPolicyVersion,
		EligibilitySourceHash:          "test-segment-recalculation",
		InLeaderboard:                  true,
	}
}
