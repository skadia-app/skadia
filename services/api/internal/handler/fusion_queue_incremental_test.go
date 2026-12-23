package handler

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func runFusionJob(t *testing.T, h *Handler, userID string) string {
	t.Helper()
	ctx := context.Background()
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("InsertBackgroundJobGuarded: created=%v err=%v", created, err)
	}
	h.runFusionQueueCompute(ctx, jobID, userID)
	return jobID
}

func fusionTestTrack(start time.Time, lat, lng float64) []model.StreamPoint {
	points := make([]model.StreamPoint, 20)
	for i := range points {
		la, ln := lat+float64(i)*0.0005, lng+float64(i)*0.0005
		points[i] = model.StreamPoint{Time: start.Add(time.Duration(i*10) * time.Second), Lat: &la, Lng: &ln}
	}
	return points
}

// fusionAnnouncements returns the counts of the candidate notifications.
func fusionAnnouncements(t *testing.T, db *database.DB, userID string) []string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(),
		`SELECT data->'params'->>'count' FROM notifications WHERE user_id = $1 AND category = 'fusion' ORDER BY created_at`, userID)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return counts
}
