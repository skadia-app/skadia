package handler

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionEnrichmentDataUsesLocationOnlyForMissingAxes(t *testing.T) {
	act := &model.Activity{
		LocationLat: new(10.0), LocationLng: new(20.0),
		StartLat: new(0.0), EndLat: new(2.0), EndLon: new(3.0),
	}
	data := storedEnrichmentData(act)
	if data.StartLat != 0 || data.StartLng != 20 || data.EndLat != 2 || data.EndLng != 3 {
		t.Fatalf("start (%v, %v), end (%v, %v)", data.StartLat, data.StartLng, data.EndLat, data.EndLng)
	}
	act.StartLat, act.StartLon = nil, new(0.0)
	data = storedEnrichmentData(act)
	if data.StartLat != 10 || data.StartLng != 0 {
		t.Fatalf("start (%v, %v)", data.StartLat, data.StartLng)
	}
}

func TestFusionCleanupClearsSourceCandidatesAfterCancellation(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	a := insertMinimalActivity(t, db, userID)
	b := insertMinimalActivity(t, db, userID)
	other := insertMinimalActivity(t, db, userID)
	insertGroupRefreshCandidate(t, pool, userID, a, other)
	insertGroupRefreshCandidate(t, pool, userID, b, other)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.postCommitFusionCleanup(ctx, fusionFinalizeParams{
		userID: userID, merged: &model.Activity{ID: uuid.NewString()}, allSourceIDs: []string{a, b},
	})
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM fusion_candidates WHERE user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("%d source candidates left after cancellation", count)
	}
}
