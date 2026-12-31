// Package queryrights holds the functions that the free queries of the
// assistant may use. The check of a query, the rights of the database role and
// the check before each run all take them from here.
package queryrights

// Callable names the functions a free query may call: read-only ones for
// analysis. Every other name is refused by default.
var Callable = map[string]bool{
	// Aggregates
	"count": true, "sum": true, "avg": true, "min": true, "max": true,
	"bool_and": true, "bool_or": true, "every": true, "bit_and": true, "bit_or": true,
	"array_agg": true, "string_agg": true,
	"json_agg": true, "jsonb_agg": true, "json_object_agg": true, "jsonb_object_agg": true,
	"stddev": true, "stddev_pop": true, "stddev_samp": true,
	"variance": true, "var_pop": true, "var_samp": true,
	"percentile_cont": true, "percentile_disc": true, "mode": true,
	"corr": true, "covar_pop": true, "covar_samp": true,
	"regr_slope": true, "regr_intercept": true, "regr_r2": true,

	// Window functions
	"row_number": true, "rank": true, "dense_rank": true,
	"percent_rank": true, "cume_dist": true, "ntile": true,
	"lag": true, "lead": true, "first_value": true, "last_value": true, "nth_value": true,

	// Math
	"abs": true, "ceil": true, "ceiling": true, "floor": true, "round": true, "trunc": true,
	"mod": true, "power": true, "pow": true, "sqrt": true, "cbrt": true,
	"exp": true, "ln": true, "log": true, "log10": true, "sign": true, "div": true,
	"pi": true, "degrees": true, "radians": true,
	"sin": true, "cos": true, "tan": true, "asin": true, "acos": true, "atan": true, "atan2": true,
	"width_bucket": true, "scale": true,

	// Date & time
	"now": true, "age": true, "date_part": true, "date_trunc": true, "date_bin": true,
	"make_date": true, "make_time": true, "make_timestamp": true, "make_timestamptz": true, "make_interval": true,
	"to_timestamp": true, "to_date": true, "to_char": true, "to_number": true,
	"isfinite": true, "justify_days": true, "justify_hours": true, "justify_interval": true,

	// Strings
	"lower": true, "upper": true, "initcap": true,
	"length": true, "char_length": true, "character_length": true, "octet_length": true, "bit_length": true,
	"btrim": true, "ltrim": true, "rtrim": true, "left": true, "right": true,
	"substr": true, "concat": true, "concat_ws": true, "replace": true, "translate": true,
	"split_part": true, "strpos": true, "starts_with": true, "lpad": true, "rpad": true,
	"repeat": true, "reverse": true,
	"regexp_replace": true, "regexp_match": true, "regexp_matches": true, "regexp_substr": true, "regexp_count": true,

	// Arrays, sets & JSON/JSONB read-only
	"array_length": true, "array_lower": true, "array_upper": true, "array_dims": true,
	"array_position": true, "array_positions": true, "array_to_string": true, "string_to_array": true,
	"cardinality": true, "unnest": true, "generate_series": true, "generate_subscripts": true,
	"json_array_length": true, "jsonb_array_length": true,
	"json_typeof": true, "jsonb_typeof": true,
	"json_extract_path": true, "json_extract_path_text": true,
	"jsonb_extract_path": true, "jsonb_extract_path_text": true,
	"json_array_elements": true, "json_array_elements_text": true,
	"jsonb_array_elements": true, "jsonb_array_elements_text": true,
	"json_each": true, "json_each_text": true, "jsonb_each": true, "jsonb_each_text": true,
	"json_object_keys": true, "jsonb_object_keys": true,
	"jsonb_pretty": true, "jsonb_path_exists": true, "jsonb_path_query_first": true,
	"to_json": true, "to_jsonb": true, "row_to_json": true,

	// PostGIS read-only geometry functions
	"st_distance": true, "st_distancesphere": true, "st_dwithin": true,
	"st_length": true, "st_length2d": true, "st_3dlength": true, "st_area": true, "st_perimeter": true,
	"st_x": true, "st_y": true, "st_z": true, "st_xmin": true, "st_xmax": true, "st_ymin": true, "st_ymax": true,
	"st_astext": true, "st_asgeojson": true, "st_asbinary": true,
	"st_makepoint": true, "st_point": true, "st_setsrid": true, "st_srid": true, "st_transform": true,
	"st_centroid": true, "st_pointonsurface": true,
	"st_intersects": true, "st_contains": true, "st_within": true, "st_covers": true, "st_coveredby": true,
	"st_crosses": true, "st_touches": true, "st_overlaps": true, "st_disjoint": true,
	"st_buffer": true, "st_simplify": true, "st_simplifypreservetopology": true,
	"st_startpoint": true, "st_endpoint": true, "st_npoints": true,
	"st_numgeometries": true, "st_geometryn": true, "st_geometrytype": true,
	"st_isempty": true, "st_isvalid": true, "st_envelope": true, "st_extent": true,
	"st_geomfromtext": true, "st_geogfromtext": true, "st_geomfromgeojson": true,
	"st_makeline": true, "st_pointn": true, "st_lineinterpolatepoint": true,
	"st_linelocatepoint": true, "st_linesubstring": true, "st_azimuth": true,

	// Read-only full-text helpers (ts_stat and ts_rewrite are intentionally excluded)
	"to_tsvector": true, "plainto_tsquery": true, "websearch_to_tsquery": true, "phraseto_tsquery": true,
	"ts_rank": true, "ts_rank_cd": true, "ts_headline": true,

	// Skadia rules
	"health_sleep_seconds": true,

	// Null / conditional helpers
	"coalesce": true, "nullif": true, "greatest": true, "least": true,
	"num_nulls": true, "num_nonnulls": true,
}

// behind names functions a query does not call itself. They run inside a
// callable function, in its place when an index can answer the call, or inside
// the row rules of the tables it reads. The raster variants of the callable
// functions need more, but free queries read no rasters.
var behind = []string{
	"_st_bestsrid", "postgis_transform_geometry", "st_isvaliddetail", "st_expand", "_st_expand",
	"skadia_db_role", "skadia_current_user_can_view_access_scope", "skadia_accounts_with_visible_segments",
}
