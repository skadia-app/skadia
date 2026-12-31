package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

type ruleValueFixture struct {
	h       *Handler
	fixture *pgxpool.Pool
	user    string
}

func newRuleValueFixture(t *testing.T) ruleValueFixture {
	t.Helper()
	fixture := testdb.Open(t)
	user := insertTestUser(t, fixture)
	pool, accounts := strict.Open(t)
	return ruleValueFixture{&Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}, fixture, user}
}

// request sends one of the user's own requests through its handler.
func (f ruleValueFixture) request(t *testing.T, handle http.HandlerFunc, id, body string) []byte {
	t.Helper()
	return f.requestURL(t, handle, "/", id, body)
}

func (f ruleValueFixture) requestURL(t *testing.T, handle http.HandlerFunc, url, id, body string) []byte {
	t.Helper()
	req := ruleSafetyRequest(http.MethodPost, url, f.user, id, body)
	w := httptest.NewRecorder()
	handle(w, req.WithContext(dbaccount.As(req.Context(), f.user)))
	if w.Code < 200 || w.Code > 299 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func (f ruleValueFixture) activity(t *testing.T, columns, values string) string {
	t.Helper()
	var id string
	if err := f.fixture.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, distance_m, `+columns+`)
		VALUES ($1, 'cycling', '2025-01-01 10:00Z', 5000, `+values+`) RETURNING id::text`, f.user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f ruleValueFixture) recompute(t *testing.T, id string) {
	t.Helper()
	if _, err := f.h.reprocessTags(dbaccount.As(t.Context(), f.user), id, f.user, nil); err != nil {
		t.Fatal(err)
	}
}

// Options of the user's "apply rules" action.
const (
	overrideValues = "override_manual_values=true"
	overrideTags   = "override_tag_removals=true"
)

// apply calls "apply rules" for one rule, or for all without an ID.
func (f ruleValueFixture) apply(t *testing.T, ruleID, query string) []byte {
	t.Helper()
	handle := f.h.ApplyRules
	if ruleID != "" {
		handle = f.h.ApplySingleRule
	}
	return f.requestURL(t, handle, "/?"+query, ruleID, "")
}

// preview shows what "apply rules" would do, as "action area or tag" with the
// reason that holds it back, and how many values set by hand it keeps.
func (f ruleValueFixture) preview(t *testing.T, ruleID, options string) (effects []string, kept int) {
	t.Helper()
	var result struct {
		Matches []struct {
			Rules []struct{ Action, Area, Reason string }
		}
		Kept       int `json:"kept_manual_values_total"`
		Activities int `json:"kept_manual_value_activities_total"`
	}
	if err := json.Unmarshal(f.apply(t, ruleID, "dry_run=true&compare=true&"+options), &result); err != nil {
		t.Fatal(err)
	}
	for _, match := range result.Matches {
		for _, hit := range match.Rules {
			effects = append(effects, strings.Join(strings.Fields(hit.Action+" "+hit.Area+" "+hit.Reason), " "))
		}
	}
	if result.Activities != min(result.Kept, 1) {
		t.Errorf("%d activities keep %d values", result.Activities, result.Kept)
	}
	return effects, result.Kept
}

// applyRules runs the user's "apply rules" action and waits for its job.
func (f ruleValueFixture) applyRules(t *testing.T, ruleID, options string) {
	t.Helper()
	var job struct {
		ID string `json:"job_id"`
	}
	if err := json.Unmarshal(f.apply(t, ruleID, options), &job); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for status := ""; status != "completed"; time.Sleep(20 * time.Millisecond) {
		if err := f.fixture.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, job.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "failed" {
			t.Fatal("the job that applies the rules failed")
		}
	}
}

func (f ruleValueFixture) wantValues(t *testing.T, id, when, want string) {
	t.Helper()
	var got string
	if err := f.fixture.QueryRow(t.Context(), `SELECT concat_ws(' ', visibility, 'map', NOT hide_map,
		'totals', NOT exclude_from_totals, 'load', NOT exclude_from_load, 'records', NOT exclude_from_records,
		'indoor', is_indoor, 'electric', is_electric, 'commute', is_commute)
		FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", when, got, want)
	}
}

// Rules leave every value the user set by hand alone and still write the
// others, also when the user applies them. Only the option of that action
// replaces the values.
func TestAutomaticRulesKeepHandSetValues(t *testing.T) {
	f := newRuleValueFixture(t)
	electric := ruleSafetyTag(t, f.fixture, f.user, "E-Bike", true)
	commute := ruleSafetyTag(t, f.fixture, f.user, "Pendeln", true)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[
		{"action":"set_visibility","params":{"visibility":"public"}},
		{"action":"set_field","params":{"field":"hide_map","value":false}},
		{"action":"set_counting","params":{"areas":["totals","load","records"],"counts":true}},
		{"action":"set_field","params":{"field":"is_indoor","value":true}},
		{"action":"add_tag","params":{"tag_id":"`+electric+`"}},
		{"action":"set_field","params":{"field":"is_commute","value":true}}]`)

	const (
		excluded = "exclude_from_totals, exclude_from_load, exclude_from_records"
		byRules  = "public map t totals t load t records t indoor t electric t commute t"
	)
	untouched := f.activity(t, excluded, "true, true, true")
	id := f.activity(t, excluded, "true, true, true")
	f.request(t, f.h.UpdateActivity, id, `{"visibility":"bekannte","hide_map":true,"counting":{"totals":false},"is_indoor":false,"is_electric":false}`)
	f.request(t, f.h.AssignActivitiesToTag, commute, `{"activity_ids":["`+id+`"]}`)
	f.request(t, f.h.UnassignActivitiesFromTag, commute, `{"activity_ids":["`+id+`"]}`)
	if err := f.h.DB.UpsertBestEffortExclusion(dbaccount.As(t.Context(), f.user), f.user, id, database.AllEffortCategories); err != nil {
		t.Fatal(err)
	}

	f.recompute(t, untouched)
	f.wantValues(t, untouched, "recomputed without edits", byRules)
	f.recompute(t, id)
	f.wantValues(t, id, "recomputed after edits", "bekannte map f totals f load t records f indoor f electric f commute f")

	f.applyRules(t, "", "")
	f.wantValues(t, id, "rules applied by the user", "bekannte map f totals f load t records f indoor f electric f commute f")
	f.applyRules(t, "", overrideValues)
	f.wantValues(t, id, "values set by hand replaced", byRules)

	// The values now come from rules again.
	f.setActions(t, `[{"action":"set_visibility","params":{"visibility":"private"}},
		{"action":"set_counting","params":{"areas":["totals","records"],"counts":false}}]`)
	f.recompute(t, id)
	f.wantValues(t, id, "recomputed after applying", "private map t totals f load t records f indoor t electric t commute t")
}

// Modifier tags in the tag list of an edit set the same values.
func TestAutomaticRulesKeepModifierTagsOfAnEdit(t *testing.T) {
	f := newRuleValueFixture(t)
	ruleSafetyTag(t, f.fixture, f.user, "Indoor", true)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[{"action":"set_field","params":{"field":"is_indoor","value":false}}]`)
	id := f.activity(t, "is_indoor", "false")
	f.request(t, f.h.UpdateActivity, id, `{"tags":["Indoor"]}`)
	f.recompute(t, id)
	f.wantValues(t, id, "recomputed", "private map t totals t load t records t indoor t electric f commute f")
}

// Nobody recorded who set the visibility of an activity stored before the
// marks existed. A rule may narrow it. To widen it takes the option.
func TestAutomaticRulesDoNotWidenAnUnknownVisibility(t *testing.T) {
	f := newRuleValueFixture(t)
	ruleID := ruleSafetyRule(t, f.fixture, f.user, true, nil, `[]`)
	id := f.activity(t, "visibility, hide_map, manual_fields", "'bekannte', true, '{unknown_visibility}'")
	for _, step := range []struct {
		rule, options string
		byUser        bool
		want          string
	}{
		{"public", "", false, "bekannte"},
		{"public", "", true, "bekannte"},
		{"private", "", true, "private"},
		{"instanz", "", false, "private"},
		{"instanz", "", true, "private"},
		{"instanz", overrideValues, true, "instanz"},
		{"public", "", false, "public"},
	} {
		if _, err := f.fixture.Exec(t.Context(), `UPDATE automation_rules SET actions = jsonb_build_array(
			jsonb_build_object('action', 'set_visibility', 'params', jsonb_build_object('visibility', $2::text)),
			'{"action":"set_field","params":{"field":"hide_map","value":false}}'::jsonb) WHERE id = $1`, ruleID, step.rule); err != nil {
			t.Fatal(err)
		}
		if step.byUser {
			f.applyRules(t, "", step.options)
		} else {
			f.recompute(t, id)
		}
		f.wantValues(t, id, step.rule, step.want+" map t totals t load t records t indoor f electric f commute f")
	}
}

func (f ruleValueFixture) setActions(t *testing.T, actions string) {
	t.Helper()
	if _, err := f.fixture.Exec(t.Context(), `UPDATE automation_rules SET actions = $2 WHERE user_id = $1`, f.user, actions); err != nil {
		t.Fatal(err)
	}
}

// A new main recording takes over what the user excluded by hand on the
// previous one, and a rule can still count what another rule excluded.
func TestAutomaticRulesKeepExclusionsOfAGroup(t *testing.T) {
	f := newRuleValueFixture(t)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[{"action":"set_counting","params":{"areas":["totals","load"],"counts":true}}]`)
	id := f.activity(t, "ended_at, exclude_from_load", "'2025-01-01 10:20Z', true")
	longer := f.activity(t, "ended_at, has_gps", "'2025-01-01 12:00Z', true")
	f.request(t, f.h.UpdateActivity, id, `{"counting":{"totals":false}}`)
	f.request(t, f.h.CreateRecordingGroup, "", `{"activity_ids":["`+id+`","`+longer+`"]}`)
	var primary string
	if err := f.fixture.QueryRow(t.Context(), `SELECT primary_activity_id::text FROM recording_groups WHERE user_id = $1`, f.user).Scan(&primary); err != nil {
		t.Fatal(err)
	}
	if primary != longer {
		t.Fatal("the longer recording is not the main one")
	}
	f.wantValues(t, longer, "grouped", "private map t totals f load f records t indoor f electric f commute f")
	f.recompute(t, longer)
	f.wantValues(t, longer, "recomputed", "private map t totals f load t records t indoor f electric f commute f")
}

// Merging a tag into a modifier tag assigns that modifier by hand.
func TestAutomaticRulesKeepTheModifierOfAMergedTag(t *testing.T) {
	f := newRuleValueFixture(t)
	commute := ruleSafetyTag(t, f.fixture, f.user, "Pendeln", true)
	old := ruleSafetyTag(t, f.fixture, f.user, "Arbeitsweg", false)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[{"action":"set_field","params":{"field":"is_commute","value":false}}]`)
	id := f.activity(t, "is_commute", "false")
	f.request(t, f.h.AssignActivitiesToTag, old, `{"activity_ids":["`+id+`"]}`)
	f.request(t, f.h.MergeTag, commute, `{"source_tag_id":"`+old+`"}`)
	f.recompute(t, id)
	f.wantValues(t, id, "recomputed", "private map t totals t load t records t indoor f electric f commute t")
}

// A virtual activity is never on the heatmap. A rule that makes one virtual
// replaces the value set by hand, so a later rule may show the track again.
func TestAutomaticRulesReleaseTheHeatmapOfAVirtualActivity(t *testing.T) {
	f := newRuleValueFixture(t)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[]`)
	id := f.activity(t, "is_virtual", "false")
	f.request(t, f.h.UpdateActivity, id, `{"counting":{"heatmap":true,"totals":true}}`)
	for _, step := range []struct{ virtual, counts string }{{"true", "false"}, {"false", "true"}} {
		f.setActions(t, `[{"action":"set_field","params":{"field":"is_virtual","value":`+step.virtual+`}},
			{"action":"set_counting","params":{"areas":["heatmap","totals"],"counts":`+step.counts+`}}]`)
		f.recompute(t, id)
		var got string
		if err := f.fixture.QueryRow(t.Context(), `SELECT concat_ws(' ', is_virtual::text, (NOT exclude_from_heatmap)::text, (NOT exclude_from_totals)::text)
			FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := step.virtual + " " + step.counts + " true"; got != want {
			t.Errorf("virtual, heatmap, totals = %s, want %s", got, want)
		}
	}
}

// The preview of "apply rules" names each value it keeps, and the run then does
// the same. Each of the two options covers its own cases.
func TestApplyRulesPreviewsValuesSetByHand(t *testing.T) {
	f := newRuleValueFixture(t)
	electric := ruleSafetyTag(t, f.fixture, f.user, "E-Bike", true)
	commute := ruleSafetyTag(t, f.fixture, f.user, "Pendeln", true)
	tour := ruleSafetyTag(t, f.fixture, f.user, "Tour", false)
	ruleID := ruleSafetyRule(t, f.fixture, f.user, true, nil, `[
		{"action":"set_visibility","params":{"visibility":"public"}},
		{"action":"set_counting","params":{"areas":["totals","load"],"counts":false}},
		{"action":"add_tag","params":{"tag_id":"`+electric+`"}},
		{"action":"add_tag","params":{"tag_id":"`+commute+`"}},
		{"action":"add_tag","params":{"tag_id":"`+tour+`"}}]`)
	const before = "private map t totals t load t records t indoor f electric f commute f"
	for i, tc := range []struct {
		options string
		kept    int
		effects []string // reasons of visibility, totals, load, e-bike, commute, tour
		want    string
		tour    bool
	}{
		{"", 4, []string{"unknown_origin", "set_by_hand", "", "set_by_hand", "set_by_hand", "removed_by_user"},
			"private map t totals t load f records t indoor f electric f commute f", false},
		{overrideTags, 4, []string{"unknown_origin", "set_by_hand", "", "set_by_hand", "set_by_hand", ""},
			"private map t totals t load f records t indoor f electric f commute f", true},
		{overrideValues, 0, []string{"", "", "", "", "", "removed_by_user"},
			"public map t totals f load f records t indoor f electric t commute t", false},
		{overrideTags + "&" + overrideValues, 0, []string{"", "", "", "", "", ""},
			"public map t totals f load f records t indoor f electric t commute t", true},
	} {
		id := f.activity(t, "manual_fields", "'{unknown_visibility}'")
		f.request(t, f.h.UpdateActivity, id, `{"counting":{"totals":true},"is_electric":false}`)
		if _, err := f.fixture.Exec(t.Context(), `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'rule')`, id, tour); err != nil {
			t.Fatal(err)
		}
		for _, tag := range []string{commute, tour} {
			f.request(t, f.h.UnassignActivitiesFromTag, tag, `{"activity_ids":["`+id+`"]}`)
		}
		f.wantValues(t, id, "before", before)

		want := []string{"set_visibility", "set_counting totals", "set_counting load", "add_tag: E-Bike", "add_tag: Pendeln", "add_tag: Tour"}
		for n, reason := range tc.effects {
			want[n] = strings.TrimSpace(want[n] + " " + reason)
		}
		for _, rule := range []string{"", ruleID} {
			if effects, kept := f.preview(t, rule, tc.options); !slices.Equal(effects, want) || kept != tc.kept {
				t.Errorf("preview of rule %q with %q keeps %d values, want %d:\n got %q\nwant %q", rule, tc.options, kept, tc.kept, effects, want)
			}
		}
		f.wantValues(t, id, "previewed", before)
		f.applyRules(t, []string{"", ruleID}[i%2], tc.options) // both endpoints take turns
		f.wantValues(t, id, "applied with "+tc.options, tc.want)
		var tagged bool
		if err := f.fixture.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`, id, tour).Scan(&tagged); err != nil {
			t.Fatal(err)
		}
		if tagged != tc.tour {
			t.Errorf("applied with %q: removed tag present = %t, want %t", tc.options, tagged, tc.tour)
		}
		if _, err := f.fixture.Exec(t.Context(), `DELETE FROM activities WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
}

// Rules also keep a modifier tag that the user assigned. A rule that makes an
// activity virtual takes over its place on the heatmap, for the actions after it.
func TestApplyRulesPreviewsModifierTagsSetByHand(t *testing.T) {
	f := newRuleValueFixture(t)
	electric := ruleSafetyTag(t, f.fixture, f.user, "E-Bike", true)
	ruleSafetyRule(t, f.fixture, f.user, true, nil, `[
		{"action":"remove_tag","params":{"tag_id":"`+electric+`"}},
		{"action":"set_field","params":{"field":"is_virtual","value":true}}]`)
	later := ruleSafetyRule(t, f.fixture, f.user, true, nil, `[
		{"action":"set_field","params":{"field":"is_virtual","value":false}},
		{"action":"set_counting","params":{"areas":["heatmap"],"counts":true}}]`)
	if _, err := f.fixture.Exec(t.Context(), `UPDATE automation_rules SET priority = 1 WHERE id = $1`, later); err != nil {
		t.Fatal(err)
	}
	id := f.activity(t, "manual_fields", "'{}'")
	f.request(t, f.h.AssignActivitiesToTag, electric, `{"activity_ids":["`+id+`"]}`)
	f.request(t, f.h.UpdateActivity, id, `{"counting":{"heatmap":true}}`)

	want := []string{"remove_tag: E-Bike set_by_hand", "set_field", "set_field", "set_counting heatmap"}
	if effects, kept := f.preview(t, "", ""); !slices.Equal(effects, want) || kept != 1 {
		t.Errorf("preview keeps %d values:\n got %q\nwant %q", kept, effects, want)
	}
	f.applyRules(t, "", "")
	var got string
	if err := f.fixture.QueryRow(t.Context(), `SELECT concat_ws(' ', 'electric', is_electric, 'virtual', is_virtual, 'heatmap', NOT exclude_from_heatmap)
		FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "electric t virtual f heatmap t" {
		t.Errorf("applied: %s", got)
	}
}
