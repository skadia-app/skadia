package database

import (
	"fmt"
	"strconv"
)

// segmentQueryArgs keeps positional placeholders aligned with optional filters.
type segmentQueryArgs []any

func (args *segmentQueryArgs) bind(value any) string {
	*args = append(*args, value)
	return "$" + strconv.Itoa(len(*args))
}

func activeCourseGPSV1VersionLateral(joinKind, segmentIDExpr, atExpr, selectList string) string {
	return activeSegmentVersionLateral(joinKind, segmentIDExpr, "'course_gps_v1'", atExpr, selectList)
}

func activeSegmentCourseVersionLateral(joinKind, segmentIDExpr, courseKindExpr, atExpr, selectList string) string {
	contract := fmt.Sprintf(`CASE
		WHEN %s = 'checkpoint_sequence' THEN 'checkpoint_sequence_v1'
		ELSE 'course_gps_v1'
	END`, courseKindExpr)
	return activeSegmentVersionLateral(joinKind, segmentIDExpr, contract, atExpr, selectList)
}

func activeSegmentVersionLateral(joinKind, segmentIDExpr, contractExpr, atExpr, selectList string) string {
	return fmt.Sprintf(`
		%s LATERAL (
			SELECT %s
			FROM segment_versions
			WHERE segment_id = %s
			  AND matching_contract_key = %s
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND (valid_from_at IS NULL OR valid_from_at <= %s)
			  AND (valid_until_at IS NULL OR %s < valid_until_at)
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		) sv ON true`, joinKind, selectList, segmentIDExpr, contractExpr, atExpr, atExpr)
}
