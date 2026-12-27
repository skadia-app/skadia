package database

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// An outing is what the user did as one activity: a multisport activity with
// its legs, or any other activity. Its units are the rows that are added up:
// the legs, or the activity itself. The columns outing_id and is_unit of
// skadia_counted_activities tell them apart.
//
// OutingFilter selects units and outings for CountedOutingsSQL. Conditions are
// SQL, with values passed through Arg. The zero value selects everything that
// counts.
type OutingFilter struct {
	units   []string
	members []memberCondition
	totals  []string
	args    []any
	// transitions is set if the sports select nothing but transitions.
	transitions bool
	// only is the placeholder of the outings to read.
	only string
	// unknownZones is the placeholder of zones to treat as not recorded.
	unknownZones string
}

// memberCondition is a condition on the recordings of an outing: at least one of
// them meets sql, or none does. With whole, only the row of the outing itself
// counts.
type memberCondition struct {
	sql         string
	whole, none bool
}

// Arg adds a value and returns its placeholder. $1 is the id of the user.
func (f *OutingFilter) Arg(value any) string {
	f.args = append(f.args, value)
	return "$" + strconv.Itoa(len(f.args)+1)
}

// Units keeps the units that meet the condition on their activity row a, such
// as a sport. An outing without such a unit is left out, and one with some of
// them has the values of these units only. The condition can also use whole.id,
// the multisport activity of a leg, which is null for other units.
func (f *OutingFilter) Units(condition string) { f.units = append(f.units, condition) }

// Whole keeps the outings whose own activity row a meets the condition, such as
// a date: a multisport activity past midnight belongs to the day it began.
func (f *OutingFilter) Whole(condition string) {
	f.members = append(f.members, memberCondition{sql: condition, whole: true})
}

// Any keeps the outings of which at least one recording meets the condition on
// its activity row a: the activity itself, a leg or another device of a recording
// group, also one that is not selected or left out of the area. A tag at one of
// them is a tag of the outing, as in TagActivityCountsSQL.
func (f *OutingFilter) Any(condition string) {
	f.members = append(f.members, memberCondition{sql: condition})
}

// None is the opposite of Any.
func (f *OutingFilter) None(condition string) {
	f.members = append(f.members, memberCondition{sql: condition, none: true})
}

// Totals keeps the outings whose result meets the condition. Its columns are
// those of outings in CountedOutingsSQL, with the alias outing.
func (f *OutingFilter) Totals(condition string) { f.totals = append(f.totals, condition) }

// Only reads just the outings with these ids, which are no legs. For a few of
// them this is much faster than reading all activities of the user.
func (f *OutingFilter) Only(ids []string) { f.only = f.Arg(ids) + "::uuid[]" }

// QueryArgs returns the arguments of a query with this filter: the user, the
// values of the filter, then more. nextArg is the number of the first of more.
func (f OutingFilter) QueryArgs(userID string, more ...any) []any {
	return slices.Concat([]any{userID}, f.args, more)
}

func (f OutingFilter) nextArg() int { return len(f.args) + 2 }

// withKnownActivityZonesTx runs query, which reads the local days of outings
// from activities.timezone via outingDaysSQL, inside an already-bound request
// transaction. It wraps the initial query in a savepoint so a PostgreSQL
// unknown-time-zone error (SQLSTATE 22023) can be recovered within the same
// REPEATABLE READ / READ ONLY snapshot without querying public.users.
func withKnownActivityZonesTx(
	ctx context.Context,
	tx pgx.Tx,
	accountID string,
	filter OutingFilter,
	query func(Querier, OutingFilter) error,
) error {
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		return query(sp, filter)
	})
	if !isUnknownZoneError(err) {
		return err
	}
	broken, findErr := unknownActivityZonesTx(ctx, tx, accountID)
	if findErr != nil {
		return findErr
	}
	if len(broken) == 0 {
		return err
	}
	slog.Warn("activities have an unknown time zone", "user_id", accountID, "zones", broken)
	known := filter
	known.args = slices.Clone(filter.args)
	known.unknownZones = known.Arg(broken)
	return query(tx, known)
}

// UnitGearSQL returns the id of the primary gear a unit was done with: its own,
// or else that of its multisport activity, such as the shoes entered for the
// whole. The arguments are the ids of the unit and of the multisport activity,
// which is null or the unit itself for any other activity.
func UnitGearSQL(unit, whole string) string {
	const gearOf = `(SELECT aga.gear_id FROM activity_gear_assignments aga WHERE aga.activity_id = %s AND aga.role_key = 'primary')`
	return "COALESCE(" + fmt.Sprintf(gearOf, unit) + ", " + fmt.Sprintf(gearOf, whole) + ")"
}

// hasSportSQL is the condition that an activity or a unit is no change between
// the disciplines of a multisport activity. It follows the alias of the row. The
// time and the load of such a transition belong to the outing, but to no sport:
// it holds no records and has no part in averages. The query of the activity
// clusters in the ML service has the same condition.
const hasSportSQL = `.sport_type <> '` + transitionSport + `'`

// transitionSport is the sport of the changes between the disciplines.
const transitionSport = "transition"

// UnitWithSportSQL is the condition on a row u of units that it counts for a
// sport, for gear, in averages and among records (hasSportSQL). Transitions do if
// the filter asks for this sport alone, not if only they are left of an outing.
func (f OutingFilter) UnitWithSportSQL() string {
	if f.transitions {
		return "TRUE"
	}
	return "u" + hasSportSQL
}

// Only a real leg inherits the switch of its parent. A fusion source does not.
const outingParentJoinSQL = `
		LEFT JOIN LATERAL (
			SELECT parent.id, parent.started_at, parent.exclude_lift_subtraction FROM activities parent
			WHERE a.parent_id IS NOT NULL AND parent.id = a.parent_id AND parent.user_id IS NOT DISTINCT FROM a.user_id
			  AND ` + multisportParentIDSQL + ` IS NOT NULL
			OFFSET 0
		) whole ON true`

type liftMeasure struct {
	value, lift string
}

var liftMeasures = []liftMeasure{
	{"distance_m", "lift_distance_m"},
	{"elevation_gain_m", "lift_ascent_m"},
	{"elevation_loss_m", "lift_descent_m"},
}

// The deduction is bounded per unit, including a leg with no measurement.
func (m liftMeasure) deductionSQL() string {
	return fmt.Sprintf(`CASE WHEN a.exclude_lift_subtraction OR whole.exclude_lift_subtraction THEN 0
 ELSE LEAST(COALESCE(a.%s, 0), COALESCE(a.%s, 0)) END`, m.value, m.lift)
}

// ActivityNetJoinSQL adds net values for an individual activity a, including
// excluded recordings. Unlike statistics, a whole starts with its own totals.
// Deduct the lifts of all its legs, or its own lifts if it has no legs.
func ActivityNetJoinSQL() string {
	var legs, values []string
	for _, m := range liftMeasures {
		legs = append(legs, "SUM("+m.deductionSQL()+") AS "+m.value)
		values = append(values, fmt.Sprintf(`CASE WHEN a.%[1]s IS NOT NULL THEN
  GREATEST(0, a.%[1]s - COALESCE(legs.%[1]s, %[2]s)) END AS net_%[1]s`, m.value, m.deductionSQL()))
	}
	return outingParentJoinSQL + `
 CROSS JOIN LATERAL (
  SELECT ` + strings.Join(legs, ", ") + `
  FROM (SELECT a.id, a.user_id, a.exclude_lift_subtraction) whole
  JOIN activities a ON a.parent_id = whole.id AND a.user_id = whole.user_id
  WHERE ` + multisportParentIDSQL + ` IS NOT NULL
 ) legs
 CROSS JOIN LATERAL (SELECT ` + strings.Join(values, ", ") + `) net `
}

// CountedOutingsSQL returns the common table expressions, without WITH, on which
// all statistics are based. $1 is the id of the user, the arguments of the
// filter follow.
//
//   - outings has one row per outing with a selected unit: id and started_at of
//     the activity itself, and its values. A unit is selected if it counts in the
//     area and meets the conditions on units. Distance, elevation, calories,
//     lifts and load are the sum of the selected units. The times come from the
//     activity itself if all its units are selected and it has the value, since
//     they include the time between the legs, and otherwise from the sum.
//     Conditions on outings and on their values apply afterwards.
//   - units has the selected units of these outings: activity id, outing_id,
//     outing_started_at, sport_type, sub_type, visited_country_codes, the
//     stored avg_speed_ms, avg_heart_rate, max_heart_rate and avg_power_w, and
//     the same values.
//
// The net_ values are without the lifts, never below zero per unit. The switch
// of a multisport activity to keep the lifts applies to its legs.
//
// The activities of the user are read once and combined without a join: right
// after a large import the planner expects a single row and would compare every
// activity with every other.
func CountedOutingsSQL(area CountingArea, f OutingFilter) string {
	zone := "a.timezone"
	if f.unknownZones != "" {
		zone = "CASE WHEN a.timezone <> ALL(" + f.unknownZones + "::text[]) THEN a.timezone END"
	}
	countedOnly, activitiesOnly := "", ""
	if f.only != "" {
		activitiesOnly = " AND (a.id = ANY(" + f.only + ") OR a.parent_id = ANY(" + f.only + "))"
		countedOnly = " AND counted.activity_id IN (SELECT a.id FROM activities a WHERE a.user_id = $1" + activitiesOnly + ")"
	}
	var sql strings.Builder
	if slices.ContainsFunc(f.members, func(member memberCondition) bool { return !member.whole }) {
		// The other devices of a group are not among recordings, which has the
		// values: they would count as further legs there.
		sql.WriteString("recordings_of_outings AS MATERIALIZED (" + recordingsOfOutingsSQL("$1") + "), ")
	}
	sql.WriteString(`recordings AS MATERIALIZED (
		SELECT a.id, COALESCE(whole.id, a.id) AS outing_id, COALESCE(whole.started_at, a.started_at) AS outing_started_at,
		       a.started_at, ` + zone + ` AS timezone, COALESCE(a.sport_type, 'unknown') AS sport_type, a.sub_type, a.visited_country_codes,
		       a.avg_speed_ms, a.avg_heart_rate, a.max_heart_rate, a.avg_power_w,
		       a.elapsed_time_s, a.timer_time_s, a.moving_time_s,
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m, a.total_calories, a.tss,
		       a.lift_count, a.lift_distance_m, a.lift_ascent_m, a.lift_descent_m,
`)
	for _, m := range liftMeasures {
		fmt.Fprintf(&sql, "\t\t       GREATEST(0, COALESCE(a.%[1]s, 0) - %[2]s) AS net_%[1]s,\n", m.value, m.deductionSQL())
	}
	sql.WriteString(`		       (((a.id, COALESCE(whole.id, a.id)) IN (
		           SELECT counted.activity_id, counted.outing_id FROM skadia_counted_activities counted
		           WHERE counted.user_id = $1 AND counted.is_unit AND counted.` + countingAreaColumns[area] + countedOnly + `
		       ))`)
	for _, condition := range f.units {
		sql.WriteString("\n\t\t       AND (" + condition + ")")
	}
	sql.WriteString(`) IS TRUE AS selected`)
	for i, member := range f.members {
		if member.whole {
			fmt.Fprintf(&sql, ",\n\t\t       (%s) IS TRUE AS member_%d", member.sql, i)
		}
	}
	// The gate on parent_id keeps other activities from looking for a parent.
	sql.WriteString(`
		FROM activities a` + outingParentJoinSQL + `
		WHERE a.user_id = $1` + activitiesOnly + `
	), outings AS MATERIALIZED (
		SELECT * FROM (
			SELECT outing_id AS id, outing_started_at AS started_at`)
	for _, column := range []string{"elapsed_time_s", "timer_time_s", "moving_time_s"} {
		fmt.Fprintf(&sql, `,
			       COALESCE(CASE WHEN bool_and(selected) FILTER (WHERE id <> outing_id) IS NOT FALSE
			                     THEN max(%[1]s) FILTER (WHERE id = outing_id) END,
			                sum(%[1]s) FILTER (WHERE selected)) AS %[1]s`, column)
	}
	for _, column := range []string{
		"distance_m", "elevation_gain_m", "elevation_loss_m", "total_calories", "tss",
		"lift_count", "lift_distance_m", "lift_ascent_m", "lift_descent_m",
		"net_distance_m", "net_elevation_gain_m", "net_elevation_loss_m",
	} {
		fmt.Fprintf(&sql, ",\n\t\t\t       sum(%[1]s) FILTER (WHERE selected) AS %[1]s", column)
	}
	sql.WriteString(`
			FROM recordings
			GROUP BY outing_id, outing_started_at
			HAVING bool_or(selected)`)
	for i, member := range f.members {
		switch {
		case member.whole:
			fmt.Fprintf(&sql, "\n\t\t\t   AND bool_or(member_%d AND id = outing_id)", i)
		case member.none:
			sql.WriteString("\n\t\t\t   AND (outing_id IN (" + outingsOfRecordingsSQL("recordings_of_outings", "$1", member.sql) + ")) IS NOT TRUE")
		default:
			sql.WriteString("\n\t\t\t   AND (outing_id IN (" + outingsOfRecordingsSQL("recordings_of_outings", "$1", member.sql) + ")) IS TRUE")
		}
	}
	sql.WriteString(`
		) outing`)
	for i, condition := range f.totals {
		keyword := " AND ("
		if i == 0 {
			keyword = "\n\t\tWHERE ("
		}
		sql.WriteString(keyword + condition + ")")
	}
	sql.WriteString(`
	), units AS (
		SELECT * FROM recordings
		WHERE ` + countedUnitSQL + `
	)`)
	return sql.String()
}

// countedUnitSQL is the condition on a row of recordings that it is among units.
const countedUnitSQL = `selected AND (outing_id IN (SELECT id FROM outings)) IS TRUE`

// ListedSQL returns the condition that an activity row a stands for an outing
// with a unit that meets the conditions on units, and that the outing meets those
// on its recordings. The rules are those of CountedOutingsSQL, but nothing is
// added up: Totals and Only have no effect, and an outing left out of the
// statistics is listed as well. A change between the disciplines meets no
// condition on units unless the filter asks for this sport alone. An outing with
// no other unit, such as a multisport activity whose legs are all hidden, stands
// for itself, so that it can still be found by its own values. The arguments are
// those of QueryArgs.
//
// The first condition looks up each activity, so that a page of the latest ones
// does not read the whole account. The others read it once. IS TRUE keeps the
// planner from joining them, see contributionsSQL.
func (f OutingFilter) ListedSQL() string {
	var sql strings.Builder
	sql.WriteString(`a.user_id = $1 AND (
		SELECT counted.is_whole FROM skadia_counted_activities counted
		WHERE counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
	) IS TRUE`)
	if len(f.units) > 0 {
		sql.WriteString(` AND (a.id IN (
		SELECT counted.outing_id FROM skadia_counted_activities counted
		JOIN activities a ON a.id = counted.activity_id
		CROSS JOIN LATERAL (SELECT NULLIF(counted.outing_id, counted.activity_id) AS id) whole
		WHERE counted.user_id = $1 AND `)
		if f.transitions {
			sql.WriteString("counted.is_unit")
		} else {
			sql.WriteString(`CASE WHEN counted.is_whole THEN NOT EXISTS (
			SELECT 1 FROM activities leg
			JOIN skadia_counted_activities part ON part.activity_id = leg.id
			WHERE leg.parent_id = a.id AND leg.user_id = $1 AND leg` + hasSportSQL + `
		) ELSE a` + hasSportSQL + ` END`)
		}
		for _, condition := range f.units {
			sql.WriteString(" AND (" + condition + ")")
		}
		sql.WriteString(`)) IS TRUE`)
	}
	for _, member := range f.members {
		switch {
		case member.whole:
			sql.WriteString(" AND (" + member.sql + ")")
		case member.none:
			sql.WriteString(" AND NOT (" + OutingsWithSQL("$1", member.sql) + ")")
		default:
			sql.WriteString(" AND " + OutingsWithSQL("$1", member.sql))
		}
	}
	return sql.String()
}

// outingDaysSQL returns one more table expression, days, to follow those of
// CountedOutingsSQL. It has one row per calendar day on which a selected unit
// began: day, and the net values of these units. The parts of a tour over
// several days count on their own days, also a change between the disciplines. The
// zone is that of the part, else of the whole, else of the first part that has
// one, and at last UTC. Active days, streaks and Eddington numbers read this, in
// withKnownActivityZonesTx. The day of a training load has its own rule
// (activityLoadDaySQL). Weeks, months, years and the period of a filter go by the
// start of the outing.
//
// The window finds the zone of the outing without a join, for the reason given
// at CountedOutingsSQL.
func outingDaysSQL() string {
	return `, days AS (
		SELECT ` + localDateSQL("started_at", "zone") + ` AS day,
		       sum(net_distance_m) AS net_distance_m, sum(net_elevation_gain_m) AS net_elevation_gain_m,
		       sum(net_elevation_loss_m) AS net_elevation_loss_m
		FROM (
			SELECT *, COALESCE(NULLIF(timezone, ''), NULLIF(first_value(timezone) OVER (
				PARTITION BY outing_id ORDER BY (timezone <> '') IS TRUE DESC, id = outing_id DESC, started_at, id
			), '')) AS zone
			FROM recordings
		) part
		WHERE ` + countedUnitSQL + `
		GROUP BY 1
	)`
}

// metricSumSQL returns the sum of a whitelisted column (safeMetricColumn) over
// rows of outings or units, or for the metric count the expression count.
func metricSumSQL(column, count string) string {
	if column == "count" {
		return count + "::float8"
	}
	return "COALESCE(SUM(" + column + "), 0)::float8"
}
