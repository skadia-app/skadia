package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

type groupMergeFixture struct {
	h                 *Handler
	user, left, right string
	ids               []string
}

func newGroupMergeFixture(t *testing.T) groupMergeFixture {
	t.Helper()
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	f := groupMergeFixture{h: &Handler{DB: db}, user: insertTestUser(t, pool)}
	// The longer of the two previous primaries is on the right, but the
	// longest recording overall is a secondary on the left.
	for _, minutes := range []int{45, 90, 60, 30} {
		f.ids = append(f.ids, insertPrimaryChoiceActivity(t, db, f.user, minutes, 12000, 2))
	}
	f.left = mergeTestGroup(t, db, f.user, f.ids[:2])
	f.right = mergeTestGroup(t, db, f.user, f.ids[2:])
	return f
}

func mergeTestGroup(t *testing.T, db *database.DB, owner string, ids []string) string {
	t.Helper()
	g, err := db.CreateRecordingGroup(t.Context(), owner, ids, ids[0], "")
	if err != nil {
		t.Fatal(err)
	}
	return g.ID
}

func (f groupMergeFixture) request(t *testing.T, target, source string, ids []string) *httptest.ResponseRecorder {
	t.Helper()
	return requestRecordingGroup(t, f.h.MergeRecordingGroups, f.user, target, mergeRecordingGroupsRequest{GroupID: source, ActivityIDs: ids})
}

func (f groupMergeFixture) expectConflict(t *testing.T, code string) {
	t.Helper()
	rr := f.request(t, f.left, f.right, f.ids)
	if rr.Code != http.StatusConflict || problemCode(t, rr) != code {
		t.Fatalf("want 409 %s, got %d %s", code, rr.Code, rr.Body)
	}
	if recordingGroupCount(t, f.h.DB, f.user) != 2 {
		t.Fatal("groups changed on conflict")
	}
}

func (f groupMergeFixture) merge(t *testing.T) database.RecordingGroup {
	t.Helper()
	rr := f.request(t, f.left, f.right, f.ids)
	if rr.Code != http.StatusOK {
		t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	var g database.RecordingGroup
	if err := json.Unmarshal(rr.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if g.ID != f.left || g.UserID != f.user || g.PrimaryActivityID == nil || recordingGroupCount(t, f.h.DB, f.user) != 1 {
		t.Fatalf("unexpected merged group: %+v", g)
	}
	members, err := f.h.DB.GetRecordingGroupMembers(t.Context(), g.ID)
	if err != nil || len(members) != len(f.ids) {
		t.Fatalf("members = %v, err %v", members, err)
	}
	for _, m := range members {
		if !slices.Contains(f.ids, m.ActivityID) {
			t.Errorf("unexpected member %s", m.ActivityID)
		}
	}
	assertPrimaryChoiceFlags(t, f.h.DB.Pool, *g.PrimaryActivityID, f.ids...)
	if id, choice := primaryChoiceState(t, f.h.DB.Pool, g.ID); id != *g.PrimaryActivityID || choice != g.PrimaryChoice {
		t.Fatalf("stored primary %s (%s) differs from response %+v", id, choice, g)
	}
	return g
}

func TestMergeRecordingGroups_ChoiceAndExclusions(t *testing.T) {
	for _, tc := range []struct {
		left, right, choice string
		winner              int
	}{
		{"user", "user", "user", 2},
		{"user", "legacy", "user", 0},
		{"user", "auto", "user", 0},
		{"legacy", "user", "user", 2},
		{"legacy", "legacy", "legacy", 2},
		{"legacy", "auto", "legacy", 0},
		{"auto", "user", "user", 2},
		{"auto", "legacy", "legacy", 2},
		{"auto", "auto", "auto", 1},
	} {
		for _, keep := range []string{"left", "right"} {
			t.Run(tc.left+"-"+tc.right+"/keep-"+keep, func(t *testing.T) {
				f := newGroupMergeFixture(t)
				db := f.h.DB
				// An automatic choice can predate an edit of the recording's span.
				execFusionTestSQL(t, db, `UPDATE recording_groups SET primary_choice=$2,
					sport_choice='chosen',sport_type='cycling',sub_type='mountain',is_electric=true,is_indoor=true,is_virtual=true WHERE id=$1`, f.left, tc.left)
				execFusionTestSQL(t, db, `UPDATE recording_groups SET primary_choice=$2 WHERE id=$1`, f.right, tc.right)
				execFusionTestSQL(t, db, `UPDATE activities SET exclude_from_totals=true, exclude_from_load=true,
					exclude_from_places=true, is_virtual=true, exclude_from_heatmap=true WHERE id=$1`, f.ids[0])
				execFusionTestSQL(t, db, `UPDATE activities SET exclude_from_records=true,
					exclude_from_gear=true, exclude_from_segments=true WHERE id=$1`, f.ids[2])
				execFusionTestSQL(t, db, `UPDATE activities SET exclude_from_heatmap=true WHERE id=$1`, f.ids[3])
				if keep == "right" {
					f.left, f.right = f.right, f.left
				}
				g := f.merge(t)
				winner := f.ids[tc.winner]
				if *g.PrimaryActivityID != winner || g.PrimaryChoice != tc.choice {
					t.Fatalf("got %s (%s), want %s (%s)", *g.PrimaryActivityID, g.PrimaryChoice, winner, tc.choice)
				}
				if tc.winner == 2 {
					if g.SportType != nil || g.SubType != nil || g.IsElectric || g.IsIndoor || g.IsVirtual {
						t.Errorf("sport retained: %+v", g)
					}
				} else if g.SportType == nil || *g.SportType != "cycling" || g.SubType == nil || *g.SubType != "mountain" || !g.IsElectric || !g.IsIndoor || !g.IsVirtual {
					t.Errorf("missing sport: %+v", g)
				}
				var correct bool
				err := db.Pool.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(activity_id=$2 AND NOT in_totals
					AND NOT in_load AND NOT in_places AND NOT in_records AND NOT in_gear AND NOT in_segments AND in_heatmap=$3)
					AND (SELECT count(*)=1 AND bool_and(activity_id=$2) FROM counting_companion_changes WHERE user_id=$1)
					FROM skadia_counted_activities WHERE user_id=$1`, f.user, winner, tc.winner != 0).Scan(&correct)
				if err != nil || !correct {
					t.Fatalf("counting and companion change: %v, %v", correct, err)
				}
				if tc.choice == "auto" {
					longer := insertPrimaryChoiceActivity(t, db, f.user, 150, 24000, 2)
					if joined, err := db.JoinRecordingGroup(t.Context(), f.user, g.ID, longer); err != nil || !joined {
						t.Fatal("join after merge", err)
					}
					if id, choice := primaryChoiceState(t, db.Pool, g.ID); id != longer || choice != "auto" {
						t.Errorf("next choice: %s (%s)", id, choice)
					}
				}
			})
		}
	}
}

func TestMergeRecordingGroups_OpenPairsAndRefresh(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	for _, a := range f.ids[:2] {
		for _, b := range f.ids[2:] {
			insertPrimaryChoiceCandidate(t, db.Pool, f.user, a, b, 98, 2, 2)
		}
	}
	if err := database.DismissFusionCandidates(t.Context(), db.Pool, f.user, []string{f.ids[0], f.ids[2]}); err != nil {
		t.Fatal(err)
	}
	checkPairs := func(n int) {
		t.Helper()
		if pairs, err := db.GetCachedFusionCandidates(t.Context(), f.user, 50); err != nil || len(pairs) != n {
			t.Fatalf("open pairs: %d, want %d, err %v", len(pairs), n, err)
		}
	}
	checkPairs(3)
	execFusionTestSQL(t, db, `UPDATE activity_derived_recompute_queue SET recheck_totals=false,recompute_derived=true WHERE activity_id=$1`, f.ids[0])
	execFusionTestSQL(t, db, `DELETE FROM activity_derived_recompute_queue WHERE user_id=$1 AND activity_id<>$2`, f.user, f.ids[0])
	execFusionTestSQL(t, db, `UPDATE activities SET exclude_from_heatmap=true WHERE id=$1`, f.ids[0])
	execFusionTestSQL(t, db, `DELETE FROM counting_changes WHERE user_id=$1`, f.user)
	f.left, f.right = f.right, f.left
	g := f.merge(t)
	checkPairs(0)
	if *g.PrimaryActivityID != f.ids[2] {
		t.Fatal("target primary changed")
	}
	var ok bool
	err := db.Pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*)=4 AND bool_and(recheck_totals) AND bool_or(recompute_derived AND activity_id=$2)
		 FROM activity_derived_recompute_queue WHERE user_id=$1)
		AND EXISTS(SELECT FROM counting_changes WHERE user_id=$1 AND activity_id=$2)
		AND (SELECT count(*)=1 AND bool_and(in_totals AND in_records AND NOT in_heatmap)
		 FROM skadia_counted_activities WHERE user_id=$1)
		AND (SELECT count(*)=4 AND bool_and(NOT is_electric AND NOT is_indoor AND sport_type='cycling')
		 FROM activities WHERE user_id=$1)
		AND (SELECT count(*)=4 AND count(dismissed_at)=1 FROM fusion_candidates WHERE user_id=$1::uuid::text)`, f.user, f.ids[0]).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("queues, counting or stored pairs: %v, %v", ok, err)
	}
	if rr := f.request(t, f.left, f.right, f.ids); rr.Code != http.StatusNotFound {
		t.Errorf("repeat: %d", rr.Code)
	}
}

func TestMergeRecordingGroups_AccountAndConfirmation(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	other := insertTestUser(t, db.Pool)
	foreignIDs := []string{insertMinimalActivity(t, db, other), insertMinimalActivity(t, db, other)}
	foreign := mergeTestGroup(t, db, other, foreignIDs)
	for _, tc := range []struct {
		a, b string
		ids  []string
		want int
	}{
		{"bad", f.right, f.ids, 400}, {f.left, "bad", f.ids, 400}, {f.left, strings.ToUpper(f.left), f.ids, 400},
		{f.left, f.right, nil, 400}, {f.left, f.right, []string{"bad"}, 400},
		{f.left, foreign, slices.Concat(f.ids[:2], foreignIDs), 404}, {foreign, f.left, slices.Concat(f.ids[:2], foreignIDs), 404},
		{uuid.NewString(), f.right, f.ids, 404}, {f.left, uuid.NewString(), f.ids, 404},
	} {
		if rr := f.request(t, tc.a, tc.b, tc.ids); rr.Code != tc.want {
			t.Errorf("got %d %s, want %d", rr.Code, rr.Body, tc.want)
		}
	}
	if recordingGroupCount(t, db, f.user) != 2 || recordingGroupCount(t, db, other) != 1 {
		t.Fatal("group count changed")
	}
	assertPrimaryChoiceFlags(t, db.Pool, foreignIDs[0], foreignIDs...)
	f.merge(t)
	if members, err := db.GetRecordingGroupMembers(t.Context(), foreign); err != nil || len(members) != 2 {
		t.Fatalf("foreign group: %v, %v", members, err)
	}
}

func TestMergeRecordingGroups_FusionAndRevert(t *testing.T) {
	r := newRevertFixture(t)
	f := groupMergeFixture{user: r.user, h: r.h, ids: []string{insertMinimalActivity(t, r.h.DB, r.user), insertMinimalActivity(t, r.h.DB, r.user), r.result, r.source, r.other}}
	f.left = mergeTestGroup(t, r.h.DB, f.user, f.ids[:2])
	f.right = mergeTestGroup(t, r.h.DB, f.user, f.ids[2:])
	execFusionTestSQL(t, r.h.DB, `UPDATE recording_groups SET primary_choice='auto' WHERE id=$1`, f.left)
	execFusionTestSQL(t, r.h.DB, `UPDATE recording_group_members SET is_fused=true WHERE activity_id=$1`, r.result)
	g := f.merge(t)
	var fused bool
	if err := r.pool.QueryRow(t.Context(), `SELECT is_fused FROM recording_group_members WHERE group_id=$1 AND activity_id=$2`, g.ID, r.result).Scan(&fused); err != nil || !fused || *g.PrimaryActivityID != r.result {
		t.Fatalf("fusion result: %v %v", fused, err)
	}
	if rr := r.revert(t.Context()); rr.Code != http.StatusNoContent {
		t.Fatalf("revert: %d %s", rr.Code, rr.Body)
	}
	members, err := r.h.DB.GetRecordingGroupMembers(t.Context(), g.ID)
	if err != nil || len(members) != 4 {
		t.Fatalf("after revert: %v %v", members, err)
	}
	id, choice := primaryChoiceState(t, r.pool, g.ID)
	if choice != "auto" || id == r.result {
		t.Fatalf("after revert: %s (%s)", id, choice)
	}
	assertPrimaryChoiceFlags(t, r.pool, id, f.ids[0], f.ids[1], r.source, r.other)
}

func TestMergeRecordingGroups_HiddenPrimaryRollsBack(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	result := insertMinimalActivity(t, db, f.user)
	// Sources whose result is outside both groups stay hidden.
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SET LOCAL skadia.skip_rgm_cleanup='true'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id) VALUES ($1,$2,'gps',$4),($1,$3,'hr',$4)`, result, f.ids[0], f.ids[2], f.user); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	execFusionTestSQL(t, db, `UPDATE activities SET exclude_from_totals=true WHERE id=$1`, f.ids[0])
	f.expectConflict(t, "primary_hidden")
	f.assertOriginalGroups(t)
	var changed bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT exclude_from_totals OR EXISTS (SELECT FROM counting_companion_changes WHERE user_id=$2)
		FROM activities WHERE id=$1`, f.ids[2], f.user).Scan(&changed); err != nil || changed {
		t.Fatalf("exclusions after rollback: %v %v", changed, err)
	}
}

func TestMergeRecordingGroups_BusyAndRestore(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	execFusionTestSQL(t, db, `INSERT INTO workshop_accounts(user_id) VALUES ($1) ON CONFLICT DO NOTHING`, f.user)
	for sql, id := range map[string]string{
		`SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE`:                         f.user,
		`SELECT activity_id FROM activity_derived_recompute_queue WHERE activity_id=$1 FOR UPDATE`: f.ids[2],
		`SELECT id FROM recording_groups WHERE id=$1 FOR KEY SHARE`:                                f.right,
		`SELECT id FROM activities WHERE id=$1 FOR UPDATE`:                                         f.ids[1],
		`SELECT activity_id FROM recording_group_members WHERE activity_id=$1 FOR UPDATE`:          f.ids[3],
	} {
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		if _, err := tx.Exec(t.Context(), sql, id); err != nil {
			t.Fatal(err)
		}
		f.expectConflict(t, fusionCodeBusy)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	release, err := db.HoldWorkshopRestore(t.Context(), f.user)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	f.expectConflict(t, fusionCodeBusy)
	release()
	job := uuid.NewString()
	execFusionTestSQL(t, db, `INSERT INTO background_jobs(id,user_id,job_type,status) VALUES($1,$2,'data_import','running')`, job, f.user)
	t.Cleanup(func() { execFusionTestSQL(t, db, `DELETE FROM background_jobs WHERE id=$1`, job) })
	f.expectConflict(t, fusionCodeBusy)
	execFusionTestSQL(t, db, `UPDATE background_jobs SET status='completed' WHERE id=$1`, job)
	f.merge(t)
}

func TestMergeRecordingGroups_RestoreAfterMove(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	// The restore does not take the fusion lock. Start it only after the
	// membership update was executed and keep its mark until rollback.
	pool := hookedTestPool(t, queryHook{text: "UPDATE recording_group_members SET group_id", onEnd: func() {
		release, err := db.HoldWorkshopRestore(t.Context(), f.user)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}})
	f.h = &Handler{DB: &database.DB{Pool: pool}}
	f.expectConflict(t, fusionCodeBusy)
	f.assertOriginalGroups(t)
}

func (f groupMergeFixture) assertOriginalGroups(t *testing.T) {
	t.Helper()
	db := f.h.DB
	for i, group := range []string{f.left, f.right} {
		members, err := db.GetRecordingGroupMembers(t.Context(), group)
		if err != nil || len(members) != 2 {
			t.Fatalf("rollback members: %v %v", members, err)
		}
		assertPrimaryChoiceFlags(t, db.Pool, f.ids[2*i], f.ids[2*i:2*i+2]...)
	}
}

// Pause one request with both groups and their members locked. A reverse
// merge and a join must fail immediately. Even a direct insert needs the FK
// lock on the group to be deleted.
func TestMergeRecordingGroups_ConcurrentChanges(t *testing.T) {
	f := newGroupMergeFixture(t)
	joiner := insertMinimalActivity(t, f.h.DB, f.user)
	locked, resume := make(chan struct{}), make(chan struct{})
	pool := hookedTestPool(t, queryHook{text: "UPDATE recording_group_members SET group_id", onStart: func() { close(locked); <-resume }})
	first := f
	first.h = &Handler{DB: &database.DB{Pool: pool}}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- first.request(t, first.left, first.right, first.ids) }()
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	select {
	case <-locked:
	case rr := <-done:
		t.Fatalf("first request finished early: %d %s", rr.Code, rr.Body)
	case <-time.After(15 * time.Second):
		t.Fatal("first request never reached move")
	}
	f.left, f.right = f.right, f.left
	f.expectConflict(t, fusionCodeBusy)
	rr := requestRecordingGroup(t, f.h.AddGroupMember, f.user, f.left, addGroupMemberRequest{ActivityID: joiner})
	if rr.Code != 409 || problemCode(t, rr) != fusionCodeBusy {
		t.Fatalf("join: %d %s", rr.Code, rr.Body)
	}
	tx, err := f.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout='200ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO recording_group_members(group_id,activity_id) VALUES ($1,$2)`, f.left, joiner); !database.IsRecordingGroupBusy(err) {
		t.Fatalf("concurrent insert: %v", err)
	}
	unblock()
	if rr := <-done; rr.Code != 200 {
		t.Fatalf("first merge: %d %s", rr.Code, rr.Body)
	}
	if rr := f.request(t, f.left, f.right, f.ids); rr.Code != 404 {
		t.Errorf("reverse after commit: %d", rr.Code)
	}
}

func TestMergeRecordingGroups_JoinDuringConfirmation(t *testing.T) {
	f := newGroupMergeFixture(t)
	joiner := insertMinimalActivity(t, f.h.DB, f.user)
	tx, err := f.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `INSERT INTO recording_group_members(group_id,activity_id) VALUES ($1,$2)`, f.right, joiner); err != nil {
		t.Fatal(err)
	}
	f.expectConflict(t, fusionCodeBusy)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.expectConflict(t, "groups_changed")
	f.ids = append(f.ids, joiner)
	f.merge(t)
}

func TestMergeRecordingGroups_LegacyMultisportLeg(t *testing.T) {
	f := newGroupMergeFixture(t)
	parent := insertMinimalActivity(t, f.h.DB, f.user)
	execFusionTestSQL(t, f.h.DB, `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent)
	// Model an old group from before the membership constraint.
	tx, err := f.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET parent_id=$1 WHERE id=$2`, parent, f.ids[3]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.expectConflict(t, "multisport_leg")
}

func TestMergeRecordingGroups_CheckEveryMemberOwner(t *testing.T) {
	f := newGroupMergeFixture(t)
	db := f.h.DB
	other := insertTestUser(t, db.Pool)
	foreign := insertMinimalActivity(t, db, other)
	execFusionTestSQL(t, db, `INSERT INTO recording_group_members(group_id,activity_id) VALUES ($1,$2)`, f.right, foreign)
	for _, ids := range [][]string{f.ids, slices.Concat(f.ids, []string{foreign})} {
		if rr := f.request(t, f.left, f.right, ids); rr.Code != 404 {
			t.Fatalf("group with another account's member: %d %s", rr.Code, rr.Body)
		}
	}
	if recordingGroupCount(t, db, f.user) != 2 {
		t.Fatal("merged a group with a foreign member")
	}
	execFusionTestSQL(t, db, `DELETE FROM recording_group_members WHERE activity_id=$1`, foreign)
	f.merge(t)
}
