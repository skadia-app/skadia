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
// compute it when they are asked. The gear of an activity is in
// activity_gear_assignments, which has the data area of its own.
//
// automation_rules, tags: list_automation_rules tells connected programs what a
// rule does, if they may read every area its definition uses. The conditions of
// a tag have the same form.
//
// osm_import_regions: where the map files come from and are kept is a matter
// of the administration.
var sqlLimitedTables = map[string]sqlTableColumns{
	"segment_efforts": {
		shown: []string{
			"id", "segment_id", "segment_version_id", "activity_id", "user_id", "started_at", "elapsed_time_s",
			"is_reverse", "sport_type", "sub_type", "avg_power_w", "avg_heart_rate", "avg_speed_ms",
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
		hidden: []string{"rank_overall", "is_personal_best", "personal_rank", "is_segment_record", "gear_id"},
	},
	"automation_rules": {
		shown: []string{
			"id", "user_id", "name", "is_active", "priority", "times_applied", "created_at", "conditions_logic",
			"is_system", "system_type", "trigger_event", "stop_on_match", "apply_retroactively",
			"last_evaluated_at", "last_matched_count", "last_warning_at", "last_warning_code", "version", "updated_at",
		},
		hidden: []string{"conditions", "condition_groups", "actions", "branches", "last_warning_message", "gear_delivery_digest"},
	},
	"tags": {
		shown: []string{
			"id", "user_id", "name", "color", "text_color", "category", "is_system", "activity_count", "created_at",
			"is_auto", "description", "conditions_logic", "lat", "lng", "has_automation", "cover_file_id", "system_code",
		},
		hidden: []string{"conditions", "condition_groups"},
	},
	"osm_import_regions": {
		shown: []string{
			"region_id", "label", "continent", "imported_at", "pbf_date", "pbf_size_bytes", "import_duration_s",
			"categories", "status", "last_sequence_number", "data_date", "last_updated_at", "update_duration_s",
		},
		hidden: []string{"pbf_path", "replication_url"},
	},
}

// SQLColumnShown reports whether free queries read a column of one of their
// tables. It knows only the columns sqlLimitedTables leaves out.
func SQLColumnShown(table, column string) bool {
	limited, ok := sqlLimitedTables[table]
	return !ok || slices.Contains(limited.shown, column)
}

// limitSQLColumns returns the query as it is executed: every table of
// sqlLimitedTables that sql names is covered by a selection of the same name
// with only the shown columns. A name in the query reaches the table in no
// other way, since a schema-qualified name does not pass ValidateSQL. Functions
// that read a table named in a value are not on the list of allowed ones. So the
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
