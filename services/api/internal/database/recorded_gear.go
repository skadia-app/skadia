package database

// notMergedSQL is the condition that neither activity is a hidden source of the
// other. The sources of a merged activity are linked like legs, but count no use.
func notMergedSQL(a, b string) string {
	return `NOT EXISTS (SELECT FROM activity_fusion_memberships fm WHERE fm.user_id=` + a + `.user_id
   AND (fm.source_id,fm.merged_id) IN ((` + a + `.id,` + b + `.id),(` + b + `.id,` + a + `.id)))`
}

// gearUsedElsewhereSQL is the condition that the recording the activity
// belongs to, or one of its legs, has the gear. Its use then already counts.
func gearUsedElsewhereSQL(activity, gearID string) string {
	return `EXISTS (SELECT FROM activity_gear_assignments used JOIN activities part ON part.id=used.activity_id AND part.user_id=used.user_id
  WHERE used.user_id=` + activity + `.user_id AND used.gear_id=` + gearID + `
  AND (part.id=` + activity + `.parent_id OR part.parent_id=` + activity + `.id) AND ` + notMergedSQL("part", activity) + `)`
}
