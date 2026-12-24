package database

// CountingArea names one of the places where an activity can count. An activity
// left out of an area stays visible.
type CountingArea int

const (
	// CountingTotals covers sums, charts and counters.
	CountingTotals CountingArea = iota
	// CountingLoad covers the training load curve and sums of the load.
	CountingLoad
	// CountingRecords covers best efforts, records and the detected maximum
	// heart rate.
	CountingRecords
	// CountingSegments covers segment ranks and counters. Queries over efforts
	// use effortCountingJoin instead: a time only another recording of a group
	// has counts as well.
	CountingSegments
	// CountingPlaces covers summits, countries and map suggestions.
	CountingPlaces
	// CountingHeatmap covers the heatmap and the coverage derived from it.
	CountingHeatmap
	// CountingGear covers the totals of gear and components.
	CountingGear
)

// countingAreaColumns are the columns of skadia_counted_activities.
var countingAreaColumns = [...]string{
	CountingTotals:   "in_totals",
	CountingLoad:     "in_load",
	CountingRecords:  "in_records",
	CountingSegments: "in_segments",
	CountingPlaces:   "in_places",
	CountingHeatmap:  "in_heatmap",
	CountingGear:     "in_gear",
}

// CountedActivitySQL returns the condition that an activity counts in an area:
// it is visible (see VisibleActivitySQL) and neither it nor its multisport
// activity is left out there. The activity row must be aliased as a. The rule
// itself is the view skadia_counted_activities, which the ML service reads as
// well.
//
// The user is compared with IS NOT DISTINCT FROM so that the planner looks each
// activity up by its id. With = it may read all activities of the user for each
// one, if it does not know yet how many there are. In a request transaction the
// row policies add such a comparison, so use countedActivitiesOfUserSQL there.
func CountedActivitySQL(area CountingArea) string {
	return countedActivitySQL("counted." + countingAreaColumns[area])
}

// CountedUnitSQL is CountedActivitySQL without multisport activities that have
// legs: values of single activities are added up or ranked per leg, and the
// activity itself would count beside its legs. Transitions hold no records
// (hasSportSQL). CountedOutingsSQL adds up whole outings.
func CountedUnitSQL(area CountingArea) string {
	return countedActivitySQL("counted.is_unit AND counted."+countingAreaColumns[area]) + unitOfAreaSQL(area)
}

func unitOfAreaSQL(area CountingArea) string {
	if area == CountingRecords {
		return " AND a" + hasSportSQL
	}
	return ""
}

func countedActivitySQL(condition string) string {
	return `EXISTS (
        SELECT 1 FROM skadia_counted_activities counted
        WHERE counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
          AND ` + condition + `
    )`
}

// countedActivitiesOfUserSQL is CountedActivitySQL for request transactions and
// for queries over many rows per activity, such as all best efforts of a user.
// user is the parameter of the query with the id of the user. IS TRUE keeps the
// planner from turning the condition into a join, whose size it underestimates
// by far: the activities that count are read once and looked up for each row.
func countedActivitiesOfUserSQL(area CountingArea, user string) string {
	return countedOfUserSQL("counted."+countingAreaColumns[area], user)
}

// countedUnitsOfUserSQL is CountedUnitSQL in the form of
// countedActivitiesOfUserSQL.
func countedUnitsOfUserSQL(area CountingArea, user string) string {
	return countedOfUserSQL("counted.is_unit AND counted."+countingAreaColumns[area], user) + unitOfAreaSQL(area)
}

func countedOfUserSQL(condition, user string) string {
	return `(a.id IN (
        SELECT counted.activity_id FROM skadia_counted_activities counted
        WHERE counted.user_id = ` + user + ` AND ` + condition + `
    )) IS TRUE`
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
