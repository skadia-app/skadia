package importer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// An import analyses the track with the readers its service was given, asked
// at the time of the import. Without routing tiles it then measures the
// forest and the protected share in the coverage grids.
func TestImport_TrackAnalysisUsesTheReadersOfTheService(t *testing.T) {
	e := newIVEnv(t)
	const wayID = -8304001
	e.exec(`INSERT INTO osm_ways (osm_id, highway, surface, geom) VALUES ($1, 'path', 'gravel',
		ST_SetSRID(ST_MakeLine(ST_MakePoint($2::float8, $3::float8), ST_MakePoint($2::float8, $3::float8 + 0.04)), 4326))`,
		wayID, ivLng0, ivLat0)
	t.Cleanup(func() {
		_, _ = e.db.Pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = $1`, wayID)
	})

	// Forest everywhere in the tile of the hike, no protected area.
	dir := t.TempDir()
	header := coverage.FCOVHeader{Magic: [4]byte{'F', 'C', 'O', 'V'}, ResM: 100, Rows: 1, Cols: 1, MinLat: -52, MinLon: -142, MaxLat: -51, MaxLon: -141}
	for layer, value := range map[string]uint8{coverage.LayerForest: 1, coverage.LayerProtected: 0} {
		if err := coverage.WriteFCOV(filepath.Join(dir, layer, "-52_-142.bin"), header, []uint8{value}); err != nil {
			t.Fatalf("write coverage file: %v", err)
		}
	}
	landscape := coverage.NewReloadable(dir, 16)
	t.Cleanup(landscape.Close)
	asked := 0
	e.svc.TrackSources = func() enrichment.TrackSources {
		asked++
		return enrichment.TrackSources{Landscape: landscape}
	}

	ref := ivReference(t, ivStart)
	data := e.hikeData(ivStart, ref, ref.GPS, "its-a-"+uuid.NewString())
	for _, p := range data.Streams {
		data.TrackPoints = append(data.TrackPoints, model.TrackPoint{Lat: *p.Lat, Lng: *p.Lng})
	}
	id, _ := e.importNew(data, "")
	if asked == 0 {
		t.Fatal("the import did not ask the service for its readers")
	}
	var forest, protected *float64
	var path string
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT (SELECT percentage FROM activity_enrichments WHERE activity_id = $1 AND category = 'forest_pct'),
		       (SELECT percentage FROM activity_enrichments WHERE activity_id = $1 AND category = 'protected_pct'),
		       path
		FROM activity_enrichment_meta WHERE activity_id = $1`, id).Scan(&forest, &protected, &path); err != nil {
		t.Fatalf("read the track analysis of the import: %v", err)
	}
	if path != "sql" || forest == nil || *forest != 100 || protected == nil || *protected != 0 {
		t.Errorf("path %q, forest %v, protected %v; want the fallback with 100 and a measured 0", path, deref(forest), deref(protected))
	}
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
