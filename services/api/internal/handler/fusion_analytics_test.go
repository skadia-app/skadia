package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func TestFusionPMCOnlyRetriesLockWaitOnce(t *testing.T) {
	lockWait := fmt.Errorf("recalculate training load: %w", pmc.ErrRecalcLockTimeout)
	dbDeadline := fmt.Errorf("compute training load: %w", context.DeadlineExceeded)
	for _, tc := range []struct {
		name         string
		results      []error
		cancelBefore bool
		cancelDuring bool
		want         error
	}{
		{name: "success", results: []error{nil}},
		{name: "lock became available", results: []error{lockWait, nil}},
		{name: "lock remained busy", results: []error{lockWait, lockWait}, want: pmc.ErrRecalcLockTimeout},
		{name: "ordinary deadline", results: []error{dbDeadline}, want: dbDeadline},
		{name: "shutdown during wait", results: []error{lockWait}, cancelDuring: true, want: context.Canceled},
		{name: "already shutting down", cancelBefore: true, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelBefore {
				cancel()
			}
			calls := 0
			err := retryFusionPMCLock(ctx, func() error {
				calls++
				if calls > len(tc.results) {
					t.Fatalf("unexpected recalculation attempt %d", calls)
				}
				if tc.cancelDuring {
					cancel()
				}
				return tc.results[calls-1]
			})
			if calls != len(tc.results) || !errors.Is(err, tc.want) {
				t.Fatalf("attempts=%d, error=%v; want attempts=%d, error=%v", calls, err, len(tc.results), tc.want)
			}
		})
	}
}

func storedTrainingLoad(t *testing.T, pool *pgxpool.Pool, userID string) float64 {
	t.Helper()
	var load float64
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(SUM(tss), 0) FROM pmc_daily
		WHERE user_id = $1 AND sport_group = '__combined__'`, userID).Scan(&load); err != nil {
		t.Fatal(err)
	}
	return load
}

func waitForTrainingLoad(t *testing.T, pool *pgxpool.Pool, userID string, want float64) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := storedTrainingLoad(t, pool, userID)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stored load = %.0f, want %.0f", got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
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
	body := fusionGearUsageJSON(t, FusionMergeRequest{Sources: []string{first, second}, FieldMap: map[string]string{"hr": first}})
	rr := request(h.FusionMerge, "/fusion-merge", "/fusion-merge", body, http.StatusCreated)
	var merged fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil {
		t.Fatal(err)
	}
	var mergedLoad float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(computed_tss, 0) FROM activities WHERE id = $1`, merged.ID).Scan(&mergedLoad); err != nil {
		t.Fatal(err)
	}
	if mergedLoad >= 100 {
		t.Fatalf("merged load = %.0f, fixture cannot show double counting", mergedLoad)
	}
	waitForTrainingLoad(t, pool, user, mergedLoad)

	request(h.RevertFusion, "/activities/{id}/revert-fusion", "/activities/"+merged.ID+"/revert-fusion", "", http.StatusNoContent)
	waitForTrainingLoad(t, pool, user, 100)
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
		ids[i] = insertFusionGearUsageActivity(t, db, user)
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
	refreshes := 0
	waitForRefresh := func(want float64) {
		t.Helper()
		refreshes++
		waitForTrainingLoad(t, pool, user, want)
		deadline := time.Now().Add(20 * time.Second)
		for len(invalidator.CallsCopy()) < refreshes && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if got := len(invalidator.CallsCopy()); got != refreshes {
			t.Fatalf("analytics refreshed %d times, want %d", got, refreshes)
		}
	}

	insertGroupRefreshCandidate(t, pool, user, ids[0], ids[1])
	insertGroupRefreshCandidate(t, pool, user, ids[0], ids[2])
	insertGroupRefreshCandidate(t, pool, user, ids[1], ids[2])
	if err := h.runCliqueIntegration(ctx, user, 75, nil); err != nil {
		t.Fatal(err)
	}
	groups, err := db.GetRecordingGroupsForActivities(ctx, ids[:1])
	if err != nil || groups[ids[0]] == nil || groups[ids[0]].PrimaryActivityID == nil {
		t.Fatalf("groups = %v, err %v; want a group", groups, err)
	}
	groupID, primary := groups[ids[0]].ID, *groups[ids[0]].PrimaryActivityID
	waitForRefresh(load[primary] + load[ids[3]])
	if err := h.runCliqueIntegration(ctx, user, 75, nil); err != nil {
		t.Fatal(err)
	}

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
	waitForRefresh(load[chosen] + load[ids[3]])
	change("join", h.AddGroupMember, map[string]any{"activity_id": ids[3]})
	waitForRefresh(load[chosen])
	change("repeated join", h.AddGroupMember, map[string]any{"activity_id": ids[3]})
	change("dissolve", h.DissolveRecordingGroup, nil)
	waitForRefresh(100)

	rr := requestRecordingGroup(t, h.CreateRecordingGroup, user, "", groupRecordingsBody(ids[2], ids[3]))
	var created database.RecordingGroup
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.PrimaryActivityID == nil {
		t.Fatalf("create: status = %d, body = %s, err %v", rr.Code, rr.Body, err)
	}
	waitForRefresh(load[ids[0]] + load[ids[1]] + load[*created.PrimaryActivityID])
}
