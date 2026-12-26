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

// segmentCourseContractSQL is the matching contract of the versions of a course.
func segmentCourseContractSQL(courseKindExpr string) string {
	return fmt.Sprintf(`CASE
		WHEN %s = 'checkpoint_sequence' THEN 'checkpoint_sequence_v1'
		ELSE 'course_gps_v1'
	END`, courseKindExpr)
}

// segmentVersionValidAtSQL holds for the segment_versions valid at atExpr.
func segmentVersionValidAtSQL(atExpr string) string {
	return fmt.Sprintf(`(valid_from_at IS NULL OR valid_from_at <= %s)
			  AND (valid_until_at IS NULL OR %s < valid_until_at)`, atExpr, atExpr)
}

// Only the live membership counts for comparisons, even for an older effort.
func currentLeaderboardGroupJoin(versionIDExpr, alias string) string {
	return fmt.Sprintf(`
		LEFT JOIN segment_leaderboard_equivalence_group_versions %[2]s
		       ON %[2]s.segment_version_id = %[1]s
		      AND %[2]s.leaderboard_surface = 'default'
		      AND %[2]s.retired_at IS NULL`, versionIDExpr, alias)
}

func activeCourseGPSV1VersionLateral(joinKind, segmentIDExpr, atExpr, selectList string) string {
	return activeSegmentVersionLateral(joinKind, segmentIDExpr, "'course_gps_v1'", atExpr, selectList)
}

func activeSegmentCourseVersionLateral(joinKind, segmentIDExpr, courseKindExpr, atExpr, selectList string) string {
	return activeSegmentVersionLateral(joinKind, segmentIDExpr, segmentCourseContractSQL(courseKindExpr), atExpr, selectList)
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
			  AND %s
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		) sv ON true`, joinKind, selectList, segmentIDExpr, contractExpr, segmentVersionValidAtSQL(atExpr))
}

// referenceSegmentCourseVersionLateral joins the segment's reference version as
// alias: the version valid at atExpr, else the one that was valid last, else the
// first future one. Without any version that was not taken back, a LEFT JOIN
// yields NULL columns.
func referenceSegmentCourseVersionLateral(joinKind, segmentIDExpr, courseKindExpr, atExpr, alias, selectList string) string {
	return fmt.Sprintf(`
		%[1]s LATERAL (
			SELECT %[2]s
			FROM segment_versions
			WHERE segment_id = %[3]s
			  AND matching_contract_key = %[4]s
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			ORDER BY
				(%[5]s) DESC,
				(valid_from_at > %[6]s) IS TRUE,
				CASE WHEN valid_until_at <= %[6]s THEN valid_until_at END DESC NULLS LAST,
				CASE WHEN valid_from_at > %[6]s THEN valid_from_at END,
				COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
				version_number DESC
			LIMIT 1
		) %[7]s ON true`,
		joinKind, selectList, segmentIDExpr, segmentCourseContractSQL(courseKindExpr),
		segmentVersionValidAtSQL(atExpr), atExpr, alias)
}

// effectiveEffortIsReverseSQL converts an effort's stored is_reverse to the
// direction relative to the segment's reference version. When the effort's
// version and the reference version differ in reversed, the direction flips.
// When no reference version exists (all versions retired), it returns the
// stored direction.
func effectiveEffortIsReverseSQL(effortAlias, effortVersionAlias, referenceVersionAlias string) string {
	return fmt.Sprintf(
		`CASE WHEN %s.reversed IS NULL THEN %s.is_reverse ELSE (%s.is_reverse <> (%s.reversed <> %s.reversed)) END`,
		referenceVersionAlias, effortAlias, effortAlias, effortVersionAlias, referenceVersionAlias,
	)
}

// effectiveEffortDirectionSQL formats effectiveEffortIsReverseSQL as 'forward'
// or 'reverse' for leaderboard ranking partitions.
func effectiveEffortDirectionSQL(effortAlias, effortVersionAlias, referenceVersionAlias string) string {
	return fmt.Sprintf(
		`CASE WHEN %s THEN 'reverse' ELSE 'forward' END`,
		effectiveEffortIsReverseSQL(effortAlias, effortVersionAlias, referenceVersionAlias),
	)
}
