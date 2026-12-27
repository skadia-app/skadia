package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// The three group views expose exactly the same choices, even before the
// worker runs. An open pair and sport questions have independent counts.
func TestRecordingSportQuestionViews(t *testing.T) {
	f := newGroupMergeFixture(t)
	h, db := f.h, f.h.DB
	h.FusionQueueDebounce = time.Hour
	t.Cleanup(h.StopPendingTimers)
	execFusionTestSQL(t, db, `UPDATE activities SET sport_type='cycling',sub_type=NULL WHERE id=ANY($1)`, f.ids)
	execFusionTestSQL(t, db, `UPDATE activities SET sub_type='road',is_electric=true,is_virtual=true WHERE id=$1`, f.ids[1])
	execFusionTestSQL(t, db, `UPDATE activities SET sport_type='running' WHERE id=$1`, f.ids[0])
	read := func(fn http.HandlerFunc, dst any) {
		t.Helper()
		rr := requestRecordingGroup(t, fn, f.user, f.left, nil)
		if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), dst) != nil {
			t.Fatalf("read: %d %s", rr.Code, rr.Body.String())
		}
	}
	type view struct {
		ID       string          `json:"id"`
		Question json.RawMessage `json:"sport_question"`
	}
	var list []view
	var page struct {
		Groups []view `json:"groups"`
	}
	var single view
	read(h.GetRecordingGroups, &list)
	read(h.GetRecordingGroupOverview, &page)
	read(h.GetRecordingGroup, &single)
	if len(list) != 2 || len(page.Groups) != 2 || single.ID != f.left {
		t.Fatalf("wrong groups: %+v %+v %+v", list, page, single)
	}
	for _, v := range append(append(list, page.Groups...), single) {
		if v.ID == f.right {
			if string(v.Question) != "null" {
				t.Fatalf("unnecessary question: %s", v.Question)
			}
			continue
		}
		var got any
		primary := map[string]any{"sport_type": "running", "sub_type": nil, "is_electric": false, "is_indoor": false}
		road := map[string]any{"sport_type": "cycling", "sub_type": "road", "is_electric": true, "is_indoor": false}
		want := map[string]any{"choices": []any{primary, road}, "suggested": primary}
		if err := json.Unmarshal(v.Question, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("group %s: %s, %v", v.ID, v.Question, err)
		}
	}
	insertPrimaryChoiceCandidate(t, db.Pool, f.user, f.ids[0], f.ids[2], 95, 2, 2)
	for _, limit := range []int{0, 1} {
		cases, err := db.GetFusionCases(t.Context(), f.user, limit)
		if err != nil || cases.Total != 1 || cases.SportQuestionCount != 1 || len(cases.Cases) != limit {
			t.Fatalf("limit %d: %+v, %v", limit, cases, err)
		}
	}
}
