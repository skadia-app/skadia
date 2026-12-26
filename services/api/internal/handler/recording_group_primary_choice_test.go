package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// insertPrimaryChoiceActivity inserts a minimal activity and gives it a
// covered time of spanMin minutes, a distance and richness of the six
// summary fields counted by fn_recording_group_field_richness.
func insertPrimaryChoiceActivity(t *testing.T, db *database.DB, userID string, spanMin int, distanceM float64, richness int) string {
	t.Helper()
	id := insertMinimalActivity(t, db, userID)
	set := func(i int) bool { return richness > i }
	val := func(i int, v float64) *float64 {
		if !set(i) {
			return nil
		}
		return &v
	}
	start := time.Date(2026, 4, 18, 7, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(context.Background(), `
		UPDATE activities
		   SET started_at = $2, ended_at = $3, distance_m = $4,
		       avg_heart_rate = $5, avg_power_w = $6, has_gps = $7,
		       avg_temperature_c = $8, avg_cadence = $9, elevation_gain_m = $10
		 WHERE id = $1`,
		id, start, start.Add(time.Duration(spanMin)*time.Minute), distanceM,
		val(0, 140), val(1, 180), set(2), val(3, 18), val(4, 85), val(5, 400),
	); err != nil {
		t.Fatalf("shape activity: %v", err)
	}
	return id
}

// insertPrimaryChoiceCandidate stores a fusion candidate pair. The stored
// field richness favours richA, which the automatic rule must ignore.
func insertPrimaryChoiceCandidate(t *testing.T, pool *pgxpool.Pool, userID, a, b string, overlap float64, richA, richB int) {
	t.Helper()
	if b < a {
		a, b = b, a
		richA, richB = richB, richA
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b)
		VALUES ($1, $2, $3, $4, $5, $6)`, userID, a, b, overlap, richA, richB,
	); err != nil {
		t.Fatalf("insert fusion candidate: %v", err)
	}
}

func primaryChoiceState(t *testing.T, pool *pgxpool.Pool, groupID string) (primary, choice string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`SELECT primary_activity_id::text, primary_choice FROM recording_groups WHERE id = $1`, groupID,
	).Scan(&primary, &choice); err != nil {
		t.Fatalf("load group primary: %v", err)
	}
	return primary, choice
}

func assertPrimaryChoiceFlags(t *testing.T, pool *pgxpool.Pool, primary string, members ...string) {
	t.Helper()
	for _, id := range members {
		want := id != primary
		if got := groupRefreshSecondary(t, pool, id); got != want {
			t.Errorf("activity %s is_group_secondary = %v, want %v", id, got, want)
		}
	}
}

// A new group from clique integration gets the primary that covers the most
// time, not the one with the most data fields.
func TestRunCliqueIntegration_NewGroupPrimaryByCoveredTime(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	partial := insertPrimaryChoiceActivity(t, db, userID, 600, 145000, 6)
	full := insertPrimaryChoiceActivity(t, db, userID, 900, 150000, 3)
	insertPrimaryChoiceCandidate(t, pool, userID, partial, full, 99, 8, 3)

	h := &Handler{DB: db}
	if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatalf("runCliqueIntegration: %v", err)
	}
	g, err := db.GetRecordingGroupForActivity(ctx, full)
	if err != nil || g == nil {
		t.Fatalf("group for full recording: %v / %v", g, err)
	}
	primary, choice := primaryChoiceState(t, pool, g.ID)
	if primary != full || choice != database.PrimaryChoiceAuto {
		t.Fatalf("primary = %s (%s), want full recording %s (auto)", primary, choice, full)
	}
	if g.PrimaryChoice != database.PrimaryChoiceAuto {
		t.Fatalf("API group primary_choice = %q, want auto", g.PrimaryChoice)
	}
	assertPrimaryChoiceFlags(t, pool, full, partial, full)
}

// A recording joining an existing group through clique integration changes an
// automatic primary only; user and legacy choices stay.
func TestRunCliqueIntegration_JoinKeepsUserAndLegacyPrimary(t *testing.T) {
	for _, tc := range []struct {
		choice     string
		wantJoiner bool
	}{
		{database.PrimaryChoiceAuto, true},
		{database.PrimaryChoiceUser, false},
		{database.PrimaryChoiceLegacy, false},
	} {
		t.Run(tc.choice, func(t *testing.T) {
			pool := fusionTestPool(t)
			t.Cleanup(shutdown.Reset)
			ctx := context.Background()
			db := &database.DB{Pool: pool}
			userID := insertTestUser(t, pool)

			a := insertPrimaryChoiceActivity(t, db, userID, 600, 100000, 6)
			b := insertPrimaryChoiceActivity(t, db, userID, 590, 98000, 5)
			g, err := db.CreateRecordingGroup(ctx, userID, []string{a, b}, "", "")
			if err != nil {
				t.Fatalf("CreateRecordingGroup: %v", err)
			}
			before := a
			switch tc.choice {
			case database.PrimaryChoiceUser:
				if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, b); err != nil {
					t.Fatalf("SetRecordingGroupPrimary: %v", err)
				}
				before = b
			case database.PrimaryChoiceLegacy:
				if _, err := pool.Exec(ctx,
					`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = 'legacy' WHERE id = $1`,
					g.ID, b,
				); err != nil {
					t.Fatalf("seed legacy group: %v", err)
				}
				before = b
			}

			// The joiner covers far more time; its stored field richness is low.
			joiner := insertPrimaryChoiceActivity(t, db, userID, 900, 120000, 2)
			insertPrimaryChoiceCandidate(t, pool, userID, a, b, 99, 6, 5)
			insertPrimaryChoiceCandidate(t, pool, userID, a, joiner, 98, 6, 2)
			insertPrimaryChoiceCandidate(t, pool, userID, b, joiner, 97, 5, 2)

			h := &Handler{DB: db}
			if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
				t.Fatalf("runCliqueIntegration: %v", err)
			}
			if jg, err := db.GetRecordingGroupForActivity(ctx, joiner); err != nil || jg == nil || jg.ID != g.ID {
				t.Fatalf("joiner not in group %s: %v / %v", g.ID, jg, err)
			}
			want := before
			if tc.wantJoiner {
				want = joiner
			}
			primary, choice := primaryChoiceState(t, pool, g.ID)
			if primary != want || choice != tc.choice {
				t.Fatalf("primary = %s (%s), want %s (%s)", primary, choice, want, tc.choice)
			}
			assertPrimaryChoiceFlags(t, pool, want, a, b, joiner)
		})
	}
}

// A fusion into a group with an automatic primary makes the fused recording
// the primary as a user choice.
func TestFusionMerge_GroupMode_PrimaryIsUserChoice(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	t.Cleanup(shutdown.Reset)
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if _, choice := primaryChoiceState(t, pool, group.ID); choice != database.PrimaryChoiceAuto {
		t.Fatalf("group origin before merge = %q, want auto", choice)
	}

	reqBody := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false,"group_id":%q}`,
		actA, actB, actA, group.ID,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	(&Handler{DB: db}).FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}

	var mergedID string
	if err := pool.QueryRow(ctx,
		`SELECT DISTINCT merged_id::text FROM activity_fusion_memberships WHERE source_id = $1`, actA,
	).Scan(&mergedID); err != nil {
		t.Fatalf("load merged id: %v", err)
	}
	primary, choice := primaryChoiceState(t, pool, group.ID)
	if primary != mergedID || choice != database.PrimaryChoiceUser {
		t.Fatalf("primary = %s (%s), want fused recording %s (user)", primary, choice, mergedID)
	}
	assertPrimaryChoiceFlags(t, pool, mergedID, actA, actB, mergedID)
}

// An ad-hoc fusion (no group) takes its sources out of their recording
// groups (fn_fusion_source_removes_group_member). When a source is the
// group's user or legacy primary, the rule chooses among the remaining
// members and the origin becomes automatic.
func TestFusionMerge_AdHoc_PrimaryLeavesGroupRechoosesAsAuto(t *testing.T) {
	for _, choice := range []string{database.PrimaryChoiceUser, database.PrimaryChoiceLegacy} {
		t.Run(choice, func(t *testing.T) {
			pool := fusionTestPool(t)
			t.Cleanup(shutdown.Reset)
			ctx := context.Background()
			db := &database.DB{Pool: pool}
			userID := insertTestUser(t, pool)

			primary := insertPrimaryChoiceActivity(t, db, userID, 300, 60000, 6)
			long := insertPrimaryChoiceActivity(t, db, userID, 900, 150000, 2)
			partial := insertPrimaryChoiceActivity(t, db, userID, 600, 20000, 6)
			outside := insertPrimaryChoiceActivity(t, db, userID, 300, 60000, 4)
			g, err := db.CreateRecordingGroup(ctx, userID, []string{primary, long, partial}, "", "")
			if err != nil {
				t.Fatalf("CreateRecordingGroup: %v", err)
			}
			if _, err := pool.Exec(ctx,
				`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = $3 WHERE id = $1`,
				g.ID, primary, choice,
			); err != nil {
				t.Fatalf("seed %s primary: %v", choice, err)
			}
			if got, gotChoice := primaryChoiceState(t, pool, g.ID); got != primary || gotChoice != choice {
				t.Fatalf("seeded primary = %s (%s), want %s (%s)", got, gotChoice, primary, choice)
			}

			reqBody := fmt.Sprintf(
				`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false}`,
				primary, outside, primary,
			)
			httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
			rr := httptest.NewRecorder()
			(&Handler{DB: db}).FusionMerge(rr, httpReq)
			if rr.Code != http.StatusCreated {
				t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
			}

			if pg, err := db.GetRecordingGroupForActivity(ctx, primary); err != nil || pg != nil {
				t.Fatalf("fused primary still in a group: %v / %v", pg, err)
			}
			got, gotChoice := primaryChoiceState(t, pool, g.ID)
			if got != long || gotChoice != database.PrimaryChoiceAuto {
				t.Fatalf("primary = %s (%s), want the longest remaining member %s (auto)", got, gotChoice, long)
			}
			assertPrimaryChoiceFlags(t, pool, long, long, partial)
		})
	}
}

func TestSetRecordingGroupPrimary_Automatic(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	partial := insertPrimaryChoiceActivity(t, db, userID, 200, 20000, 6)
	full := insertPrimaryChoiceActivity(t, db, userID, 900, 150000, 3)
	group, err := db.CreateRecordingGroup(t.Context(), userID, []string{partial, full}, partial, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, body := range []map[string]any{{}, {"automatic": false}, {"automatic": true, "activity_id": full}} {
		if rr := requestRecordingGroup(t, h.SetRecordingGroupPrimary, userID, group.ID, body); rr.Code != http.StatusBadRequest {
			t.Errorf("%v: status = %d, want 400", body, rr.Code)
		}
	}
	if primary, choice := primaryChoiceState(t, pool, group.ID); primary != partial || choice != database.PrimaryChoiceUser {
		t.Fatalf("primary = %s (%s), want %s (user)", primary, choice, partial)
	}

	if rr := requestRecordingGroup(t, h.SetRecordingGroupPrimary, userID, group.ID, map[string]any{"automatic": true}); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	if primary, choice := primaryChoiceState(t, pool, group.ID); primary != full || choice != database.PrimaryChoiceAuto {
		t.Errorf("primary = %s (%s), want %s (auto)", primary, choice, full)
	}
}
