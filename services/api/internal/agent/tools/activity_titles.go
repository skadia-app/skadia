package tools

import (
	"strings"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Carry the entered text alongside the display text only as far as the row
// decoder. A title also present verbatim as entered text must survive an edit.
func activityTitleSQL(alias string) string {
	return "ARRAY[" + activitytitle.DisplayTitleSQLWithPublicSettings(alias) + ", COALESCE(BTRIM(" + alias + ".title), '')]"
}

// Look up titles only for the final visits and personal records, never for
// every visit or effort being ranked.
func rankedTitleSQL(id string) string {
	return "(SELECT " + activityTitleSQL("t") + " FROM activities t WHERE t.user_id=$1 AND t.id=" + id + "::uuid)"
}

func ownTitleMatches(pattern string) string {
	return "(a.title ILIKE " + pattern + " OR a.title_auto ILIKE " + pattern + ")"
}

// Filter recordings before looking up and sorting their matching titles.
// Materialize once, even when several returned legs need the same match.
func outingTitleMatches(pattern string, includePrimary bool) string {
	// The list checks its own titles directly. A ranked leg may need the
	// primary recording's title, too.
	other := ""
	if !includePrimary {
		other = " WHERE c.activity_id <> c.outing_id"
	}
	return `title_matches AS MATERIALIZED (
 WITH matches AS MATERIALIZED (` + database.MatchingRecordingsSQL("$1", ownTitleMatches(pattern)) + `)
 SELECT DISTINCT ON (c.outing_id) c.outing_id, ARRAY[m.title, m.entered] AS pair
 FROM matches c
 CROSS JOIN LATERAL (
     SELECT BTRIM(v.title) AS title, COALESCE(BTRIM(a.title), '') AS entered
     FROM activities a CROSS JOIN LATERAL (VALUES (a.title), (a.title_auto)) v(title)
     WHERE a.id=c.activity_id AND a.user_id=$1 AND v.title ILIKE ` + pattern + `
     OFFSET 0
 ) m` + other + `
 ORDER BY c.outing_id, m.title, (m.title=m.entered) DESC
 )`
}

// Compare before sanitizing or shortening. The row's own title wins over
// every other recording, including when a record belongs to a ranked leg.
func titleColumns(pattern, outingID string) string {
	columns := activityTitleSQL("a") + " AS _title"
	if pattern == "" {
		return columns + ", NULL::text[] AS _matched_title"
	}
	own := `(SELECT ARRAY[BTRIM(v.title), COALESCE(BTRIM(a.title), '')]
 FROM (VALUES (a.title),(a.title_auto)) v(title)
 WHERE v.title ILIKE ` + pattern + ` ORDER BY BTRIM(v.title) LIMIT 1)`
	if outingID != "" {
		own = "COALESCE(" + own + ", (SELECT pair FROM title_matches WHERE outing_id=" + outingID + "))"
	}
	return columns + ", CASE WHEN " + activitytitle.DisplayTitleSQLWithPublicSettings("a") + " NOT ILIKE " + pattern + " THEN " + own + " END AS _matched_title"
}

func readActivityTitle(display, entered string) string {
	clean := singleLineName(display)
	if display != entered && utf8.RuneCountInString(clean) > maxPlaceNameRunes {
		return strings.TrimSpace(string([]rune(clean)[:maxPlaceNameRunes-1])) + "…"
	}
	return clean
}

func decodeActivityTitles(row map[string]any) {
	for _, field := range []string{"title", "matched_title", "activity_title", "pr_activity_title"} {
		raw, ok := row["_"+field]
		if !ok {
			continue
		}
		delete(row, "_"+field)
		pair, ok := raw.([]any)
		if ok && len(pair) == 2 {
			row[field] = readActivityTitle(stringValue(pair[0]), stringValue(pair[1]))
		} else if field != "matched_title" {
			row[field] = ""
		}
	}
}
