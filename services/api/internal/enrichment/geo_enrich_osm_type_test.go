package enrichment

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The geo enrichment stores the OSM object type with every tag it takes from
// osm_pois, so a summit node and a summit way with the same id number become
// two tags of the same activity instead of colliding.
func TestGeoEnrichmentStoresOSMType(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}

	const (
		sharedID     = int64(990000000401)
		settlementID = int64(-990000000402)
	)
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		($1, 'N', 'Synthetic Node Peak', 'summit', 'natural', 'peak', 2100, ST_SetSRID(ST_MakePoint(31.0000, -31.0000), 4326)),
		($1, 'W', 'Synthetic Way Peak',  'summit', 'natural', 'peak', 1900, ST_GeomFromText('POLYGON((31 -31,31.004 -31,31.004 -30.999,31.001 -30.999,31.001 -30.996,31 -30.996,31 -31))',4326)),
		($2, 'R', 'Synthetic Village',   'settlement', 'place', 'village', NULL, ST_GeomFromText('MULTIPOLYGON(((31 -31,31.004 -31,31.004 -30.999,31.001 -30.999,31.001 -30.996,31 -30.996,31 -31)))',4326))`,
		sharedID, settlementID); err != nil {
		t.Fatalf("insert osm_pois: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id IN ($1, $2)`, sharedID, settlementID)
	})

	suffix := uuid.NewString()
	var userID, activityID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`,
		"geo-osm-type-"+suffix, "geo-osm-type-"+suffix+"@example.test").Scan(&userID); err != nil {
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
		INSERT INTO activity_tracks (activity_id, track_full, point_count)
		VALUES ($1, ST_GeomFromText('LINESTRING(30.9995 -31.0000, 31.0030 -31.0000)', 4326), 2)`,
		activityID); err != nil {
		t.Fatalf("insert track: %v", err)
	}

	if err := enrichGeoTagsSummits(ctx, db, activityID, 80); err != nil {
		t.Fatalf("enrichGeoTagsSummits: %v", err)
	}
	if err := enrichGeoTagsSettlements(ctx, db, activityID); err != nil {
		t.Fatalf("enrichGeoTagsSettlements: %v", err)
	}

	// Only the edge is near the track. The marker must still be inside
	// the concave area, even though its centroid is outside.
	candidates, err := fetchPOICandidates(ctx, db, activityID)
	if err != nil {
		t.Fatal(err)
	}
	foundWay := false
	for _, p := range candidates {
		if p.OsmType == "W" && p.OsmID == sharedID {
			foundWay = true
			if p.Lng >= 31.001 {
				t.Errorf("stop point outside area: %+v", p)
			}
		}
	}
	if !foundWay {
		t.Error("missing way stop candidate")
	}
	var inside int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_geo_tags g JOIN osm_pois p USING (osm_type, osm_id)
          WHERE g.activity_id=$1 AND ST_Intersects(p.geom, ST_Point(g.lng, g.lat, 4326))`, activityID).Scan(&inside); err != nil || inside != 3 {
		t.Errorf("tags on their POI: %d, want 3, err %v", inside, err)
	}

	rows, err := pool.Query(ctx, `
		SELECT category, name, osm_type, osm_id FROM activity_geo_tags
		WHERE activity_id = $1 ORDER BY category, name`, activityID)
	if err != nil {
		t.Fatalf("query tags: %v", err)
	}
	defer rows.Close()
	type tag struct {
		category, name, osmType string
		osmID                   int64
	}
	var got []tag
	for rows.Next() {
		var g tag
		if err := rows.Scan(&g.category, &g.name, &g.osmType, &g.osmID); err != nil {
			t.Fatalf("scan tag: %v", err)
		}
		got = append(got, g)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	want := []tag{
		{"settlement", "Synthetic Village", "R", settlementID},
		{"summit", "Synthetic Node Peak", "N", sharedID},
		{"summit", "Synthetic Way Peak", "W", sharedID},
	}
	if len(got) != len(want) {
		t.Fatalf("tags = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tag %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
