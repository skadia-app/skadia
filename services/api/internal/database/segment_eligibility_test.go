package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Read both lists from the installed validator, including non-selectable tuples.
// A probe of only the tuples known to the application would miss a new DB sport.
func TestSegmentEligibilityStoredSports(t *testing.T) {
	db, user := segmentPRTestDB(t)
	ctx := t.Context()
	var definition string
	if err := db.Pool.QueryRow(ctx, "SELECT prosrc FROM pg_proc WHERE oid='fn_validate_predicates(jsonb)'::regprocedure").Scan(&definition); err != nil {
		t.Fatal(err)
	}
	prefix, _, ok := strings.Cut(definition, "items AS (")
	if !ok {
		t.Fatal("cannot read the sport lists of fn_validate_predicates")
	}
	rows, err := db.Pool.Query(ctx, strings.TrimSuffix(strings.TrimSpace(prefix), ",")+" SELECT sport,'' FROM allowed_sports UNION ALL SELECT sport,sub_type FROM allowed_subtypes")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type pair struct{ sport, sub string }
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.sport, &p.sub); err != nil {
			t.Fatal(err)
		}
		pairs = append(pairs, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	segment := uuid.NewString()
	insertCandidateSegment(t, db, user, segment, "All activities", "generic", "standard", "")
	expected := map[string]pair{}
	missing := 0
	for i, p := range pairs {
		if _, ok := storedSegmentSports()[sport.Tuple{SportType: p.sport, SubType: p.sub}]; !ok {
			t.Errorf("missing stored sport %v", p)
		}
		id, at := insertSpatialCandidateActivity(t, db, user, p.sport)
		if _, err := db.Pool.Exec(ctx, "UPDATE activities SET sub_type=CASE WHEN $3 THEN NULL ELSE $2 END WHERE id=$1", id, p.sub, p.sub == "" && i%2 == 0); err != nil {
			t.Fatal(err)
		}
		key, has := sport.ActivityTraitBucketKeyForActivityLegacyCandidate(p.sport, p.sub, sport.ActivityModifierState{})
		got, err := GetSpatialCandidateSegments(ctx, db.Pool, SegmentMatchScope{ActivityID: id, UserID: user, SegmentIDs: []string{segment}}, key, at)
		if err != nil || (len(got) == 1) != has {
			t.Fatalf("%v: candidates %d, has bucket %t, %v", p, len(got), has, err)
		}
		if has {
			expected[id] = p
		} else {
			missing++
		}
	}
	if len(pairs) != 171 || missing != 27 {
		t.Errorf("%d pairs, %d without a bucket", len(pairs), missing)
	}
	run, _, err := db.SeedSegmentRecalculationRun(ctx, user, SegmentRecalculationScope{SegmentID: segment, Audience: SegmentUser(user), OperationID: uuid.NewString()}, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = db.Pool.Query(ctx, "SELECT activity_id FROM segment_recalculation_run_activities WHERE run_id=$1", run)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, ok := expected[id]; !ok {
			t.Errorf("unexpected activity %s", id)
		}
		delete(expected, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range expected {
		t.Errorf("missing from recalculation: %v", p)
	}
}

func TestSegmentEligibilityVersionPeriods(t *testing.T) {
	db, user := segmentPRTestDB(t)
	ctx := t.Context()
	id := uuid.NewString()
	insertCandidateSegment(t, db, user, id, "Periods", "bike", "standard", "")
	cut := time.Now().UTC().Truncate(time.Second)
	exec := func(sql string, args ...any) {
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE segment_versions SET valid_from_at=NULL,valid_until_at=$2 WHERE segment_id=$1", id, cut)
	exec(`INSERT INTO segment_versions(segment_id,version_number,track,valid_from,created_by,valid_from_at,validity_basis,eligibility_sport_group)
 SELECT segment_id,2,track,CURRENT_DATE,created_by,$2,'editor_asserted','foot' FROM segment_versions WHERE segment_id=$1`, id, cut)
	expected := map[string]bool{}
	for _, kind := range []string{"cycling", "running"} {
		for _, at := range []time.Time{cut.Add(-time.Hour), cut} {
			activity, _ := insertSpatialCandidateActivity(t, db, user, kind)
			exec("UPDATE activities SET started_at=$2 WHERE id=$1", activity, at)
			want := at.Before(cut) == (kind == "cycling")
			if want {
				expected[activity] = true
			}
			got, err := GetSpatialCandidateSegments(ctx, db.Pool, SegmentMatchScope{ActivityID: activity, UserID: user, SegmentIDs: []string{id}}, candidateBucketKey(t, kind, ""), at)
			if err != nil || (len(got) == 1) != want {
				t.Fatalf("%s %v: candidates %d, want match %t, %v", kind, at, len(got), want, err)
			}
		}
	}
	seed := func(want int) string {
		run, total, err := db.SeedSegmentRecalculationRun(ctx, user, SegmentRecalculationScope{SegmentID: id, Audience: SegmentUser(user), OperationID: uuid.NewString(), IdempotencyKey: uuid.NewString()}, "test", nil)
		if err != nil || total != want {
			t.Fatalf("queued %d, want %d, %v", total, want, err)
		}
		return run
	}
	run := seed(2)
	for activity := range expected {
		var ok bool
		if err := db.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM segment_recalculation_run_activities WHERE run_id=$1 AND activity_id=$2)", run, activity).Scan(&ok); err != nil || !ok {
			t.Fatalf("missing activity %s: %v", activity, err)
		}
	}
	exec("UPDATE segment_versions SET validity_basis='rollback_retired' WHERE segment_id=$1", id)
	seed(0)
	for activity := range expected {
		basis, err := LoadSegmentMatchBasis(ctx, db.Pool, SegmentMatchScope{ActivityID: activity, UserID: user, SegmentIDs: []string{id}})
		if err != nil || basis == nil || len(basis.Courses) != 0 {
			t.Fatalf("retired candidates: %+v %v", basis, err)
		}
	}
}

type candidateQueryHook struct {
	Querier
	queries     int
	beforeExact func([]string)
}

func (q *candidateQueryHook) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	if q.queries == 2 {
		q.beforeExact(args[len(args)-1].([]string))
	}
	return q.Querier.Query(ctx, sql, args...)
}

func TestSegmentEligibilityBetweenSearches(t *testing.T) {
	db, user := segmentPRTestDB(t)
	ctx := t.Context()
	activity, at := insertSpatialCandidateActivity(t, db, user, "cycling")
	old, next, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertCandidateSegment(t, db, user, old, "Old", "bike", "standard", "")
	insertCandidateSegment(t, db, user, next, "Next", "foot", "standard", "")
	insertCandidateSegment(t, db, insertObjectAccessTestUser(t, db), hidden, "Hidden", "bike", "standard", "")
	if _, err := db.Pool.Exec(ctx, "UPDATE segments SET visibility='private' WHERE id=$1", hidden); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := db.Pool.QueryRow(ctx, "SELECT id FROM segment_versions WHERE segment_id=$1", old).Scan(&version); err != nil {
		t.Fatal(err)
	}
	scope := SegmentMatchScope{ActivityID: activity, UserID: user, SegmentIDs: []string{old, next, hidden}}
	hook := &candidateQueryHook{Querier: db.Pool, beforeExact: func(ids []string) {
		if len(ids) != 1 || ids[0] != version {
			t.Fatalf("preselection %v, want %s", ids, version)
		}
		if _, err := db.Pool.Exec(ctx, "UPDATE segment_versions SET eligibility_sport_group=CASE WHEN segment_id=$1 THEN 'foot' ELSE 'bike' END WHERE segment_id IN ($1,$2)", old, next); err != nil {
			t.Fatal(err)
		}
	}}
	key := candidateBucketKey(t, "cycling", "")
	got, err := GetSpatialCandidateSegments(ctx, hook, scope, key, at)
	if err != nil || len(got) != 0 || hook.queries != 2 {
		t.Fatalf("stale candidates %v, queries %d: %v", got, hook.queries, err)
	}
	basis, err := LoadSegmentMatchBasis(ctx, db.Pool, scope)
	if err != nil || len(basis.Courses) != 1 || basis.Courses[0].SegmentID != next {
		t.Fatalf("retry: %v %v", basis, err)
	}
	basis.Courses = got
	if _, err := db.StoreSegmentMatch(ctx, scope, &SegmentMatch{Basis: basis}, nil); !errors.Is(err, ErrSegmentMatchOutdated) {
		t.Fatalf("newly eligible course overlooked: %v", err)
	}
	scope.SegmentIDs = []string{old, hidden}
	hook.queries = 0
	got, err = GetSpatialCandidateSegments(ctx, hook, scope, key, at)
	if err != nil || len(got) != 0 || hook.queries != 1 {
		t.Fatalf("empty preselection: %v, queries %d: %v", got, hook.queries, err)
	}
}

func TestSegmentEligibilityBetweenCheckpointSearches(t *testing.T) {
	db, user := segmentPRTestDB(t)
	ctx := t.Context()
	activity, at := insertSpatialCandidateActivity(t, db, user, "cycling")
	course, err := db.CreateCheckpointCourse(ctx, user, &model.CheckpointCourseCreate{
		Name: "Checkpoint rule change", SportGroup: "bike", Visibility: "private",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 8, 49, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 8.01, 49.01, 30),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := SegmentMatchScope{ActivityID: activity, UserID: user, SegmentIDs: []string{course.ID}}
	key := candidateBucketKey(t, "cycling", "")
	initial, err := LoadSegmentMatchBasis(ctx, db.Pool, scope)
	if err != nil || initial == nil || len(initial.Checkpoints) != 1 {
		t.Fatalf("initial checkpoint: %+v, %v", initial, err)
	}
	hook := &candidateQueryHook{Querier: db.Pool, beforeExact: func(ids []string) {
		if len(ids) != 1 || ids[0] != initial.Checkpoints[0].VersionID {
			t.Fatalf("unexpected checkpoint preselection: %v", ids)
		}
		if _, err := db.Pool.Exec(ctx, "UPDATE segment_versions SET eligibility_allowed_predicates_set=true, eligibility_allowed_predicates='[]' WHERE id=$1", ids[0]); err != nil {
			t.Fatal(err)
		}
	}}
	got, err := GetCheckpointCandidateSegments(ctx, hook, scope, key, at)
	if err != nil || len(got) != 0 || hook.queries != 2 {
		t.Fatalf("stale checkpoint candidates %v, queries %d: %v", got, hook.queries, err)
	}
	if _, err := db.StoreSegmentMatch(ctx, scope, &SegmentMatch{Basis: initial}, nil); !errors.Is(err, ErrSegmentMatchOutdated) {
		t.Fatalf("stale checkpoint basis accepted: %v", err)
	}
}
