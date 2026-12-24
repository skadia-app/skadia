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
