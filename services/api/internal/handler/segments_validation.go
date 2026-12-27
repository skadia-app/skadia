package handler

import "github.com/skadia-app/skadia/services/api/internal/model"

var enrichableSegmentTypes = map[string]struct{}{
	"standard":    {},
	"trail":       {},
	"lap":         {},
	"wintersport": {},
	"wassersport": {},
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
