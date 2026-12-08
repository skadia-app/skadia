package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// machineError is the body of a machine error.
type machineError struct {
	Error   string         `json:"error"`
	Details map[string]any `json:"details"`
}

const luxembourgRect = `{"min_lon":6.0,"min_lat":49.6,"max_lon":6.2,"max_lat":49.8}`

func TestGeodataAPI_CreateRectangle(t *testing.T) {
	e := newGeoTestEnv(t)
	e.settings.values[geodata.DefaultsKey] = `{"features":["osm_data"],"auto_update":false}`

	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"bbox","label":"Mein Ausschnitt","bbox":`+luxembourgRect+`,"features":["osm_data"],"auto_update":true}`)
	e.expect(rr, http.StatusCreated, "")
	a := decodeAs[GeodataAreaView](t, rr)
	if !strings.HasPrefix(a.ID, geodata.RectangleIDPrefix) || a.Kind != geodata.AreaKindBBox || a.Label != "Mein Ausschnitt" {
		t.Fatalf("area = %+v", a)
	}
	if a.BBox != (geodata.BBox{MinLon: 6.0, MinLat: 49.6, MaxLon: 6.2, MaxLat: 49.8}) || !a.AutoUpdate || a.State != areaStatePending {
		t.Errorf("bbox %+v, auto_update %v, state %q", a.BBox, a.AutoUpdate, a.State)
	}
	if len(a.Sources) != 1 || a.Sources[0].ID != "luxembourg" {
		t.Errorf("sources = %+v", a.Sources)
	}
	if a.RegionID != nil || a.LabelDefault || len(a.ISO) != 0 {
		t.Errorf("naming of a rectangle = %+v", a.GeodataAreaNaming)
	}
	var raw map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &raw)
	if v, ok := raw["region_id"]; !ok || v != nil {
		t.Errorf("region_id of a rectangle = %v (present %v)", v, ok)
	}
	if w, ok := raw["warnings"].([]any); !ok || len(w) != 0 {
		t.Errorf("warnings of a covered rectangle = %v", raw["warnings"])
	}
	if e.runs != 1 {
		t.Errorf("runs requested = %d", e.runs)
	}

	// The source choice's warnings come with the new area, as in the plan.
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"bbox","label":"Küste","bbox":{"min_lon":4.0,"min_lat":52.9,"max_lon":5.0,"max_lat":53.5},"features":["osm_data"]}`)
	e.expect(rr, http.StatusCreated, "")
	coast := decodeAs[createdRectangleView](t, rr)
	if len(coast.Sources) != 1 || coast.Sources[0].ID != "netherlands" || len(coast.Warnings) != 1 ||
		coast.Warnings[0].Code != geodata.WarnOutsideCoverage || coast.Warnings[0].Params["area"] != coast.ID {
		t.Errorf("coast = sources %+v warnings %+v", coast.Sources, coast.Warnings)
	}

	// A rectangle inside a stored area gets inside_area like the plan, with
	// the new id as area.
	inner := `{"kind":"bbox","label":"Innen","bbox":{"min_lon":6.05,"min_lat":49.65,"max_lon":6.1,"max_lat":49.7},"features":["osm_data"]}`
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"add","area":`+inner+`}]}`)
	e.expect(rr, http.StatusOK, "")
	planned := decodeAs[geodata.Plan](t, rr)
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/areas", inner)
	e.expect(rr, http.StatusCreated, "")
	in := decodeAs[createdRectangleView](t, rr)
	insideOf := func(ws []geodata.PlanWarning) []string {
		var out []string
		for _, w := range ws {
			if w.Code == geodata.WarnInsideArea {
				out = append(out, fmt.Sprint(w.Params["area"], " ", w.Params["inside"]))
			}
		}
		return out
	}
	if got, want := insideOf(in.Warnings), []string{in.ID + " " + a.ID}; !slices.Equal(got, want) {
		t.Errorf("inside_area of the created rectangle = %v (warnings %+v), want %v", got, in.Warnings, want)
	}
	if got, want := insideOf(planned.Warnings), []string{"new-1 " + a.ID}; !slices.Equal(got, want) {
		t.Errorf("inside_area of the plan = %v, want %v", got, want)
	}
	if len(in.Warnings) != 1 {
		t.Errorf("warnings of the inner rectangle = %+v", in.Warnings)
	}

	// Errors: the rectangle rules with the setting's limit, no source, a
	// missing rectangle or name.
	e.settings.values[settings.GeodataMaxBBoxSqDegKey] = "1.5"
	for _, tc := range []struct {
		name, body, code string
		rule             string
	}{
		{"too large", `{"kind":"bbox","label":"x","bbox":{"min_lon":6,"min_lat":49,"max_lon":8,"max_lat":50},"features":["osm_data"]}`,
			geodata.CodeBBoxInvalid, geodata.RectangleRuleArea},
		{"too narrow", `{"kind":"bbox","label":"x","bbox":{"min_lon":6,"min_lat":49,"max_lon":6.01,"max_lat":50},"features":["osm_data"]}`,
			geodata.CodeBBoxInvalid, geodata.RectangleRuleSide},
		{"beyond 85°", `{"kind":"bbox","label":"x","bbox":{"min_lon":6,"min_lat":85,"max_lon":7,"max_lat":86},"features":["osm_data"]}`,
			geodata.CodeBBoxInvalid, geodata.RectangleRuleRange},
		{"no bbox", `{"kind":"bbox","label":"x","features":["osm_data"]}`, geodata.CodeBBoxInvalid, geodata.RectangleRuleRange},
		{"open sea", `{"kind":"bbox","label":"x","bbox":{"min_lon":-30,"min_lat":30,"max_lon":-29,"max_lat":31},"features":["osm_data"]}`,
			geodata.CodeNoSource, ""},
		{"no name", `{"kind":"bbox","label":"  ","bbox":` + luxembourgRect + `,"features":["osm_data"]}`, geodataErrInvalidArea, ""},
		{"bad feature", `{"kind":"bbox","label":"x","bbox":` + luxembourgRect + `,"features":["coverage"]}`,
			geodata.CodeRequirementMissing, ""},
	} {
		rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas", tc.body)
		e.expect(rr, http.StatusUnprocessableEntity, tc.code)
		if tc.code != geodata.CodeBBoxInvalid {
			continue
		}
		body := decodeAs[machineError](t, rr)
		if body.Details["rule"] != tc.rule || body.Details["max_sq_deg"] != 1.5 {
			t.Errorf("%s: details = %v", tc.name, body.Details)
		}
	}
	if e.runs != 3 {
		t.Errorf("rejected requests requested runs: %d", e.runs)
	}
}

func TestGeodataAPI_PlanRectangle(t *testing.T) {
	e := newGeoTestEnv(t)
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","label":"Mein Ausschnitt","bbox":`+luxembourgRect+`,"features":["osm_data"],
		 "auto_update":true}}]}`)
	e.expect(rr, http.StatusOK, "")
	plan := decodeAs[geodata.Plan](t, rr)
	if len(plan.Areas) != 1 || plan.Areas[0].ID != "new-1" {
		t.Fatalf("plan = %+v", plan)
	}
	p := plan.Areas[0]
	if !p.HasStep(geodata.StepSourceFetch) || !p.HasStep(geodata.StepOSMExtract) || !p.HasStep(geodata.StepOSMImport) {
		t.Errorf("steps = %+v", p.Steps)
	}
	if len(p.Sources) != 1 || p.Sources[0].ID != "luxembourg" {
		t.Errorf("sources = %+v", p.Sources)
	}
	areas, err := geodata.ListAreas(context.Background(), e.tx)
	if err != nil || len(areas) != 0 {
		t.Errorf("the plan wrote areas: %v, %v", areas, err)
	}

	// The setting bounds the rectangle of a plan, too.
	e.settings.values[settings.GeodataMaxBBoxSqDegKey] = "0.01"
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","label":"x","bbox":`+luxembourgRect+`,"features":["osm_data"]}}]}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeBBoxInvalid)
	if d := decodeAs[machineError](t, rr).Details; d["rule"] != geodata.RectangleRuleArea || d["max_sq_deg"] != 0.01 {
		t.Errorf("details = %v", d)
	}
	// An invalid setting falls back to the default (25 square degrees).
	e.settings.values[settings.GeodataMaxBBoxSqDegKey] = "lots"
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","label":"x","bbox":`+luxembourgRect+`,"features":["osm_data"]}}]}`),
		http.StatusOK, "")
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","label":"x","bbox":{"min_lon":0,"min_lat":40,"max_lon":6,"max_lat":45},"features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeBBoxInvalid)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","label":"x","bbox":{"min_lon":-30,"min_lat":30,"max_lon":-29,"max_lat":31},"features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeNoSource)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"bbox","bbox":`+luxembourgRect+`,"features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodataErrInvalidArea)
	// An unknown kind is refused as on POST /areas.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","area":{"kind":"foo","region_id":"luxembourg","features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodataErrInvalidArea)
	// A region that no longer exists upstream cannot be planned either.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","id":"san-marino","area":{"kind":"catalog","region_id":"san-marino","features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodataErrUnknownRegion)
}

func TestGeodataAPI_CatalogFields(t *testing.T) {
	e := newGeoTestEnv(t)
	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/catalog", "")
	e.expect(rr, http.StatusOK, "")
	if strings.Contains(rr.Body.String(), `"iso":null`) || strings.Contains(rr.Body.String(), `"url"`) {
		t.Errorf("catalogue JSON has a null iso or a URL")
	}
	entries := decodeAs[[]GeodataCatalogEntry](t, rr)
	by := map[string]GeodataCatalogEntry{}
	for _, c := range entries {
		by[c.ID] = c
	}
	de, by1, sm, eu := by["germany"], by["bayern"], by["san-marino"], by["europe"]
	if de.Class != osm.ClassCountry || !slices.Equal(de.ISO, []string{"DE"}) || de.Parent != "europe" || de.Continent != "europe" ||
		de.Name == "" || de.SourceMissing {
		t.Errorf("germany = %+v", de)
	}
	if by1.Class != osm.ClassSubdivision || by1.Parent != "germany" || by1.Continent != "europe" || len(by1.ISO) != 0 {
		t.Errorf("bayern = %+v", by1)
	}
	if !sm.SourceMissing {
		t.Errorf("san-marino = %+v", sm)
	}
	if eu.Class != osm.ClassContinent || eu.Parent != "" || eu.Continent != "europe" {
		t.Errorf("europe = %+v", eu)
	}
}

func TestWriteGeodataError_AreaError(t *testing.T) {
	for _, tc := range []struct {
		err     error
		code    string
		details map[string]any
	}{
		{&geodata.AreaError{Code: geodata.CodeBBoxInvalid, Params: map[string]any{"rule": "side", "max_sq_deg": 25.0}, Message: "m"},
			geodata.CodeBBoxInvalid, map[string]any{"rule": "side", "max_sq_deg": 25.0}},
		{fmt.Errorf("wrapped: %w", &geodata.AreaError{Code: geodata.CodeNoSource, Message: "m"}), geodata.CodeNoSource, nil},
		{&geodata.AreaError{Code: geodata.CodeSourcesInvalid, Params: map[string]any{"area": "a", "reason": "r"}, Message: "m"},
			geodata.CodeSourcesInvalid, map[string]any{"area": "a", "reason": "r"}},
		{fmt.Errorf("%w: label", geodata.ErrInvalidArea), geodataErrInvalidArea, nil},
	} {
		rr := httptest.NewRecorder()
		writeGeodataError(rr, httptest.NewRequest(http.MethodPost, "/x", nil), tc.err)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%v: status %d", tc.err, rr.Code)
			continue
		}
		var body machineError
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error != tc.code || fmt.Sprint(body.Details) != fmt.Sprint(tc.details) {
			t.Errorf("%v: body = %+v", tc.err, body)
		}
	}
	if !errors.Is(&geodata.AreaError{}, geodata.ErrInvalidArea) {
		t.Fatal("AreaError no longer wraps ErrInvalidArea: the mapping order no longer matters")
	}
}

// TestGeodataMaxBBoxSettingAgrees pins the setting's copy of the rectangle
// limits to the geodata package's constants.
func TestGeodataMaxBBoxSettingAgrees(t *testing.T) {
	def, err := strconv.ParseFloat(settings.DefaultGeodataMaxBBoxSqDeg, 64)
	if err != nil || def != geodata.DefaultMaxBBoxSqDeg {
		t.Errorf("settings default %q, geodata default %v", settings.DefaultGeodataMaxBBoxSqDeg, geodata.DefaultMaxBBoxSqDeg)
	}
	if minArea := geodata.MinRectangleSide * geodata.MinRectangleSide; settings.MinGeodataMaxBBoxSqDeg < minArea-1e-12 ||
		settings.MinGeodataMaxBBoxSqDeg > minArea+1e-12 {
		t.Errorf("settings minimum %v, smallest rectangle %v", settings.MinGeodataMaxBBoxSqDeg, minArea)
	}
	if settings.MaxGeodataMaxBBoxSqDeg != geodata.MaxBBoxSqDegLimit {
		t.Errorf("settings maximum %v, geodata limit %v", settings.MaxGeodataMaxBBoxSqDeg, geodata.MaxBBoxSqDegLimit)
	}
	if maxArea := 360 * 2 * geodata.MaxRectangleLat; geodata.MaxBBoxSqDegLimit > maxArea {
		t.Errorf("limit %v above the largest rectangle %v", geodata.MaxBBoxSqDegLimit, maxArea)
	}
}
