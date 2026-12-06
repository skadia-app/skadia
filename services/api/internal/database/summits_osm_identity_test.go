package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A summit node and an unrelated summit way share one OSM id number. They are
// different summits: the lookup along a route, the collection and the
// per-summit activity list must keep them apart.
func TestSummitsKeepNodeAndWayWithSameIDApart(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	const sharedID = int64(990000000301)
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		($1, 'N', 'Synthetic Node Peak', 'summit', 'natural', 'peak', 2100, ST_SetSRID(ST_MakePoint(11.0000, 47.0000), 4326)),
		($1, 'W', 'Synthetic Way Peak',  'summit', 'natural', 'peak', 1900, ST_SetSRID(ST_MakeEnvelope(11.0010, 47.0000, 11.0012, 47.0002), 4326))`,
		sharedID); err != nil {
		t.Fatalf("insert osm_pois: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, sharedID)
	})

	// Route passing both POIs.
	var wkb []byte
	if err := pool.QueryRow(ctx, `
		SELECT ST_AsBinary(ST_SetSRID(ST_MakeLine(ST_MakePoint(10.9995, 47.0001), ST_MakePoint(11.0015, 47.0001)), 4326))`,
	).Scan(&wkb); err != nil {
		t.Fatalf("build route: %v", err)
	}
	passed, err := FindSummitsAlongGeom(ctx, pool, wkb, 100)
	if err != nil {
		t.Fatalf("FindSummitsAlongGeom: %v", err)
	}
	got := map[string]string{}
	for _, s := range passed {
		if s.OsmID == sharedID {
			got[s.OsmType] = s.Name
		}
	}
	if got["N"] != "Synthetic Node Peak" || got["W"] != "Synthetic Way Peak" || len(got) != 2 {
		t.Fatalf("summits along route with id %d = %v, want node and way separately", sharedID, got)
	}

	suffix := uuid.NewString()
	var userID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`,
		"summit-identity-"+suffix, "summit-identity-"+suffix+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	now := time.Now().UTC()
	nodeActivity, wayActivity := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, title, started_at) VALUES
		($1, $3, 'hiking', 'Node hike', $4),
		($2, $3, 'hiking', 'Way hike',  $4 - interval '1 day')`,
		nodeActivity, wayActivity, userID, now); err != nil {
		t.Fatalf("insert activities: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES
		($1, 'summit', 'Synthetic Node Peak', 'N', $3, 2100),
		($2, 'summit', 'Synthetic Way Peak',  'W', $3, 1900)`,
		nodeActivity, wayActivity, sharedID); err != nil {
		t.Fatalf("insert geo tags: %v", err)
	}

	collection, err := db.GetSummitCollection(ctx, userID, SummitCollectionFilter{})
	if err != nil {
		t.Fatalf("GetSummitCollection: %v", err)
	}
	if len(collection) != 2 {
		t.Fatalf("collection has %d entries, want 2: %+v", len(collection), collection)
	}
	for _, s := range collection {
		if s.OsmType == nil || s.OsmID == nil || *s.OsmID != sharedID || s.VisitCount != 1 {
			t.Fatalf("unexpected collection entry %+v", s)
		}
		if s.Lat == nil || s.Lng == nil {
			t.Fatalf("collection entry %s has no position", s.Name)
		}
		wantLng := 11.0
		if *s.OsmType == "W" {
			wantLng = 11.0011 // point on the way polygon
		}
		if d := *s.Lng - wantLng; d > 0.0002 || d < -0.0002 {
			t.Errorf("%s position lng = %f, want about %f", s.Name, *s.Lng, wantLng)
		}
	}

	for osmType, wantTitle := range map[string]string{"N": "Node hike", "W": "Way hike"} {
		acts, err := db.GetSummitActivities(ctx, userID, osmType, new(sharedID), "")
		if err != nil {
			t.Fatalf("GetSummitActivities(%s): %v", osmType, err)
		}
		if len(acts) != 1 || acts[0].Title != wantTitle {
			t.Errorf("GetSummitActivities(%s) = %+v, want only %q", osmType, acts, wantTitle)
		}
	}
	// The unknown-type filter only matches tags without a type; without a
	// filter (clients that only send the id) every type matches.
	acts, err := db.GetSummitActivities(ctx, userID, SummitOSMTypeUnknown, new(sharedID), "")
	if err != nil {
		t.Fatalf("GetSummitActivities(unknown type): %v", err)
	}
	if len(acts) != 0 {
		t.Errorf("GetSummitActivities(unknown type) = %+v, want none", acts)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, title, started_at)
		VALUES ($1, $2, 'hiking', 'Untyped hike', $3::timestamptz - interval '2 days')`,
		uuid.NewString(), userID, now); err != nil {
		t.Fatalf("insert untyped activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_geo_tags (activity_id, category, name, osm_id)
		SELECT id, 'summit', 'Synthetic Node Peak', $2 FROM activities WHERE user_id = $1 AND title = 'Untyped hike'`,
		userID, sharedID); err != nil {
		t.Fatalf("insert untyped tag: %v", err)
	}
	acts, err = db.GetSummitActivities(ctx, userID, SummitOSMTypeUnknown, new(sharedID), "")
	if err != nil {
		t.Fatalf("GetSummitActivities(unknown type): %v", err)
	}
	if len(acts) != 1 || acts[0].Title != "Untyped hike" {
		t.Errorf("GetSummitActivities(unknown type) = %+v, want only the untyped hike", acts)
	}
	acts, err = db.GetSummitActivities(ctx, userID, SummitOSMTypeAny, new(sharedID), "")
	if err != nil {
		t.Fatalf("GetSummitActivities(any type): %v", err)
	}
	if len(acts) != 3 {
		t.Errorf("GetSummitActivities(any type) = %+v, want all 3 activities", acts)
	}
}
