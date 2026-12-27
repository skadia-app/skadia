package database

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var (
	sacScaleRe = regexp.MustCompile(`^T[1-6]$`)
	mtbScaleRe = regexp.MustCompile(`^S[0-5]$`)
)

// validSurfaces spiegelt frontend/src/components/segment-editor/constants.ts
// SURFACE_DROPDOWN_OPTIONS — minus "Wechselnd" (editor-only, nicht filterbar)
var validSurfaces = map[string]bool{
	"Asphalt":         true,
	"Pflaster":        true,
	"Schotter (fein)": true,
	"Schotter (grob)": true,
	"Naturweg":        true,
	"Sand":            true,
	"Gras":            true,
	"Fels":            true,
	"Schnee":          true,
	"Sportbelag":      true,
}

func IsValidSacList(s string) bool {
	if s == "" {
		return true
	}
	for v := range strings.SplitSeq(s, ",") {
		if !sacScaleRe.MatchString(v) {
			return false
		}
	}
	return true
}

func IsValidMtbList(s string) bool {
	if s == "" {
		return true
	}
	for v := range strings.SplitSeq(s, ",") {
		if !mtbScaleRe.MatchString(v) {
			return false
		}
	}
	return true
}

func IsValidSurfaceList(s string) bool {
	if s == "" {
		return true
	}
	for v := range strings.SplitSeq(s, ",") {
		if !validSurfaces[v] {
			return false
		}
	}
	return true
}

var validSegmentTypes = map[string]struct{}{
	"standard":    {},
	"trail":       {},
	"lap":         {},
	"wintersport": {},
	"wassersport": {},
	"lift":        {},
}

// stripIncompatibleMeta removes segment_type_meta keys that don't apply to the
// given segType. Wassersport/Wintersport/Lift have implicit surface
// (water/snow/infrastructure) and no ground-based difficulty scales — frontend
// already hides these fields, this is backend defense-in-depth so hand-crafted
// API payloads (or legacy data still in the map) don't persist orphaned values
// that the filter queries would still match.
func stripIncompatibleMeta(m map[string]any, segType string) {
	switch segType {
	case "wassersport", "wintersport", "lift":
		delete(m, "surface")
		delete(m, "sac_scale")
		delete(m, "mtb_scale")
	}
}

func IsValidSegmentType(segType string) bool {
	_, ok := validSegmentTypes[segType]
	return ok
}

func ValidateRequestedSegmentElevationKind(requested *string) error {
	if requested == nil {
		return nil
	}
	switch *requested {
	case "flat", "hilly", "uphill", "downhill":
		return nil
	default:
		return fmt.Errorf("invalid elevation_kind")
	}
}

func legacySegmentElevationKind(climbType string) string {
	switch climbType {
	case "bergauf", "bergfahrt":
		return "uphill"
	case "bergab", "talfahrt":
		return "downhill"
	default:
		return "flat"
	}
}

func SegmentElevationKind(segmentType, climbType string, requested *string) (string, error) {
	if err := ValidateRequestedSegmentElevationKind(requested); err != nil {
		return "", err
	}
	if segmentType == SegmentTypeLap {
		return "flat", nil
	}
	if requested != nil {
		return *requested, nil
	}
	return legacySegmentElevationKind(climbType), nil
}

// SegmentTypeMetaForType prepares segment_type_meta of a request for storing:
// current labels, and nothing that does not apply to the segment type.
func SegmentTypeMetaForType(raw json.RawMessage, segType string) (json.RawMessage, error) {
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	NormalizeSegmentTypeMeta(meta)
	stripIncompatibleMeta(meta, segType)
	return json.Marshal(meta)
}
