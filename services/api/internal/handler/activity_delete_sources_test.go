package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// deleteMode is one of the ways a client deletes activities.
type deleteMode struct {
	name string
	bulk bool
	// sources is the parameter of the single route and the field of the bulk one.
	sources string
}

func (f photoReturnFixture) deleteAs(t *testing.T, mode deleteMode, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := withUserAndAdmin(f.ctx(t), f.user, false)
	rr := httptest.NewRecorder()
	if !mode.bulk {
		req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/activities/"+ids[0]+"?sources="+mode.sources, nil)
		f.h.DeleteActivity(rr, injectChiURLParam(req, "id", ids[0]))
		return rr
	}
	body := `{"ids":["` + strings.Join(ids, `","`) + `"]`
	if mode.sources != "" {
		body += `,"sources":"` + mode.sources + `"`
	}
	f.h.DeleteActivities(rr, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/activities", strings.NewReader(body+"}")))
	return rr
}

// wantLeft checks which of the named activities are left and which of those the
// activity list shows.
func (f photoReturnFixture) wantLeft(t *testing.T, names map[string]string, left, shown []string) {
	t.Helper()
	ids := func(query string) []string {
		var got []string
		for name, id := range names {
			var found bool
			if err := f.pool.QueryRow(t.Context(), query, id).Scan(&found); err != nil {
				t.Fatal(err)
			}
			if found {
				got = append(got, name)
			}
		}
		slices.Sort(got)
		return got
	}
	if got := ids(`SELECT EXISTS (SELECT FROM activities WHERE id = $1)`); !slices.Equal(got, left) {
		t.Errorf("activities left: %v, want %v", got, left)
	}
	if got := ids(`SELECT EXISTS (SELECT FROM activities a WHERE id = $1 AND parent_id IS NULL AND NOT is_group_secondary
		AND ` + database.NotFusionSourceSQL("a") + `)`); !slices.Equal(got, shown) {
		t.Errorf("activities shown: %v, want %v", got, shown)
	}
}

// Every name is an activity of its own. A leg names its whole after a slash,
// also a source of an older merge.
type deleteCase struct {
	name       string
	activities []string
	fusions    map[string][]string
	selected   []string
	// What is left, and of it what the list shows.
	left, shown         []string // everything deleted
	keptLeft, keptShown []string // legs and sources kept
}

func TestDeletingWithSourcesLeavesNothingHidden(t *testing.T) {
	for _, tc := range []deleteCase{
		{
			name:       "merge in a group",
			activities: []string{"result", "a", "b"},
			fusions:    map[string][]string{"result": {"a", "b"}},
			selected:   []string{"result"},
			keptLeft:   []string{"a", "b"}, keptShown: []string{"a", "b"},
		},
		{
			name:       "older merge",
			activities: []string{"result", "a/result", "b/result"},
			fusions:    map[string][]string{"result": {"a", "b"}},
			selected:   []string{"result"},
			keptLeft:   []string{"a", "b"}, keptShown: []string{"a", "b"},
		},
		{
			name:       "nested merge",
			activities: []string{"outer", "inner", "a", "b", "c"},
			fusions:    map[string][]string{"outer": {"inner", "c"}, "inner": {"a", "b"}},
			selected:   []string{"outer"},
			keptLeft:   []string{"a", "b", "c", "inner"}, keptShown: []string{"c", "inner"},
		},
		{
			name:       "multisport with a merged leg",
			activities: []string{"whole", "swim/whole", "ride/whole", "a", "b"},
			fusions:    map[string][]string{"ride": {"a", "b"}},
			selected:   []string{"whole"},
			keptLeft:   []string{"a", "b", "ride", "swim"}, keptShown: []string{"ride", "swim"},
		},
		{
			name:       "merged multisport",
			activities: []string{"result", "whole", "swim/whole", "ride/whole", "other"},
			fusions:    map[string][]string{"result": {"whole", "other"}},
			selected:   []string{"result"},
			keptLeft:   []string{"other", "ride", "swim", "whole"}, keptShown: []string{"other", "whole"},
		},
		{
			name:       "source of another result",
			activities: []string{"result", "a", "shared", "remaining"},
			fusions:    map[string][]string{"result": {"a", "shared"}, "remaining": {"shared"}},
			selected:   []string{"result"},
			left:       []string{"remaining", "shared"}, shown: []string{"remaining"},
			keptLeft: []string{"a", "remaining", "shared"}, keptShown: []string{"a", "remaining"},
		},
		{
			name:       "shared source with parts of its own",
			activities: []string{"result", "a", "inner", "deep", "whole", "leg/whole", "remaining"},
			fusions: map[string][]string{
				"result": {"a", "inner", "deep", "whole"}, "inner": {"deep"}, "remaining": {"inner", "whole"},
			},
			selected: []string{"result"},
			left:     []string{"deep", "inner", "leg", "remaining", "whole"}, shown: []string{"remaining"},
			keptLeft: []string{"a", "deep", "inner", "leg", "remaining", "whole"}, keptShown: []string{"a", "remaining"},
		},
		{
			name:       "source below a deleted result that another one needs",
			activities: []string{"outer", "inner", "a", "shared", "remaining"},
			fusions:    map[string][]string{"outer": {"inner"}, "inner": {"a", "shared"}, "remaining": {"shared"}},
			selected:   []string{"outer"},
			left:       []string{"remaining", "shared"}, shown: []string{"remaining"},
			keptLeft: []string{"a", "inner", "remaining", "shared"}, keptShown: []string{"inner", "remaining"},
		},
		{
			name:       "selected source of a remaining result",
			activities: []string{"remaining", "inner", "a", "b"},
			fusions:    map[string][]string{"remaining": {"inner", "b"}, "inner": {"a"}},
			selected:   []string{"inner"},
			left:       []string{"b", "remaining"}, shown: []string{"remaining"},
			keptLeft: []string{"a", "b", "remaining"}, keptShown: []string{"a", "remaining"},
		},
		{
			name:       "source that is a leg of a remaining multisport",
			activities: []string{"result", "a", "whole", "ride/whole"},
			fusions:    map[string][]string{"result": {"a", "ride"}},
			selected:   []string{"result"},
			left:       []string{"ride", "whole"}, shown: []string{"whole"},
			keptLeft: []string{"a", "ride", "whole"}, keptShown: []string{"a", "whole"},
		},
		{
			name:       "leg that another result needs",
			activities: []string{"whole", "swim/whole", "ride/whole", "a", "remaining"},
			fusions:    map[string][]string{"remaining": {"ride", "a"}},
			selected:   []string{"whole"},
			left:       []string{"a", "remaining", "ride"}, shown: []string{"remaining"},
			keptLeft: []string{"a", "remaining", "ride", "swim"}, keptShown: []string{"remaining", "swim"},
		},
		{
			name:       "merged leg only",
			activities: []string{"whole", "swim/whole", "ride/whole", "a", "b"},
			fusions:    map[string][]string{"ride": {"a", "b"}},
			selected:   []string{"ride"},
			left:       []string{"swim", "whole"}, shown: []string{"whole"},
			keptLeft: []string{"a", "b", "swim", "whole"}, keptShown: []string{"a", "b", "whole"},
		},
		{
			name:       "both results of a shared source",
			activities: []string{"one", "two", "shared", "a", "single"},
			fusions:    map[string][]string{"one": {"shared", "a"}, "two": {"shared"}},
			selected:   []string{"one", "two", "single"},
			keptLeft:   []string{"a", "shared"}, keptShown: []string{"a", "shared"},
		},
	} {
		for _, mode := range []deleteMode{
			{"single, delete", false, "delete"}, {"single, keep", false, ""}, {"bulk, delete", true, "delete"}, {"bulk, keep", true, ""},
		} {
			if !mode.bulk && len(tc.selected) > 1 {
				continue
			}
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				f := newPhotoReturnFixture(t)
				names := map[string]string{}
				for i, entry := range tc.activities {
					name, whole, _ := strings.Cut(entry, "/")
					sport := "cycling"
					if name == "whole" {
						sport = "multisport"
					}
					names[name] = f.recorded(t, sport, names[whole], time.Duration(i)*time.Minute)
				}
				for result, sources := range tc.fusions {
					for _, source := range sources {
						f.fused(t, names[result], names[source])
					}
				}
				other := newPhotoReturnFixture(t)
				foreign := map[string]string{"result": other.recorded(t, "cycling", "", 0), "source": other.recorded(t, "cycling", "", 0)}
				other.fused(t, foreign["result"], foreign["source"])
				var selected []string
				for _, name := range tc.selected {
					selected = append(selected, names[name])
				}
				if mode.bulk {
					// An activity of another account is ignored with all its parts.
					selected = append(selected, foreign["result"])
				}

				if rr := f.deleteAs(t, mode, selected...); rr.Code >= http.StatusMultipleChoices {
					t.Fatalf("delete: %d %s", rr.Code, rr.Body)
				}

				if mode.sources == "delete" {
					f.wantLeft(t, names, tc.left, tc.shown)
				} else {
					f.wantLeft(t, names, tc.keptLeft, tc.keptShown)
				}
				other.wantLeft(t, foreign, []string{"result", "source"}, []string{"result"})
			})
		}
	}
}

// Only "delete" removes the sources, on both routes.
func TestDeletingKeepsSourcesUnlessAsked(t *testing.T) {
	for _, sources := range []string{"restore", "keep", "all", "DELETE"} {
		for _, bulk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/bulk %t", sources, bulk), func(t *testing.T) {
				f := newPhotoReturnFixture(t)
				names := map[string]string{"result": f.recorded(t, "cycling", "", 0)}
				names["source"] = f.recorded(t, "cycling", names["result"], 0)
				f.fused(t, names["result"], names["source"])
				if rr := f.deleteAs(t, deleteMode{bulk: bulk, sources: sources}, names["result"]); rr.Code >= http.StatusMultipleChoices {
					t.Fatalf("delete: %d %s", rr.Code, rr.Body)
				}
				f.wantLeft(t, names, []string{"source"}, []string{"source"})
			})
		}
	}
}

// The group keeps the recording that was not merged and shows it. Its answered
// comparison starts again, because recordings are gone.
func TestDeletingWithSourcesUpdatesTheGroup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		others int
		state  string
	}{{"one left", 1, ""}, {"two left", 2, "new"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPhotoReturnFixture(t)
			result, a, b := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
			f.fused(t, result, a, b)
			names := map[string]string{"result": result, "a": a, "b": b}
			members, left := []string{result, a, b}, []string{}
			for i := range tc.others {
				name := []string{"first", "second"}[i]
				names[name] = f.recorded(t, "running", "", time.Duration(i)*time.Second)
				members, left = append(members, names[name]), append(left, name)
			}
			f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id)
				INSERT INTO recording_group_members (group_id, activity_id, is_fused, sport_sync)
				SELECT grp.id, m.id, m.id = $2, 'open' FROM grp, unnest($3::uuid[]) m(id)`, f.user, result, members)
			f.exec(t, `UPDATE recording_group_members SET sport_sync = 'open' WHERE activity_id = ANY($1::uuid[])`, members)
			gear := uuid.NewString()
			f.exec(t, `INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Synthetic bike', 'bike', 'bike')`, gear, f.user)
			f.exec(t, `INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
				SELECT $1, id, $2, 'primary', 'user' FROM unnest($3::uuid[]) id`, f.user, gear, members)

			if rr := f.deleteAs(t, deleteMode{sources: "delete"}, result); rr.Code != http.StatusNoContent {
				t.Fatalf("delete: %d %s", rr.Code, rr.Body)
			}

			f.wantLeft(t, names, left, left[:1])
			var state string
			var counted int
			if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT string_agg(DISTINCT sport_sync, ',') FROM recording_group_members
				WHERE activity_id = ANY($1::uuid[])), ''), (SELECT total_activities FROM gear WHERE id = $2)`, members, gear).Scan(&state, &counted); err != nil {
				t.Fatal(err)
			}
			if state != tc.state || counted != 1 {
				t.Errorf("comparison = %q, gear counts %d activities; want %q and 1", state, counted, tc.state)
			}
		})
	}
}

// A merge that begins or ends between planning and deleting changes what the
// selection consists of.
func TestDeletionRefusesAChangedMerge(t *testing.T) {
	link, unlink := photoReturnFixture.fused, func(f photoReturnFixture, t *testing.T, result string, sources ...string) {
		f.exec(t, `DELETE FROM activity_fusion_memberships WHERE merged_id = $1 AND source_id = $2`, result, sources[0])
	}
	for _, tc := range []struct {
		name           string
		change         func(photoReturnFixture, *testing.T, string, ...string)
		result, source string
		onlyDelete     bool // The sources stay either way when they are kept.
	}{
		{"new source", link, "result", "other", false},
		{"removed source", unlink, "result", "source", false},
		{"now also a source of another result", link, "other", "source", true},
		{"no longer a source of another result", unlink, "other", "shared", true},
	} {
		for _, withParts := range []bool{true, false} {
			if tc.onlyDelete && !withParts {
				continue
			}
			t.Run(fmt.Sprintf("%s/with parts %t", tc.name, withParts), func(t *testing.T) {
				f, ids := newPhotoReturnFixture(t), map[string]string{}
				for _, name := range []string{"result", "source", "other", "shared"} {
					ids[name] = f.recorded(t, "cycling", "", 0)
				}
				f.fused(t, ids["result"], ids["source"], ids["shared"])
				f.fused(t, ids["other"], ids["shared"])
				plan, err := f.h.DB.PlanActivityDeletion(f.ctx(t), f.user, []string{ids["result"]}, withParts)
				if err != nil {
					t.Fatal(err)
				}
				tc.change(f, t, ids[tc.result], ids[tc.source])

				if _, err := f.h.DB.DeletePlannedActivities(f.ctx(t), f.user, plan); !errors.Is(err, database.ErrActivityDeleteSelectionChanged) {
					t.Errorf("deletion after the change: %v", err)
				}
				var left int
				if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE user_id = $1`, f.user).Scan(&left); err != nil || left != len(ids) {
					t.Errorf("%d activities left, %v; want %d", left, err, len(ids))
				}
			})
		}
	}
}

// Two results share a source and are deleted at the same time. Whichever comes
// second finds that nothing else needs the source any more: it deletes it, or
// answers 409 and does so when it is repeated.
func TestDeletingTwoResultsOfASharedSourceAtOnce(t *testing.T) {
	f := newPhotoReturnFixture(t)
	one, two, shared := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	f.fused(t, one, shared)
	f.fused(t, two, shared)
	names := map[string]string{"one": one, "two": two, "shared": shared}
	mode := deleteMode{sources: "delete"}

	results := []string{one, two}
	answers := make([]*httptest.ResponseRecorder, len(results))
	var wg sync.WaitGroup
	for i, id := range results {
		wg.Go(func() { answers[i] = f.deleteAs(t, mode, id) })
	}
	wg.Wait()

	var refused []string
	for i, rr := range answers {
		switch rr.Code {
		case http.StatusNoContent:
		case http.StatusConflict:
			refused = append(refused, results[i])
		default:
			t.Fatalf("delete: %d %s", rr.Code, rr.Body)
		}
	}
	if len(refused) == len(results) {
		t.Fatal("both deletions were refused")
	}
	for _, id := range refused {
		if rr := f.deleteAs(t, mode, id); rr.Code != http.StatusNoContent {
			t.Fatalf("repeated delete: %d %s", rr.Code, rr.Body)
		}
	}
	f.wantLeft(t, names, nil, nil)
}
