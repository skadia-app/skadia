package database

// accountNotDeletedSQL holds unless the account is marked as deleted. Its data
// stays until the account is removed for good, so that it can be restored. A
// query that shows it to others uses this condition to leave it out until then.
// userID is a column or parameter that is not null. The deleted accounts are
// read once per query, not per row.
func accountNotDeletedSQL(userID string) string {
	return userID + ` NOT IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)`
}

// noDeletedAccountSQL is accountNotDeletedSQL for a column that may be null,
// because the content belongs to an organization or its author is gone.
func noDeletedAccountSQL(userID string) string {
	return "(" + userID + " IS NULL OR " + accountNotDeletedSQL(userID) + ")"
}

// segmentKeptSQL holds unless the segment goes with a deleted account.
// Imported lifts stay: they belong to whoever imported them first only
// technically.
func segmentKeptSQL(segments string) string {
	return "(" + importedLiftSQL(segments) + " OR " + accountNotDeletedSQL(segments+".created_by") + ")"
}

// keptForViewerSQL applies one of the conditions above unless the viewer also
// sees what deleted accounts shared, as administrators do.
func keptForViewerSQL(seesDeletedExpr, keptSQL string) string {
	if seesDeletedExpr == "false" {
		return keptSQL
	}
	return "(" + seesDeletedExpr + " = true OR " + keptSQL + ")"
}

// targetKeptSQL holds unless the object is a segment, publication, place,
// region or collection that goes with a deleted account. Queries that name
// objects of any kind use it; a query on one kind has the owner at hand.
func targetKeptSQL(kindExpr, idExpr string) string {
	owned := func(table string) string {
		return "NOT EXISTS (SELECT FROM " + table + " kept WHERE kept.id = " + idExpr +
			" AND NOT " + noDeletedAccountSQL("kept.owner_user_id") + ")"
	}
	return `CASE ` + kindExpr + `
		WHEN 'course' THEN NOT EXISTS (SELECT FROM segments kept WHERE kept.id = ` + idExpr + ` AND NOT ` + segmentKeptSQL("kept") + `)
		WHEN 'route_publication' THEN NOT EXISTS (
			SELECT FROM route_course_publications publication JOIN segments kept ON kept.id = publication.course_segment_id
			WHERE publication.id = ` + idExpr + ` AND NOT ` + segmentKeptSQL("kept") + `)
		WHEN 'place' THEN ` + owned("target_places") + `
		WHEN 'region' THEN ` + owned("target_regions") + `
		WHEN 'collection' THEN ` + owned("target_collections") + `
		ELSE true
	END`
}
