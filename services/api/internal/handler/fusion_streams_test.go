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

func TestFusionStitchHonorsEachWindow(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	a := insertMinimalActivity(t, h.DB, user)
	b := insertMinimalActivity(t, h.DB, user)
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `UPDATE activities SET started_at=CASE WHEN id=$1 THEN $3::timestamptz ELSE $4::timestamptz END,
    ended_at=$5,has_edits=true WHERE id IN ($1,$2)`, a, b, start.Add(time.Minute), start, start.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_edits(activity_id,user_id,edit_type,edit_data) VALUES ($1,$2,'trim','{}')`, a, user); err != nil {
		t.Fatal(err)
	}
	point := func(at time.Time, lat float64) model.StreamPoint {
		return model.StreamPoint{Time: at, Lat: new(lat), Lng: new(3.0), PowerW: new(int16(190))}
	}
	insertStreams(t, h.DB, a, []model.StreamPoint{point(start.Add(-time.Minute), 20), point(start, 21), point(start.Add(time.Minute), 22)})
	insertStreams(t, h.DB, b, []model.StreamPoint{point(start, 30)})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	input := &fusionMergeInput{userID: user, req: FusionMergeRequest{Sources: []string{a, b}, FieldMap: map[string]string{"gps": "fuse", "power": a}}, activities: map[string]*model.Activity{a: {ID: a}, b: {ID: b}}}
	merged, err := createMergedActivity(ctx, tx, input.activities[a])
	if err != nil {
		t.Fatal(err)
	}
	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		t.Fatal(err)
	}
	var lat []float64
	var powers int
	if err := tx.QueryRow(ctx, `SELECT array_agg(lat::float8 ORDER BY time),count(power_w) FROM activity_streams WHERE activity_id=$1`, merged.ID).Scan(&lat, &powers); err != nil || !slices.Equal(lat, []float64{30, 22}) || powers != 1 {
		t.Fatalf("coordinates %v, powers %d, err=%v", lat, powers, err)
	}
}
