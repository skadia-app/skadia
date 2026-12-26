package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// The centroid of the L lies outside the building. A second building clips
// the edge of the hull but its representative point is outside.
func TestPOIAreasSearchAndHull(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	if _, err := pool.Exec(ctx, `
        INSERT INTO osm_pois (osm_id, osm_type, name, category, type, tags, geom) VALUES
        (9811001, 'W', 'Zzfork', 'gastronomy', 'amenity', '{"access":"private"}', ST_GeomFromText('POLYGON((20 20,24 20,24 21,21 21,21 24,20 24,20 20))',4326)),
        (9811002, 'W', 'Zzedge', 'gastronomy', 'amenity', NULL, ST_MakeEnvelope(20,23,21,26,4326)),
        (9811003, 'W', 'Zzlot', 'parking', 'amenity', '{"access":"private"}', ST_MakeEnvelope(21,21,22,22,4326)),
        (9811004, 'N', 'Zzclosed', 'parking', 'amenity', '{"access":"no"}', ST_Point(22,22,4326)),
        (9811005, 'N', 'Zzopen', 'parking', 'amenity', NULL, ST_Point(22,22,4326)),
        (9811006, 'N', 'Zzstore', 'parking', 'amenity', '{"access":"customers"}', ST_Point(22,22,4326))`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM osm_pois WHERE osm_id BETWEEN 9811001 AND 9811006")
	})
	for _, filter := range []string{"", "amenity"} {
		rows, err := h.DB.SearchAmenities(ctx, "Zzfork", filter, 5)
		if err != nil || len(rows) != 1 || rows[0].Lat != 22.5 || rows[0].Lng != 20.5 {
			t.Errorf("search %q: %+v, %v", filter, rows, err)
		}
	}
	if rows, err := h.DB.SearchAmenities(ctx, "Zzlot", "", 5); err != nil || len(rows) != 1 || rows[0].OsmID != 9811003 {
		t.Errorf("private parking search: %+v, %v", rows, err)
	}
	hull := orb.Ring{{19, 19}, {25, 19}, {25, 24}, {19, 24}, {19, 19}}
	r := httptest.NewRequest("POST", "/", nil)
	rows, err := h.queryPOIsInHull(r, hull, []string{"gastronomy"})
	if err != nil || len(rows) != 1 || rows[0].OsmID != 9811001 || rows[0].Lat != 22.5 || rows[0].Lng != 20.5 {
		t.Errorf("restaurant in hull: %+v, %v", rows, err)
	}
	rows, err = h.queryPOIsInHull(r, hull, []string{"parking"})
	if err != nil || len(rows) != 2 || rows[0].OsmID != 9811005 || rows[1].OsmID != 9811006 {
		t.Errorf("parking in hull: %+v, %v", rows, err)
	}
	// Unnamed lots must not crowd named places out of the first 200.
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, category, type, geom)
		SELECT i, 'W', 'parking', 'amenity', ST_MakeEnvelope(21,21,22,22,4326)
		FROM generate_series(9812001,9812200) i`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM osm_pois WHERE osm_id BETWEEN 9812001 AND 9812200")
	})
	rows, err = h.queryPOIsInHull(r, hull, []string{"parking", "gastronomy"})
	if err != nil || len(rows) != 200 || rows[0].OsmID != 9811001 {
		t.Errorf("limited hull: %d places, %v", len(rows), err)
	}
}

func TestPOIAreaPassLandmarks(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	if _, err := pool.Exec(ctx, `
        INSERT INTO osm_pois (osm_id,osm_type,name,category,type,ele,geom)
        VALUES (9811007, 'R', 'Zzpass', 'pass','natural', 1245,
          ST_GeomFromText('MULTIPOLYGON(((20 20,24 20,24 21,21 21,21 24,20 24,20 20)))',4326))`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM osm_pois WHERE osm_id = 9811007") })
	db := &database.DB{Pool: pool}
	if rows, err := db.SearchSummits(ctx, "Zzpass", 5); err != nil || len(rows) != 1 || rows[0].Lat != 22.5 || rows[0].Lng != 20.5 {
		t.Errorf("pass search: %+v, %v", rows, err)
	}
	check := func(rows []routing.OSMLandmark, err error) {
		t.Helper()
		if err != nil || len(rows) != 1 || rows[0].Lat != 22.5 || rows[0].Lon != 20.5 {
			t.Errorf("pass landmark: %+v, %v", rows, err)
		}
	}
	check(routing.QueryOSMPassLandmarks(ctx, pool, 19, 19, 25, 25, 10))
	check(routing.QueryOutdoorCrossings(ctx, pool, 19, 19, 25, 25))
	check(routing.SelectCrossingSeedsSQL(ctx, pool, 19, 19, 25, 25))
	check(routing.QueryOSMPassLandmarks(ctx, pool, 20, 22, 21, 23, 10))
	if rows, err := routing.QueryOutdoorCrossings(ctx, pool, 22, 20, 23, 21); err != nil || len(rows) != 0 {
		t.Errorf("pass point outside box: %+v, %v", rows, err)
	}
}

func TestPOIFilteredSearchIncludesOutlines(t *testing.T) {
	pool := testdb.Open(t)
	seedActivityStopsTestWay(t, pool)
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "full"}, DB: &database.DB{Pool: pool}}
	if _, err := pool.Exec(t.Context(), `INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,tags,geom)
		VALUES (9811010,'W','Zzfiltered','gastronomy','amenity','restaurant',NULL,ST_MakeEnvelope(20,20,21,21,4326)),
		       (9811011,'W','Zzfiltered','parking','amenity','surface','{"access":"private"}',ST_MakeEnvelope(21,21,22,22,4326))`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM osm_pois WHERE osm_id IN (9811010,9811011)")
	})
	for _, tc := range []struct {
		filter string
		count  int
		id     int64
	}{{"", 2, 0}, {"amenities", 2, 0}, {"restaurant", 1, 9811010}, {"parking", 1, 9811011}, {"cafe", 0, 0}} {
		req := httptest.NewRequest("GET", "/api/v1/search/pois?q=Zzfiltered&types="+tc.filter, nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), "00000000-0000-0000-0000-000000000022", false))
		rec := httptest.NewRecorder()
		h.SearchPOIs(rec, req)
		var rows []POIResult
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || rec.Code != 200 || len(rows) != tc.count || tc.id != 0 && rows[0].OsmID != tc.id {
			t.Errorf("filter %q: %d %s", tc.filter, rec.Code, rec.Body.String())
		}
	}
}
