package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

func groupRefreshTestDB(t *testing.T) *DB {
	t.Helper()
	return &DB{Pool: testdb.Open(t)}
}

func insertGroupRefreshTestUser(t *testing.T, db *DB) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "grp_refresh_"+userID[:8], "grp_refresh_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func insertGroupRefreshTestGear(t *testing.T, db *DB, userID string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Test Bike', 'bike', 'bike')`,
		id, userID,
	); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	return id
}

// insertGroupRefreshTestActivity inserts a GPS activity with a synthetic track
// and assigns it to gearID as primary gear.
func insertGroupRefreshTestActivity(t *testing.T, db *DB, userID, gearID string, startedAt time.Time, distanceM float64, elapsedS int) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at,
		                        distance_m, moving_time_s, elapsed_time_s, has_gps)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6, $6, true)`,
		id, userID, startedAt, startedAt.Add(time.Duration(elapsedS)*time.Second), distanceM, elapsedS,
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES (
			$1,
			ST_GeomFromText('LINESTRING(0 0, 0.001 0.001, 0.002 0.002)', 4326),
			ST_GeomFromText('LINESTRING(0 0, 0.002 0.002)', 4326),
			ST_Envelope(ST_GeomFromText('LINESTRING(0 0, 0.002 0.002)', 4326)),
			3
		)`, id,
	); err != nil {
		t.Fatalf("insert activity track: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'user')`,
		userID, id, gearID,
	); err != nil {
		t.Fatalf("insert gear assignment: %v", err)
	}
	return id
}

type groupRefreshFixture struct {
	userID      string
	gearA       string
	gearB       string
	primaryID   string
	secondaryID string
	groupID     string
}

// setupGroupRefreshFixture creates a two-member group whose members use
// different gear, then brings gear totals and heatmap rows into the state a
// grouped secondary has: excluded from its gear totals and without heatmap rows.
func setupGroupRefreshFixture(t *testing.T, db *DB) groupRefreshFixture {
	t.Helper()
	ctx := context.Background()
	f := groupRefreshFixture{userID: insertGroupRefreshTestUser(t, db)}
	f.gearA = insertGroupRefreshTestGear(t, db, f.userID)
	f.gearB = insertGroupRefreshTestGear(t, db, f.userID)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	f.primaryID = insertGroupRefreshTestActivity(t, db, f.userID, f.gearA, base, 20000, 3600)
	f.secondaryID = insertGroupRefreshTestActivity(t, db, f.userID, f.gearB, base.Add(time.Minute), 19000, 3500)

	group, err := db.CreateRecordingGroup(ctx, f.userID, []string{f.primaryID, f.secondaryID}, f.primaryID, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	f.groupID = group.ID

	if got := activitySecondaryFlag(t, db, f.secondaryID); !got {
		t.Fatalf("secondary is_group_secondary = false after grouping, want true")
	}
	for _, gearID := range []string{f.gearA, f.gearB} {
		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
			t.Fatalf("initial gear refresh: %v", err)
		}
	}
	for _, id := range []string{f.primaryID, f.secondaryID} {
		if err := db.RebuildActivityHeatmapAtomic(ctx, f.userID, id); err != nil {
			t.Fatalf("initial heatmap rebuild: %v", err)
		}
	}
	if n := heatmapLineCount(t, db, f.secondaryID); n != 0 {
		t.Fatalf("secondary heatmap rows before dissolve = %d, want 0", n)
	}
	if n := heatmapLineCount(t, db, f.primaryID); n == 0 {
		t.Fatalf("primary heatmap rows before dissolve = 0, want > 0")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 0 || count != 0 {
		t.Fatalf("secondary gear totals before dissolve = %v m / %d, want 0 / 0", dist, count)
	}
	return f
}

// applyCountingChanges does for the user's pending changes what the
// counting_refresh job does for gear totals and heatmap rows.
func applyCountingChanges(t *testing.T, db *DB, userID string) {
	t.Helper()
	ctx := t.Context()
	batch, err := db.LoadCountingBatch(ctx, userID, 500)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := db.StaleHeatmapActivities(ctx, userID, batch.ActivityIDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range stale {
		if err := db.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RefreshCountingGear(ctx, userID, batch); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishCountingBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
}

func activitySecondaryFlag(t *testing.T, db *DB, activityID string) bool {
	t.Helper()
	var v bool
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT is_group_secondary FROM activities WHERE id = $1`, activityID,
	).Scan(&v); err != nil {
		t.Fatalf("load is_group_secondary: %v", err)
	}
	return v
}

func heatmapLineCount(t *testing.T, db *DB, activityID string) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM heatmap_lines WHERE activity_id = $1`, activityID,
	).Scan(&n); err != nil {
		t.Fatalf("count heatmap lines: %v", err)
	}
	return n
}

func gearTotals(t *testing.T, db *DB, gearID string) (float64, int) {
	t.Helper()
	var dist float64
	var count int
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT total_distance_m, total_activities FROM gear WHERE id = $1`, gearID,
	).Scan(&dist, &count); err != nil {
		t.Fatalf("load gear totals: %v", err)
	}
	return dist, count
}

func TestDissolveRecordingGroup_RefreshesGearTotalsAndHeatmap(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	if err := db.DissolveRecordingGroup(ctx, f.userID, f.groupID); err != nil {
		t.Fatalf("DissolveRecordingGroup: %v", err)
	}
	applyCountingChanges(t, db, f.userID)

	var groups int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM recording_groups WHERE id = $1`, f.groupID).Scan(&groups); err != nil {
		t.Fatalf("count groups: %v", err)
	}
	if groups != 0 {
		t.Fatalf("group still exists after dissolve")
	}
	if activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("former secondary still flagged as group secondary")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 19000 || count != 1 {
		t.Fatalf("former secondary gear totals = %v m / %d, want 19000 / 1", dist, count)
	}
	if dist, count := gearTotals(t, db, f.gearA); dist != 20000 || count != 1 {
		t.Fatalf("primary gear totals = %v m / %d, want 20000 / 1", dist, count)
	}
	if heatmapLineCount(t, db, f.secondaryID) == 0 {
		t.Fatal("no heatmap restore of former secondary")
	}
	if n := heatmapLineCount(t, db, f.primaryID); n == 0 {
		t.Fatalf("primary lost its heatmap rows after dissolve")
	}
}

func TestDissolveRecordingGroup_RejectsOtherOwner(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)
	otherUserID := insertGroupRefreshTestUser(t, db)

	err := db.DissolveRecordingGroup(ctx, otherUserID, f.groupID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("DissolveRecordingGroup by other user: err = %v, want ErrNotFound", err)
	}

	var groups int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM recording_groups WHERE id = $1`, f.groupID).Scan(&groups); err != nil {
		t.Fatalf("count groups: %v", err)
	}
	if groups != 1 {
		t.Fatalf("group removed by other user")
	}
	if !activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("secondary flag cleared by other user")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 0 || count != 0 {
		t.Fatalf("gear totals changed by other user: %v m / %d", dist, count)
	}
	if n := heatmapLineCount(t, db, f.secondaryID); n != 0 {
		t.Fatalf("heatmap rows rebuilt by other user: %d", n)
	}
}

func TestDissolveRecordingGroup_LeavesOtherUsersGearUntouched(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	// Another user's stored totals must stay as they are.
	otherUserID := insertGroupRefreshTestUser(t, db)
	otherGear := insertGroupRefreshTestGear(t, db, otherUserID)
	if _, err := db.Pool.Exec(ctx,
		`UPDATE gear SET total_distance_m = 123, total_activities = 7 WHERE id = $1`, otherGear,
	); err != nil {
		t.Fatalf("seed other gear totals: %v", err)
	}

	if err := db.DissolveRecordingGroup(ctx, f.userID, f.groupID); err != nil {
		t.Fatalf("DissolveRecordingGroup: %v", err)
	}
	applyCountingChanges(t, db, f.userID)
	if dist, count := gearTotals(t, db, otherGear); dist != 123 || count != 7 {
		t.Fatalf("other user's gear totals changed: %v m / %d", dist, count)
	}
}

func TestDissolveRecordingGroup_NotFound(t *testing.T) {
	db := groupRefreshTestDB(t)
	userID := insertGroupRefreshTestUser(t, db)
	if err := db.DissolveRecordingGroup(context.Background(), userID, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSetRecordingGroupPrimary_RefreshesGearTotalsAndHeatmap(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	if err := db.SetRecordingGroupPrimary(ctx, f.userID, f.groupID, f.secondaryID); err != nil {
		t.Fatalf("SetRecordingGroupPrimary: %v", err)
	}
	applyCountingChanges(t, db, f.userID)

	if activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("new primary still flagged as group secondary")
	}
	if !activitySecondaryFlag(t, db, f.primaryID) {
		t.Fatalf("old primary not flagged as group secondary")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 19000 || count != 1 {
		t.Fatalf("new primary gear totals = %v m / %d, want 19000 / 1", dist, count)
	}
	if dist, count := gearTotals(t, db, f.gearA); dist != 0 || count != 0 {
		t.Fatalf("old primary gear totals = %v m / %d, want 0 / 0", dist, count)
	}
	if heatmapLineCount(t, db, f.secondaryID) == 0 {
		t.Fatal("no heatmap restore of new primary")
	}
	// A demoted primary keeps its heatmap rows; frequency counting per group
	// is handled separately (#181).
	if n := heatmapLineCount(t, db, f.primaryID); n == 0 {
		t.Fatalf("demoted primary lost its heatmap rows")
	}
}

func TestSetRecordingGroupPrimaryAuto_RefreshesGearTotals(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	// Make the secondary the rule's choice: it covers the most time.
	if _, err := db.Pool.Exec(ctx,
		`UPDATE activities SET ended_at = started_at + INTERVAL '20 hours' WHERE id = $1`, f.secondaryID,
	); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRecordingGroupPrimaryAuto(ctx, f.userID, f.groupID); err != nil {
		t.Fatalf("SetRecordingGroupPrimaryAuto: %v", err)
	}
	applyCountingChanges(t, db, f.userID)
	if dist, count := gearTotals(t, db, f.gearB); dist != 19000 || count != 1 {
		t.Fatalf("new primary gear totals = %v m / %d, want 19000 / 1", dist, count)
	}
	if dist, count := gearTotals(t, db, f.gearA); dist != 0 || count != 0 {
		t.Fatalf("old primary gear totals = %v m / %d, want 0 / 0", dist, count)
	}
}

func TestSetRecordingGroupPrimaryRefreshesChildOnlyGear(t *testing.T) {
	db := groupRefreshTestDB(t)
	for _, tc := range []struct {
		name         string
		dissolve     bool
		fusionSource bool
	}{
		{name: "primary_switch"},
		{name: "fused_source_primary_switch", fusionSource: true},
		{name: "dissolve", dissolve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			userID := insertGroupRefreshTestUser(t, db)
			type recording struct {
				parentID, legID, gearID string
				distance                float64
			}
			insertRecording := func(distance float64) recording {
				t.Helper()
				r := recording{parentID: uuid.NewString(), legID: uuid.NewString(), gearID: insertGroupRefreshTestGear(t, db, userID), distance: distance}
				if _, err := db.Pool.Exec(ctx, `
					INSERT INTO activities (id, user_id, sport_type, started_at, parent_id, distance_m)
					VALUES ($1, $2, 'multisport', now(), NULL, $4), ($3, $2, 'cycling', now(), $1, $4)`,
					r.parentID, userID, r.legID, r.distance); err != nil {
					t.Fatalf("insert recording and leg: %v", err)
				}
				if _, err := db.Pool.Exec(ctx, `
					INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
					VALUES ($1, $2, $3, 'primary', 'user')`, userID, r.legID, r.gearID); err != nil {
					t.Fatalf("assign gear to leg: %v", err)
				}
				return r
			}
			primary, secondary := insertRecording(25000), insertRecording(19000)
			group, err := db.CreateRecordingGroup(ctx, userID, []string{primary.parentID, secondary.parentID}, primary.parentID, "")
			if err != nil {
				t.Fatalf("create recording group: %v", err)
			}

			if tc.fusionSource {
				// A fusion keeps its sources in the group, and its membership
				// entry stays when a source is chosen as the visible primary again.
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key)
                    VALUES ($1, $2, $3, 'hr')`, userID, primary.parentID, secondary.parentID); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}

			assertState := func(r recording, wantSecondary bool) {
				t.Helper()
				if got := activitySecondaryFlag(t, db, r.parentID); got != wantSecondary {
					t.Errorf("recording %s secondary = %t, want %t", r.parentID, got, wantSecondary)
				}
				var wantDistance float64
				var wantCount int
				if !wantSecondary {
					wantDistance, wantCount = r.distance, 1
				}
				if dist, count := gearTotals(t, db, r.gearID); dist != wantDistance || count != wantCount {
					t.Errorf("gear used only by leg %s totals = %v m / %d, want %v m / %d", r.legID, dist, count, wantDistance, wantCount)
				}
				var linked bool
				if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
					SELECT 1 FROM activities a JOIN activity_gear_assignments aga
					  ON aga.activity_id = a.id AND aga.user_id = a.user_id
					WHERE a.id = $1 AND a.user_id = $2 AND a.parent_id = $3 AND aga.gear_id = $4)`,
					r.legID, userID, r.parentID, r.gearID).Scan(&linked); err != nil || !linked {
					t.Errorf("leg %s parent and gear assignment preserved = %t, err = %v", r.legID, linked, err)
				}
			}
			// Seed the persisted totals once. The mutation must refresh them itself.
			for _, r := range []recording{primary, secondary} {
				if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, r.gearID); err != nil {
					t.Fatalf("seed leg gear totals: %v", err)
				}
			}
			assertState(primary, false)
			assertState(secondary, true)

			if tc.dissolve {
				if err := db.DissolveRecordingGroup(ctx, userID, group.ID); err != nil {
					t.Fatalf("dissolve recording group: %v", err)
				}
			} else if err := db.SetRecordingGroupPrimary(ctx, userID, group.ID, secondary.parentID); err != nil {
				t.Fatalf("switch recording group primary: %v", err)
			}
			applyCountingChanges(t, db, userID)
			assertState(primary, !tc.dissolve)
			assertState(secondary, false)
		})
	}
}

func TestSetRecordingGroupPrimary_RejectsOtherOwner(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)
	otherUserID := insertGroupRefreshTestUser(t, db)

	err := db.SetRecordingGroupPrimary(ctx, otherUserID, f.groupID, f.secondaryID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRecordingGroupPrimary by other user: err = %v, want ErrNotFound", err)
	}
	if !activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("secondary flag changed by other user")
	}
}

func TestDeleteActivity_RefreshesRemainingGroupMember(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	// Deleting the primary drops the group below two members; the membership
	// trigger dissolves it and clears the remaining member's secondary flag.
	if err := db.DeleteActivity(ctx, f.userID, f.primaryID); err != nil {
		t.Fatalf("DeleteActivity: %v", err)
	}
	applyCountingChanges(t, db, f.userID)

	if activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("remaining member still flagged as group secondary")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 19000 || count != 1 {
		t.Fatal("no gear refresh of remaining member")
	}
	if heatmapLineCount(t, db, f.secondaryID) == 0 {
		t.Fatal("no heatmap restore of remaining member")
	}
}

func TestDeleteActivities_RefreshesRemainingGroupMember(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	deleted, err := db.DeleteActivities(ctx, f.userID, []string{f.primaryID})
	if err != nil {
		t.Fatalf("DeleteActivities: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	applyCountingChanges(t, db, f.userID)

	if activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("remaining member still flagged as group secondary")
	}
	if dist, count := gearTotals(t, db, f.gearB); dist != 19000 || count != 1 {
		t.Fatal("no gear refresh of remaining member")
	}
	if heatmapLineCount(t, db, f.secondaryID) == 0 {
		t.Fatal("no heatmap restore of remaining member")
	}
}

func TestSetRecordingGroupPrimary_RejectsNonMember(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)
	outsider := insertGroupRefreshTestActivity(t, db, f.userID, f.gearA,
		time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC), 1000, 600)

	err := db.SetRecordingGroupPrimary(ctx, f.userID, f.groupID, outsider)
	if !errors.Is(err, ErrNotGroupMember) {
		t.Fatalf("err = %v, want ErrNotGroupMember", err)
	}
}

func TestDissolveRecordingGroup_FusionLockBusy(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder tx: %v", err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`,
		dbutil.AdvisoryLockKey("fusion:"+f.userID)); err != nil {
		t.Fatalf("hold fusion lock: %v", err)
	}

	if err := db.DissolveRecordingGroup(ctx, f.userID, f.groupID); !errors.Is(err, ErrFusionOperationInProgress) {
		t.Fatalf("DissolveRecordingGroup err = %v, want ErrFusionOperationInProgress", err)
	}
	if err := db.SetRecordingGroupPrimary(ctx, f.userID, f.groupID, f.secondaryID); !errors.Is(err, ErrFusionOperationInProgress) {
		t.Fatalf("SetRecordingGroupPrimary err = %v, want ErrFusionOperationInProgress", err)
	}
	if !activitySecondaryFlag(t, db, f.secondaryID) {
		t.Fatalf("secondary flag changed while the fusion lock was held")
	}
}

func TestDissolveRecordingGroup_DismissesIntraGroupCandidatesOnly(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)
	outsider := insertGroupRefreshTestActivity(t, db, f.userID, f.gearA,
		time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC), 1000, 600)

	insertPair := func(a, b string) {
		t.Helper()
		if b < a {
			a, b = b, a
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent)
			VALUES ($1, $2, $3, 95)`, f.userID, a, b); err != nil {
			t.Fatalf("insert fusion candidate: %v", err)
		}
	}
	insertPair(f.primaryID, f.secondaryID)
	insertPair(f.primaryID, outsider)

	if err := db.DissolveRecordingGroup(ctx, f.userID, f.groupID); err != nil {
		t.Fatalf("DissolveRecordingGroup: %v", err)
	}
	applyCountingChanges(t, db, f.userID)

	var intraDismissed, outsideDismissed int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE activity_id_a <> $2 AND activity_id_b <> $2 AND dismissed_at IS NOT NULL),
		       count(*) FILTER (WHERE (activity_id_a = $2 OR activity_id_b = $2) AND dismissed_at IS NOT NULL)
		  FROM fusion_candidates WHERE user_id = $1`, f.userID, outsider,
	).Scan(&intraDismissed, &outsideDismissed); err != nil {
		t.Fatalf("count dismissed candidates: %v", err)
	}
	if intraDismissed != 1 {
		t.Fatalf("dismissed intra-group pairs = %d, want 1", intraDismissed)
	}
	if outsideDismissed != 0 {
		t.Fatalf("dismissed pairs with a non-member = %d, want 0", outsideDismissed)
	}
}

func TestDeleteActivity_PrimaryOfThreeMemberGroup(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	gearA := insertGroupRefreshTestGear(t, db, userID)
	gearB := insertGroupRefreshTestGear(t, db, userID)
	gearC := insertGroupRefreshTestGear(t, db, userID)
	base := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	actA := insertGroupRefreshTestActivity(t, db, userID, gearA, base, 20000, 3600)
	actB := insertGroupRefreshTestActivity(t, db, userID, gearB, base.Add(time.Minute), 19000, 3500)
	actC := insertGroupRefreshTestActivity(t, db, userID, gearC, base.Add(2*time.Minute), 18000, 3400)

	group, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB, actC}, actA, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	for _, g := range []string{gearA, gearB, gearC} {
		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, g); err != nil {
			t.Fatalf("initial gear refresh: %v", err)
		}
	}
	// Simulate secondaries whose heatmap rows an earlier rebuild removed.
	for _, id := range []string{actB, actC} {
		if _, err := db.Pool.Exec(ctx, `WITH l AS (DELETE FROM heatmap_lines WHERE activity_id = $1)
			DELETE FROM heatmap_points WHERE activity_id = $1`, id); err != nil {
			t.Fatalf("delete heatmap rows: %v", err)
		}
	}

	if err := db.DeleteActivity(ctx, userID, actA); err != nil {
		t.Fatalf("DeleteActivity: %v", err)
	}
	applyCountingChanges(t, db, userID)

	var grp *RecordingGroup
	if grp, err = db.GetRecordingGroup(ctx, group.ID); err != nil || grp == nil {
		t.Fatalf("group should survive with two members: group=%v err=%v", grp, err)
	}
	newPrimary, newPrimaryGear, stillSecondary, stillSecondaryGear := actB, gearB, actC, gearC
	if activitySecondaryFlag(t, db, actB) {
		newPrimary, newPrimaryGear, stillSecondary, stillSecondaryGear = actC, gearC, actB, gearB
	}
	if activitySecondaryFlag(t, db, newPrimary) || !activitySecondaryFlag(t, db, stillSecondary) {
		t.Fatalf("expected exactly one remaining member to become primary")
	}

	if _, count := gearTotals(t, db, newPrimaryGear); count != 1 {
		t.Fatal("no gear refresh of new primary")
	}
	if heatmapLineCount(t, db, newPrimary) == 0 {
		t.Fatal("no heatmap restore of new primary")
	}
	if _, count := gearTotals(t, db, stillSecondaryGear); count != 0 {
		t.Fatalf("remaining secondary gear activities = %d, want 0", count)
	}
	if n := heatmapLineCount(t, db, stillSecondary); n != 0 {
		t.Fatalf("remaining secondary got %d heatmap rows, want none restored", n)
	}
}

func TestStaleHeatmapActivities_LeavesRowsOfSecondary(t *testing.T) {
	db := groupRefreshTestDB(t)
	ctx := context.Background()
	f := setupGroupRefreshFixture(t, db)

	// Give the secondary heatmap rows directly, as an import before grouping does.
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_group_secondary = FALSE WHERE id = $1`, f.secondaryID); err != nil {
		t.Fatalf("clear flag: %v", err)
	}
	if err := db.RebuildActivityHeatmapAtomic(ctx, f.userID, f.secondaryID); err != nil {
		t.Fatalf("build heatmap rows: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_group_secondary = TRUE WHERE id = $1`, f.secondaryID); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	before := heatmapLineCount(t, db, f.secondaryID)
	if before == 0 {
		t.Fatalf("setup: secondary has no heatmap rows")
	}

	stale, err := db.StaleHeatmapActivities(ctx, f.userID, []string{f.primaryID, f.secondaryID})
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale = %v, %v; want none", stale, err)
	}
	// Another user cannot see them, whatever their state.
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = TRUE WHERE user_id = $1`, f.userID); err != nil {
		t.Fatal(err)
	}
	if stale, err = db.StaleHeatmapActivities(ctx, f.userID, []string{f.primaryID, f.secondaryID}); err != nil || len(stale) != 2 {
		t.Fatalf("stale = %v, %v; want both excluded activities", stale, err)
	}
	other := insertGroupRefreshTestUser(t, db)
	if stale, err = db.StaleHeatmapActivities(ctx, other, []string{f.primaryID, f.secondaryID}); err != nil || len(stale) != 0 {
		t.Fatalf("stale for another user = %v, %v; want none", stale, err)
	}
}
