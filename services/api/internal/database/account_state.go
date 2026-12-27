package database

import "github.com/skadia-app/skadia/services/api/internal/accesssql"

// targetKeptSQL holds unless the object is a segment, publication, place,
// region or collection that goes with a deleted account. Queries that name
// objects of any kind use it; a query on one kind has the owner at hand.
func targetKeptSQL(kindExpr, idExpr string) string {
	owned := func(table string) string {
		return "NOT EXISTS (SELECT FROM " + table + " kept WHERE kept.id = " + idExpr +
			" AND NOT " + accesssql.NoDeletedAccountSQL("kept.owner_user_id") + ")"
	}
	return `CASE ` + kindExpr + `
		WHEN 'course' THEN NOT EXISTS (SELECT FROM segments kept WHERE kept.id = ` + idExpr + ` AND NOT ` + accesssql.SegmentKeptSQL("kept") + `)
		WHEN 'route_publication' THEN NOT EXISTS (
			SELECT FROM route_course_publications publication JOIN segments kept ON kept.id = publication.course_segment_id
			WHERE publication.id = ` + idExpr + ` AND NOT ` + accesssql.SegmentKeptSQL("kept") + `)
		WHEN 'place' THEN ` + owned("target_places") + `
		WHEN 'region' THEN ` + owned("target_regions") + `
		WHEN 'collection' THEN ` + owned("target_collections") + `
		ELSE true
	END`
}
