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

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// gearProposals drives an account kept in the workshop whose recordings of one
// ride have proposed gear. Activities and gear go by their names.
type gearProposals struct {
	t        *testing.T
	h        *Handler
	user     string
	at       time.Time
	ids      map[string]string
	warnings []string // of the last merge
}

func newGearProposals(t *testing.T, recordings ...string) *gearProposals {
	t.Helper()
	pool := fusionGearUsageTestPool(t)
	e := &gearProposals{t: t, h: &Handler{DB: &database.DB{Pool: pool}}, at: time.Now().UTC().Truncate(time.Second).Add(-time.Hour), ids: map[string]string{}}
	e.user = insertFusionGearUsageUser(t, pool)
	t.Cleanup(shutdown.Reset)
	for _, name := range recordings {
		e.ids[name] = insertFusionGearUsageActivity(t, e.h.DB, e.user)
	}
	e.exec(`UPDATE activities SET distance_m=25000, started_at=$2, ended_at=$3 WHERE user_id=$1`, e.user, e.at, e.at.Add(30*time.Minute))
	e.commit("takeover", database.WorkshopRef{Kind: "account"}, e.at.Add(-time.Hour), `{"zone":"UTC"}`)
	return e
}

func (e *gearProposals) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.h.DB.Pool.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gearProposals) view() database.WorkshopView {
	e.t.Helper()
	view, err := e.h.DB.WorkshopView(e.t.Context(), e.user, database.WorkshopQuery{Section: "proposals"})
	if err != nil {
		e.t.Fatal(err)
	}
	return view
}

func (e *gearProposals) commit(kind string, target database.WorkshopRef, at time.Time, data string) database.WorkshopResult {
	e.t.Helper()
	request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: e.view().Revision, Changes: []database.WorkshopChange{{Kind: kind, At: at, Target: target, Data: json.RawMessage(data)}}}
	preview, err := e.h.DB.PreviewWorkshop(e.t.Context(), e.user, request)
	if err != nil {
		e.t.Fatal(err)
	}
	request.Digest = preview.Digest
	result, err := e.h.DB.CommitWorkshop(e.t.Context(), e.user, request)
	if err != nil {
		e.t.Fatalf("%s: %v %+v", kind, err, preview.Issues)
	}
	return result
}

// gear adds an item whose history starts after the recordings, so that its
// status is unknown when they begin.
func (e *gearProposals) gear(typeKey string, names ...string) {
	e.t.Helper()
	for _, name := range names {
		e.ids[name] = e.commit("create", database.WorkshopRef{Kind: "gear", LocalRef: "a"}, e.at.Add(30*time.Minute),
			`{"identity":{"typeKey":"`+typeKey+`","name":"`+name+`"}}`).References["a"].ID
	}
}

func (e *gearProposals) status(gear, state string) {
	e.t.Helper()
	e.commit("status", database.WorkshopRef{Kind: "gear", ID: e.ids[gear]}, e.at.Add(-time.Minute), `{"state":"`+state+`"}`)
}

func (e *gearProposals) offer(activity string, gear ...string) {
	e.t.Helper()
	var ids []string
	for _, name := range gear {
		ids = append(ids, e.ids[name])
	}
	if out, err := e.h.DB.OfferRecordedGear(e.t.Context(), e.user, e.ids[activity], database.RecordedGear{Items: ids}); err != nil || !out.Proposed {
		e.t.Fatalf("offer %v for %s: %+v %v", gear, activity, out, err)
	}
}

func (e *gearProposals) assign(activity, gear, role string) {
	e.t.Helper()
	e.exec(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,$4,'import')`, e.user, e.ids[activity], e.ids[gear], role)
}

func (e *gearProposals) decide(activity, gear, decision string) {
	e.t.Helper()
	e.commit("assignmentReview", database.WorkshopRef{Kind: "gear", ID: e.ids[gear]}, time.Now().UTC(), `{"review":{"activityId":"`+e.ids[activity]+`","decision":"`+decision+`"}}`)
}

// merge merges the sources into the activity name. gearSource may be empty.
func (e *gearProposals) merge(name, gearSource, group string, sources ...string) {
	e.t.Helper()
	request := FusionMergeRequest{FieldMap: map[string]string{"hr": e.ids[sources[1]]}}
	for _, s := range sources {
		request.Sources = append(request.Sources, e.ids[s])
	}
	if gearSource != "" {
		request.GearSource = new(e.ids[gearSource])
	}
	request.GroupID = group
	rr := httptest.NewRecorder()
	e.h.FusionMerge(rr, httptest.NewRequestWithContext(fusionGearUsageContext(e.t.Context(), e.user, false), http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(fusionGearUsageJSON(e.t, request))))
	shutdown.Reset() // waits for the work after the commit
	var response fusionMergeResponse
	if rr.Code != http.StatusCreated || json.Unmarshal(rr.Body.Bytes(), &response) != nil {
		e.t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	e.ids[name], e.warnings = response.ID, nil
	for _, w := range response.WarningDetails {
		e.warnings = append(e.warnings, w.Code)
	}
}

func (e *gearProposals) post(handle http.HandlerFunc, activity, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	route := chi.NewRouteContext()
	route.URLParams.Add("id", e.ids[activity])
	ctx := context.WithValue(fusionGearUsageContext(e.t.Context(), e.user, false), chi.RouteCtxKey, route)
	rr := httptest.NewRecorder()
	handle(rr, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body)))
	shutdown.Reset()
	return rr
}

func (e *gearProposals) revert(activity string) {
	e.t.Helper()
	if rr := e.post(e.h.RevertFusion, activity, ""); rr.Code >= 300 {
		e.t.Fatalf("revert: %d %s", rr.Code, rr.Body)
	}
}

// expect compares the listed proposals, as "activity gear role".
func (e *gearProposals) expect(when string, want ...string) {
	e.t.Helper()
	names := map[string]string{}
	for name, id := range e.ids {
		names[id] = name
	}
	var got []string
	view := e.view()
	for _, p := range view.Proposals {
		got = append(got, names[p.ActivityID]+" "+names[p.GearID]+" "+p.Role)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || view.Counts.Proposals != len(want) {
		e.t.Errorf("%s: proposals %q (%d), want %q", when, got, view.Counts.Proposals, want)
	}
}

// expectGear compares the assigned gear, as "gear role", and its distance.
func (e *gearProposals) expectGear(activity string, want ...string) {
	e.t.Helper()
	var got []string
	if err := e.h.DB.Pool.QueryRow(e.t.Context(), `SELECT ARRAY(SELECT g.name||' '||s.role_key||' '||g.total_distance_m
 FROM activity_gear_assignments s JOIN gear g ON g.id=s.gear_id WHERE s.activity_id=$1 ORDER BY 1)`, e.ids[activity]).Scan(&got); err != nil {
		e.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("gear of %s %q, want %q", activity, got, want)
	}
}

func (e *gearProposals) expectWarnings(want ...string) {
	e.t.Helper()
	if !slices.Equal(e.warnings, want) {
		e.t.Errorf("warnings %q, want %q", e.warnings, want)
	}
}

// Undecided gear moves to the merged activity, where confirming it counts.
// The recordings ask again once the merge is undone.
func TestFusionMergeCarriesProposals(t *testing.T) {
	e := newGearProposals(t, "first", "second")
	e.gear("bike", "Bike")
	e.gear("helmet", "Helmet")
	e.offer("first", "Bike")
	e.offer("second", "Bike", "Helmet")
	before := []string{"first Bike primary", "second Bike primary", "second Helmet worn"}
	e.expect("before", before...)

	group := mergeTestGroup(t, e.h.DB, e.user, []string{e.ids["first"], e.ids["second"]})
	e.merge("merged", "first", group, "first", "second")
	e.expect("merged", "merged Bike primary", "merged Helmet worn")
	e.expectWarnings("gear_unavailable")
	e.revert("merged")
	e.expect("undone", before...)

	e.merge("merged", "", group, "first", "second")
	e.status("Bike", "active")
	e.status("Helmet", "active")
	e.decide("merged", "Bike", "approve")
	e.decide("merged", "Helmet", "approve")
	e.expect("confirmed")
	e.expectGear("merged", "Bike primary 25000", "Helmet worn 25000")
	e.expectGear("first")
}

// The import's rule for the primary gear applies to the proposals of all
// recordings, unless the merge names the recording whose gear to use.
func TestFusionMergeProposesPrimaryGear(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare    func(e *gearProposals)
		gearSource string
		want       []string
		gear       []string
		warnings   []string
	}{
		"two bikes to choose from": {
			prepare: func(e *gearProposals) { e.offer("first", "Bike"); e.offer("second", "Other") },
			want:    []string{"merged Bike primary", "merged Other primary"}, warnings: []string{"gear_unavailable"},
		},
		"the bike of the chosen recording": {
			prepare: func(e *gearProposals) {
				e.offer("first", "Bike")
				e.offer("second", "Other", "Shoes")
			},
			gearSource: "second",
			want:       []string{"merged Other primary", "merged Shoes worn"}, warnings: []string{"gear_unavailable"},
		},
		"the chosen recording waits for its bike": {
			prepare: func(e *gearProposals) {
				e.status("Bike", "active")
				e.assign("first", "Bike", "primary")
				e.offer("second", "Other")
			},
			gearSource: "second",
			want:       []string{"merged Other primary"}, warnings: []string{"gear_unavailable"},
		},
		"next to a bike in use": {
			prepare: func(e *gearProposals) {
				e.status("Bike", "active")
				e.assign("first", "Bike", "primary")
				e.offer("second", "Shoes")
			},
			gearSource: "first",
			want:       []string{"merged Shoes worn"}, gear: []string{"Bike primary 25000"}, warnings: []string{"gear_unavailable"},
		},
		"another bike than the one in use": {
			prepare: func(e *gearProposals) {
				e.status("Bike", "active")
				e.assign("first", "Bike", "primary")
				e.offer("second", "Other")
			},
			gearSource: "first",
			gear:       []string{"Bike primary 25000"},
		},
		"proposed and in use": {
			prepare: func(e *gearProposals) {
				e.status("Bike", "active")
				e.assign("first", "Bike", "primary")
				e.offer("second", "Bike")
			},
			gearSource: "first",
			gear:       []string{"Bike primary 25000"},
		},
		"in use without a known status": {
			prepare: func(e *gearProposals) {
				e.assign("first", "Bike", "primary")
				e.assign("second", "Shoes", "worn")
			},
			gearSource: "first",
			want:       []string{"merged Bike primary", "merged Shoes worn"}, warnings: []string{"gear_unavailable"},
		},
		"stored at the start": {
			prepare:  func(e *gearProposals) { e.offer("first", "Bike"); e.status("Bike", "stored") },
			warnings: []string{"gear_unavailable"},
		},
		"taken off the other recording": {
			prepare: func(e *gearProposals) {
				e.offer("first", "Bike")
				e.offer("second", "Bike")
				e.decide("second", "Bike", "reject")
			},
		},
		"on a leg": {
			prepare: func(e *gearProposals) {
				e.ids["leg"] = insertFusionGearUsageActivity(e.t, e.h.DB, e.user)
				e.exec(`UPDATE activities SET sport_type='multisport' WHERE id=$1`, e.ids["second"])
				e.exec(`UPDATE activities SET parent_id=$2, started_at=$3, ended_at=$4 WHERE id=$1`, e.ids["leg"], e.ids["second"], e.at, e.at.Add(10*time.Minute))
				e.offer("leg", "Bike")
			},
			warnings: []string{"gear_unavailable"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newGearProposals(t, "first", "second")
			e.gear("bike", "Bike", "Other")
			e.gear("shoes", "Shoes")
			tc.prepare(e)
			group := mergeTestGroup(t, e.h.DB, e.user, []string{e.ids["first"], e.ids["second"]})
			e.merge("merged", tc.gearSource, group, "first", "second")
			e.expect("merged", tc.want...)
			e.expectGear("merged", tc.gear...)
			e.expectWarnings(tc.warnings...)
		})
	}
}

// Each recording is asked about once, however often it was merged.
func TestFusionMergeRepeatedKeepsProposalsOnce(t *testing.T) {
	t.Run("merged again", func(t *testing.T) {
		e := newGearProposals(t, "first", "second", "third")
		e.gear("bike", "Bike")
		for _, recording := range []string{"first", "second", "third"} {
			e.offer(recording, "Bike")
		}
		group := mergeTestGroup(t, e.h.DB, e.user, []string{e.ids["first"], e.ids["second"], e.ids["third"]})
		e.merge("merged", "", group, "first", "second")
		e.merge("all", "", group, "merged", "third")
		e.expect("merged twice", "all Bike primary")
		e.revert("all")
		e.expect("second merge undone", "merged Bike primary", "third Bike primary")
		e.revert("merged")
		e.expect("first merge undone", "first Bike primary", "second Bike primary", "third Bike primary")
	})
	t.Run("in a group", func(t *testing.T) {
		e := newGearProposals(t, "first", "second")
		e.gear("bike", "Bike")
		e.offer("first", "Bike")
		e.offer("second", "Bike")
		group, err := e.h.DB.CreateRecordingGroup(t.Context(), e.user, []string{e.ids["first"], e.ids["second"]}, e.ids["first"], "cycling")
		if err != nil {
			t.Fatal(err)
		}
		e.expect("grouped", "first Bike primary", "second Bike primary")
		e.merge("merged", "", group.ID, "first", "second")
		e.expect("merged", "merged Bike primary")
		if err := e.h.DB.SetRecordingGroupPrimary(t.Context(), e.user, group.ID, e.ids["second"]); err != nil {
			t.Fatal(err)
		}
		e.expect("a recording leads the group", "second Bike primary")
	})
}

// The second part of a split activity asks about the same gear as the first.
func TestSplitCarriesGear(t *testing.T) {
	for name, assigned := range map[string]bool{"proposed bike": false, "assigned bike": true} {
		t.Run(name, func(t *testing.T) {
			e := newGearProposals(t, "first")
			e.gear("bike", "Bike", "Other")
			e.gear("helmet", "Helmet")
			e.gear("shoes", "Shoes")
			for _, gear := range []string{"Bike", "Helmet"} {
				e.status(gear, "active")
			}
			e.offer("first", "Other", "Shoes")
			e.assign("first", "Helmet", "worn")
			want := []string{"first Shoes worn", "second Shoes worn"}
			gear := []string{"Helmet worn"}
			if assigned {
				e.assign("first", "Bike", "primary")
				gear = []string{"Bike primary", "Helmet worn"}
			} else {
				want = append(want, "first Other primary", "second Other primary")
			}
			points := make([]model.StreamPoint, 1801)
			for i := range points {
				points[i] = model.StreamPoint{Time: e.at.Add(time.Duration(i) * time.Second), DistanceM: new(float64(i) * 10)}
			}
			if err := e.h.DB.InsertStreams(t.Context(), e.ids["first"], points); err != nil {
				t.Fatal(err)
			}
			rr := e.post(e.h.SplitActivity, "first", `{"split_at":"`+e.at.Add(15*time.Minute).Format(time.RFC3339)+`"}`)
			if rr.Code != http.StatusCreated {
				t.Fatalf("split: %d %s", rr.Code, rr.Body)
			}
			var id string
			var got []string
			if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT a.id, ARRAY(SELECT g.name||' '||s.role_key FROM activity_gear_assignments s JOIN gear g ON g.id=s.gear_id WHERE s.activity_id=a.id ORDER BY 1)
 FROM activities a WHERE a.user_id=$1 AND a.id<>$2`, e.user, e.ids["first"]).Scan(&id, &got); err != nil {
				t.Fatal(err)
			}
			e.ids["second"] = id
			if !slices.Equal(got, gear) {
				t.Errorf("gear of the second part %q, want %q", got, gear)
			}
			e.expect("split", want...)
		})
	}
}
