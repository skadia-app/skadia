package database

// Several recordings can belong to one outing: the legs of a multisport
// activity and the devices of a recording group. Each may carry something the
// others lack, such as a tag or a summit, but the outing counts once. The view
// skadia_outing_contributions leads from every recording to its outing and says
// whether that outing counts, which are the outings of CountedOutingsSQL. The
// function contributionsSQL reads it once per query, for a whole account: it has
// to look at all recordings of the user anyway.

// outingAreaColumns are the columns of skadia_outing_contributions that say
// whether an outing counts. The view has them for these areas only.
var outingAreaColumns = map[CountingArea]string{
	CountingTotals: "outing_totals",
	CountingPlaces: "outing_places",
}

// contributesToPlacesSQL returns the condition that a recording adds its summits
// and other places to those its user visited: neither it nor its multisport
// activity nor the primary of its group is left out there. A secondary of a
// group contributes, since only one of several devices may have recorded a
// summit. user is the parameter of the query with the id of the user. The
// activity row must be aliased as a. The rule itself is the view
// skadia_activity_contributions, which the summit tiles read as well.
func contributesToPlacesSQL(user string) string {
	return `(a.id IN (
        SELECT c.activity_id FROM skadia_activity_contributions c
        WHERE c.user_id = ` + user + ` AND c.in_places
    )) IS TRUE`
}

// contributionsSQL returns the common table expression contributions, without
// WITH. It has the recordings of all outings of the user that count in the area,
// which is CountingTotals or CountingPlaces: activity_id, outing_id, the id of
// the activity that stands for the outing, and contributes, which is false for a
// recording that is itself left out of the area. user is the parameter of the
// query with the id of the user.
//
// Join it only with a lookup by activity_id. Right after a large import the
// planner expects a single row and may otherwise read all of it for each row of
// another table.
func contributionsSQL(area CountingArea, user string) string {
	return `contributions AS MATERIALIZED (
        SELECT c.activity_id, c.outing_id, c.` + countingAreaColumns[area] + ` AS contributes
        FROM skadia_outing_contributions c
        WHERE c.user_id = ` + user + ` AND c.` + outingAreaColumns[area] + `
    )`
}

// recordingsOfOutingsSQL returns a query for all recordings of the user with their
// outings, activity_id and outing_id, also those that do not count anywhere. user
// is the parameter of the query with the id of the user.
func recordingsOfOutingsSQL(user string) string {
	return `SELECT activity_id, outing_id FROM skadia_activity_contributions WHERE user_id = ` + user
}

// outingsOfRecordingsSQL returns a query for the outings of which at least one
// recording meets the condition on its activity row a. recordings names a table
// with the rows of recordingsOfOutingsSQL.
//
// Both sets and those within the condition are read once and looked up for each
// row. IS TRUE keeps the planner from joining them, as it might compare every
// recording with every other then, see contributionsSQL.
func outingsOfRecordingsSQL(recordings, user, condition string) string {
	return `SELECT r.outing_id FROM ` + recordings + ` r
        WHERE (r.activity_id IN (SELECT a.id FROM activities a WHERE a.user_id = ` + user + ` AND (` + condition + `) IS TRUE)) IS TRUE`
}

// OutingsWithSQL is the condition that an activity stands for an outing of which
// at least one recording meets the condition on its activity row a: itself, a leg
// or another device of a recording group. OutingFilter.Any has the same rule. user
// is the parameter of the query with the id of the user. The activity row must be
// aliased as a.
func OutingsWithSQL(user, condition string) string {
	return `(a.id IN (` + outingsOfRecordingsSQL("("+recordingsOfOutingsSQL(user)+")", user, condition) + `)) IS TRUE`
}

// TagActivityCountsSQL returns a query for the number of activities with a tag:
// tag_id and activity_count, without the tags that have none. A tag at any
// recording is a tag of the outing, also at one that is itself left out of the
// statistics (OutingFilter.Any has the same rule), but an outing that does not
// count is left out. user is the parameter of the query with the id of the user.
// tags are the ids of the tags to count, as the operand of IN, or empty for all.
func TagActivityCountsSQL(user, tags string) string {
	return `WITH ` + contributionsSQL(CountingTotals, user) + ` ` + tagCountsOfContributionsSQL(tags)
}

// tagCountsOfContributionsSQL is TagActivityCountsSQL for a query that has the
// expression contributions already.
func tagCountsOfContributionsSQL(tags string) string {
	assigned := `JOIN activity_tags at ON at.activity_id = c.activity_id`
	if tags != "" {
		// OFFSET 0 keeps the lookup per recording, see contributionsSQL.
		assigned = `CROSS JOIN LATERAL (
            SELECT tag_id FROM activity_tags
            WHERE activity_id = c.activity_id AND tag_id IN (` + tags + `)
            OFFSET 0
        ) at`
	}
	return `SELECT at.tag_id, count(DISTINCT c.outing_id)::int AS activity_count
        FROM contributions c ` + assigned + `
        GROUP BY at.tag_id`
}

// tagNameCountsOfContributionsSQL returns a query for the number of activities
// with names in activities.tags: name and activity_count. user and names are the
// parameters of the query with the id of the user and the array of names. The
// query needs the expression contributions.
func tagNameCountsOfContributionsSQL(user, names string) string {
	// The set of recordings that have a name at all saves most of the lookups.
	return `SELECT named.name, count(DISTINCT c.outing_id)::int AS activity_count
        FROM contributions c CROSS JOIN LATERAL (
            SELECT unnest(a.tags) AS name FROM activities a WHERE a.id = c.activity_id OFFSET 0
        ) named
        WHERE (c.activity_id IN (
            SELECT id FROM activities WHERE user_id = ` + user + ` AND tags && ` + names + `::text[]
        )) IS TRUE
          AND named.name = ANY(` + names + `::text[])
        GROUP BY named.name`
}
