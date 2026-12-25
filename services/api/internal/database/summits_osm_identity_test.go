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
		acts, err := db.GetSummitActivities(ctx, userID, SummitActivitiesFilter{OSMType: osmType, OSMID: new(sharedID)})
		if err != nil {
			t.Fatalf("GetSummitActivities(%s): %v", osmType, err)
		}
		if len(acts) != 1 || acts[0].Title != wantTitle {
			t.Errorf("GetSummitActivities(%s) = %+v, want only %q", osmType, acts, wantTitle)
		}
	}
	// The unknown-type filter only matches tags without a type; without a
	// filter (clients that only send the id) every type matches.
	acts, err := db.GetSummitActivities(ctx, userID, SummitActivitiesFilter{OSMType: SummitOSMTypeUnknown, OSMID: new(sharedID)})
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
	acts, err = db.GetSummitActivities(ctx, userID, SummitActivitiesFilter{OSMType: SummitOSMTypeUnknown, OSMID: new(sharedID)})
	if err != nil {
		t.Fatalf("GetSummitActivities(unknown type): %v", err)
	}
	if len(acts) != 1 || acts[0].Title != "Untyped hike" {
		t.Errorf("GetSummitActivities(unknown type) = %+v, want only the untyped hike", acts)
	}
	acts, err = db.GetSummitActivities(ctx, userID, SummitActivitiesFilter{OSMType: SummitOSMTypeAny, OSMID: new(sharedID)})
	if err != nil {
		t.Fatalf("GetSummitActivities(any type): %v", err)
	}
	if len(acts) != 3 {
		t.Errorf("GetSummitActivities(any type) = %+v, want all 3 activities", acts)
	}
}

// The collection returns summits and passes together and tells them apart by
// category and subtype; saddles are passes with subtype "saddle".
func TestSummitCollectionReturnsCategoryAndSubtype(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	const (
		peakID   = int64(990000000311)
		saddleID = int64(990000000312)
		roadID   = int64(990000000313)
	)
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		($1, 'N', 'Synthetic Peak',   'summit', 'natural', 'peak',   2100, ST_SetSRID(ST_MakePoint(11.1000, 47.1000), 4326)),
		($2, 'N', 'Synthetic Saddle', 'pass',   'natural', 'saddle', 1900, ST_SetSRID(ST_MakePoint(11.1010, 47.1000), 4326)),
		($3, 'N', 'Synthetic Road Pass', 'pass', 'highway', 'road',  1800, ST_SetSRID(ST_MakePoint(11.1020, 47.1000), 4326))`,
		peakID, saddleID, roadID); err != nil {
		t.Fatalf("insert osm_pois: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id IN ($1, $2, $3)`, peakID, saddleID, roadID)
	})

	suffix := uuid.NewString()
	var userID, activityID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`,
		"summit-category-"+suffix, "summit-category-"+suffix+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'hiking', now()) RETURNING id`,
		userID).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES
		($1, 'summit', 'Synthetic Peak',      'N', $2, 2100),
		($1, 'pass',   'Synthetic Saddle',    'N', $3, 1900),
		($1, 'pass',   'Synthetic Road Pass', 'N', $4, 1800)`,
		activityID, peakID, saddleID, roadID); err != nil {
		t.Fatalf("insert geo tags: %v", err)
	}

	collection, err := db.GetSummitCollection(ctx, userID, SummitCollectionFilter{})
	if err != nil {
		t.Fatalf("GetSummitCollection: %v", err)
	}
	type entry struct{ category, subtype string }
	got := map[string]entry{}
	for _, s := range collection {
		sub := ""
		if s.Subtype != nil {
			sub = *s.Subtype
		}
		got[s.Name] = entry{s.Category, sub}
	}
	want := map[string]entry{
		"Synthetic Peak":      {"summit", "peak"},
		"Synthetic Saddle":    {"pass", "saddle"},
		"Synthetic Road Pass": {"pass", "road"},
	}
	if len(got) != len(want) {
		t.Fatalf("collection = %v, want %v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
		}
	}
}
