package handler

import (
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var validSegmentTypes = map[string]struct{}{
	"standard":    {},
	"trail":       {},
	"lap":         {},
	"wintersport": {},
	"wassersport": {},
	"lift":        {},
}

var enrichableSegmentTypes = map[string]struct{}{
	"standard":    {},
	"trail":       {},
	"lap":         {},
	"wintersport": {},
	"wassersport": {},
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

func isValidSegmentType(segType string) bool {
	_, ok := validSegmentTypes[segType]
	return ok
}

func isValidCourseKind(kind string) bool {
	switch kind {
	case string(model.CourseKindLine), string(model.CourseKindCheckpointSequence):
		return true
	default:
		return false
	}
}

func isEnrichableSegmentType(segType string) bool {
	_, ok := enrichableSegmentTypes[segType]
	return ok
}

func validateRequestedSegmentElevationKind(requested *string) error {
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

func normalizeSegmentElevationKindForCreate(segmentType, climbType string, requested *string) (string, error) {
	if err := validateRequestedSegmentElevationKind(requested); err != nil {
		return "", err
	}
	if segmentType == database.SegmentTypeLap {
		return "flat", nil
	}
	if requested != nil {
		return *requested, nil
	}
	return legacySegmentElevationKind(climbType), nil
}

func normalizeSegmentElevationKindForUpdate(
	stored string,
	segmentType string,
	climbType string,
	requested *string,
	climbTypeChanged bool,
	segmentTypeChanged bool,
) (string, error) {
	if err := validateRequestedSegmentElevationKind(requested); err != nil {
		return "", err
	}
	if segmentType == database.SegmentTypeLap {
		return "flat", nil
	}
	if requested != nil {
		return *requested, nil
	}
	if climbTypeChanged || segmentTypeChanged {
		return legacySegmentElevationKind(climbType), nil
	}
	return stored, nil
}

// normalizeSegmentTypeMeta prepares segment_type_meta of a request for storing:
// current labels, and nothing that does not apply to the segment type.
func normalizeSegmentTypeMeta(raw json.RawMessage, segType string) (json.RawMessage, error) {
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	database.NormalizeSegmentTypeMeta(meta)
	stripIncompatibleMeta(meta, segType)
	return json.Marshal(meta)
}
