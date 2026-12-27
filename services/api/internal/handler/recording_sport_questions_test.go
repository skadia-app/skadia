package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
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

func TestKeepRecordingSports(t *testing.T) {
	f := newGroupMergeFixture(t)
	db, ctx := f.h.DB, t.Context()
	a, b := f.ids[0], f.ids[1]
	execFusionTestSQL(t, db, `UPDATE activities SET sub_type=CASE WHEN id=$1 THEN 'mountain' ELSE 'road' END WHERE id IN ($1,$2)`, a, b)
	if _, err := db.ReportSportConflict(ctx, f.user, a, map[string]any{"activity_id": a, "platform_sport": "running"}, nil); err != nil {
		t.Fatal(err)
	}
	g, err := db.GetRecordingGroupDetails(ctx, f.user, f.left)
	if err != nil || g.SportQuestion == nil {
		t.Fatalf("group: %+v %v", g, err)
	}
	choices := g.SportQuestion.Choices
	post := func(user, group string, shown []database.RecordingSportChoice, want int, code string) {
		t.Helper()
		rr := requestRecordingGroup(t, f.h.KeepRecordingSports, user, group, keepRecordingSportsRequest{Choices: shown})
		if rr.Code != want || code != "" && problemCode(t, rr) != code {
			t.Fatalf("keep: %d %s, want %d %s", rr.Code, rr.Body, want, code)
		}
	}
	post(insertTestUser(t, db.Pool), f.left, choices, 404, "")
	post(f.user, uuid.NewString(), choices, 404, "")
	post(f.user, f.right, choices, 409, "groups_changed")
	post(f.user, f.left, choices[:1], 409, "groups_changed")
	post(f.user, f.left, []database.RecordingSportChoice{choices[0], choices[0]}, 409, "groups_changed")
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT FROM recording_group_members WHERE activity_id=$1 FOR UPDATE`, a); err != nil {
		t.Fatal(err)
	}
	post(f.user, f.left, choices, 409, fusionCodeBusy)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// The same two disciplines are still present but a modifier changed.
	execFusionTestSQL(t, db, `UPDATE activities SET is_electric=true WHERE id=$1`, b)
	post(f.user, f.left, choices, 409, "groups_changed")
	check := func(choice, state string) {
		t.Helper()
		var ok bool
		err := db.Pool.QueryRow(ctx, `SELECT g.sport_choice=$2 AND count(*)=2
			AND bool_and(m.sport_sync=$3 AND (m.sport_baseline IS NULL)=($3='new')
				AND (m.sport_baseline IS NULL OR m.sport_baseline=jsonb_build_array(a.sport_type,a.sub_type,a.is_electric,a.is_indoor))
				AND a.sport_type='cycling' AND a.is_electric=(a.id=$4)
				AND a.sub_type=CASE WHEN a.id=$4 THEN 'road' ELSE 'mountain' END
				AND a.sport_conflict_pending=(a.id=$5))
			AND EXISTS (SELECT FROM import_queue WHERE user_id=g.user_id AND queue_type='sport_conflict'
				AND status='pending' AND metadata->>'activity_id'=$5::uuid::text)
			FROM recording_groups g JOIN recording_group_members m ON m.group_id=g.id
			JOIN activities a ON a.id=m.activity_id WHERE g.id=$1 GROUP BY g.id`, f.left, choice, state, b, a).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("expected %s/%s and original sports and import question: %v", choice, state, err)
		}
	}
	check("auto", "new")
	g, err = db.GetRecordingGroupDetails(ctx, f.user, f.left)
	if err != nil || g.SportQuestion == nil {
		t.Fatalf("refresh: %+v %v", g, err)
	}
	choices = g.SportQuestion.Choices
	slices.Reverse(choices)
	post(f.user, f.left, choices, 200, "")
	check("keep", "matched")
	post(f.user, f.left, choices, 409, "groups_changed")
}
