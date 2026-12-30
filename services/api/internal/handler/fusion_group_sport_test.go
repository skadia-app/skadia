package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// The primary is not a source. The second source supplies metadata, the
// first supplies GPS and neither supplies the sport of the result.
func TestFusionGroupPrimarySport(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		sourceSport                          string
		metadataVirtual, choose, excludeReal bool
	}{
		{"changed threshold", "walking", false, false, false},
		{"same threshold", "running", true, false, false},
		{"choice and real metadata", "walking", false, true, false},
		{"choice and virtual metadata", "walking", true, true, false},
		{"explicit exclusion", "walking", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFUEnv(t)
			req := e.request()
			primary := e.source(nil)
			members := append([]string{primary}, req.Sources...)
			e.exec(`UPDATE activities SET is_indoor=true,is_virtual=$2,exclude_from_heatmap=$2 WHERE id=$1`, primary, !tc.metadataVirtual)
			e.exec(`UPDATE activities SET sport_type=$2,is_virtual=$3,exclude_from_heatmap=$3 OR $4 WHERE id=$1`, req.Sources[0], tc.sourceSport, !tc.metadataVirtual, tc.excludeReal)
			e.exec(`UPDATE activities SET description='Timing source',avg_heart_rate=145,max_heart_rate=170,
                moving_time_s=35,timer_time_s=50,sport_type=$2,is_virtual=$3,exclude_from_heatmap=$3 OR $4 WHERE id=$1`,
				req.Sources[1], tc.sourceSport, tc.metadataVirtual, tc.excludeReal)
			req.GroupID = mergeTestGroup(t, e.h.DB, e.userID, members)
			var id string
			if tc.choose {
				req.Sport = &FusionSportSelection{SportType: "running", IsIndoor: new(true)}
				req.TagsSource = &req.Sources[0]
				// Older clients also send a virtual status with the choice.
				body := strings.Replace(mustJSON(req), `"sport":{`, fmt.Sprintf(`"sport":{"is_virtual":%t,`, !tc.metadataVirtual), 1)
				if !strings.Contains(body, "is_virtual") {
					t.Fatal("request lacks the field of an older client")
				}
				id = e.interrupted(func() string { return e.startMergeBody(body, false) })
			} else {
				req.TagsMerge = true
				id = e.merge(req)
			}
			if e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND sport_type='running' AND is_indoor AND
                is_virtual=$2 AND exclude_from_heatmap=$3 AND description='Timing source' AND sport_type_is_manual
				AND EXISTS (SELECT FROM recording_group_members WHERE activity_id=$1 AND sport_from_rule=$4
					AND sport_baseline IS NOT DISTINCT FROM CASE WHEN NOT $4 THEN '["running",null,false,true]'::jsonb END)`,
				id, tc.metadataVirtual, tc.metadataVirtual || tc.excludeReal, !tc.choose) != 1 {
				t.Fatal("wrong sport, metadata or heatmap exclusion on result")
			}
			if e.srCount(`SELECT count(*) FROM activities WHERE id=ANY($1) AND is_virtual`, req.Sources) != 1 ||
				e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND is_virtual=$2`, primary, !tc.metadataVirtual) != 1 {
				t.Fatal("changed virtual status on a member")
			}
			want := 35
			if tc.sourceSport != "running" {
				points, err := e.h.DB.GetStreamPoints(e.ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				want = activityutil.WindowMovingTime(points, "running", "", fuSeconds-1, nil)
				if want <= 50 {
					t.Fatal("merged points do not distinguish source timer")
				}
			}
			if e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND moving_time_s=$2`, id, want) != 1 ||
				e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1 AND NOT moving_time`, id) != 1 {
				t.Fatalf("expected moving time %d and a durable refresh", want)
			}
			if !tc.choose && (e.srCount(`SELECT count(*) FROM activities WHERE id=ANY($1) AND sport_type=$2 AND NOT is_indoor`, req.Sources, tc.sourceSport) != 2 ||
				e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=ANY($1)`, members) != 0) {
				t.Fatal("implicit choice propagated to the members")
			}
		})
	}
}

func TestFusionGroupQuestionAndRevert(t *testing.T) {
	for _, remove := range []bool{false, true} {
		e := newFUEnv(t)
		req := e.request()
		primary := e.source(nil)
		members := append([]string{primary}, req.Sources...)
		e.exec(`UPDATE activities SET sport_type='cycling',sub_type=CASE WHEN id=$1 THEN 'mountain' END
            WHERE id IN ($1,$2)`, req.Sources[0], primary)
		group := mergeTestGroup(t, e.h.DB, e.userID, members)
		req.GroupID = group
		reconcile := func() {
			t.Helper()
			if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
				t.Fatal(err)
			}
		}
		reconcile()
		checkOpen := func(n int) {
			t.Helper()
			if e.srCount(`SELECT count(*) FROM recording_group_members m JOIN recording_groups g ON g.id=m.group_id
                WHERE g.id=$1 AND g.sport_choice='auto' AND m.activity_id=ANY($2) AND m.sport_sync='open'
                AND m.sport_baseline IS NOT NULL`, group, members) != n {
				t.Fatal("lost the original question")
			}
		}
		checkOpen(3)
		id := e.merge(req)
		checkOpen(3)
		if e.srCount(`SELECT count(*) FROM activities a JOIN recording_group_members m ON a.id=m.activity_id
            WHERE a.id=$1 AND a.sport_type='cycling' AND a.sub_type IS NULL AND m.sport_sync='open'
            AND m.sport_baseline='["cycling",null,false,false]'::jsonb`, id) != 1 {
			t.Fatal("used the mountain bike suggestion instead of the primary sport")
		}
		if remove {
			if err := e.h.DB.RemoveRecordingGroupMember(e.ctx, group, req.Sources[0]); err != nil {
				t.Fatal(err)
			}
			reconcile()
		}
		rr := requestRecordingGroup(t, e.h.RevertFusion, e.userID, id, nil)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("revert: %d %s", rr.Code, rr.Body)
		}
		if remove {
			checkOpen(2)
			if e.srCount(`SELECT count(*) FROM recording_group_members WHERE activity_id=$1`, req.Sources[0]) != 0 {
				t.Fatal("removed source rejoined the group")
			}
		} else {
			checkOpen(3)
		}
	}
}

func TestFusionGroupRereadsComparablePrimary(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	container, other := e.source(nil), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='multisport' WHERE id=$1`, container)
	req.GroupID = mergeTestGroup(t, e.h.DB, e.userID, append([]string{container, other}, req.Sources...))
	rr := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(e.ctx, http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(req)))
	input, ok := e.h.prepareFusionMerge(rr, r, e.userID)
	if !ok {
		t.Fatal(rr.Body.String())
	}
	ids, err := database.FusionSourceIDs(e.ctx, e.pool, e.userID, req.Sources)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE activities SET sport_type='cycling',ended_at=ended_at+interval '1 day' WHERE id=$1`, other)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck
	locked, ok := input.lockSourcesTx(rr, r, tx, ids)
	if !ok || locked.inheritedSport == nil || locked.inheritedSport.SportType != "cycling" {
		t.Fatalf("did not read the current comparable primary: %s", rr.Body)
	}
}

func TestFusionGroupOnlyMultisportSources(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	e.exec(`UPDATE activities SET sport_type='multisport' WHERE id=ANY($1)`, req.Sources)
	req.GroupID = mergeTestGroup(t, e.h.DB, e.userID, append([]string{e.source(nil)}, req.Sources...))
	rr := requestRecordingGroup(t, e.h.FusionMerge, e.userID, "", req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "choose a sport") {
		t.Fatalf("missing choice: %d %s", rr.Code, rr.Body)
	}
}

// An arrival can become the primary before the question is answered. Its
// replacement must still be compared with the previously matched members.
func TestFusionGroupKeepsArrivalQuestion(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	group := mergeTestGroup(t, e.h.DB, e.userID, req.Sources)
	req.GroupID = group
	if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
		t.Fatal(err)
	}
	arrival := e.source(nil)
	e.exec(`UPDATE activities SET sport_type='walking' WHERE id=$1`, arrival)
	if _, err := e.h.DB.JoinRecordingGroup(e.ctx, e.userID, group, arrival); err != nil {
		t.Fatal(err)
	}
	if err := e.h.DB.SetRecordingGroupPrimary(e.ctx, e.userID, group, arrival); err != nil {
		t.Fatal(err)
	}
	if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
		t.Fatal(err)
	}
	check := func(primary string) {
		t.Helper()
		g, err := e.h.DB.GetRecordingGroupDetails(e.ctx, e.userID, group)
		if err != nil || g.PrimaryActivityID == nil || *g.PrimaryActivityID != primary ||
			g.SportQuestion == nil || len(g.SportQuestion.Choices) != 2 || g.SportQuestion.Suggested.SportType != "walking" {
			t.Fatalf("lost the pending comparison with running: %+v %v", g, err)
		}
	}
	check(arrival)
	check(e.merge(req))
}

// A merge replaces the primary. A later arrival must still respect an
// individual decision and must still be able to refine an automatic sport.
func TestFusionGroupPrimaryProtection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		manual      bool
		wantSubType string
	}{
		{"manual", true, ""},
		{"automatic", false, "mountain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFUEnv(t)
			req := e.request()
			e.exec(`UPDATE activities SET sport_type='cycling',sport_type_is_manual=(id=$2 AND $3) WHERE id=ANY($1)`,
				req.Sources, req.Sources[0], tc.manual)
			group := mergeTestGroup(t, e.h.DB, e.userID, req.Sources)
			req.GroupID = group
			reconcile := func() {
				t.Helper()
				if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
					t.Fatal(err)
				}
			}
			reconcile()
			result := e.merge(req)
			arrival := e.source(nil)
			e.exec(`UPDATE activities SET sport_type='cycling',sub_type='mountain' WHERE id=$1`, arrival)
			if joined, err := e.h.DB.JoinRecordingGroup(e.ctx, e.userID, group, arrival); err != nil || !joined {
				t.Fatalf("join: %t %v", joined, err)
			}
			reconcile()
			if e.srCount(`SELECT count(*) FROM recording_groups g JOIN recording_group_members m ON m.group_id=g.id
				JOIN activities a ON a.id=m.activity_id WHERE g.id=$1 AND g.primary_activity_id=$2
				AND g.sport_choice='auto' AND a.id=ANY($3) AND a.sport_type='cycling' AND COALESCE(a.sub_type,'')=$4`,
				group, result, append(req.Sources, result), tc.wantSubType) != 3 {
				t.Fatal("merge changed whether the primary permits a later refinement")
			}
			if e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND sub_type='mountain'`, arrival) != 1 {
				t.Fatal("lost the more specific sport of the arrival")
			}
		})
	}
}

// An individual correction must stay distinguishable from the automatic
// sport the primary received before the merge, even after undoing it.
func TestFusionGroupInheritsComparisonBeforeEdit(t *testing.T) {
	for _, tc := range []struct {
		name, baseline string
		fromRule       bool
	}{
		{"known comparison", `["cycling",null,true,false]`, true},
		{"legacy write after correction", `[]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFUEnv(t)
			req := e.request()
			primary := req.Sources[0]
			e.exec(`UPDATE activities SET sport_type='cycling',is_electric=(id<>$2) WHERE id=ANY($1)`, req.Sources, primary)
			group := mergeTestGroup(t, e.h.DB, e.userID, req.Sources)
			req.GroupID = group
			if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
				t.Fatal(err)
			}
			e.exec(`UPDATE activities SET is_electric=false WHERE id=$1`, primary)
			if !tc.fromRule {
				// An older merge copies the group sport after the individual edit.
				e.exec(`UPDATE recording_groups SET sport_type='cycling' WHERE id=$1`, group)
			}
			result := e.merge(req)
			check := func(id string) {
				t.Helper()
				if e.srCount(`SELECT count(*) FROM recording_group_members m JOIN activities a ON a.id=m.activity_id
    WHERE a.id=$1 AND NOT a.is_electric AND m.sport_from_rule=$2 AND m.sport_sync='matched'
    AND m.sport_baseline=$3::jsonb`, id, tc.fromRule, tc.baseline) != 1 {
					t.Fatal("lost the original comparison or electric correction")
				}
			}
			check(result)
			if rr := requestRecordingGroup(t, e.h.RevertFusion, e.userID, result, nil); rr.Code != http.StatusNoContent {
				t.Fatal(rr.Body)
			}
			check(primary)
		})
	}
}
