package handler

import (
	"context"
	"encoding/json"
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

type releaseFixture struct {
	h           *Handler
	user, group string
	body        releaseRecordingsRequest
}

func newReleaseFixture(t *testing.T) releaseFixture {
	t.Helper()
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	user := insertTestUser(t, pool)
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = insertMinimalActivity(t, db, user)
	}
	execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, ids[0], ids[1], user)
	return releaseFixture{&Handler{DB: db}, user, mergeTestGroup(t, db, user, ids), releaseRecordingsRequest{ids, ids[2:]}}
}

func (f releaseFixture) request(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return requestRecordingGroup(t, f.h.ReleaseRecordings, f.user, f.group, f.body)
}

func assertRecordingConflict(t *testing.T, rr *httptest.ResponseRecorder, code string) {
	t.Helper()
	if rr.Code != http.StatusConflict || problemCode(t, rr) != code {
		t.Fatalf("want conflict %s, got %d %s", code, rr.Code, rr.Body)
	}
}

func TestReleaseRecordingsContract(t *testing.T) {
	f := newReleaseFixture(t)
	ids, release := f.body.ActivityIDs, f.body.ReleaseIDs
	foreign := newReleaseFixture(t)
	tx, err := f.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if locked, err := database.TryFusionLockTx(t.Context(), tx, f.user); err != nil || !locked {
		t.Fatalf("lock %t %v", locked, err)
	}
	for _, body := range []releaseRecordingsRequest{{}, {nil, release}, {ids, nil}, {ids, []string{}}, {[]string{}, release}, {ids, []string{"invalid"}}, {[]string{"invalid"}, release}, {ids, []string{release[0], release[0]}}, {append(slices.Clone(ids), ids[0]), release}} {
		if rr := requestRecordingGroup(t, f.h.ReleaseRecordings, f.user, foreign.group, body); rr.Code != 400 {
			t.Fatalf("invalid: %d %s", rr.Code, rr.Body)
		}
	}
	for _, id := range []string{uuid.NewString(), foreign.group} {
		if rr := requestRecordingGroup(t, f.h.ReleaseRecordings, f.user, id, f.body); rr.Code != 404 {
			t.Fatalf("missing: %d %s", rr.Code, rr.Body)
		}
	}
	if rr := requestRecordingGroup(t, f.h.RevertFusion, f.user, foreign.body.ActivityIDs[0], nil); rr.Code != 404 {
		t.Fatalf("foreign revert %d", rr.Code)
	}
	stale := f
	stale.body.ReleaseIDs = ids[:1]
	assertRecordingConflict(t, stale.request(t), fusionCodeBusy)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRecordingConflict(t, stale.request(t), "groups_changed")
	assertRecordingConflict(t, requestRecordingGroup(t, f.h.DissolveRecordingGroup, f.user, f.group, nil), "group_contains_fusion")
	rr := f.request(t)
	var got struct {
		Group    database.RecordingGroupWithMembers `json:"group"`
		Released []string                           `json:"released_ids"`
	}
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &got) != nil || got.Group.ID != f.group || got.Group.Separation.Action != "revert" || len(got.Group.Members) != 2 || !slices.Equal(got.Released, slices.Sorted(slices.Values(release))) {
		t.Fatalf("release: %d %s", rr.Code, rr.Body)
	}
	assertRecordingConflict(t, f.request(t), "groups_changed")
}

func TestReleaseRecordingsChanges(t *testing.T) {
	for _, change := range []string{"join", "revert", "fusion", "foreign member"} {
		t.Run(change, func(t *testing.T) {
			f := newReleaseFixture(t)
			db, ids := f.h.DB, f.body.ActivityIDs
			switch change {
			case "join":
				if _, err := db.JoinRecordingGroup(t.Context(), f.user, f.group, insertMinimalActivity(t, db, f.user)); err != nil {
					t.Fatal(err)
				}
			case "revert":
				if rr := requestRecordingGroup(t, f.h.RevertFusion, f.user, ids[0], nil); rr.Code != 204 {
					t.Fatalf("revert: %d %s", rr.Code, rr.Body)
				}
			case "fusion":
				execFusionTestSQL(t, db, `UPDATE activity_fusion_memberships SET source_id=$2 WHERE merged_id=$1`, ids[0], ids[2])
			case "foreign member":
				foreign := insertMinimalActivity(t, db, insertTestUser(t, db.Pool))
				execFusionTestSQL(t, db, `INSERT INTO recording_group_members(group_id,activity_id) VALUES($1,$2)`, f.group, foreign)
				for _, rr := range []*httptest.ResponseRecorder{f.request(t), requestRecordingGroup(t, f.h.DissolveRecordingGroup, f.user, f.group, nil)} {
					if rr.Code != 404 || strings.Contains(rr.Body.String(), foreign) {
						t.Fatalf("member: %d %s", rr.Code, rr.Body)
					}
				}
				return
			}
			assertRecordingConflict(t, f.request(t), "groups_changed")
			for _, id := range f.body.ReleaseIDs {
				if group, err := db.GetRecordingGroupForActivity(t.Context(), id); err != nil || group == nil || group.ID != f.group {
					t.Fatalf("recording lost: %v %v", group, err)
				}
			}
		})
	}
}

func TestReleaseRecordingsConcurrentWriters(t *testing.T) {
	f := newReleaseFixture(t)
	ids := f.body.ActivityIDs
	joiner := insertMinimalActivity(t, f.h.DB, f.user)
	locked, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	first := f
	first.h = &Handler{DB: &database.DB{Pool: hookedTestPool(t, queryHook{text: "DELETE FROM recording_group_members", onStart: func() { close(locked); <-resume }})}}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- first.request(t) }()
	select {
	case <-locked:
	case rr := <-done:
		t.Fatalf("early release %d %s", rr.Code, rr.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("release never reached deletion")
	}
	assertRecordingConflict(t, requestRecordingGroup(t, f.h.FusionMerge, f.user, f.group, FusionMergeRequest{GroupID: f.group, Sources: ids[2:], FieldMap: map[string]string{"gps": ids[2]}}), fusionCodeBusy)
	assertRecordingConflict(t, requestRecordingGroup(t, f.h.RevertFusion, f.user, ids[0], nil), fusionCodeBusy)
	assertRecordingConflict(t, requestRecordingGroup(t, f.h.AddGroupMember, f.user, f.group, addGroupMemberRequest{ActivityID: joiner}), fusionCodeBusy)
	// A restore can start even after the first check. The deferred writes
	// must be rolled back together when the second check sees it.
	release, err := f.h.DB.HoldWorkshopRestore(t.Context(), f.user)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(release)
	defer release()
	unblock()
	select {
	case rr := <-done:
		assertRecordingConflict(t, rr, fusionCodeBusy)
	case <-time.After(10 * time.Second):
		t.Fatal("release stalled")
	}
	assertRecordingConflict(t, f.request(t), fusionCodeBusy)
	release()
	if rr := f.request(t); rr.Code != 200 {
		t.Fatalf("retry %d %s", rr.Code, rr.Body)
	}
}

func TestReleaseRecordingsBusyRows(t *testing.T) {
	f := newReleaseFixture(t)
	db, source := f.h.DB, f.body.ActivityIDs[1]
	for sql, id := range map[string]string{
		"DELETE FROM activities WHERE id=$1":                                           source,
		"SELECT FROM recording_groups WHERE id=$1 FOR KEY SHARE":                       f.group,
		"SELECT FROM recording_group_members WHERE activity_id=$1 FOR UPDATE":          source,
		"SELECT FROM activity_derived_recompute_queue WHERE activity_id=$1 FOR UPDATE": source,
	} {
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		if tag, err := tx.Exec(t.Context(), sql, id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v %v", sql, tag, err)
		}
		assertRecordingConflict(t, f.request(t), fusionCodeBusy)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if rr := f.request(t); rr.Code != 200 {
		t.Fatalf("retry %d %s", rr.Code, rr.Body)
	}
}

func TestReleaseRecordingsSnapshotAtCommit(t *testing.T) {
	f := newReleaseFixture(t)
	db := f.h.DB
	// Delete the group on another connection as soon as the release commits.
	var removed bool
	f.h = &Handler{DB: &database.DB{Pool: hookedTestPool(t, queryHook{text: "commit", onEnd: sync.OnceFunc(func() {
		tag, err := db.Pool.Exec(t.Context(), "DELETE FROM recording_groups WHERE id=$1", f.group)
		removed = err == nil && tag.RowsAffected() == 1
	})})}}
	rr := f.request(t)
	var got struct {
		Group database.RecordingGroupWithMembers `json:"group"`
	}
	if !removed || rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &got) != nil || got.Group.ID != f.group || got.Group.PrimaryActivityID == nil || len(got.Group.Members) != 2 || got.Group.Separation.Action != "revert" {
		t.Fatalf("release snapshot: removed=%t %d %s", removed, rr.Code, rr.Body)
	}
}

func TestReleaseRecordingsSourceDeletion(t *testing.T) {
	for _, deletingFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleting first=%t", deletingFirst), func(t *testing.T) {
			f := newReleaseFixture(t)
			source := f.body.ActivityIDs[1]
			locked, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			sql := "DELETE FROM recording_group_members"
			if deletingFirst {
				sql = "DELETE FROM activities WHERE user_id"
			}
			first := f
			first.h = &Handler{DB: &database.DB{Pool: hookedTestPool(t, queryHook{text: sql, onStart: sync.OnceFunc(func() { close(locked); <-resume })})}}
			defer unblock()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if deletingFirst {
					done <- requestActivityDelete(t, first.h, f.user, source)
				} else {
					done <- first.request(t)
				}
			}()
			select {
			case <-locked:
			case rr := <-done:
				t.Fatalf("first finished before lock %d %s", rr.Code, rr.Body)
			case <-time.After(10 * time.Second):
				t.Fatal("first writer stalled")
			}
			want := 200
			if deletingFirst {
				want = 204
				assertRecordingConflict(t, f.request(t), fusionCodeBusy)
			} else {
				// A lock timeout on the deleting connection must be retryable.
				cfg := f.h.DB.Pool.Config()
				cfg.ConnConfig.RuntimeParams["lock_timeout"] = "150ms"
				pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pool.Close)
				h := &Handler{DB: &database.DB{Pool: pool}}
				assertRecordingConflict(t, requestActivityDelete(t, h, f.user, source), fusionCodeBusy)
			}
			unblock()
			select {
			case rr := <-done:
				if rr.Code != want {
					t.Fatalf("first failed %d %s", rr.Code, rr.Body)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("first did not resume")
			}
			if !deletingFirst {
				if rr := requestActivityDelete(t, f.h, f.user, source); rr.Code != 204 {
					t.Fatalf("delete retry %d %s", rr.Code, rr.Body)
				}
			}
			var deleted bool
			if err := f.h.DB.Pool.QueryRow(t.Context(), "SELECT NOT EXISTS(SELECT FROM activities WHERE id=$1)", source).Scan(&deleted); err != nil || !deleted {
				t.Fatalf("source not deleted: %v", err)
			}
			for _, id := range f.body.ReleaseIDs {
				g, err := f.h.DB.GetRecordingGroupForActivity(t.Context(), id)
				if err != nil || (g != nil) != deletingFirst {
					t.Fatalf("wrong group after race %v %v", g, err)
				}
			}
		})
	}
}

func TestReleaseRecordingsRejectsCycle(t *testing.T) {
	f := newReleaseFixture(t)
	ids := f.body.ActivityIDs
	tx, err := f.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), "SET LOCAL skadia.skip_rgm_cleanup='true'"); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertFusionMemberships(t.Context(), tx, []database.FusionMembership{{MergedID: ids[1], SourceID: ids[0], FieldKey: "gps", UserID: f.user}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRecordingConflict(t, f.request(t), "groups_changed")
	assertRecordingConflict(t, requestRecordingGroup(t, f.h.DissolveRecordingGroup, f.user, f.group, nil), "groups_changed")
	g, err := f.h.DB.GetRecordingGroupDetails(t.Context(), f.user, f.group)
	if err != nil || len(g.Members) != 4 || g.Separation.Action != "blocked" {
		t.Fatalf("changed: %v %v", g, err)
	}
}

func TestRecordingSeparationExecutesRevert(t *testing.T) {
	for _, choice := range []string{"auto", "user"} {
		for _, sourcePrimary := range []bool{false, true} {
			for _, n := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s/source primary=%t/sources=%d", choice, sourcePrimary, n), func(t *testing.T) {
					pool := fusionTestPool(t)
					t.Cleanup(shutdown.Reset)
					db := &database.DB{Pool: pool}
					user := insertTestUser(t, pool)
					result := insertMinimalActivity(t, db, user)
					sources := []string{}
					for i := range n {
						source := insertPrimaryChoiceActivity(t, db, user, 30+60*i, 10000, 1)
						sources = append(sources, source)
						execFusionTestSQL(t, db, "INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')", result, source, user)
					}
					g := mergeTestGroup(t, db, user, append([]string{result}, sources...))
					primary := result
					if sourcePrimary {
						primary = sources[0]
					}
					execFusionTestSQL(t, db, "UPDATE recording_groups SET primary_activity_id=$2,primary_choice=$3 WHERE id=$1", g, primary, choice)
					before, err := db.GetRecordingGroupDetails(t.Context(), user, g)
					if err != nil || before.Separation.Action != "revert" || len(before.Separation.RevertResults) != 1 || before.Separation.RevertResults[0].ID != result {
						t.Fatalf("initial group %v %v", before, err)
					}
					if rr := requestRecordingGroup(t, (&Handler{DB: db}).RevertFusion, user, before.Separation.RevertResults[0].ID, nil); rr.Code != 204 {
						t.Fatalf("revert: %d %s", rr.Code, rr.Body)
					}
					want := sources[n-1]
					wantChoice := "auto"
					if sourcePrimary && choice == "user" {
						want = sources[0]
						wantChoice = "user"
					}
					after, err := db.GetRecordingGroupDetails(t.Context(), user, g)
					if n == 1 {
						if !errors.Is(err, database.ErrNotFound) {
							t.Fatalf("group survived: %v %v", after, err)
						}
					} else if err != nil || len(after.Members) != n || after.PrimaryActivityID == nil || *after.PrimaryActivityID != want || after.PrimaryChoice != wantChoice || after.Separation.Action != "dissolve" || len(after.Separation.RevertResults) != 0 {
						t.Fatalf("wrong next action or primary: %v %v", after, err)
					}
					assertPrimaryChoiceFlags(t, pool, want, sources...)
					wantMembers := n
					if n == 1 {
						wantMembers = 0
					}
					var correct bool
					err = pool.QueryRow(t.Context(), `SELECT count(*)=$2 AND bool_and(a.id=ANY($3::uuid[]))
						AND bool_and((`+database.VisibleActivitySQL()+`)=(a.id=$4))
						AND NOT EXISTS(SELECT FROM activity_fusion_memberships WHERE user_id=$1)
						AND (SELECT count(*) FROM recording_group_members WHERE group_id=$5)=$6
						FROM activities a WHERE a.user_id=$1`, user, n, sources, want, g, wantMembers).Scan(&correct)
					if err != nil || !correct {
						t.Fatalf("sources, links or visibility: %v", err)
					}
				})
			}
		}
	}
}
