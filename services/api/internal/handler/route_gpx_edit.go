package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var (
	errGPXEditVersion = errors.New("gpx_edit_version 1 required")
	errGPXFields      = errors.New("invalid GPX route fields")
)

func editsGPXGeometry(fields map[string]json.RawMessage) bool {
	for key := range fields {
		switch key {
		case "geometry_geojson", "waypoints", "segments", "profile", "elevation_profile", "routing_engine", "enrichment", "total_distance_m", "total_elevation_gain", "total_elevation_loss":
			return true
		}
	}
	return false
}

func checkGPXEdit(fields map[string]json.RawMessage) (replace bool, err error) {
	var version int
	if json.Unmarshal(fields["gpx_edit_version"], &version) != nil || version != 1 {
		return false, errGPXEditVersion
	}
	if raw, ok := fields["replace_gpx_original"]; ok && json.Unmarshal(raw, &replace) != nil {
		return false, errGPXFields
	}
	return replace, validateGPXFields(fields)
}

func checkedGPXFields(current *model.PlannedRoute, fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	// Unmarshalling null into a string keeps its old value, and malformed
	// UTF-8 would silently be replaced before metadata validation.
	if name, ok := fields["name"]; ok && (!utf8.Valid(name) || bytes.Equal(name, []byte("null"))) {
		return nil, errGPXFields
	}
	// Echoing an unchanged, possibly newer enrichment is a metadata edit.
	if raw, ok := fields["enrichment"]; ok && sameRouteJSON(raw, current.Enrichment) {
		fields = maps.Clone(fields)
		delete(fields, "enrichment")
	}
	return fields, nil
}

func patchPlannedRoute(current *model.PlannedRoute, fields map[string]json.RawMessage) error {
	original := current.Segments
	protected := routing.HasGPXOriginal(original)
	if protected {
		var err error
		fields, err = checkedGPXFields(current, fields)
		if err != nil {
			return err
		}
	}
	edit := protected && editsGPXGeometry(fields)
	var replace bool
	if edit {
		var err error
		replace, err = checkGPXEdit(fields)
		if err != nil {
			return err
		}
	}
	previousEnrichment := current.Enrichment
	sportWasOpen := current.SportType == sport.UnknownSportType
	if err := applyRoutePatch(current, fields); err != nil {
		return err
	}
	if _, changed := fields["enrichment"]; changed {
		if err := validateRouteSettings(current, previousEnrichment); err != nil {
			return err
		}
	}
	if !sportWasOpen || sport.CanonicalSportTypeID(current.SportType) != sport.UnknownSportType {
		if err := database.NormalizeNewRouteSport(current); err != nil {
			return err
		}
	}
	if !protected {
		if routing.HasGPXOriginal(current.Segments) {
			return routing.ErrGPXOriginal
		}
		return nil
	}
	if !edit {
		return routing.NormalizeGPXMetadata(current)
	}
	if err := routing.CheckOriginals(original, current.Segments, replace); err != nil {
		return err
	}
	_, err := routing.NormalizeGPXRoute(current)
	return err
}

// JSON null otherwise decodes as zero for a number, and arrays of the wrong
// length are silently padded or truncated by the fixed-size waypoint type.
func validGPXCoordinates(points [][]*float64, latFirst bool) bool {
	for _, p := range points {
		if len(p) < 2 || len(p) > 3 || latFirst && len(p) != 2 {
			return false
		}
		for _, v := range p {
			if v == nil {
				return false
			}
		}
		if latFirst && (math.Abs(*p[0]) > 85.0511 || math.Abs(*p[1]) > 180) {
			return false
		}
	}
	return true
}

func validateGPXFields(fields map[string]json.RawMessage) error {
	if raw, ok := fields["enrichment"]; ok && !bytes.Equal(raw, []byte("null")) {
		var stats struct {
			RoutingProfile  json.RawMessage         `json:"routing_profile"`
			Version         int                     `json:"enrichment_version"`
			ForestPct       *float64                `json:"forest_pct"`
			ProtectedPct    *float64                `json:"protected_pct"`
			ForestRanges    []CoordRange            `json:"forest_ranges"`
			ProtectedRanges []CoordRange            `json:"protected_ranges"`
			SacRanges       map[string][]CoordRange `json:"sac_ranges"`
			MtbRanges       map[string][]CoordRange `json:"mtb_ranges"`
			VfRanges        map[string][]CoordRange `json:"vf_ranges"`
			VfUnknownRanges []CoordRange            `json:"vf_unknown_ranges"`
			Summits         []ResponsePassedSummit  `json:"summits_passed"`
		}
		if routing.DecodeRouteJSON(raw, &stats) != nil || stats.Version != 1 {
			return errGPXFields
		}
	}
	if raw, ok := fields["waypoints"]; ok {
		var points []struct {
			LatLng []*float64 `json:"latlng"`
		}
		if json.Unmarshal(raw, &points) != nil {
			return errGPXFields
		}
		for _, p := range points {
			if !validGPXCoordinates([][]*float64{p.LatLng}, true) {
				return errGPXFields
			}
		}
	}
	if raw, ok := fields["segments"]; ok {
		return validateGPXSegments(raw)
	}
	return nil
}

func validateGPXSegments(raw json.RawMessage) error {
	var legs []struct {
		Geometry struct {
			Coordinates [][]*float64 `json:"coordinates"`
		} `json:"geometry"`
		From     [][]*float64    `json:"approach_from"`
		To       [][]*float64    `json:"approach_to"`
		Control  [][]*float64    `json:"control_points"`
		Distance *float64        `json:"distance_m"`
		Up       *float64        `json:"elevation_gain"`
		Down     *float64        `json:"elevation_loss"`
		Sub      json.RawMessage `json:"sub_segments"`
	}
	if json.Unmarshal(raw, &legs) != nil {
		return errGPXFields
	}
	for _, leg := range legs {
		if leg.Distance == nil || leg.Up == nil || leg.Down == nil || !validGPXCoordinates(leg.Geometry.Coordinates, false) ||
			!validGPXCoordinates(leg.From, false) || !validGPXCoordinates(leg.To, false) || !validGPXCoordinates(leg.Control, true) {
			return errGPXFields
		}
		if len(leg.Sub) > 0 && routing.DecodeRouteJSON(leg.Sub, new([]routing.RouteSegment)) != nil {
			return errGPXFields
		}
	}
	return nil
}
