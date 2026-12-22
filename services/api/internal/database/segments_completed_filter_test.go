package database

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestListSegmentsCompletedOnlyFiltersByUserEffort(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	prefix := fmt.Sprintf("completed-filter-%d", time.Now().UnixNano())

	completed := createCompletedFilterSegment(t, db, userID, prefix+"-completed")
	incomplete := createCompletedFilterSegment(t, db, userID, prefix+"-incomplete")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, []string{completed.ID, incomplete.ID})
	})

	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}

	versionID := latestSegmentVersionID(t, db, completed.ID)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, $5, 60, 'cycling', 'generic')
	`, completed.ID, versionID, act.ID, userID, time.Now().UTC()); err != nil {
		t.Fatalf("insert segment effort: %v", err)
	}

	all, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:       userID,
		Name:         prefix,
		SegmentTypes: "standard",
		Limit:        -1,
	})
	if err != nil {
		t.Fatalf("ListSegments all: %v", err)
	}
	if len(all.Segments) != 2 {
		t.Fatalf("all segments count = %d, want 2", len(all.Segments))
	}

	wantCounts := map[string]int{completed.ID: 1, incomplete.ID: 0}
	for _, segment := range all.Segments {
		want, ok := wantCounts[segment.ID]
		if !ok {
			t.Fatalf("unexpected or duplicate segment %s", segment.ID)
		}
		if segment.RiddenCount != want {
			t.Fatalf("batched ridden count for %s = %d, want %d", segment.ID, segment.RiddenCount, want)
		}
		delete(wantCounts, segment.ID)
	}

	onlyCompleted, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:        userID,
		Name:          prefix,
		SegmentTypes:  "standard",
		CompletedOnly: true,
		Limit:         -1,
	})
	if err != nil {
		t.Fatalf("ListSegments completed only: %v", err)
	}
	if len(onlyCompleted.Segments) != 1 {
		t.Fatalf("completed segments count = %d, want 1", len(onlyCompleted.Segments))
	}
	if onlyCompleted.Segments[0].ID != completed.ID {
		t.Fatalf("completed segment id = %s, want %s", onlyCompleted.Segments[0].ID, completed.ID)
	}
	if onlyCompleted.Segments[0].RiddenCount != 1 {
		t.Fatalf("completed segment ridden_count = %d, want 1", onlyCompleted.Segments[0].RiddenCount)
	}
}

func TestListSegmentsCompletedOnlyFiltersLiftSegments(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	prefix := fmt.Sprintf("completed-lift-filter-%d", time.Now().UnixNano())

	completed := createCompletedFilterSegmentOfType(t, db, userID, prefix+"-completed", "lift")
	incomplete := createCompletedFilterSegmentOfType(t, db, userID, prefix+"-incomplete", "lift")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, []string{completed.ID, incomplete.ID})
	})

	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}

	versionID := latestSegmentVersionID(t, db, completed.ID)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, $5, 60, 'cycling', 'generic')
	`, completed.ID, versionID, act.ID, userID, time.Now().UTC()); err != nil {
		t.Fatalf("insert segment effort: %v", err)
	}

	onlyCompleted, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:        userID,
		Name:          prefix,
		SegmentTypes:  "lift",
		CompletedOnly: true,
		Limit:         -1,
	})
	if err != nil {
		t.Fatalf("ListSegments completed lift only: %v", err)
	}
	if len(onlyCompleted.Segments) != 1 {
		t.Fatalf("completed lift segments count = %d, want 1", len(onlyCompleted.Segments))
	}
	if onlyCompleted.Segments[0].ID != completed.ID {
		t.Fatalf("completed lift segment id = %s, want %s", onlyCompleted.Segments[0].ID, completed.ID)
	}
}

func TestListSegmentsLimitMinusOneKeepsAllRowsAndGeoJSON(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	prefix := fmt.Sprintf("limit-minus-one-%d", time.Now().UnixNano())

	first := createCompletedFilterSegment(t, db, userID, prefix+"-a")
	second := createCompletedFilterSegment(t, db, userID, prefix+"-b")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, []string{first.ID, second.ID})
	})

	result, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:         userID,
		Name:           prefix,
		SegmentTypes:   "standard",
		IncludeGeoJSON: true,
		Limit:          -1,
	})
	if err != nil {
		t.Fatalf("ListSegments: %v", err)
	}
	if len(result.Segments) != 2 {
		t.Fatalf("segments count = %d, want 2", len(result.Segments))
	}
	if result.HasMore {
		t.Fatal("has_more = true, want false for limit=-1")
	}
	for _, segment := range result.Segments {
		if segment.TrackGeoJSON == nil || !strings.Contains(*segment.TrackGeoJSON, "LineString") {
			t.Fatalf("segment %s missing LineString GeoJSON: %#v", segment.ID, segment.TrackGeoJSON)
		}
	}
}

func TestListSegmentsElevationKindFiltersProjection(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	prefix := fmt.Sprintf("elevation-kind-%d", time.Now().UnixNano())

	flat := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-flat", "standard", "standard", nil)
	uphill := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-uphill", "standard", "bergauf", nil)
	hillyKind := "hilly"
	hilly := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-hilly", "standard", "standard", &hillyKind)
	downhill := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-downhill", "standard", "bergab", nil)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, []string{flat.ID, uphill.ID, hilly.ID, downhill.ID})
	})

	for _, tc := range []struct {
		kind string
		want string
	}{
		{"flat", flat.ID},
		{"uphill", uphill.ID},
		{"hilly", hilly.ID},
		{"downhill", downhill.ID},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			result, err := db.ListSegments(ctx, model.ListSegmentsParams{
				UserID:        userID,
				Name:          prefix,
				SegmentTypes:  "standard",
				ElevationKind: tc.kind,
				Limit:         -1,
			})
			if err != nil {
				t.Fatalf("ListSegments: %v", err)
			}
			if len(result.Segments) != 1 {
				t.Fatalf("segments count = %d, want 1 (%s)", len(result.Segments), tc.want)
			}
			if result.Segments[0].ID != tc.want {
				t.Fatalf("segment id = %s, want %s", result.Segments[0].ID, tc.want)
			}
			if result.Segments[0].ElevationKind != tc.kind {
				t.Fatalf("elevation_kind = %s, want %s", result.Segments[0].ElevationKind, tc.kind)
			}
		})
	}
}

func TestListSegmentsElevationKindDoesNotIncludeLiftsByAccident(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	prefix := fmt.Sprintf("elevation-lift-gate-%d", time.Now().UnixNano())

	standard := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-standard", "standard", "bergauf", nil)
	lift := createCompletedFilterSegmentWithElevation(t, db, userID, prefix+"-lift", "lift", "standard", nil)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = ANY($1::uuid[])`, []string{standard.ID, lift.ID})
	})

	result, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:        userID,
		Name:          prefix,
		ElevationKind: "uphill",
		Limit:         -1,
	})
	if err != nil {
		t.Fatalf("ListSegments without lift type: %v", err)
	}
	if len(result.Segments) != 1 || result.Segments[0].ID != standard.ID {
		t.Fatalf("segments without explicit lift = %#v, want only %s", result.Segments, standard.ID)
	}

	withLift, err := db.ListSegments(ctx, model.ListSegmentsParams{
		UserID:        userID,
		Name:          prefix,
		SegmentTypes:  "standard,lift",
		ElevationKind: "uphill",
		Limit:         -1,
	})
	if err != nil {
		t.Fatalf("ListSegments with lift type: %v", err)
	}
	if len(withLift.Segments) != 2 {
		t.Fatalf("segments with explicit lift = %d, want 2", len(withLift.Segments))
	}
}

func createCompletedFilterSegment(t *testing.T, db *DB, userID, name string) *model.Segment {
	return createCompletedFilterSegmentOfType(t, db, userID, name, "standard")
}

func createCompletedFilterSegmentOfType(t *testing.T, db *DB, userID, name, segmentType string) *model.Segment {
	t.Helper()
	segment, err := db.CreateSegment(context.Background(), userID, &model.SegmentCreate{
		Name:         name,
		SportGroup:   "bike",
		SegmentType:  segmentType,
		GeoJSONTrack: `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`,
		Visibility:   "public",
	})
	if err != nil {
		t.Fatalf("CreateSegment %s: %v", name, err)
	}
	return segment
}

func createCompletedFilterSegmentWithElevation(t *testing.T, db *DB, userID, name, segmentType, climbType string, elevationKind *string) *model.Segment {
	t.Helper()
	segment, err := db.CreateSegment(context.Background(), userID, &model.SegmentCreate{
		Name:          name,
		SportGroup:    "bike",
		SegmentType:   segmentType,
		GeoJSONTrack:  `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`,
		Visibility:    "public",
		ClimbType:     climbType,
		ElevationKind: elevationKind,
	})
	if err != nil {
		t.Fatalf("CreateSegment %s: %v", name, err)
	}
	return segment
}

func latestSegmentVersionID(t *testing.T, db *DB, segmentID string) string {
	t.Helper()
	var versionID string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT id FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number DESC
		LIMIT 1
	`, segmentID).Scan(&versionID); err != nil {
		t.Fatalf("latest segment version: %v", err)
	}
	return versionID
}

func TestListSegmentsVisibilityFiltersWithResolvedScopes(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	name := "visibility-" + userID
	segment := createCompletedFilterSegment(t, db, userID, name)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
	})

	for _, tc := range []struct {
		filter string
		want   int
	}{
		{"public", 1},
		{"private", 0},
		{"public,private", 1},
		{"shared", 0},
		{"public,shared,private", 1},
		{"unknown", 0},
	} {
		t.Run(tc.filter, func(t *testing.T) {
			result, err := db.ListSegments(t.Context(), model.ListSegmentsParams{
				UserID: userID, Name: name, VisibilityFilter: tc.filter,
				VisibleAccessScopeIDs: []string{"00000000-0000-4000-8000-000000000099"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Segments) != tc.want || tc.want == 1 && result.Segments[0].ID != segment.ID {
				t.Fatalf("got %v, want %d matching segments", result.Segments, tc.want)
			}
		})
	}
}

func TestListSegmentsMixedCourseBoundsAndCursor(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	name := "bounds-" + userID
	line := createCompletedFilterSegment(t, db, userID, name+"-line")
	course, err := db.CreateCheckpointCourse(ctx, userID, &model.CheckpointCourseCreate{
		Name: name + "-controls", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 11, 45, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 11.01, 45.01, 30),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = ANY($1::uuid[])", []string{line.ID, course.ID})
	})
	if _, err := db.Pool.Exec(ctx, "UPDATE segments SET created_at = NOW() - INTERVAL '1 day' WHERE id = $1", line.ID); err != nil {
		t.Fatal(err)
	}
	p := model.ListSegmentsParams{
		UserID: userID, Name: name, CourseKinds: []string{"line", "checkpoint_sequence"},
		SegmentTypes: "standard, lap", Limit: 1, BBox: "6,44,12,48",
	}
	page := func(wantID string, more bool) string {
		t.Helper()
		result, err := db.ListSegments(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Segments) != 1 || result.Segments[0].ID != wantID || result.HasMore != more || (result.NextCursor != "") != more {
			t.Fatalf("page = %+v, want %s, more=%t", result, wantID, more)
		}
		if (result.Segments[0].TrackGeoJSON != nil) != p.IncludeGeoJSON {
			t.Fatalf("unexpected geometry for IncludeGeoJSON=%t", p.IncludeGeoJSON)
		}
		return result.NextCursor
	}
	p.Cursor = page(course.ID, true)
	page(line.ID, false)

	p.Cursor = ""
	p.BBox = "6,46,8,48"
	page(line.ID, false)
	p.IncludeGeoJSON = true
	page(line.ID, false)
	p.BBox = "10,44,12,46"
	p.SegmentTypes = "lap"
	page(course.ID, false)
	p.CourseKinds = []string{"checkpoint_sequence"}
	p.IncludeGeoJSON = false
	page(course.ID, false)
}

func TestListSegmentsDifficultyAndSurface(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	name := "difficulty-" + userID
	for _, row := range []struct {
		suffix, meta string
	}{
		{"both", `{"sac_scale":"T2","mtb_scale":"S1","surface":"Sand"}`},
		{"one", `{"mtb_scale":"S1","surface":"Sand"}`},
		{"other", `{"sac_scale":"T2","surface":"Fels"}`},
	} {
		segment := createCompletedFilterSegment(t, db, userID, name+"-"+row.suffix)
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
		})
		if _, err := db.Pool.Exec(ctx, "UPDATE segments SET segment_type_meta = $1 WHERE id = $2", row.meta, segment.ID); err != nil {
			t.Fatal(err)
		}
	}
	params := model.ListSegmentsParams{
		UserID: userID, Name: name, SacScale: "T1,T2", MtbScale: "S1", Surface: "Sand",
	}
	for mode, count := range map[string]int{"any": 2, "all": 1, "": 1} {
		params.DifficultyMatch = mode
		result, err := db.ListSegments(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Segments) != count {
			t.Errorf("mode %q returned %d rows, want %d", mode, len(result.Segments), count)
		}
	}
}

func TestListSegmentsReturnsBidirectional(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	name := "direction-" + userID
	want := map[string]bool{}
	for _, bidirectional := range []bool{true, false} {
		segment, err := db.CreateSegment(ctx, userID, &model.SegmentCreate{
			Name: name, SportGroup: "bike", SegmentType: "standard", Visibility: "private",
			GeoJSONTrack:  `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`,
			Bidirectional: &bidirectional,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
		})
		want[segment.ID] = bidirectional
	}
	// Both select variants must return the stored value.
	for _, kinds := range [][]string{nil, {"line", "checkpoint_sequence"}} {
		result, err := db.ListSegments(ctx, model.ListSegmentsParams{UserID: userID, Name: name, CourseKinds: kinds})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Segments) != len(want) {
			t.Fatalf("got %d segments, want %d", len(result.Segments), len(want))
		}
		for _, segment := range result.Segments {
			if segment.Bidirectional != want[segment.ID] {
				t.Errorf("kinds %v: bidirectional = %t, want %t", kinds, segment.Bidirectional, want[segment.ID])
			}
		}
	}
}

func TestListSegmentsRiddenOrOwn(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	name := "ridden-or-own-" + userID
	var otherID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $1 || '@example.com', 'local') RETURNING id
	`, name).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE name LIKE $1", name+"%")
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", otherID)
	})

	createCompletedFilterSegment(t, db, userID, name+"-own")
	createCompletedFilterSegmentOfType(t, db, userID, name+"-own-lift", "lift")
	ownRidden := createCompletedFilterSegment(t, db, userID, name+"-own-ridden")
	createCompletedFilterSegment(t, db, otherID, name+"-other")
	otherRidden := createCompletedFilterSegment(t, db, otherID, name+"-other-ridden")
	otherPrivate := createCompletedFilterSegment(t, db, otherID, name+"-other-private")
	imported := createCompletedFilterSegmentOfType(t, db, userID, name+"-imported-lift", "lift")
	importedRidden := createCompletedFilterSegmentOfType(t, db, userID, name+"-imported-lift-ridden", "lift")
	for i, lift := range []string{imported.ID, importedRidden.ID} {
		if _, err := db.Pool.Exec(ctx, "UPDATE segments SET osm_lift_id = $1 WHERE id = $2", -(time.Now().UnixNano() + int64(i)), lift); err != nil {
			t.Fatal(err)
		}
	}

	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{SportType: "cycling", StartedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	for _, segment := range []*model.Segment{ownRidden, otherRidden, otherPrivate, importedRidden} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
			VALUES ($1, $2, $3, $4, $5, 60, 'cycling', 'generic')
		`, segment.ID, latestSegmentVersionID(t, db, segment.ID), act.ID, userID, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	// The filter must not widen what the viewer may see.
	if _, err := db.Pool.Exec(ctx, "UPDATE segments SET visibility = 'private' WHERE id = $1", otherPrivate.ID); err != nil {
		t.Fatal(err)
	}

	ridden := []string{"-imported-lift-ridden", "-other-ridden", "-own-ridden"}
	for _, tc := range []struct {
		label  string
		params model.ListSegmentsParams
		want   []string
	}{
		{"ridden or own", model.ListSegmentsParams{RiddenOrOwn: true},
			[]string{"-imported-lift-ridden", "-other-ridden", "-own", "-own-lift", "-own-ridden"}},
		{"with visibility filter", model.ListSegmentsParams{RiddenOrOwn: true, VisibilityFilter: "public"},
			[]string{"-imported-lift-ridden", "-other-ridden", "-own", "-own-lift", "-own-ridden"}},
		{"completed only", model.ListSegmentsParams{CompletedOnly: true}, ridden},
		{"both", model.ListSegmentsParams{CompletedOnly: true, RiddenOrOwn: true}, ridden},
		{"with ridden lifts only", model.ListSegmentsParams{RiddenOrOwn: true, LiftsOnlyRidden: true},
			[]string{"-imported-lift-ridden", "-other-ridden", "-own", "-own-ridden"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			tc.params.UserID, tc.params.Name, tc.params.Limit = userID, name, -1
			result, err := db.ListSegments(ctx, tc.params)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(result.Segments))
			for _, segment := range result.Segments {
				got = append(got, strings.TrimPrefix(segment.Name, name))
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("pages", func(t *testing.T) {
		var got []string
		params := model.ListSegmentsParams{UserID: userID, Name: name, RiddenOrOwn: true, Limit: 2}
		for page := 1; ; page++ {
			result, err := db.ListSegments(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			for _, segment := range result.Segments {
				got = append(got, strings.TrimPrefix(segment.Name, name))
			}
			if !result.HasMore {
				break
			}
			if len(result.Segments) != params.Limit || page == 3 {
				t.Fatalf("page %d has %d segments and more to come", page, len(result.Segments))
			}
			params.Cursor = result.NextCursor
		}
		slices.Sort(got)
		if want := []string{"-imported-lift-ridden", "-other-ridden", "-own", "-own-lift", "-own-ridden"}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestNewSegmentsArePrivateByDefault(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	segment, err := db.CreateSegment(ctx, userID, &model.SegmentCreate{
		Name: "default-line", SportGroup: "bike", SegmentType: "standard",
		GeoJSONTrack: `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	course, err := db.CreateCheckpointCourse(ctx, userID, &model.CheckpointCourseCreate{
		Name: "default-controls", SportGroup: "bike",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 11, 45, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 11.01, 45.01, 30),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = ANY($1::uuid[])", []string{segment.ID, course.ID})
	})
	for _, created := range []*model.Segment{segment, course} {
		if created.Visibility != "private" {
			t.Errorf("%s: visibility = %q, want private", created.Name, created.Visibility)
		}
	}
}
