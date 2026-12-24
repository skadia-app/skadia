package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// The collection, the list of a summit, the summit tiles and the food stops
// must show the same visits: those of every recording that is not left out of the places. The
// secondary of a group contributes, as its device may be the only one that
// recorded the summit.
func TestSummitsFollowCounting(t *testing.T) {
	const osmID = int64(990000000401)
	f := newVisibilityFixture(t)
	f.exec(t, `INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom)
		VALUES ($1, 'N', 'Synthetic Counting Peak', 'summit', 'natural', 'peak', 2100, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326))`, osmID)
	t.Cleanup(func() {
		if _, err := f.db.Pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, osmID); err != nil {
			t.Error(err)
		}
	})
	exclude := `UPDATE activities SET exclude_from_stats = true WHERE id = $1`

	for _, tc := range []struct {
		name   string
		visits int
		// change gets an activity with the summit and another one without it.
		change func(f visibilityFixture, visited, other string)
	}{
		{"unchanged", 1, func(visibilityFixture, string, string) {}},
		{"excluded", 0, func(f visibilityFixture, visited, _ string) { f.exec(t, exclude, visited) }},
		{"other activity excluded", 1, func(f visibilityFixture, _, other string) { f.exec(t, exclude, other) }},
		{"part of a multisport activity", 1, func(f visibilityFixture, visited, other string) {
			f.exec(t, `UPDATE activities SET parent_id = $2 WHERE id = $1`, visited, other)
		}},
		{"part of an excluded multisport activity", 0, func(f visibilityFixture, visited, other string) {
			f.exec(t, `UPDATE activities SET parent_id = $2 WHERE id = $1`, visited, other)
			f.exec(t, exclude, other)
		}},
		{"secondary of a group", 1, func(f visibilityFixture, visited, other string) { f.group(t, other, visited) }},
		{"secondary of an excluded primary", 0, func(f visibilityFixture, visited, other string) {
			f.group(t, other, visited)
			f.exec(t, exclude, other)
		}},
		{"primary with an excluded secondary", 1, func(f visibilityFixture, visited, other string) {
			f.group(t, visited, other)
			f.exec(t, exclude, other)
		}},
		{"source of a fused activity", 0, func(f visibilityFixture, visited, other string) { f.membership(t, other, visited) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVisibilityFixture(t)
			visited, other := f.activity(t, 10000), f.activity(t, 9000)
			f.exec(t, `INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m)
				VALUES ($1, 'summit', 'Synthetic Counting Peak', 'N', $2, 2100)`, visited, osmID)
			f.exec(t, `INSERT INTO activity_stops (activity_id, poi_name, poi_category, poi_type, duration_s, location, started_at, ended_at)
				VALUES ($1, 'Synthetic Counting Hut', 'accommodation', 'alpine_hut', 1800, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326), now(), now()),
				       ($1, 'Synthetic Counting Hotel', 'accommodation', 'hotel', 1800, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326), now(), now()),
				       ($1, 'Synthetic Counting Cafe', 'gastronomy', 'cafe', 600, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326), now(), now())`, visited)
			tc.change(f, visited, other)

			collection, err := f.db.GetSummitCollection(t.Context(), f.userID, SummitCollectionFilter{})
			if err != nil {
				t.Fatal(err)
			}
			visits := 0
			for _, summit := range collection {
				visits += summit.VisitCount
			}
			byID, err := f.db.GetSummitActivities(t.Context(), f.userID, "N", new(osmID), "")
			if err != nil {
				t.Fatal(err)
			}
			byName, err := f.db.GetSummitActivities(t.Context(), f.userID, "", nil, "Synthetic Counting Peak")
			if err != nil {
				t.Fatal(err)
			}
			if visits != tc.visits || len(byID) != tc.visits || len(byName) != tc.visits {
				t.Errorf("collection %d, list %d, list by name %d; want %d", visits, len(byID), len(byName), tc.visits)
			}
			stops, err := f.db.GetVisitedPOIs(t.Context(), f.userID)
			if err != nil {
				t.Fatal(err)
			}
			if len(stops) != tc.visits {
				t.Errorf("food stops %+v, want %d: only the hut, as a hotel serves no food and the stop at the cafe was short", stops, tc.visits)
			}
			// Below zoom 10 a tile holds only visited summits.
			var tile []byte
			if err := f.db.Pool.QueryRow(t.Context(), `SELECT summits_mvt(8, p.x, p.y, json_build_object('user_id', $1::text))
				FROM (SELECT floor((-140.5 + 180) / 360 * 256)::int AS x,
				             floor((1 - ln(tan(radians(-45.5)) + 1 / cos(radians(-45.5))) / pi()) / 2 * 256)::int AS y) p`, f.userID).Scan(&tile); err != nil {
				t.Fatal(err)
			}
			if (len(tile) > 0) != (tc.visits > 0) {
				t.Errorf("tile of %d bytes, want visits %d", len(tile), tc.visits)
			}
		})
	}
	if _, err := f.db.GetSummitCollection(t.Context(), uuid.NewString(), SummitCollectionFilter{}); err != nil {
		t.Errorf("collection of an account without activities: %v", err)
	}
}
