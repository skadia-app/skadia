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
	// CountingSegments covers segment ranks and counters.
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
// one, if it does not know yet how many there are.
func CountedActivitySQL(area CountingArea) string {
	return `EXISTS (
        SELECT 1 FROM skadia_counted_activities counted
        WHERE counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
          AND counted.` + countingAreaColumns[area] + `
    )`
}
