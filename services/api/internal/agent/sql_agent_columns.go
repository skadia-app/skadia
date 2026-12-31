package agent

import (
	"maps"
	"slices"
	"strings"
)

// sqlTableColumns sorts the columns of a table into those a free query reads
// and those it does not get. Every column of a table named here belongs to one
// of the two lists (TestSQLAgentColumnsAreClassified).
type sqlTableColumns struct {
	shown, hidden []string
}

// sqlLimitedTables names the tables of which free queries read only some
// columns.
//
// segment_efforts: the stored ranks give each traversal a place of its own.
// Leaderboards and the dedicated segment tools give each person one place and
// compute it when they are asked.
var sqlLimitedTables = map[string]sqlTableColumns{
	"segment_efforts": {
		shown: []string{
			"id", "segment_id", "segment_version_id", "activity_id", "user_id", "started_at", "elapsed_time_s",
			"is_reverse", "sport_type", "sub_type", "gear_id", "avg_power_w", "avg_heart_rate", "avg_speed_ms",
			"in_leaderboard", "created_at", "distance_m", "elevation_gain_m",
			"is_lift_segment_match", "is_method_a_only", "is_cable_hold_merge",
			"matching_contract_key", "matching_contract_version", "match_source_type", "match_source_id",
			"match_identity_key", "occurrence_index", "occurrence_hash", "superseded_by_effort_id",
			"leaderboard_sport_type", "leaderboard_sub_type", "leaderboard_equipment_class",
			"leaderboard_assist_class", "leaderboard_indoor_policy_state", "leaderboard_virtual_policy_state",
			"leaderboard_electric_policy_state", "leaderboard_direction", "leaderboard_version_policy_key",
			"leaderboard_contract_key", "leaderboard_contract_version", "activity_trait_bucket_key",
			"eligibility_policy_key", "eligibility_policy_version", "eligibility_source_hash",
			"superseded_at", "superseded_reason", "superseded_by_recalculation_run_id",
			"created_by_recalculation_run_id", "leaderboard_equivalence_group_id", "in_privacy_zone",
		},
		hidden: []string{"rank_overall", "is_personal_best", "personal_rank", "is_segment_record"},
	},
}

// limitSQLColumns returns the query as it is executed: every table of
// sqlLimitedTables that sql names is covered by a selection of the same name
// with only the shown columns. A name of the selection reaches the table in no
// other way, since a schema-qualified name does not pass ValidateSQL. So the
// hidden columns are missing from whole rows, positions and conversions as
// well, and naming one fails like any unknown column, while a column the query
// defines under such a name works.
//
// Two things differ from the table. The selection has no primary key, so a
// query grouped by the id names its other columns in GROUP BY as well
// (sqlGrouping). A whole row is a record without column names, so SELECT se
// returns a plain list of values; to_jsonb(se) and se.* keep the names.
//
// Everything that checks a query reads the original text; only the execution
// uses this one. The query becomes a subquery: PostgreSQL keeps the order, the
// row limit and the column names of a subquery that the outer query selects
// from unchanged. The line break ends a comment in its last line.
func limitSQLColumns(sql string) (string, error) {
	scan, err := scanSQL(sql)
	if err != nil {
		return "", sqlStatement
	}
	var covers []string
	for _, table := range slices.Sorted(maps.Keys(sqlLimitedTables)) {
		// Any mention counts, also where AnalyzeSQL sees no table.
		if !slices.ContainsFunc(scan.tokens, func(token sqlToken) bool { return pgNormalizeIdentifier(token.text) == table }) {
			continue
		}
		covers = append(covers, table+" AS NOT MATERIALIZED (SELECT "+
			strings.Join(sqlLimitedTables[table].shown, ", ")+" FROM public."+table+")")
	}
	if len(covers) == 0 {
		return sql, nil
	}
	return "WITH " + strings.Join(covers, ", ") + " SELECT * FROM (" + sql + "\n) query", nil
}
