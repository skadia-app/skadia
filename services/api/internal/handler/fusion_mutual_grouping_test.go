package handler

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// A partial recording (mutual coverage below the threshold) must stay a
// candidate in the fusion queue but must not be grouped automatically, while
// a mutually covering pair is grouped.
func TestRunCliqueIntegration_GroupsOnlyMutuallyCoveringPairs(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	full1 := insertMinimalActivity(t, db, userID)
	full2 := insertMinimalActivity(t, db, userID)
	partial := insertMinimalActivity(t, db, userID)

	insertPair := func(a, b string, overlap float64) {
		t.Helper()
		if b < a {
			a, b = b, a
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b)
			VALUES ($1, $2, $3, $4, 1, 1)`, userID, a, b, overlap,
		); err != nil {
			t.Fatalf("insert fusion candidate: %v", err)
		}
	}
	insertPair(full1, full2, 98)
	insertPair(full1, partial, 13)
	insertPair(full2, partial, 12)

	h := &Handler{DB: db}
	if err := h.runCliqueIntegration(ctx, userID, 75, nil); err != nil {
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
