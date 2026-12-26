package handler

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A partial recording (mutual coverage below the threshold) must stay a
// candidate in the fusion queue but must not be grouped automatically, while
// a mutually covering pair is grouped.
func TestRunCliqueIntegration_GroupsOnlyMutuallyCoveringPairs(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	full1 := insertPrimaryChoiceActivity(t, db, userID, 60, 10000, 3)
	full2 := insertPrimaryChoiceActivity(t, db, userID, 60, 10000, 3)
	partial := insertPrimaryChoiceActivity(t, db, userID, 60, 10000, 3)

	insertPrimaryChoiceCandidate(t, pool, userID, full1, full2, 98, 1, 1)
	insertPrimaryChoiceCandidate(t, pool, userID, full1, partial, 13, 1, 1)
	insertPrimaryChoiceCandidate(t, pool, userID, full2, partial, 12, 1, 1)

	h := &Handler{DB: db}
	if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatalf("runCliqueIntegration: %v", err)
	}

	groups, err := db.GetRecordingGroupsForActivities(ctx, []string{full1, full2, partial})
	if err != nil {
		t.Fatalf("GetRecordingGroupsForActivities: %v", err)
	}
	g1, g2 := groups[full1], groups[full2]
	if g1 == nil || g2 == nil || g1.ID != g2.ID {
		t.Fatalf("mutually covering pair not grouped together: %v / %v", g1, g2)
	}
	if groups[partial] != nil {
		t.Fatalf("partial recording was grouped into %s", groups[partial].ID)
	}

	// The partial recording's pairs remain in the fusion queue.
	rows, err := db.GetCachedFusionCandidates(ctx, userID, 100)
	if err != nil {
		t.Fatalf("GetCachedFusionCandidates: %v", err)
	}
	partialPairs := 0
	for _, r := range rows {
		if r.ActivityIDA == partial || r.ActivityIDB == partial {
			partialPairs++
		}
	}
	if partialPairs != 2 {
		t.Errorf("fusion queue lists %d pairs of the partial recording, want 2", partialPairs)
	}
}

// A single leg can cover the entire route on an out-and-back trip.
func TestRunCliqueIntegration_DistanceThreshold(t *testing.T) {
	for _, tc := range []struct {
		name               string
		shorter, threshold float64
		group              bool
	}{
		{"one leg", 5000, 75, false},
		{"zero distance", 0, 75, false},
		{"missing distance", 10000, 75, false},
		{"below", 7499, 75, false},
		{"at threshold", 7500, 75, true},
		{"stricter setting", 7500, 80, false},
		{"lower setting", 7000, 70, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := fusionTestPool(t)
			db := &database.DB{Pool: pool}
			userID := insertTestUser(t, pool)
			execFusionTestSQL(t, db, `UPDATE users SET gps_duplicate_threshold = $2 WHERE id = $1`, userID, int(tc.threshold))
			a := insertPrimaryChoiceActivity(t, db, userID, 60, 10000, 3)
			b := insertPrimaryChoiceActivity(t, db, userID, 60, tc.shorter, 3)
			if tc.name == "missing distance" {
				execFusionTestSQL(t, db, `UPDATE activities SET distance_m = NULL WHERE id = $1`, b)
			}
			insertPrimaryChoiceCandidate(t, pool, userID, a, b, 100, 3, 3)
			h := &Handler{DB: db}
			if err := h.runCliqueIntegration(t.Context(), userID, tc.threshold, model.DefaultFusionTimeWindowMin, nil); err != nil {
				t.Fatal(err)
			}
			g, err := db.GetRecordingGroupForActivity(t.Context(), a)
			if err != nil || (g != nil) != tc.group {
				t.Fatalf("group = %v, err %v, want grouped = %v", g, err, tc.group)
			}
			if !tc.group {
				rows, err := db.GetCachedFusionCandidates(t.Context(), userID, 10)
				if err != nil || len(rows) != 1 || rows[0].OverlapPercent != 100 {
					t.Fatalf("want the original pair left open, got %v, err %v", rows, err)
				}
			}
		})
	}
}

func TestRunCliqueIntegration_ChecksEveryExistingMember(t *testing.T) {
	for _, reason := range []string{"missing", "low coverage", "distance", "unsettled", "dismissed", "matches"} {
		t.Run(reason, func(t *testing.T) {
			pool := fusionTestPool(t)
			db := &database.DB{Pool: pool}
			userID := insertTestUser(t, pool)
			ctx := t.Context()
			dist := 10000.0
			if reason == "distance" {
				dist = 7000
			}
			a := insertPrimaryChoiceActivity(t, db, userID, 60, dist, 3)
			b := insertPrimaryChoiceActivity(t, db, userID, 60, 9000, 3)
			c := insertPrimaryChoiceActivity(t, db, userID, 60, 10000, 3)
			g, err := db.CreateRecordingGroup(ctx, userID, []string{a, b}, a, "")
			if err != nil {
				t.Fatal(err)
			}
			insertPrimaryChoiceCandidate(t, pool, userID, a, b, 98, 3, 3)
			insertPrimaryChoiceCandidate(t, pool, userID, b, c, 100, 3, 3)
			if reason != "missing" {
				coverage := 98.0
				if reason == "low coverage" {
					coverage = 74
				}
				insertPrimaryChoiceCandidate(t, pool, userID, a, c, coverage, 3, 3)
			}
			var unsettled []database.FusionPair
			switch reason {
			case "unsettled":
				unsettled = []database.FusionPair{{ActivityIDA: min(a, c), ActivityIDB: max(a, c)}}
			case "dismissed":
				if err := database.DismissFusionCandidates(ctx, pool, userID, []string{a, c}); err != nil {
					t.Fatal(err)
				}
			}
			h := &Handler{DB: db}
			if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, unsettled); err != nil {
				t.Fatal(err)
			}
			groups, err := db.GetRecordingGroupsForActivities(ctx, []string{a, b, c})
			if err != nil || groups[a] == nil || groups[b] == nil || groups[a].ID != g.ID || groups[b].ID != g.ID {
				t.Fatalf("original group changed: %v, err %v", groups, err)
			}
			if reason == "matches" {
				if groups[c] == nil || groups[c].ID != g.ID {
					t.Fatal("matching recording did not join")
				}
			} else if groups[c] != nil {
				t.Fatal("recording joined through B without a valid match with A")
			}
		})
	}
}
