package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFollowUpSegmentVersionsConsistentAcrossSettingsReverseAndRoute(t *testing.T) {
	t.Run("settings with changed type and sports", func(t *testing.T) {
		db, ownerID := segmentPRTestDB(t)
		ctx := t.Context()
		segmentID, firstVersionID := insertVersioningTestSegment(t, db, ownerID, "Settings")

		updated, err := updateSegmentWithState(t, db, segmentID, ownerID, false, model.SegmentUpdate{
			SegmentType:       new("trail"),
			AllowedPredicates: json.RawMessage(`[{"sport":"running","sub_type":"trail"}]`),
			SegmentTypeMeta:   new(json.RawMessage(`{"surface":"gravel"}`)),
			VersionChange:     changedSinceDaysAgo(0, false),
		})
		if err != nil {
			t.Fatalf("UpdateSegment changed_since: %v", err)
		}
		if updated == nil || updated.SegmentType != "trail" {
			t.Fatalf("updated segment = %#v, want trail", updated)
		}
		secondVersionID := latestSegmentVersionID(t, db, segmentID)
		if secondVersionID == firstVersionID {
			t.Fatal("expected a new segment version")
		}

		var (
			v1Until      *time.Time
			v1SegType    string
			v1PredSet    bool
			v1Meta       string
			v2From       *time.Time
			v2Until      *time.Time
			v2ValidFrom  time.Time
			v2CreatedBy  string
			v2SegType    string
			v2PredSet    bool
			v2Predicates []byte
			v2Meta       string
		)
		if err := db.Pool.QueryRow(ctx, `
			SELECT valid_until_at, eligibility_segment_type, eligibility_allowed_predicates_set, segment_type_meta::text
			FROM segment_versions WHERE id = $1
		`, firstVersionID).Scan(&v1Until, &v1SegType, &v1PredSet, &v1Meta); err != nil {
			t.Fatalf("load v1: %v", err)
		}
		if err := db.Pool.QueryRow(ctx, `
			SELECT valid_from_at, valid_until_at, valid_from, created_by,
			       eligibility_segment_type, eligibility_allowed_predicates_set, eligibility_allowed_predicates, segment_type_meta::text
			FROM segment_versions WHERE id = $1
		`, secondVersionID).Scan(&v2From, &v2Until, &v2ValidFrom, &v2CreatedBy, &v2SegType, &v2PredSet, &v2Predicates, &v2Meta); err != nil {
			t.Fatalf("load v2: %v", err)
		}
		if v1Until == nil || v2From == nil || !v1Until.Equal(*v2From) || v2Until != nil {
			t.Fatalf("timeline v1.until=%v v2=[%v, %v), want contiguous open-ended", v1Until, v2From, v2Until)
		}
		if wantDate := v2From.UTC().Format("2006-01-02"); v2ValidFrom.Format("2006-01-02") != wantDate {
			t.Errorf("valid_from = %s, want %s", v2ValidFrom.Format("2006-01-02"), wantDate)
		}
		if v2CreatedBy != ownerID {
			t.Errorf("v2 created_by = %s, want owner %s", v2CreatedBy, ownerID)
		}
		if v1SegType != "standard" || v1PredSet {
			t.Errorf("v1 rules changed: type=%q predSet=%v, want standard/false", v1SegType, v1PredSet)
		}
		if v2SegType != "trail" || !v2PredSet || string(v2Predicates) == "" {
			t.Errorf("v2 rules = type=%q predSet=%v predicates=%s, want trail/true", v2SegType, v2PredSet, string(v2Predicates))
		}
		if v1Meta != "{}" || v2Meta != `{"surface": "gravel"}` {
			t.Errorf("meta v1=%s v2=%s, want {} and gravel", v1Meta, v2Meta)
		}

		// Revision before_snapshot must reflect the state before the segment row changed.
		var actorID string
		var beforeRaw, afterRaw []byte
		if err := db.Pool.QueryRow(ctx, `
			SELECT actor_user_id, before_snapshot, after_snapshot
			FROM segment_version_revisions
			WHERE segment_id = $1 AND operation = 'manual_new_version' AND before_snapshot_sha256 <> '' AND after_snapshot_sha256 <> ''
			ORDER BY created_at DESC LIMIT 1
		`, segmentID).Scan(&actorID, &beforeRaw, &afterRaw); err != nil {
			t.Fatalf("load revision: %v", err)
		}
		if actorID != ownerID {
			t.Errorf("revision actor = %s, want %s", actorID, ownerID)
		}
		var beforeSnap, afterSnap SegmentVersionSnapshot
		if err := json.Unmarshal(beforeRaw, &beforeSnap); err != nil {
			t.Fatalf("unmarshal before: %v", err)
		}
		if err := json.Unmarshal(afterRaw, &afterSnap); err != nil {
			t.Fatalf("unmarshal after: %v", err)
		}
		if beforeSnap.Segment.SegmentType != "standard" || afterSnap.Segment.SegmentType != "trail" {
			t.Errorf("snapshot segment_type before=%q after=%q, want standard/trail", beforeSnap.Segment.SegmentType, afterSnap.Segment.SegmentType)
		}
	})

	t.Run("reverse records owner as version creator and actor in revision", func(t *testing.T) {
		db, ownerID := segmentPRTestDB(t)
		ctx := t.Context()
		actorID := insertTestUser(t, db)
		segmentID, firstVersionID := insertVersioningTestSegment(t, db, ownerID, "Reverse")

		newVersionID := reverseVersionForTest(t, db, segmentID, ownerID, actorID)

		var v1Until, v2From, v2Until *time.Time
		var v2ValidFrom time.Time
		var v2CreatedBy string
		if err := db.Pool.QueryRow(ctx, `SELECT valid_until_at FROM segment_versions WHERE id = $1`, firstVersionID).Scan(&v1Until); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `
			SELECT valid_from_at, valid_until_at, valid_from, created_by
			FROM segment_versions WHERE id = $1
		`, newVersionID).Scan(&v2From, &v2Until, &v2ValidFrom, &v2CreatedBy); err != nil {
			t.Fatal(err)
		}
		if v1Until == nil || v2From == nil || !v1Until.Equal(*v2From) || v2Until != nil {
			t.Fatalf("reverse timeline v1.until=%v v2=[%v, %v)", v1Until, v2From, v2Until)
		}
		if wantDate := v2From.UTC().Format("2006-01-02"); v2ValidFrom.Format("2006-01-02") != wantDate {
			t.Errorf("valid_from = %s, want %s", v2ValidFrom.Format("2006-01-02"), wantDate)
		}
		if v2CreatedBy != ownerID {
			t.Errorf("reversed version created_by = %s, want segment owner %s", v2CreatedBy, ownerID)
		}
		var revActorID string
		var recalcRunID *string
		if err := db.Pool.QueryRow(ctx, `
			SELECT actor_user_id, recalculation_run_id
			FROM segment_version_revisions
			WHERE segment_id = $1 AND operation = 'reverse'
			ORDER BY created_at DESC LIMIT 1
		`, segmentID).Scan(&revActorID, &recalcRunID); err != nil {
			t.Fatalf("load reverse revision: %v", err)
		}
		if revActorID != actorID {
			t.Errorf("revision actor_user_id = %s, want %s", revActorID, actorID)
		}
		if recalcRunID == nil {
			t.Error("reverse revision missing recalculation_run_id")
		}
	})

	t.Run("route republication with changed type and sports keeps predecessor rules and writes revision", func(t *testing.T) {
		db, ownerID := routeSubTypeTestDB(t)
		ctx := t.Context()
		_, firstSnap := createRoutePublicationTestSnapshot(t, db, ownerID, "Route v1")
		if _, err := db.Pool.Exec(ctx, `UPDATE planned_route_snapshots SET sport_type = 'cycling', sub_type = 'road' WHERE id = $1`, firstSnap.ID); err != nil {
			t.Fatal(err)
		}
		firstPub, err := db.PublishRouteSnapshotAsCourse(ctx, model.PublishRouteSnapshotInput{
			RouteSnapshotID:     firstSnap.ID,
			ActorUserID:         ownerID,
			SourceRouteVersion:  firstSnap.SourceRouteVersion,
			PublishPolicy:       "new_course",
			EquivalenceDecision: "version_specific",
			Visibility:          "private",
			CompatibilityPreset: "standard",
			OperationID:         "route-v1-" + uuid.NewString(),
		})
		if err != nil {
			t.Fatalf("publish v1: %v", err)
		}

		_, secondSnap := createRoutePublicationTestSnapshot(t, db, ownerID, "Route v2")
		if _, err := db.Pool.Exec(ctx, `
			UPDATE planned_route_snapshots
			SET sport_type = 'running', sub_type = 'trail',
			    geometry = ST_SetSRID(ST_GeomFromText('LINESTRING(8 49, 8.015 49.015)'), 4326)
			WHERE id = $1
		`, secondSnap.ID); err != nil {
			t.Fatal(err)
		}
		secondPub, err := db.PublishRouteSnapshotAsCourse(ctx, model.PublishRouteSnapshotInput{
			RouteSnapshotID:              secondSnap.ID,
			ActorUserID:                  ownerID,
			SourceRouteVersion:           secondSnap.SourceRouteVersion,
			PublishPolicy:                "new_version_same_course",
			Visibility:                   "private",
			CompatibilityPreset:          "trail",
			TargetPublicationID:          &firstPub.ID,
			TargetCourseSegmentID:        &firstPub.CourseSegmentID,
			TargetCourseSegmentVersionID: &firstPub.CourseSegmentVersionID,
			OperationID:                  "route-v2-" + uuid.NewString(),
		})
		if err != nil {
			t.Fatalf("publish v2: %v", err)
		}

		var (
			v1Until     *time.Time
			v1SegType   string
			v1Preds     []byte
			v2From      *time.Time
			v2Until     *time.Time
			v2ValidFrom time.Time
			v2CreatedBy string
			v2SegType   string
			v2Preds     []byte
		)
		if err := db.Pool.QueryRow(ctx, `
			SELECT valid_until_at, eligibility_segment_type, eligibility_allowed_predicates
			FROM segment_versions WHERE id = $1
		`, firstPub.CourseSegmentVersionID).Scan(&v1Until, &v1SegType, &v1Preds); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `
			SELECT valid_from_at, valid_until_at, valid_from, created_by,
			       eligibility_segment_type, eligibility_allowed_predicates
			FROM segment_versions WHERE id = $1
		`, secondPub.CourseSegmentVersionID).Scan(&v2From, &v2Until, &v2ValidFrom, &v2CreatedBy, &v2SegType, &v2Preds); err != nil {
			t.Fatal(err)
		}
		if v1Until == nil || v2From == nil || !v1Until.Equal(*v2From) || v2Until != nil {
			t.Fatalf("route timeline v1.until=%v v2=[%v, %v)", v1Until, v2From, v2Until)
		}
		if wantDate := v2From.UTC().Format("2006-01-02"); v2ValidFrom.Format("2006-01-02") != wantDate {
			t.Errorf("valid_from = %s, want %s", v2ValidFrom.Format("2006-01-02"), wantDate)
		}
		if v2CreatedBy != ownerID {
			t.Errorf("v2 created_by = %s, want %s", v2CreatedBy, ownerID)
		}
		if v1SegType != "standard" {
			t.Errorf("v1 eligibility_segment_type = %q, want standard (predecessor must keep its rules)", v1SegType)
		}
		if v2SegType != "trail" {
			t.Errorf("v2 eligibility_segment_type = %q, want trail", v2SegType)
		}
		v1Decoded, err := decodeSegmentPredicates(v1Preds)
		if err != nil || len(v1Decoded) != 1 || v1Decoded[0].Sport != "cycling" {
			t.Errorf("v1 predicates = %s (%v), want cycling", string(v1Preds), err)
		}
		v2Decoded, err := decodeSegmentPredicates(v2Preds)
		if err != nil || len(v2Decoded) != 1 || v2Decoded[0].Sport != "running" {
			t.Errorf("v2 predicates = %s (%v), want running", string(v2Preds), err)
		}
		if !courseEligibilityPresetExists(t, db, firstPub.CourseSegmentID, firstPub.CourseSegmentVersionID, "standard") {
			t.Error("v1 eligibility rule lost standard preset")
		}
		if !courseEligibilityPresetExists(t, db, firstPub.CourseSegmentID, secondPub.CourseSegmentVersionID, "trail") {
			t.Error("v2 eligibility rule missing trail preset")
		}

		// Revision log entry must be written with pre-change segment state in before_snapshot.
		var beforeRaw, afterRaw []byte
		if err := db.Pool.QueryRow(ctx, `
			SELECT before_snapshot, after_snapshot
			FROM segment_version_revisions
			WHERE segment_id = $1 AND operation = 'route_publication'
			ORDER BY created_at DESC LIMIT 1
		`, firstPub.CourseSegmentID).Scan(&beforeRaw, &afterRaw); err != nil {
			t.Fatalf("load route_publication revision: %v", err)
		}
		var beforeSnap, afterSnap SegmentVersionSnapshot
		if err := json.Unmarshal(beforeRaw, &beforeSnap); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(afterRaw, &afterSnap); err != nil {
			t.Fatal(err)
		}
		if beforeSnap.Segment.SegmentType != "standard" || afterSnap.Segment.SegmentType != "trail" {
			t.Errorf("route revision segment_type before=%q after=%q, want standard/trail", beforeSnap.Segment.SegmentType, afterSnap.Segment.SegmentType)
		}

		// Republishing with unchanged track and continue_equivalence_group keeps equivalence group behavior and writes a revision.
		_, thirdSnap := createRoutePublicationTestSnapshot(t, db, ownerID, "Route v3 unchanged track")
		if _, err := db.Pool.Exec(ctx, `
			UPDATE planned_route_snapshots
			SET sport_type = 'running', sub_type = 'trail',
			    geometry = (SELECT geometry FROM planned_route_snapshots WHERE id = $2)
			WHERE id = $1
		`, thirdSnap.ID, secondSnap.ID); err != nil {
			t.Fatal(err)
		}
		thirdPub, err := db.PublishRouteSnapshotAsCourse(ctx, model.PublishRouteSnapshotInput{
			RouteSnapshotID:              thirdSnap.ID,
			ActorUserID:                  ownerID,
			SourceRouteVersion:           thirdSnap.SourceRouteVersion,
			PublishPolicy:                "continue_equivalence_group",
			Visibility:                   "private",
			CompatibilityPreset:          "trail",
			TargetPublicationID:          &secondPub.ID,
			TargetCourseSegmentID:        &firstPub.CourseSegmentID,
			TargetCourseSegmentVersionID: &secondPub.CourseSegmentVersionID,
			OperationID:                  "route-v3-" + uuid.NewString(),
		})
		if err != nil {
			t.Fatalf("publish v3 unchanged track: %v", err)
		}
		if activeTestLeaderboardEquivalenceGroup(t, db, firstPub.CourseSegmentID, secondPub.CourseSegmentVersionID) !=
			activeTestLeaderboardEquivalenceGroup(t, db, firstPub.CourseSegmentID, thirdPub.CourseSegmentVersionID) {
			t.Error("v3 did not continue v2 equivalence group")
		}
		var revisionCount int
		if err := db.Pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM segment_version_revisions
			WHERE segment_id = $1 AND operation = 'route_publication'
		`, firstPub.CourseSegmentID).Scan(&revisionCount); err != nil {
			t.Fatal(err)
		}
		if revisionCount != 2 {
			t.Errorf("route_publication revision count = %d, want 2", revisionCount)
		}
	})
}

func TestSegmentRecalculationPublicSegmentQueuesAllUsers(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	otherUserID := insertTestUser(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Public Recalc")
	activityAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	if _, err := db.Pool.Exec(ctx, `UPDATE segment_versions SET valid_from_at = $2, valid_until_at = $3 WHERE segment_id = $1`, segmentID, activityAt, activityAt.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	insertVersioningTestActivity(t, db, userID, activityAt.Add(-time.Second))
	insertVersioningTestActivity(t, db, userID, activityAt.Add(2*time.Hour))
	own := insertVersioningTestActivity(t, db, userID, activityAt)
	other := insertVersioningTestActivity(t, db, otherUserID, activityAt)

	updated, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{
		Bidirectional: new(false),
		VersionChange: segmentCorrection,
	})
	if err != nil {
		t.Fatalf("UpdateSegment correction: %v", err)
	}
	if updated.RecalculationRunID == nil {
		t.Fatal("correction missing recalculation run id")
	}
	// A public course can also match rides left by other fixtures. Check the
	// exact rides of both users and the half-open interval for the entire run.
	var expected, unexpected int
	if err := db.Pool.QueryRow(ctx, `
        SELECT count(*) FILTER (WHERE (q.user_id, q.activity_id) IN (($2::uuid,$3::uuid),($4::uuid,$5::uuid))),
               count(*) FILTER (WHERE a.started_at < $6 OR a.started_at >= $7 OR
                  (q.user_id IN ($2,$4) AND q.activity_id NOT IN ($3,$5)))
        FROM segment_recalculation_run_activities q
        JOIN activities a ON a.id = q.activity_id
        WHERE q.run_id = $1
    `, *updated.RecalculationRunID, userID, own, otherUserID, other, activityAt, activityAt.Add(2*time.Hour)).Scan(&expected, &unexpected); err != nil {
		t.Fatal(err)
	}
	if expected != 2 || unexpected != 0 {
		t.Fatalf("queued %d expected rides and %d unexpected rides, want 2 and 0", expected, unexpected)
	}
}

func TestSegmentFollowUpVersionContinueGroupPromotesVersionSpecificSource(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Continue Group")
	oldGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, versionID)

	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{
		Bidirectional: new(false),
		VersionChange: changedSinceDaysAgo(0, true),
	}); err != nil {
		t.Fatalf("UpdateSegment changed_since: %v", err)
	}
	newVersionID := latestSegmentVersionID(t, db, segmentID)
	if newVersionID == versionID {
		t.Fatal("new version not created")
	}
	newGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, newVersionID)
	continuedOldGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, versionID)
	if newGroupID == oldGroupID || continuedOldGroupID == oldGroupID || newGroupID != continuedOldGroupID {
		t.Fatalf("groups old/new/continued-old = %s/%s/%s, want promoted shared group", oldGroupID, newGroupID, continuedOldGroupID)
	}
}

func TestSegmentFollowUpVersionContinueGroupPreservesFrozenEffortPartition(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Continue Efforts")
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 8, 1, 9, 0, 0, 0, time.UTC))
	effortID := insertSegmentRecalculationEffort(t, db, segmentID, versionID, activityID, userID, time.Date(2025, 8, 1, 9, 5, 0, 0, time.UTC), "continue-effort-"+uuid.NewString(), 60)
	oldGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, versionID)

	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{
		Bidirectional: new(false),
		VersionChange: changedSinceDaysAgo(0, true),
	}); err != nil {
		t.Fatalf("UpdateSegment changed_since: %v", err)
	}
	newVersionID := latestSegmentVersionID(t, db, segmentID)
	newGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, newVersionID)

	var effortGroupID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT leaderboard_equivalence_group_id
		FROM segment_efforts
		WHERE id = $1
	`, effortID).Scan(&effortGroupID); err != nil {
		t.Fatalf("query effort group: %v", err)
	}
	if effortGroupID != oldGroupID {
		t.Fatalf("frozen effort group = %s, want original group %s", effortGroupID, oldGroupID)
	}
	if oldGroupID == newGroupID {
		t.Fatalf("old and new group both %s, want regroup projection without rewriting effort", oldGroupID)
	}

	efforts, err := db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		SegmentID: segmentID,
		Scope:     "current_version",
		SportType: "cycling",
		ViewerID:  userID, OnlyOwn: true,
	})
	if err != nil {
		t.Fatalf("GetSegmentLeaderboardWithQuery: %v", err)
	}
	if len(efforts) != 1 || efforts[0].ID != effortID {
		t.Fatalf("current leaderboard efforts = %#v, want frozen effort %s projected into current group", efforts, effortID)
	}
}

func TestSegmentFollowUpVersionContinueGroupBuildsTrustedEvidence(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Trusted Evidence")

	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{
		Bidirectional: new(false),
		VersionChange: changedSinceDaysAgo(0, true),
	}); err != nil {
		t.Fatalf("UpdateSegment changed_since: %v", err)
	}
	newVersionID := latestSegmentVersionID(t, db, segmentID)
	if newVersionID == versionID {
		t.Fatal("new version not created")
	}
	newGroupID := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, newVersionID)
	var metadata json.RawMessage
	if err := db.Pool.QueryRow(ctx, `
		SELECT metadata
		FROM segment_leaderboard_equivalence_groups
		WHERE id = $1
	`, newGroupID).Scan(&metadata); err != nil {
		t.Fatalf("load group metadata: %v", err)
	}
	var payload struct {
		Evidence map[string]any `json:"evidence"`
	}
	if err := json.Unmarshal(metadata, &payload); err != nil {
		t.Fatalf("decode group metadata: %v", err)
	}
	for _, key := range []string{
		"source", "actor_user_id", "target_version_id", "new_version_id",
		"matching_contract_key", "matching_contract_version", "length_m",
		"target_length_m", "length_delta_ratio", "start_distance_m",
		"end_distance_m", "direction",
	} {
		if _, ok := payload.Evidence[key]; !ok {
			t.Fatalf("trusted evidence missing %q: %#v", key, payload.Evidence)
		}
	}
}

// insertTestFollowUpVersionWithTrack appends a follow-up version with the given
// GeoJSON track for tests that need a second version with a different line.
func insertTestFollowUpVersionWithTrack(t *testing.T, db *DB, segmentID, actorUserID, trackGeoJSON string) string {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	if err := authorizeSegmentOwnerTx(t.Context(), tx, segmentID, actorUserID, false); err != nil {
		t.Fatal(err)
	}
	at, err := currentDBTimeTx(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := LoadSegmentVersionSnapshotTx(t.Context(), tx, segmentID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.createSegmentFollowUpVersionTx(t.Context(), tx, segmentFollowUpVersionInput{
		SegmentID:   segmentID,
		ActorUserID: actorUserID,
		Operation:   "test_follow_up", Before: before, Now: at, ValidFromAt: at,
		Reason:              "test",
		TrackGeoJSON:        trackGeoJSON,
		EquivalenceDecision: "new_group",
	})
	if err != nil {
		t.Fatalf("createSegmentFollowUpVersionTx: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return res.VersionID
}

func TestInsertSegmentEffortRequiresActiveEquivalenceMembership(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Effort Group")
	activityID := insertVersioningTestActivity(t, db, userID, time.Now().UTC())

	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (
			segment_id, segment_version_id, activity_id, user_id,
			started_at, elapsed_time_s, sport_type, sub_type
		)
		VALUES ($1, $2, $3, $4, NOW(), 60, 'cycling', 'mountain')
	`, segmentID, versionID, activityID, userID); err != nil {
		t.Fatalf("insert effort without explicit group: %v", err)
	}
	var groupID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT leaderboard_equivalence_group_id
		FROM segment_efforts
		WHERE activity_id = $1
	`, activityID).Scan(&groupID); err != nil {
		t.Fatalf("query effort group: %v", err)
	}
	if groupID == "" {
		t.Fatal("leaderboard_equivalence_group_id was not filled")
	}
}

func reverseVersionForTest(t *testing.T, db *DB, segmentID, ownerID, actorID string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := authorizeSegmentOwnerTx(ctx, tx, segmentID, ownerID, false); err != nil {
		t.Fatal(err)
	}
	at, err := currentDBTimeTx(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	newVersionID, err := db.reverseActiveSegmentVersionAtTx(ctx, tx, segmentID, actorID, at)
	if err != nil {
		t.Fatalf("reverseActiveSegmentVersionAtTx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return newVersionID
}

func insertVersioningTestSegment(t *testing.T, db *DB, userID, name string) (string, string) {
	t.Helper()
	segmentID := uuid.NewString()
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID); err != nil {
			t.Errorf("delete versioning segment fixture: %v", err)
		}
	})
	insertCandidateSegment(t, db, userID, segmentID, name, "bike", "standard", "")
	var versionID string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT id
		FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number DESC
		LIMIT 1
	`, segmentID).Scan(&versionID); err != nil {
		t.Fatalf("lookup version: %v", err)
	}
	return segmentID, versionID
}

func insertVersioningTestActivity(t *testing.T, db *DB, userID string, startedAt time.Time) string {
	t.Helper()
	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'cycling', 'mountain', 'Versioning Test Activity', $3, $4, 'private', 'complete')
	`, activityID, userID, startedAt, "segment-versioning-"+activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES (
			$1,
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			ST_Envelope(ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326)),
			2
		)
	`, activityID); err != nil {
		t.Fatalf("insert activity track: %v", err)
	}
	return activityID
}

func activeTestLeaderboardEquivalenceGroup(t *testing.T, db *DB, segmentID, versionID string) string {
	t.Helper()
	var groupID string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT gv.group_id
		FROM segment_leaderboard_equivalence_group_versions gv
		JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
		WHERE gv.segment_version_id = $1
		  AND gv.leaderboard_surface = 'default'
		  AND gv.retired_at IS NULL
		  AND g.segment_id = $2
	`, versionID, segmentID).Scan(&groupID); err != nil {
		t.Fatalf("load active equivalence group for version %s: %v", versionID, err)
	}
	return groupID
}

func TestImportSegmentComparesActiveVersion(t *testing.T) {
	for i, versionState := range []string{"withdrawn", "scheduled future"} {
		t.Run(versionState, func(t *testing.T) {
			// Keep both courses away from other public segment fixtures.
			lon := 31 + float64(i)
			currentTrack := fmt.Sprintf(`{"type":"LineString","coordinates":[[%g,-15],[%g,-14.99]]}`, lon, lon+0.01)
			laterTrack := fmt.Sprintf(`{"type":"LineString","coordinates":[[%g,-15],[%g,-14.97]]}`, lon, lon+0.03)
			db, userID := segmentPRTestDB(t)
			ctx := context.Background()
			segmentID, versionID := insertVersioningTestSegment(t, db, userID, "Versioned import course")
			if _, err := db.Pool.Exec(ctx, `
				UPDATE segment_versions
				SET track = geometry.track,
				    start_point = ST_StartPoint(geometry.track),
				    end_point = ST_EndPoint(geometry.track)
				FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) AS track) geometry
				WHERE id = $1
			`, versionID, currentTrack); err != nil {
				t.Fatalf("set isolated current course: %v", err)
			}
			fixtureIDs := []string{segmentID}
			t.Cleanup(func() {
				if _, err := db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, fixtureIDs); err != nil {
					t.Error(err)
				}
			})

			if versionState == "withdrawn" {
				insertTestFollowUpVersionWithTrack(t, db, segmentID, userID, laterTrack)
				// The periods may overlap only after the new version is withdrawn.
				if _, err := db.Pool.Exec(ctx, `UPDATE segment_versions SET validity_basis = 'rollback_retired' WHERE segment_id = $1 AND id <> $2`, segmentID, versionID); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `UPDATE segment_versions SET valid_until_at = NULL WHERE id = $1`, versionID); err != nil {
					t.Fatal(err)
				}
			} else {
				future := time.Now().UTC().Add(24 * time.Hour)
				if _, err := db.Pool.Exec(ctx, `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, versionID, future); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `
					INSERT INTO segment_versions (
						segment_id, version_number, track, start_point, end_point, valid_from, created_by,
						valid_from_at, validity_basis, matching_contract_key, matching_contract_version, published_at
					)
					SELECT $1, 2, track, ST_StartPoint(track), ST_EndPoint(track), CURRENT_DATE, $2,
					       $3, 'editor_asserted', 'course_gps_v1', 1, NOW()
					FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($4), 4326) AS track) geometry
				`, segmentID, userID, future, laterTrack); err != nil {
					t.Fatal(err)
				}
			}

			for _, tc := range []struct {
				name    string
				track   string
				created bool
			}{
				{name: "active course stays deduplicated", track: currentTrack},
				{name: "inactive course can be imported", track: laterTrack, created: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					// A fresh file identity forces geometry comparison rather than hash reuse.
					hash := "segment-version-import-" + uuid.NewString()
					id, created, err := db.ImportSegment(ctx, userID, &model.SegmentCreate{
						Name: "Imported version course", SportGroup: "bike", SegmentType: "standard",
						TerrainType: "standard", ClimbType: "standard", Visibility: "private",
						GeoJSONTrack: tc.track, RouteHash: &hash,
					})
					if id != "" {
						fixtureIDs = append(fixtureIDs, id)
					}
					if err != nil || created != tc.created || (id != "") != tc.created {
						t.Fatalf("ImportSegment = %q, %v, %v; want created %v", id, created, err, tc.created)
					}
				})
			}
		})
	}
}

// Both courses pass the same points. Only one of them takes the long straight
// way back.
func TestImportSegmentComparesLongEdges(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	var fixtureIDs []string
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, fixtureIDs); err != nil {
			t.Error(err)
		}
	})
	// Away from other public segment fixtures, distances are about 200 to 800 m.
	const start, hill, ridge, far = "[35,-15]", "[35.002,-14.997]", "[35.006,-14.997]", "[35.008,-15]"
	loop := []string{start, hill, ridge, far, start}
	for _, tc := range []struct {
		name    string
		course  []string
		created bool
	}{
		{"loop", loop, true},
		{"same loop", loop, false},
		{"there and back without the straight edge", []string{start, hill, ridge, far, ridge, hill, start}, true},
	} {
		hash := "segment-long-edge-import-" + uuid.NewString()
		id, created, err := db.ImportSegment(t.Context(), userID, &model.SegmentCreate{
			Name: "Long edges", SportGroup: "bike", SegmentType: "standard",
			TerrainType: "standard", ClimbType: "standard", Visibility: "private",
			GeoJSONTrack: `{"type":"LineString","coordinates":[` + strings.Join(tc.course, ",") + `]}`, RouteHash: &hash,
		})
		if id != "" {
			fixtureIDs = append(fixtureIDs, id)
		}
		if err != nil || created != tc.created {
			t.Fatalf("%s: ImportSegment = %q, %v, %v; want created %v", tc.name, id, created, err, tc.created)
		}
	}
}

func TestSegmentCourseRevisionFormats(t *testing.T) {
	db, user := segmentPRTestDB(t)
	id, _ := insertVersioningTestSegment(t, db, user, "Revision formats")
	ctx := t.Context()
	var legacy string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO segment_version_revisions
 (segment_id,actor_user_id,operation,before_snapshot,after_snapshot,before_snapshot_sha256,after_snapshot_sha256)
 VALUES ($1,$2,'reverse','{"versions":[{"track_geojson":"legacy"}]}','{}','before','after') RETURNING id`, id, user).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	reverseVersionForTest(t, db, id, user, user)
	for i := range 5 {
		var line string
		if err := db.Pool.QueryRow(ctx, `SELECT ST_AsGeoJSON(ST_MakeLine(ST_MakePoint(n*0.00001,$1::double precision) ORDER BY n)) FROM generate_series(1,5000) n`, i).Scan(&line); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ChangeSegmentCourse(ctx, id, user, model.SegmentCourseUpdate{
			State: segmentEditStateForTest(t, db, id, user, false), GeoJSONTrack: line, VersionChange: segmentCorrection,
		}); err != nil {
			t.Fatal(err)
		}
	}
	old, err := db.GetSegmentVersionRevision(ctx, id, legacy, user, false)
	if err != nil || old.SnapshotSchemaVersion != 1 || !strings.Contains(string(old.BeforeSnapshot), "legacy") {
		t.Fatalf("legacy %+v: %v", old, err)
	}
	var small bool
	if err := db.Pool.QueryRow(ctx, `SELECT count(*)=6 AND bool_and(snapshot_schema_version=2 AND length(after_snapshot::text)<20000
 AND before_snapshot::text NOT LIKE '%geojson%' AND after_snapshot::text NOT LIKE '%geojson%'
 AND length(after_snapshot #>> '{versions,1,track_sha256}')=64
 AND (after_snapshot #>> '{versions,1,distance_m}')::float8>0)
 FROM segment_version_revisions WHERE segment_id=$1 AND id<>$2`, id, legacy).Scan(&small); err != nil || !small {
		t.Fatalf("compact revision: %v, %v", small, err)
	}
}
