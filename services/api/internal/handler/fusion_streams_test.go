package handler

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionMerge_AltitudeOverridesOnlyMatchingGPSSamples(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	gps := insertMinimalActivity(t, h.DB, user)
	alt := insertMinimalActivity(t, h.DB, user)
	start := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, h.DB, gps, []model.StreamPoint{
		{Time: start, Lat: new(1.0), Lng: new(2.0), AltitudeM: new(100.0)},
		{Time: start.Add(time.Second), Lat: new(1.0), Lng: new(2.0), AltitudeM: new(101.0)},
	})
	insertStreams(t, h.DB, alt, []model.StreamPoint{
		{Time: start.Add(time.Second), AltitudeM: new(201.0)},
		{Time: start.Add(2 * time.Second), AltitudeM: new(202.0)},
	})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	input := &fusionMergeInput{
		userID: user,
		req: FusionMergeRequest{
			Sources:  []string{gps, alt},
			FieldMap: map[string]string{"altitude": alt, "gps": gps},
		},
		activities: map[string]*model.Activity{gps: {ID: gps}, alt: {ID: alt}},
	}
	merged, err := createMergedActivity(ctx, tx, input.activities[gps])
	if err != nil {
		t.Fatal(err)
	}
	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		t.Fatal(err)
	}
	var heights []float64
	var positions int
	if err := tx.QueryRow(ctx, `
		SELECT array_agg(altitude_m::float8 ORDER BY time), count(lat)
		FROM activity_streams WHERE activity_id = $1`, merged.ID).Scan(&heights, &positions); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(heights, []float64{100, 201, 202}) || positions != 2 {
		t.Fatalf("got elevations %v and %d GPS samples", heights, positions)
	}
}
