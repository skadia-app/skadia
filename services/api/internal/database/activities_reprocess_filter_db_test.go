package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestListActivityIDsFiltered_BBox(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	otherID := uuid.NewString()
	for _, id := range []string{userID, otherID} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			id, "bbox-"+id[:8], "bbox-"+id[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM activities WHERE user_id = ANY($1)`, []string{userID, otherID})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{userID, otherID})
	})

	now := time.Now().UTC().Truncate(time.Second)
	newActivity := func(owner string, offset time.Duration) string {
		t.Helper()
		a, err := db.InsertActivity(ctx, owner, &model.ActivityData{
			SportType: "cycling",
			StartedAt: now.Add(offset),
			EndedAt:   now.Add(offset + 10*time.Minute),
			FileHash:  uuid.NewString(),
		})
		if err != nil {
			t.Fatalf("InsertActivity: %v", err)
		}
		return a.ID
	}
	setStart := func(id string, lon, lat float64) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`UPDATE activities SET start_location = ST_SetSRID(ST_MakePoint($2, $3), 4326) WHERE id = $1`,
			id, lon, lat); err != nil {
			t.Fatalf("set start: %v", err)
		}
	}
	setTrack := func(id string, wkt string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_tracks (activity_id, track_full) VALUES ($1, ST_GeomFromText($2, 4326))`,
			id, wkt); err != nil {
			t.Fatalf("set track: %v", err)
		}
	}

	// Track inside box A; start point also inside A.
	inA := newActivity(userID, 0)
	setStart(inA, 10.5, 50.5)
	setTrack(inA, "LINESTRING(10.5 50.5, 10.6 50.6)")
	// Track inside box B only.
	inB := newActivity(userID, -time.Hour)
	setStart(inB, 20.5, 40.5)
	setTrack(inB, "LINESTRING(20.5 40.5, 20.6 40.6)")
	// Start point in A but track elsewhere: the track decides.
	trackElsewhere := newActivity(userID, -2*time.Hour)
	setStart(trackElsewhere, 10.5, 50.5)
	setTrack(trackElsewhere, "LINESTRING(30.5 10.5, 30.6 10.6)")
	// Track row with NULL track_full falls back to start_location.
	nullTrack := newActivity(userID, -3*time.Hour)
	setStart(nullTrack, 10.7, 50.7)
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tracks (activity_id) VALUES ($1)`, nullTrack); err != nil {
		t.Fatalf("insert empty track: %v", err)
	}
	// No track row, start point inside A.
	noTrack := newActivity(userID, -4*time.Hour)
	setStart(noTrack, 10.8, 50.8)
	// No location at all.
	noLoc := newActivity(userID, -5*time.Hour)
	// Another user's activity inside A must never match.
	foreign := newActivity(otherID, 0)
	setStart(foreign, 10.5, 50.5)
	setTrack(foreign, "LINESTRING(10.5 50.5, 10.6 50.6)")

	boxA := [4]float64{10, 50, 11, 51}
	boxB := [4]float64{20, 40, 21, 41}

	list := func(f *ReprocessFilter) []string {
		t.Helper()
		ids, err := db.ListActivityIDsFiltered(ctx, userID, f)
		if err != nil {
			t.Fatalf("ListActivityIDsFiltered: %v", err)
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids ...string) []string {
		slices.Sort(ids)
		return ids
	}

	if got, want := list(&ReprocessFilter{BBox: [][4]float64{boxA}}), sorted(inA, nullTrack, noTrack); !slices.Equal(got, want) {
		t.Fatalf("box A: got %v, want %v", got, want)
	}
	if got, want := list(&ReprocessFilter{BBox: [][4]float64{boxA, boxB}}), sorted(inA, inB, nullTrack, noTrack); !slices.Equal(got, want) {
		t.Fatalf("boxes A+B: got %v, want %v", got, want)
	}
	// More boxes than the filter tests one by one: the extra boxes merge
	// among themselves (far from A and B), and the match stays the same.
	many := [][4]float64{boxA, boxB}
	for i := range maxBBoxFilterBoxes + 20 {
		x := -60 + float64(i%10)*0.5
		y := -30 + float64(i/10)*0.5
		many = append(many, [4]float64{x, y, x + 0.25, y + 0.25})
	}
	if got, want := list(&ReprocessFilter{BBox: many}), sorted(inA, inB, nullTrack, noTrack); !slices.Equal(got, want) {
		t.Fatalf("many boxes: got %v, want %v", got, want)
	}
	// Combined with another filter in the non-ids branch.
	after := now.Add(-30 * time.Minute)
	if got, want := list(&ReprocessFilter{BBox: [][4]float64{boxA, boxB}, After: &after}), sorted(inA); !slices.Equal(got, want) {
		t.Fatalf("box + after: got %v, want %v", got, want)
	}
	// ids branch: the box still applies.
	if got, want := list(&ReprocessFilter{IDs: []string{inA, inB, noLoc}, BBox: [][4]float64{boxA}}), sorted(inA); !slices.Equal(got, want) {
		t.Fatalf("ids + box: got %v, want %v", got, want)
	}
	// ids branch without a box is unchanged.
	if got, want := list(&ReprocessFilter{IDs: []string{inA, noLoc}}), sorted(inA, noLoc); !slices.Equal(got, want) {
		t.Fatalf("ids only: got %v, want %v", got, want)
	}
	// Empty box list does not filter.
	if got := list(&ReprocessFilter{}); len(got) != 6 {
		t.Fatalf("no filter: got %d ids, want 6", len(got))
	}
	// Explicit IDs bypass sport, format and time restrictions, but never
	// ownership or the bounding box.
	if got := list(&ReprocessFilter{
		IDs: []string{inA, inB, foreign}, BBox: [][4]float64{boxA},
		SportTypes: []string{"running"}, Format: "fit", Before: &after,
	}); !slices.Equal(got, []string{inA}) {
		t.Fatalf("explicit ids with conflicting filters: got %v, want %s", got, inA)
	}
}
