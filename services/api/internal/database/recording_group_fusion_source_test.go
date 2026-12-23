package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func insertPrimaryRuleFusion(t *testing.T, db *DB, userID, merged string, sources ...string) {
	t.Helper()
	for _, source := range sources {
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`, merged, source, userID); err != nil {
			t.Fatal(err)
		}
	}
}

// The activity list hides the sources of a fusion. The rule must not choose
// one while the group has a member that is listed. The result stands for what
// the user merged and comes first, unless it covers only a part of the trip.
func TestRecordingGroupPrimaryRule_FusionSources(t *testing.T) {
	db := primaryChoiceTestDB(t)
	best := primaryRuleActivity{spanS: 900 * 60, richness: 6}
	worse := primaryRuleActivity{spanS: 500 * 60, richness: 1, createdAt: time.Hour}
	partial := primaryRuleActivity{spanS: 300 * 60, richness: 6}
	for _, tc := range []struct {
		name string
		acts map[string]primaryRuleActivity
		// fusions lists result and source.
		fusions [][2]string
		// legs lists leg and parent.
		legs    [][2]string
		members []string
		want    string
	}{
		{
			name:    "the older source ties with the result",
			acts:    map[string]primaryRuleActivity{"source": {spanS: 3600, richness: 4}, "result": {spanS: 3600, richness: 4, createdAt: time.Hour}},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"source", "result"}, want: "result",
		},
		{
			name:    "a source is better in every criterion",
			acts:    map[string]primaryRuleActivity{"source": best, "result": worse},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"source", "result"}, want: "result",
		},
		{
			name:    "the result comes before a better single recording",
			acts:    map[string]primaryRuleActivity{"source": best, "result": worse, "other": {spanS: 600 * 60, richness: 2}},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"source", "result", "other"}, want: "result",
		},
		{
			name:    "a result without its sources comes before a better single recording",
			acts:    map[string]primaryRuleActivity{"source": best, "result": worse, "other": best},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"result", "other"}, want: "result",
		},
		{
			name:    "a result of a part of the trip and a recording of all of it",
			acts:    map[string]primaryRuleActivity{"source": partial, "result": partial, "whole": {spanS: 900 * 60, richness: 1}},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"result", "whole"}, want: "whole",
		},
		{
			name:    "a hidden source does not make the result a part",
			acts:    map[string]primaryRuleActivity{"source": best, "result": partial, "other": {spanS: 400 * 60, richness: 1}},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"source", "result", "other"}, want: "result",
		},
		{
			name:    "two results: one of a part of the trip",
			acts:    map[string]primaryRuleActivity{"s1": partial, "s2": worse, "part": partial, "all": {spanS: 700 * 60, richness: 1}, "other": best},
			fusions: [][2]string{{"part", "s1"}, {"all", "s2"}},
			members: []string{"part", "all", "other"}, want: "all",
		},
		{
			name:    "two results: the ordinary rule",
			acts:    map[string]primaryRuleActivity{"s1": worse, "s2": worse, "first": worse, "second": best, "other": best},
			fusions: [][2]string{{"first", "s1"}, {"second", "s2"}},
			members: []string{"first", "second", "other"}, want: "second",
		},
		{
			name:    "the result of a fusion was merged again",
			acts:    map[string]primaryRuleActivity{"source": best, "first": best, "second": worse},
			fusions: [][2]string{{"first", "source"}, {"second", "first"}},
			members: []string{"source", "first", "second"}, want: "second",
		},
		{
			name:    "the result is not a member",
			acts:    map[string]primaryRuleActivity{"source": best, "result": best, "other": worse},
			fusions: [][2]string{{"result", "source"}},
			members: []string{"source", "other"}, want: "other",
		},
		{
			name:    "only sources: the one with its result elsewhere",
			acts:    map[string]primaryRuleActivity{"source": best, "first": worse, "second": best},
			fusions: [][2]string{{"first", "source"}, {"second", "first"}},
			members: []string{"source", "first"}, want: "first",
		},
		{
			name:    "only sources of a result elsewhere: the ordinary rule",
			acts:    map[string]primaryRuleActivity{"a": worse, "b": best, "result": best},
			fusions: [][2]string{{"result", "a"}, {"result", "b"}},
			members: []string{"a", "b"}, want: "b",
		},
		{
			name:    "a leg of a merged multisport activity",
			acts:    map[string]primaryRuleActivity{"parent": best, "leg": best, "result": best, "other": worse},
			fusions: [][2]string{{"result", "parent"}},
			legs:    [][2]string{{"leg", "parent"}},
			members: []string{"leg", "other"}, want: "other",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := insertGroupRefreshTestUser(t, db)
			ids, names := map[string]string{}, map[string]string{}
			for name, act := range tc.acts {
				ids[name] = insertPrimaryRuleActivity(t, db, userID, act)
				names[ids[name]] = name
			}
			for _, f := range tc.fusions {
				insertPrimaryRuleFusion(t, db, userID, ids[f[0]], ids[f[1]])
			}
			for _, l := range tc.legs {
				if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET parent_id = $1 WHERE id = $2`, ids[l[1]], ids[l[0]]); err != nil {
					t.Fatal(err)
				}
			}
			members := make([]string, len(tc.members))
			for i, name := range tc.members {
				members[i] = ids[name]
			}
			if got := names[pickPrimary(t, db, members)]; got != tc.want {
				t.Errorf("picked %q, want %q", got, tc.want)
			}
		})
	}
}

// listedActivities returns the ids the activity list shows.
func listedActivities(t *testing.T, db *DB, userID string) []string {
	t.Helper()
	list, err := db.ListActivities(t.Context(), userID, "", 100, "started_at", "desc", model.ActivityFilters{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(list.Activities))
	for i, a := range list.Activities {
		ids[i] = a.ID
	}
	return ids
}

// The result of a fusion in a group was merged with another recording. It
// leaves the group with that, and the rule chooses among the rest.
func TestRecordingGroupPrimary_ResultLeavesGroup(t *testing.T) {
	db := primaryChoiceTestDB(t)
	userID := insertGroupRefreshTestUser(t, db)
	source := insertPrimaryRuleActivity(t, db, userID, longPoor)
	result := insertPrimaryRuleActivity(t, db, userID, longPoor)
	other := insertPrimaryRuleActivity(t, db, userID, shortRich)
	insertPrimaryRuleFusion(t, db, userID, result, source)
	g, err := db.CreateRecordingGroup(t.Context(), userID, []string{source, result, other}, result, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := listedActivities(t, db, userID); len(got) != 1 || got[0] != result {
		t.Fatalf("listed = %v, want the result %s", got, result)
	}
	outer := insertPrimaryRuleActivity(t, db, userID, longest)
	insertPrimaryRuleFusion(t, db, userID, outer, result)
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{other, PrimaryChoiceAuto}) {
		t.Errorf("state = %+v, want %s (auto)", s, other)
	}
	assertGroupFlags(t, db, other, source, other)
	if got := listedActivities(t, db, userID); len(got) != 2 {
		t.Errorf("listed = %v, want %s and %s", got, other, outer)
	}
}
