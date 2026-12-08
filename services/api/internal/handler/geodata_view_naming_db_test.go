package handler

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

const rectID = "area-0000abcd"

// insertRectangle stores a rectangle area with pending work, as adding one
// would.
func (e *geoTestEnv) insertRectangle(id string) {
	e.t.Helper()
	if err := geodata.InsertAreaRow(context.Background(), e.tx, geodata.Area{
		ID: id, Kind: geodata.AreaKindBBox, Label: "Mein Ausschnitt",
		BBox:     geodata.BBox{MinLon: 6.0, MinLat: 49.6, MaxLon: 6.2, MaxLat: 49.8},
		Features: []geodata.Feature{geodata.FeatureOSMData}, SourceIDs: []string{"luxembourg"}, DesiredRev: 1,
	}); err != nil {
		e.t.Fatalf("insert rectangle: %v", err)
	}
}

func TestGeodataAPI_AreaNaming(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	e.settle("liechtenstein")
	e.insertRectangle(rectID)
	e.exec(`UPDATE geo_areas SET applied_rev = desired_rev, osm_generation = 1, osm_source_timestamp = now()`)

	li := e.area("liechtenstein")
	if li.RegionID == nil || *li.RegionID != "liechtenstein" || !li.LabelDefault || !slices.Equal(li.ISO, []string{"LI"}) {
		t.Errorf("naming = %+v", li.GeodataAreaNaming)
	}
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"label":"Ländle"}`), http.StatusOK, "")
	if li = e.area("liechtenstein"); li.LabelDefault || li.RegionID == nil {
		t.Errorf("renamed naming = %+v", li.GeodataAreaNaming)
	}

	list := decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 2 {
		t.Fatalf("user list = %+v", list)
	}
	for _, a := range list {
		switch a.Kind {
		case geodata.AreaKindCatalog:
			if a.RegionID == nil || *a.RegionID != "liechtenstein" || a.LabelDefault || !slices.Equal(a.ISO, []string{"LI"}) {
				t.Errorf("user view of the catalogue area = %+v", a)
			}
		case geodata.AreaKindBBox:
			if a.RegionID != nil || a.LabelDefault || a.Label != "Mein Ausschnitt" {
				t.Errorf("user view of the rectangle = %+v", a)
			}
		}
	}

	// An area id the catalogue does not know (adopted from an old list)
	// has no region.
	if n := areaNaming(geodata.Area{ID: "atlantis", Kind: geodata.AreaKindCatalog, Label: "Atlantis"}); n.RegionID != nil || n.LabelDefault {
		t.Errorf("unknown region naming = %+v", n)
	}
}

// A failure of osm_extract is a failure of the map data, and its duration
// counts for the update.
func TestGeodataAPI_ExtractStepInViews(t *testing.T) {
	e := newGeoTestEnv(t)
	id := rectID
	e.insertRectangle(id)
	e.exec(`UPDATE geo_areas SET last_error = $2 WHERE id = $1`, id,
		fmt.Sprintf(`{"code":%q,"step":%q}`, geodata.CodeExtractFailed, geodata.StepOSMExtract))
	v := e.area(id)
	if v.State != areaStateFailed || v.FeaturesStatus["osm_data"].State != featureStateFailed {
		t.Errorf("state %q, osm_data %+v", v.State, v.FeaturesStatus["osm_data"])
	}
	if !slices.Contains(updateSteps, geodata.StepOSMExtract) ||
		slices.Index(updateSteps, geodata.StepOSMExtract) != slices.Index(updateSteps, geodata.StepSourceFetch)+1 {
		t.Errorf("update steps = %v", updateSteps)
	}
}
