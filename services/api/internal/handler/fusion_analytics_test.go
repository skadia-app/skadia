package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func storedTrainingLoad(t *testing.T, pool *pgxpool.Pool, userID string) float64 {
	t.Helper()
	var load float64
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(SUM(tss), 0) FROM pmc_daily
		WHERE user_id = $1 AND sport_group = '__combined__'`, userID).Scan(&load); err != nil {
		t.Fatal(err)
	}
	return load
}

// The training load curve is stored per day. It has to follow a merge and its
// revert without waiting for the next import.
func TestFusionMergeAndRevertRefreshTrainingLoad(t *testing.T) {
	ctx := t.Context()
	pool := fusionGearUsageTestPool(t)
	db := &database.DB{Pool: pool}
	invalidator := &event.FakeInvalidator{}
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}, AnalyticsInvalidator: invalidator}
	user := insertFusionGearUsageUser(t, pool)
	t.Cleanup(shutdown.Reset)

	first, second := insertFusionGearUsageActivity(t, db, user), insertFusionGearUsageActivity(t, db, user)
	if _, err := pool.Exec(ctx, `UPDATE activities SET computed_tss = CASE id WHEN $1::uuid THEN 40 ELSE 60 END
		WHERE id IN ($1::uuid, $2::uuid)`, first, second); err != nil {
		t.Fatal(err)
	}
	if err := h.PMC.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := storedTrainingLoad(t, pool, user); got != 100 {
		t.Fatalf("load before the merge = %.0f, want 100", got)
	}
	request := func(handle http.HandlerFunc, pattern, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		router := chi.NewRouter()
		router.Post(pattern, handle)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false),
			http.MethodPost, path, strings.NewReader(body)))
		if rr.Code != want {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body.String())
		}
		return rr
	}
	refreshed := func(want float64) {
		t.Helper()
		if n := drainCountingRefresh(t, h, user); n != 1 {
			t.Fatalf("%d refresh jobs, want 1", n)
		}
		if got := storedTrainingLoad(t, pool, user); got != want {
			t.Fatalf("stored load = %.0f, want %.0f", got, want)
		}
	}
	body := fusionGearUsageJSON(t, FusionMergeRequest{GroupID: mergeTestGroup(t, db, user, []string{first, second}), Sources: []string{first, second}, FieldMap: map[string]string{"hr": first}})
	interrupt := interruptFusionCleanup(t)
	rr := request(h.FusionMerge, "/fusion-merge", "/fusion-merge", body, http.StatusCreated)
	var merged fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil {
		t.Fatal(err)
	}
	// The merge marks the values that the work after the commit still has to
	// compute, and each step clears its own once it has succeeded. Until then
	// the load of a source counts.
	computed := func() (done bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT enrichment_status <> 'pending' AND rule_unavailable_sources = '{}'
			FROM activities WHERE id = $1`, merged.ID).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	interrupt(merged.ID)
	if computed() {
		t.Fatal("the merged activity was computed although its work was interrupted")
	}
	var mergedLoad float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(computed_tss, 0) FROM activities WHERE id = $1`, merged.ID).Scan(&mergedLoad); err != nil {
		t.Fatal(err)
	}
	if mergedLoad >= 100 {
		t.Fatalf("merged load = %.0f, fixture cannot show double counting", mergedLoad)
	}
	refreshed(mergedLoad)

	h.postCommitFusionCleanup(ctx, fusionFinalizeParams{
		userID: user, merged: &model.Activity{ID: merged.ID}, allSourceIDs: []string{first, second},
	})
	if !computed() {
		t.Fatal("the work after the merge did not succeed")
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(computed_tss, 0) FROM activities WHERE id = $1`, merged.ID).Scan(&mergedLoad); err != nil {
		t.Fatal(err)
	}
	// The recordings have no measurements, so the result has no load of its own.
	if got := storedTrainingLoad(t, pool, user); mergedLoad != 0 || got != 0 {
		t.Fatalf("after the work of the merge: load = %.0f, stored load = %.0f, want 0", mergedLoad, got)
	}

	request(h.RevertFusion, "/activities/{id}/revert-fusion", "/activities/"+merged.ID+"/revert-fusion", "", http.StatusNoContent)
	var primaryLoad float64
	if err := pool.QueryRow(ctx, `SELECT a.computed_tss FROM activities a JOIN recording_groups rg ON rg.primary_activity_id=a.id WHERE rg.user_id=$1`, user).Scan(&primaryLoad); err != nil || (primaryLoad != 40 && primaryLoad != 60) {
		t.Fatalf("remaining primary load %v: %v", primaryLoad, err)
	}
	refreshed(primaryLoad)
	// Older results without a group restore both recordings to the totals.
	group, err := db.GetRecordingGroupForActivity(ctx, first)
	if err != nil || group == nil {
		t.Fatalf("missing recording group: %v", err)
	}
	if err := db.DissolveRecordingGroup(ctx, user, group.ID); err != nil {
		t.Fatal(err)
	}
	refreshed(100)
	legacy := insertFusionGearUsageActivity(t, db, user)
	seedLegacyFusion(t, db, user, legacy, first, second)
	refreshed(0)
	request(h.RevertFusion, "/activities/{id}/revert-fusion", "/activities/"+legacy+"/revert-fusion", "", http.StatusNoContent)
	refreshed(100)
	if len(invalidator.CallsCopy()) == 0 {
		t.Error("dependent analytics were not invalidated")
	}
}

// Only the primary recording of a group counts. Every change of a group has to
// reach the stored training load, with one refresh per operation.
func TestRecordingGroupChangesRefreshTrainingLoad(t *testing.T) {
	ctx := t.Context()
	pool := fusionGearUsageTestPool(t)
	db := &database.DB{Pool: pool}
	invalidator := &event.FakeInvalidator{}
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}, AnalyticsInvalidator: invalidator}
	user := insertFusionGearUsageUser(t, pool)
	t.Cleanup(shutdown.Reset)

	load := map[string]float64{}
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = insertPrimaryChoiceActivity(t, db, user, 30, 5000, 3)
		load[ids[i]] = float64(10 * (i + 1))
		if _, err := pool.Exec(ctx, `UPDATE activities SET computed_tss = $2 WHERE id = $1`, ids[i], load[ids[i]]); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.PMC.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := storedTrainingLoad(t, pool, user); got != 100 {
		t.Fatalf("load before = %.0f, want 100", got)
	}
	// runs is 0 where nothing changed.
	refreshed := func(runs int, want float64) {
		t.Helper()
		if n := drainCountingRefresh(t, h, user); n != runs {
			t.Fatalf("%d refresh jobs, want %d", n, runs)
		}
		if got := storedTrainingLoad(t, pool, user); got != want {
			t.Fatalf("stored load = %.0f, want %.0f", got, want)
		}
	}
	db.StartCountingRefresh(ctx, user)
	drainCountingRefresh(t, h, user)

	insertGroupRefreshCandidate(t, pool, user, ids[0], ids[1])
	insertGroupRefreshCandidate(t, pool, user, ids[0], ids[2])
	insertGroupRefreshCandidate(t, pool, user, ids[1], ids[2])
	if err := h.runCliqueIntegration(ctx, user, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatal(err)
	}
	groups, err := db.GetRecordingGroupsForActivities(ctx, ids[:1])
	if err != nil || groups[ids[0]] == nil || groups[ids[0]].PrimaryActivityID == nil {
		t.Fatalf("groups = %v, err %v; want a group", groups, err)
	}
	groupID, primary := groups[ids[0]].ID, *groups[ids[0]].PrimaryActivityID
	refreshed(1, load[primary]+load[ids[3]])
	if err := h.runCliqueIntegration(ctx, user, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatal(err)
	}
	refreshed(0, load[primary]+load[ids[3]])

	change := func(name string, serve http.HandlerFunc, body any) {
		t.Helper()
		if rr := requestRecordingGroup(t, serve, user, groupID, body); rr.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", name, rr.Code, rr.Body)
		}
	}
	chosen := ids[0]
	if primary == chosen {
		chosen = ids[1]
	}
	change("primary", h.SetRecordingGroupPrimary, map[string]any{"activity_id": chosen})
	refreshed(1, load[chosen]+load[ids[3]])
	change("join", h.AddGroupMember, map[string]any{"activity_id": ids[3]})
	refreshed(1, load[chosen])
	change("repeated join", h.AddGroupMember, map[string]any{"activity_id": ids[3]})
	refreshed(0, load[chosen])
	change("dissolve", h.DissolveRecordingGroup, nil)
	refreshed(1, 100)

	rr := requestRecordingGroup(t, h.CreateRecordingGroup, user, "", groupRecordingsBody(ids[2], ids[3]))
	var created database.RecordingGroup
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.PrimaryActivityID == nil {
		t.Fatalf("create: status = %d, body = %s, err %v", rr.Code, rr.Body, err)
	}
	refreshed(1, load[ids[0]]+load[ids[1]]+load[*created.PrimaryActivityID])
}
