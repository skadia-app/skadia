package database

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestSegmentVersionEmptyPredicatesExcludeActivities(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	segmentID, _ := insertCourseEligibilitySegmentFixture(t, db, userID, "standard", "bike", nil)
	key := candidateBucketKey(t, "cycling", "mountain")
	if !versionRule(t, db, segmentID, latestSegmentVersionID(t, db, segmentID)).accepts(key) {
		t.Fatal("cycling excluded before edit")
	}
	emptyPredicates := json.RawMessage(`[]`)
	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{AllowedPredicates: emptyPredicates, VersionChange: changedSinceDaysAgo(0, true)}); err != nil {
		t.Fatalf("set empty predicates: %v", err)
	}
	if versionRule(t, db, segmentID, latestSegmentVersionID(t, db, segmentID)).accepts(key) {
		t.Fatal("cycling still accepted after clearing the list")
	}
}

func TestUpdateSegmentNewVersionSnapshotsEligibilityAtVersionBoundary(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	segment := createCourseEligibilitySegment(t, db, userID, "standard", "bike", nil)

	liftType := "lift"
	if _, err := updateSegmentWithState(t, db, segment.ID, userID, false, model.SegmentUpdate{
		VersionChange: changedSinceDaysAgo(0, true),
		SegmentType:   &liftType,
	}); err != nil {
		t.Fatalf("UpdateSegment new lift version: %v", err)
	}

	v1 := segmentVersionIDByNumber(t, db, segment.ID, 1)
	v2 := segmentVersionIDByNumber(t, db, segment.ID, 2)
	if !courseEligibilityPresetExists(t, db, segment.ID, v1, "standard") {
		t.Fatalf("version 1 lost standard eligibility snapshot")
	}
	if courseEligibilityPresetExists(t, db, segment.ID, v1, "lift") {
		t.Fatalf("version 1 was rebuilt from later lift metadata")
	}
	if !courseEligibilityPresetExists(t, db, segment.ID, v2, "lift") {
		t.Fatalf("version 2 did not snapshot lift eligibility")
	}
	if courseEligibilityPresetExists(t, db, segment.ID, v2, "standard") {
		t.Fatalf("version 2 kept previous standard eligibility")
	}
	rule := versionRule(t, db, segment.ID, v2)
	for _, bucket := range sport.ActivityTraitBuckets() {
		if sport.CourseEligibilityForBucket(rule.CourseEligibilityInput, bucket.Key).RankAllowed {
			t.Fatalf("lift ranks %s", bucket.Key)
		}
	}
}

// A segment that no longer has a list of sports counts for all of them, also
// when its group named a single kind of sport.
func TestUpdateSegmentToAllSports(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	allSports := json.RawMessage(`null`)
	for name, tc := range map[string]struct {
		before []sport.Predicate
		update model.SegmentUpdate
		want   string
	}{
		"list removed":            {[]sport.Predicate{{Sport: "cycling"}}, model.SegmentUpdate{AllowedPredicates: allSports}, "bike foot generic paddle ski swim"},
		"group only, repeated":    {nil, model.SegmentUpdate{AllowedPredicates: allSports}, "bike"},
		"group only, into a lift": {nil, model.SegmentUpdate{AllowedPredicates: allSports, SegmentType: new("lift")}, "bike foot generic paddle ski swim"},
	} {
		t.Run(name, func(t *testing.T) {
			segment := createCourseEligibilitySegment(t, db, userID, "standard", "bike", tc.before)
			tc.update.VersionChange = segmentCorrection
			if _, err := updateSegmentWithState(t, db, segment.ID, userID, false, tc.update); err != nil {
				t.Fatal(err)
			}
			rule := versionRule(t, db, segment.ID, latestSegmentVersionID(t, db, segment.ID))
			var accepted []string
			for _, pair := range []struct{ group, kind string }{{"bike", "cycling"}, {"foot", "running"}, {"generic", "generic"}, {"paddle", "kayaking"}, {"ski", "alpine_skiing"}, {"swim", "swimming"}} {
				if rule.accepts(candidateBucketKey(t, pair.kind, "")) {
					accepted = append(accepted, pair.group)
				}
			}
			groups := strings.Join(accepted, " ")
			if groups != tc.want {
				t.Errorf("groups = %q, want %q", groups, tc.want)
			}
		})
	}
}

func TestUpdateSegmentRollsBackVersionWhenRevisionFails(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segment := createCourseEligibilitySegment(t, db, userID, "standard", "bike", nil)
	initialVersions := countSegmentVersions(t, db, segment.ID)

	if _, err := db.Pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION fail_segment_revision_insert()
		RETURNS trigger
		LANGUAGE plpgsql
		AS $$
		BEGIN
			RAISE EXCEPTION 'forced revision failure';
		END;
		$$;
		CREATE TRIGGER fail_segment_revision_insert
		BEFORE INSERT ON segment_version_revisions
		FOR EACH ROW EXECUTE FUNCTION fail_segment_revision_insert();
	`); err != nil {
		t.Fatalf("install failing revision trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS fail_segment_revision_insert ON segment_version_revisions;
			DROP FUNCTION IF EXISTS fail_segment_revision_insert();
		`)
	})

	if _, err := updateSegmentWithState(t, db, segment.ID, userID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}); err == nil {
		t.Fatalf("UpdateSegment new version succeeded despite forced revision failure")
	}
	if got := countSegmentVersions(t, db, segment.ID); got != initialVersions {
		t.Fatalf("segment versions after failed new-version update = %d, want %d", got, initialVersions)
	}
}

func TestPublishSegmentKeepsEligibility(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	segmentID, versionID := insertCourseEligibilitySegmentFixture(t, db, userID, "standard", "bike", nil)
	publishTestSegment(t, db, segmentID, userID)
	rule := versionRule(t, db, segmentID, versionID)
	if rule.Visibility != "public" || !rule.accepts(candidateBucketKey(t, "cycling", "mountain")) {
		t.Fatalf("published rule: %+v", rule)
	}
}

func insertCourseEligibilitySegmentFixture(t *testing.T, db *DB, userID, segmentType, sportGroup string, allowedPredicatesJSON *string) (segmentID, versionID string) {
	t.Helper()
	ctx := context.Background()
	segmentID = uuid.NewString()
	versionID = uuid.NewString()
	var allowed any
	if allowedPredicatesJSON != nil {
		allowed = *allowedPredicatesJSON
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, elevation_kind, allowed_predicates)
		VALUES ($1, $2, $3, $4, $5, 'private', 'hilly', $6::jsonb)
	`, segmentID, userID, "Course Eligibility "+segmentID, sportGroup, segmentType, allowed); err != nil {
		t.Fatalf("insert segment: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, NULL, $3)
	`, versionID, segmentID, userID); err != nil {
		t.Fatalf("insert segment version: %v", err)
	}
	return segmentID, versionID
}

func createCourseEligibilitySegment(t *testing.T, db *DB, userID, segmentType, sportGroup string, allowed []sport.Predicate) *model.Segment {
	t.Helper()
	segment, err := db.CreateSegment(context.Background(), userID, &model.SegmentCreate{
		Name:              "Course Eligibility Created " + uuid.NewString(),
		SportGroup:        sportGroup,
		SegmentType:       segmentType,
		GeoJSONTrack:      `{"type":"LineString","coordinates":[[8,49],[8.01,49.01]]}`,
		Visibility:        "private",
		AllowedPredicates: allowed,
	})
	if err != nil {
		encoded, _ := json.Marshal(allowed)
		t.Fatalf("CreateSegment allowed=%s: %v", encoded, err)
	}
	return segment
}

func countSegmentVersions(t *testing.T, db *DB, segmentID string) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM segment_versions
		WHERE segment_id = $1
	`, segmentID).Scan(&count); err != nil {
		t.Fatalf("count segment versions: %v", err)
	}
	return count
}

func versionRule(t *testing.T, db *DB, segmentID, versionID string) courseRule {
	t.Helper()
	var r courseRule
	err := db.Pool.QueryRow(t.Context(), "SELECT "+courseRuleColumns+" FROM segment_versions sv WHERE sv.segment_id=$1 AND sv.id=$2", segmentID, versionID).Scan(r.fields()...)
	if err != nil || !r.decode(t.Context()) {
		t.Fatalf("read version rule: %v", err)
	}
	return r
}

func (r courseRule) accepts(key string) bool {
	return sport.CourseEligibilityForBucket(r.CourseEligibilityInput, key).MatchAllowed
}

func courseEligibilityPresetExists(t *testing.T, db *DB, segmentID, versionID, preset string) bool {
	t.Helper()
	return versionRule(t, db, segmentID, versionID).SegmentType == preset
}

func segmentVersionIDByNumber(t *testing.T, db *DB, segmentID string, versionNumber int) string {
	t.Helper()
	var versionID string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT id
		FROM segment_versions
		WHERE segment_id = $1 AND version_number = $2
	`, segmentID, versionNumber).Scan(&versionID); err != nil {
		t.Fatalf("query segment version %d: %v", versionNumber, err)
	}
	return versionID
}
