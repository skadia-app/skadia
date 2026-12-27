package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var segmentCorrection = &model.SegmentVersionChange{Kind: model.SegmentVersionChangeCorrection}

func changedSinceDaysAgo(days int, comparable bool) *model.SegmentVersionChange {
	return &model.SegmentVersionChange{
		Kind:         model.SegmentVersionChangeChangedSince,
		ValidFromDay: time.Now().UTC().AddDate(0, 0, -days).Format(time.DateOnly),
		TimeZone:     "UTC", Comparable: &comparable,
	}
}

func segmentEditStateForTest(t *testing.T, db *DB, segmentID, userID string, isAdmin bool) string {
	t.Helper()
	seg, err := db.GetSegmentWithOptions(t.Context(), segmentID, userID, isAdmin, GetSegmentOptions{IncludeState: true})
	if err != nil || seg == nil {
		t.Fatalf("load segment edit state: seg=%v err=%v", seg, err)
	}
	return seg.State
}

func updateSegmentWithState(t *testing.T, db *DB, segmentID, userID string, isAdmin bool, update model.SegmentUpdate) (*model.UpdatedSegment, error) {
	t.Helper()
	if update.State == "" {
		update.State = segmentEditStateForTest(t, db, segmentID, userID, isAdmin)
	}
	return db.UpdateSegment(t.Context(), segmentID, userID, isAdmin, &update)
}

func changeKindRequired(err error) *SegmentChangeKindRequiredError {
	required, _ := errors.AsType[*SegmentChangeKindRequiredError](err)
	return required
}

func TestClassifySegmentChange(t *testing.T) {
	cycling, running := sport.Predicate{Sport: "cycling"}, sport.Predicate{Sport: "running"}
	stored := segmentSettings{
		segmentType: "trail", bidirectional: true,
		typeMeta:   []byte(`{"surface":"Schotter","mtb_scale":"2","sac_scale":"","note":"a"}`),
		predicates: []sport.Predicate{cycling, running},
	}
	const wayDetails = `{"surface":"Schotter (grob)","mtb_scale":"2","note":"a"}`
	for name, tc := range map[string]struct {
		meta       string
		change     func(*segmentSettings)
		fields     []string
		asks       bool
		rules      bool
		comparable bool
	}{
		"nothing": {},
		"surface": {meta: `{"surface":"Asphalt","mtb_scale":"2"}`, fields: []string{"surface way"}, asks: true},
		"color of another spelling and an empty detail": {meta: `{"surface":"Schotter (grob)","mtb_scale":"2","sac_scale":null,"difficulty_color":""}`},
		"other key":       {meta: `{"surface":"Schotter (grob)","mtb_scale":"2","note":"b"}`},
		"fill a detail":   {meta: `{"surface":"Schotter (grob)","mtb_scale":"2","difficulty_color":"rot"}`, fields: []string{"difficulty_color way"}},
		"empty a detail":  {meta: `{"surface":"Schotter (grob)"}`, fields: []string{"mtb_scale way"}},
		"order of sports": {change: func(s *segmentSettings) { s.predicates = []sport.Predicate{running, cycling} }},
		"sports": {
			change: func(s *segmentSettings) { s.predicates = []sport.Predicate{cycling} },
			fields: []string{"allowed_predicates rules"}, asks: true, rules: true, comparable: true,
		},
		"no restriction": {
			change: func(s *segmentSettings) { s.predicates = nil },
			fields: []string{"allowed_predicates rules"}, asks: true, rules: true, comparable: true,
		},
		"direction": {
			change: func(s *segmentSettings) { s.bidirectional = false },
			fields: []string{"bidirectional rules"}, asks: true, rules: true, comparable: true,
		},
		"type that drops details": {
			meta: `{"note":"a"}`, change: func(s *segmentSettings) { s.segmentType = "wintersport" },
			fields: []string{"segment_type rules", "surface rules", "mtb_scale rules"}, asks: true, rules: true, comparable: true,
		},
		"direction and surface": {
			meta: `{"surface":"Asphalt","mtb_scale":"2"}`, change: func(s *segmentSettings) { s.bidirectional = false },
			fields: []string{"bidirectional rules", "surface way"}, asks: true, rules: true,
		},
		"direction and a new detail": {
			meta: `{"surface":"Schotter (grob)","mtb_scale":"2","sac_scale":"T2"}`, change: func(s *segmentSettings) { s.bidirectional = false },
			fields: []string{"bidirectional rules", "sac_scale way"}, asks: true, rules: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			next := stored
			next.typeMeta = []byte(wayDetails)
			if tc.meta != "" {
				next.typeMeta = []byte(tc.meta)
			}
			if tc.change != nil {
				tc.change(&next)
			}
			got, err := classifySegmentChange(stored, next)
			if err != nil {
				t.Fatal(err)
			}
			var fields []string
			for _, field := range got.fields {
				fields = append(fields, field.Field+" "+field.Concerns)
			}
			if !slices.Equal(fields, tc.fields) || got.ambiguous != tc.asks || got.rules != tc.rules {
				t.Errorf("fields %v, asks %v, rules %v, want %v, %v, %v", fields, got.ambiguous, got.rules, tc.fields, tc.asks, tc.rules)
			}
			wantComparable := tc.comparable
			if got.comparableDefault() != wantComparable {
				t.Errorf("comparableDefault %v, want %v", got.comparableDefault(), wantComparable)
			}
		})
	}
}

func segmentVersionCount(t *testing.T, db *DB, segmentID string) (versions, runs int) {
	t.Helper()
	if err := db.Pool.QueryRow(t.Context(), `
		SELECT (SELECT COUNT(*) FROM segment_versions WHERE segment_id = $1),
		       (SELECT COUNT(*) FROM segment_recalculation_runs WHERE segment_id = $1)`, segmentID).Scan(&versions, &runs); err != nil {
		t.Fatal(err)
	}
	return versions, runs
}

func TestCorrectSegmentDetails(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	segmentID, versionID := insertVersioningTestSegment(t, db, ownerID, "Corrected Details")
	insertVersioningTestActivity(t, db, ownerID, time.Now().Add(-time.Hour))
	update := func(meta string, change *model.SegmentVersionChange) (*model.UpdatedSegment, error) {
		return updateSegmentWithState(t, db, segmentID, ownerID, false, model.SegmentUpdate{SegmentTypeMeta: new(json.RawMessage(meta)), VersionChange: change})
	}
	if _, err := update(`{"surface":"Asphalt"}`, nil); err != nil {
		t.Fatalf("fill an empty detail: %v", err)
	}
	_, err := update(`{"surface":"Naturweg"}`, nil)
	required := changeKindRequired(err)
	if required == nil || required.Versions != 1 || len(required.Changed) != 1 {
		t.Fatalf("change without an answer: %v (%+v), want a question", err, required)
	}
	if got := required.Changed[0]; got.Field != "surface" || got.Old != "Asphalt" || got.New != "Naturweg" {
		t.Errorf("question about %+v", got)
	}
	group := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, versionID)
	for range 2 {
		segment, err := update(`{"surface":"Naturweg"}`, segmentCorrection)
		if err != nil || string(segment.SegmentTypeMeta) != `{"surface": "Naturweg"}` || segment.RecalculationRunID != nil {
			t.Fatalf("correct the surface: %+v, %v", segment, err)
		}
	}
	if versions, runs := segmentVersionCount(t, db, segmentID); versions != 1 || runs != 0 {
		t.Errorf("%d versions, %d runs after a correction, want 1 and 0", versions, runs)
	}
	if got := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, versionID); got != group {
		t.Errorf("leaderboard group = %s, want %s", got, group)
	}
	if _, err := update(`{"surface":"Asphalt"}`, &model.SegmentVersionChange{Kind: "new_version"}); !errors.Is(err, ErrSegmentValidation) {
		t.Errorf("deprecated new_version kind: %v, want ErrSegmentValidation", err)
	}
	if _, err := update(`{"surface":"Asphalt"}`, &model.SegmentVersionChange{Kind: "other"}); !errors.Is(err, ErrSegmentValidation) {
		t.Errorf("unknown kind: %v, want ErrSegmentValidation", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = NOW() - interval '1 day' WHERE segment_id = $1`, segmentID); err != nil {
		t.Fatal(err)
	}
	if _, err := update(`{"surface":"Asphalt"}`, segmentCorrection); !errors.Is(err, ErrSegmentValidation) {
		t.Errorf("correction without a version of today: %v, want ErrSegmentValidation", err)
	}
	if _, err := update(`{"surface":"Asphalt"}`, changedSinceDaysAgo(0, false)); !errors.Is(err, ErrSegmentVersionsReadOnly) {
		t.Errorf("changed_since without a version of today: %v, want ErrSegmentVersionsReadOnly", err)
	}
}

// Comparable alone decides whether the new version shares its predecessor's leaderboard.
func TestNewSegmentVersionLeaderboard(t *testing.T) {
	for name, tc := range map[string]struct {
		update model.SegmentUpdate
		same   bool
	}{
		"direction comparable":  {update: model.SegmentUpdate{Bidirectional: new(false)}, same: true},
		"direction separate":    {update: model.SegmentUpdate{Bidirectional: new(false)}, same: false},
		"sports comparable":     {update: model.SegmentUpdate{AllowedPredicates: json.RawMessage(`[{"sport":"cycling"}]`)}, same: true},
		"surface separate":      {update: model.SegmentUpdate{SegmentTypeMeta: new(json.RawMessage(`{"surface":"Naturweg"}`))}, same: false},
		"surface comparable":    {update: model.SegmentUpdate{SegmentTypeMeta: new(json.RawMessage(`{"surface":"Naturweg"}`))}, same: true},
		"direction and surface": {update: model.SegmentUpdate{Bidirectional: new(false), SegmentTypeMeta: new(json.RawMessage(`{"surface":"Naturweg"}`))}, same: false},
		"no setting separate":   {same: false},
		"no setting comparable": {same: true},
	} {
		t.Run(name, func(t *testing.T) {
			db, ownerID := segmentPRTestDB(t)
			segmentID, first := insertVersioningTestSegment(t, db, ownerID, "New Version Leaderboard")
			tc.update.VersionChange = changedSinceDaysAgo(0, tc.same)
			if _, err := updateSegmentWithState(t, db, segmentID, ownerID, false, tc.update); err != nil {
				t.Fatalf("UpdateSegment: %v", err)
			}
			second := latestSegmentVersionID(t, db, segmentID)
			if second == first {
				t.Fatal("no new version")
			}
			same := activeTestLeaderboardEquivalenceGroup(t, db, segmentID, first) == activeTestLeaderboardEquivalenceGroup(t, db, segmentID, second)
			if same != tc.same {
				t.Errorf("common leaderboard = %v, want %v", same, tc.same)
			}
		})
	}
}

// A correction evaluates the activities in the period of the version of today.
func TestCorrectSegmentRulesCreatesRun(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	segmentID, first := insertVersioningTestSegment(t, db, ownerID, "Corrected Rules")
	if _, err := db.Pool.Exec(t.Context(), `UPDATE segments SET visibility = 'private' WHERE id = $1`, segmentID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	insertVersioningTestActivity(t, db, ownerID, now.AddDate(0, 0, -20))
	today := insertVersioningTestActivity(t, db, ownerID, now.Add(-time.Hour))
	if _, err := updateSegmentWithState(t, db, segmentID, ownerID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(10, false)}); err != nil {
		t.Fatal(err)
	}
	second := latestSegmentVersionID(t, db, segmentID)
	var boundary time.Time
	if err := db.Pool.QueryRow(t.Context(), `SELECT valid_from_at FROM segment_versions WHERE id = $1`, second).Scan(&boundary); err != nil {
		t.Fatal(err)
	}

	segment, err := updateSegmentWithState(t, db, segmentID, ownerID, false, model.SegmentUpdate{
		SegmentType: new("trail"), Bidirectional: new(false), AllowedPredicates: json.RawMessage(`[{"sport":"cycling"}]`), VersionChange: segmentCorrection,
	})
	if err != nil || segment.RecalculationRunID == nil {
		t.Fatalf("correct the rules: %+v, %v", segment, err)
	}
	var from, until *time.Time
	var activities []string
	if err := db.Pool.QueryRow(t.Context(), `
		SELECT requested_from_at, requested_until_at,
		       ARRAY(SELECT activity_id::text FROM segment_recalculation_run_activities WHERE run_id = r.id)
		FROM segment_recalculation_runs r WHERE id = $1`, *segment.RecalculationRunID).Scan(&from, &until, &activities); err != nil {
		t.Fatal(err)
	}
	if from == nil || !from.Equal(boundary) || until != nil || !slices.Equal(activities, []string{today}) {
		t.Errorf("run from %v until %v over %v, want from %v over %s", from, until, activities, boundary, today)
	}
	var versions []string
	if err := db.Pool.QueryRow(t.Context(), `
		SELECT array_agg(concat_ws(' ', eligibility_segment_type, eligibility_bidirectional, eligibility_allowed_predicates IS NOT NULL) ORDER BY version_number)
		FROM segment_versions WHERE segment_id = $1`, segmentID).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if want := []string{"standard t f", "trail f t"}; !slices.Equal(versions, want) {
		t.Errorf("versions %q, want %q", versions, want)
	}
	if !courseEligibilityPresetExists(t, db, segmentID, second, "trail") || !courseEligibilityPresetExists(t, db, segmentID, first, "standard") {
		t.Error("the eligibility does not follow the versions")
	}
}

func TestSegmentSettingsLimits(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	adminID := insertObjectAccessTestUser(t, db)
	line, _ := insertVersioningTestSegment(t, db, ownerID, "Limits Line")
	lift, _ := insertVersioningTestSegment(t, db, ownerID, "Limits Lift")
	if _, err := db.Pool.Exec(ctx, `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`, lift, time.Now().UnixNano()); err != nil {
		t.Fatalf("make a lift: %v", err)
	}
	course, err := db.CreateCheckpointCourse(ctx, ownerID, &model.CheckpointCourseCreate{
		Name: "Limits Checkpoints", SportGroup: "bike", Visibility: "private",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 8.000, 49.000, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 8.020, 49.020, 30),
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, course.ID) })

	surface := func(value string) *json.RawMessage { return new(json.RawMessage(`{"surface":"` + value + `"}`)) }
	for _, tc := range []struct {
		name, segmentID string
		asAdmin         bool
		update          model.SegmentUpdate
		want            error
	}{
		{"admin fills the surface", line, true, model.SegmentUpdate{SegmentTypeMeta: surface("Asphalt")}, nil},
		{"admin corrects the surface unasked", line, true, model.SegmentUpdate{SegmentTypeMeta: surface("Naturweg")}, nil},
		{"admin changes the direction", line, true, model.SegmentUpdate{Bidirectional: new(false)}, ErrSegmentSettingsOwnerOnly},
		{"admin corrects the direction", line, true, model.SegmentUpdate{Bidirectional: new(false), VersionChange: segmentCorrection}, ErrSegmentSettingsOwnerOnly},
		{"admin changes the type", line, true, model.SegmentUpdate{SegmentType: new("trail"), VersionChange: segmentCorrection}, ErrSegmentSettingsOwnerOnly},
		{"admin adds a version", line, true, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}, ErrSegmentSettingsOwnerOnly},
		{"rename a lift", lift, false, model.SegmentUpdate{Name: new("Renamed"), Description: new("text")}, nil},
		{"surface of a lift", lift, false, model.SegmentUpdate{SegmentTypeMeta: surface("Asphalt")}, ErrSegmentOSMLift},
		{"climb type of a lift", lift, true, model.SegmentUpdate{ClimbType: new("bergauf")}, ErrSegmentOSMLift},
		{"direction of a lift", lift, true, model.SegmentUpdate{Bidirectional: new(false)}, ErrSegmentOSMLift},
		{"version of a lift", lift, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}, ErrSegmentOSMLift},
		{"rename checkpoints", course.ID, false, model.SegmentUpdate{Name: new("Renamed"), ClimbType: new("bergauf")}, nil},
		{"fill the surface of checkpoints", course.ID, false, model.SegmentUpdate{SegmentTypeMeta: surface("Asphalt")}, ErrSegmentValidation},
		{"direction of checkpoints", course.ID, false, model.SegmentUpdate{Bidirectional: new(!course.Bidirectional)}, ErrSegmentValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := ownerID
			if tc.asAdmin {
				userID = adminID
			}
			segment, err := updateSegmentWithState(t, db, tc.segmentID, userID, tc.asAdmin, tc.update)
			if !errors.Is(err, tc.want) || (segment == nil) != (tc.want != nil) {
				t.Errorf("segment %v, error %v, want %v", segment, err, tc.want)
			}
		})
	}
}

// The question about the change comes before the one about the privacy zone, and
// the last request carries both answers.
func TestSegmentChangeAndZoneAreAskedInTurn(t *testing.T) {
	f := newSegmentZoneFixture(t)
	f.setZone(t, true)
	segmentID := f.create(t, "private", segmentZoneInside)
	if _, err := updateSegmentWithState(t, f.db, segmentID, f.ownerID, false, model.SegmentUpdate{SegmentTypeMeta: new(json.RawMessage(`{"surface":"Asphalt"}`))}); err != nil {
		t.Fatal(err)
	}
	update := model.SegmentUpdate{
		State:           segmentEditStateForTest(t, f.db, segmentID, f.ownerID, false),
		SegmentTypeMeta: new(json.RawMessage(`{"surface":"Naturweg"}`)), Visibility: new("shared"), AccessScopeID: &f.scopeID,
	}
	before := f.state(t)
	send := func() error {
		_, err := f.db.UpdateSegment(t.Context(), segmentID, f.ownerID, false, &update)
		return err
	}
	if err := send(); changeKindRequired(err) == nil {
		t.Fatalf("first request: %v, want the question about the change", err)
	}
	update.VersionChange = segmentCorrection
	if err := send(); !errors.Is(err, ErrPrivacyZoneConfirmationRequired) {
		t.Fatalf("second request: %v, want the question about the zone", err)
	}
	if after := f.state(t); after != before {
		t.Fatalf("a refused step changed the segment: %s, before %s", after, before)
	}
	update.PrivacyZoneConfirmed = true
	if err := send(); err != nil {
		t.Fatalf("both answers: %v", err)
	}
	segment, err := f.db.GetSegment(t.Context(), segmentID, f.ownerID, false, false)
	if err != nil || segment.Visibility != "shared" || string(segment.SegmentTypeMeta) != `{"surface": "Naturweg"}` {
		t.Errorf("stored segment %+v, %v", segment, err)
	}
}

func TestNormalizeSurfaceLabel(t *testing.T) {
	cases := []struct {
		input, want string
	}{
		{"", ""},
		{"Asphalt", "Asphalt"},
		{"Pflaster", "Pflaster"},
		{"Schotter", "Schotter (grob)"}, // historic: promoted to grob
		{"Schotter (fein)", "Schotter (fein)"},
		{"Schotter (grob)", "Schotter (grob)"},
		{"Erde", "Naturweg"}, // historic
		{"Naturweg", "Naturweg"},
		{"Naturweg (fest)", "Naturweg (fest)"}, // user-only sub-type: pass through
		{"Holz", "Holz"},
		{"Sportbelag", "Sportbelag"},
		{"Schnee", "Schnee"},
		{"Wechselnd", "Wechselnd"},  // editor-only: pass through
		{"   Asphalt  ", "Asphalt"}, // trim whitespace
		{"Unbekannt", "Unbekannt"},
		{"NonsenseValue", "NonsenseValue"}, // unknown stays raw (UI falls back)
	}
	for _, c := range cases {
		got := normalizeSurfaceLabel(c.input)
		if got != c.want {
			t.Errorf("normalizeSurfaceLabel(%q) = %q, want %q", c.input, got, c.want)
		}
	}
}
