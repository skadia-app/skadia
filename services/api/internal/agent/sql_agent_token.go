package agent

import (
	"fmt"
	"maps"
	"strings"
	"unicode"
	"unicode/utf8"
)

type SQLAnalysis struct {
	Tables          []string
	CTENames        []string
	FirstToken      string
	MultiStatement  bool
	UnsafeKeywords  []string
	UnsafeFunctions []string
}

func AnalyzeSQL(sql string) (SQLAnalysis, error) {
	tokens, multi, err := tokenizeSQL(sql)
	if err != nil {
		return SQLAnalysis{}, err
	}
	unsafe := unsafeSQLKeywords(tokens)

	tables, ctes, cteColParenIdx, err := extractTablesAndCTEs(tokens)
	if err != nil {
		return SQLAnalysis{}, err
	}
	unsafeFunctions := disallowedSQLFunctions(tokens, cteColParenIdx)

	firstToken := ""
	if len(tokens) > 0 {
		firstToken = tokens[0]
	}

	return SQLAnalysis{
		Tables:          tables,
		CTENames:        ctes,
		FirstToken:      firstToken,
		MultiStatement:  multi,
		UnsafeKeywords:  unsafe,
		UnsafeFunctions: unsafeFunctions,
	}, nil
}

type sqlTableCollector struct {
	tokens         []string
	tables         []string
	seenTables     map[string]bool
	ctes           []string
	cteColParenIdx map[int]bool
}

func extractTablesAndCTEs(tokens []string) ([]string, []string, map[int]bool, error) {
	if err := validateBalancedParens(tokens); err != nil {
		return nil, nil, nil, err
	}
	c := &sqlTableCollector{
		tokens:         tokens,
		seenTables:     map[string]bool{},
		cteColParenIdx: map[int]bool{},
	}
	if err := c.scanQuery(0, len(tokens), nil, false); err != nil {
		return nil, nil, nil, err
	}
	return c.tables, c.ctes, c.cteColParenIdx, nil
}

func validateBalancedParens(tokens []string) error {
	depth := 0
	for _, tok := range tokens {
		switch tok {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return fmt.Errorf("unbalanced parentheses")
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("unbalanced parentheses")
	}
	return nil
}

func (c *sqlTableCollector) addTableIfNotCTE(index int, visibleCTEs map[string]bool) {
	name := relationNameAt(c.tokens, index)
	if name == "" {
		return
	}
	// Exact PostgreSQL-folded identifier comparison: quoted "USERS" != unquoted
	// users, and non-ASCII Unicode characters (e.g. U+212A Kelvin) never fold
	// to ASCII letters.
	if visibleCTEs[name] {
		return
	}
	if c.seenTables[name] {
		return
	}
	c.seenTables[name] = true
	c.tables = append(c.tables, name)
}

func (c *sqlTableCollector) scanQuery(start, end int, outerCTEs map[string]bool, initialInFrom bool) error {
	visibleCTEs := cloneStringBoolMap(outerCTEs)
	inFrom := initialInFrom

	for i := start; i < end; i++ {
		tok := c.tokens[i]

		if isKeyword(tok, "with") {
			nextIdx, err := c.parseWithClause(i+1, end, visibleCTEs)
			if err != nil {
				return err
			}
			i = nextIdx - 1
			continue
		}

		if tok == "(" {
			closeIdx := findMatchingParen(c.tokens, i, end)
			if closeIdx < 0 {
				return fmt.Errorf("unbalanced parentheses")
			}
			if err := c.scanQuery(i+1, closeIdx, visibleCTEs, false); err != nil {
				return err
			}
			i = closeIdx
			continue
		}

		if endsFromClause(tok) {
			inFrom = false
		}

		if isKeyword(tok, "table") {
			next := skipRelationModifiers(c.tokens, i+1, end)
			if next < end && c.tokens[next] != "(" {
				c.addTableIfNotCTE(next, visibleCTEs)
			}
			continue
		}

		if isKeyword(tok, "from") || isKeyword(tok, "join") || (tok == "," && inFrom) {
			if isKeyword(tok, "from") {
				inFrom = true
			}
			next := skipRelationModifiers(c.tokens, i+1, end)
			if next >= end {
				continue
			}
			if c.tokens[next] == "(" {
				closeIdx := findMatchingParen(c.tokens, next, end)
				if closeIdx < 0 {
					return fmt.Errorf("unbalanced parentheses")
				}
				if isSubqueryStart(c.tokens, next+1, closeIdx) {
					if err := c.scanQuery(next+1, closeIdx, visibleCTEs, false); err != nil {
						return err
					}
				} else {
					if err := c.scanParenthesizedFrom(next+1, closeIdx, visibleCTEs); err != nil {
						return err
					}
				}
				i = closeIdx
				continue
			}
			c.addTableIfNotCTE(next, visibleCTEs)
		}
	}
	return nil
}

// scanParenthesizedFrom scans a parenthesized FROM join expression such as
// `FROM (a CROSS JOIN b)` or `FROM ((a JOIN b ON true) JOIN c ON true)`.
func (c *sqlTableCollector) scanParenthesizedFrom(start, end int, visibleCTEs map[string]bool) error {
	next := skipRelationModifiers(c.tokens, start, end)
	if next >= end {
		return nil
	}
	if c.tokens[next] == "(" {
		closeIdx := findMatchingParen(c.tokens, next, end)
		if closeIdx < 0 {
			return fmt.Errorf("unbalanced parentheses")
		}
		if isSubqueryStart(c.tokens, next+1, closeIdx) {
			if err := c.scanQuery(next+1, closeIdx, visibleCTEs, false); err != nil {
				return err
			}
		} else {
			if err := c.scanParenthesizedFrom(next+1, closeIdx, visibleCTEs); err != nil {
				return err
			}
		}
		return c.scanQuery(closeIdx+1, end, visibleCTEs, true)
	}
	c.addTableIfNotCTE(next, visibleCTEs)
	return c.scanQuery(next+1, end, visibleCTEs, true)
}

func (c *sqlTableCollector) parseWithClause(start, end int, visibleCTEs map[string]bool) (int, error) {
	j := start
	recursive := false
	if j < end && isKeyword(c.tokens[j], "recursive") {
		recursive = true
		j++
	}

	for j < end {
		name := pgNormalizeIdentifier(c.tokens[j])
		if name == "" {
			break
		}
		j++

		// Optional CTE column list: cte_name (col1, col2) AS (...)
		if j < end && c.tokens[j] == "(" {
			c.cteColParenIdx[j] = true
			colClose := findMatchingParen(c.tokens, j, end)
			if colClose < 0 {
				return j, fmt.Errorf("unbalanced parentheses")
			}
			j = colClose + 1
		}

		if j >= end || !isKeyword(c.tokens[j], "as") {
			break
		}
		j++

		// Optional [NOT] MATERIALIZED
		if j < end && isKeyword(c.tokens[j], "not") {
			j++
		}
		if j < end && isKeyword(c.tokens[j], "materialized") {
			j++
		}

		if j >= end || c.tokens[j] != "(" {
			break
		}
		closeIdx := findMatchingParen(c.tokens, j, end)
		if closeIdx < 0 {
			return j, fmt.Errorf("unbalanced parentheses")
		}

		c.ctes = append(c.ctes, name)

		// Scan CTE body strictly BEFORE adding name to visibleCTEs so a CTE
		// cannot shadow a real table inside its own definition or via forward
		// references. For WITH RECURSIVE, self-reference is only allowed in the
		// recursive term after a top-level UNION.
		if recursive {
			unionIdx := findTopLevelUnion(c.tokens, j+1, closeIdx)
			if unionIdx >= 0 {
				if err := c.scanQuery(j+1, unionIdx, visibleCTEs, false); err != nil {
					return j, err
				}
				recCTEs := cloneStringBoolMap(visibleCTEs)
				recCTEs[name] = true
				if err := c.scanQuery(unionIdx+1, closeIdx, recCTEs, false); err != nil {
					return j, err
				}
			} else {
				if err := c.scanQuery(j+1, closeIdx, visibleCTEs, false); err != nil {
					return j, err
				}
			}
		} else {
			if err := c.scanQuery(j+1, closeIdx, visibleCTEs, false); err != nil {
				return j, err
			}
		}

		visibleCTEs[name] = true
		j = closeIdx + 1
		if j < end && c.tokens[j] == "," {
			j++
			continue
		}
		break
	}

	return j, nil
}

func findTopLevelUnion(tokens []string, start, end int) int {
	depth := 0
	for i := start; i < end; i++ {
		switch tokens[i] {
		case "(":
			depth++
		case ")":
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && isKeyword(tokens[i], "union") {
				return i
			}
		}
	}
	return -1
}

func findMatchingParen(tokens []string, openIdx, end int) int {
	if openIdx >= end || tokens[openIdx] != "(" {
		return -1
	}
	depth := 0
	for i := openIdx; i < end; i++ {
		switch tokens[i] {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isSubqueryStart(tokens []string, start, end int) bool {
	i := start
	for i < end && tokens[i] == "(" {
		i++
	}
	if i >= end {
		return false
	}
	return isKeyword(tokens[i], "select") ||
		isKeyword(tokens[i], "with") ||
		isKeyword(tokens[i], "values") ||
		isKeyword(tokens[i], "table")
}

func skipRelationModifiers(tokens []string, index, end int) int {
	for index < end && (isKeyword(tokens[index], "lateral") || isKeyword(tokens[index], "only")) {
		index++
	}
	return index
}

func cloneStringBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	maps.Copy(out, src)
	return out
}

func relationNameAt(tokens []string, index int) string {
	index = skipRelationModifiers(tokens, index, len(tokens))
	if index >= len(tokens) || tokens[index] == "(" {
		return ""
	}
	name := pgNormalizeIdentifier(tokens[index])
	if name == "" || endsFromClause(name) {
		return ""
	}
	return name
}

func endsFromClause(token string) bool {
	switch pgFoldASCII(token) {
	case "where", "group", "having", "order", "limit", "offset", "fetch", "union", "intersect", "except", "window", "returning", "for":
		return true
	default:
		return false
	}
}

func unsafeSQLKeywords(tokens []string) []string {
	unsafeSet := map[string]bool{
		"alter":      true,
		"analyze":    true,
		"begin":      true,
		"call":       true,
		"cluster":    true,
		"commit":     true,
		"copy":       true,
		"create":     true,
		"deallocate": true,
		"delete":     true,
		"discard":    true,
		"do":         true,
		"drop":       true,
		"execute":    true,
		"grant":      true,
		"insert":     true,
		"listen":     true,
		"load":       true,
		"lock":       true,
		"merge":      true,
		"notify":     true,
		"prepare":    true,
		"refresh":    true,
		"release":    true,
		"reset":      true,
		"revoke":     true,
		"rollback":   true,
		"savepoint":  true,
		"set":        true,
		"show":       true,
		"truncate":   true,
		"uescape":    true,
		"unlisten":   true,
		"update":     true,
		"vacuum":     true,
	}
	seen := map[string]bool{}
	var out []string
	for _, token := range tokens {
		key := pgFoldASCII(token)
		if unsafeSet[key] && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// sqlSyntaxKeywordsBeforeParen are SQL clause keywords and built-in type names
// that legitimately precede '(' without being function invocations.
var sqlSyntaxKeywordsBeforeParen = map[string]bool{
	"all": true, "and": true, "any": true, "array": true, "as": true,
	"between": true, "bigint": true, "bit": true, "bool": true, "boolean": true, "by": true,
	"case": true, "cast": true, "char": true, "character": true, "coalesce": true,
	"cross": true, "cube": true, "date": true, "decimal": true, "distinct": true, "double": true,
	"else": true, "except": true, "exists": true, "extract": true,
	"fetch": true, "filter": true, "float": true, "from": true, "full": true,
	"geography": true, "geometry": true, "greatest": true, "group": true, "grouping": true,
	"having": true, "ilike": true, "in": true, "inner": true, "int": true, "integer": true,
	"intersect": true, "interval": true, "into": true, "is": true,
	"join": true, "json": true, "jsonb": true,
	"lateral": true, "least": true, "left": true, "like": true, "limit": true,
	"materialized": true, "natural": true, "not": true, "nullif": true, "numeric": true,
	"offset": true, "on": true, "only": true, "or": true, "order": true, "outer": true, "over": true, "overlay": true,
	"partition": true, "position": true, "precision": true,
	"returns": true, "right": true, "rollup": true, "row": true,
	"select": true, "sets": true, "similar": true, "smallint": true, "some": true, "substring": true,
	"table": true, "text": true, "then": true, "time": true, "timestamp": true, "timestamptz": true,
	"treat": true, "trim": true,
	"union": true, "using": true, "uuid": true,
	"values": true, "varchar": true, "varying": true,
	"when": true, "where": true, "window": true, "with": true, "within": true,
}

// allowedSQLFunctions is an explicit allowlist of safe, read-only analytical
// SQL functions. Any function call not listed here (including set_config,
// ts_stat, ts_rewrite, *_to_xml*, pg_*, lo_*, dblink*, and custom SECURITY
// DEFINER helpers) is rejected by default.
var allowedSQLFunctions = map[string]bool{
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

func disallowedSQLFunctions(tokens []string, cteColParenIdx map[int]bool) []string {
	niladicUnsafe := map[string]bool{
		"current_catalog": true,
		"current_schema":  true,
		"current_role":    true,
		"current_user":    true,
		"session_user":    true,
	}

	seen := map[string]bool{}
	var out []string
	record := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}

	for i, token := range tokens {
		norm := pgNormalizeIdentifier(token)
		if niladicUnsafe[norm] {
			record(norm)
			continue
		}
		if i+1 >= len(tokens) || tokens[i+1] != "(" {
			continue
		}
		if cteColParenIdx[i+1] {
			continue
		}
		if token == "(" || token == ")" || token == "," || (len(token) == 1 && isSQLOperatorPunct(token[0])) {
			continue
		}
		// Reject any quoted or schema-qualified function invocation outright so
		// identifier-escape or catalog-prefix tricks can never slip past.
		if strings.ContainsRune(token, '"') || strings.ContainsRune(token, '.') {
			record(token)
			continue
		}
		fn := pgFoldASCII(token)
		if sqlSyntaxKeywordsBeforeParen[fn] || allowedSQLFunctions[fn] {
			continue
		}
		record(fn)
	}
	return out
}

func tokenizeSQL(sql string) ([]string, bool, error) {
	var tokens []string
	var b strings.Builder
	multi := false

	flush := func() {
		if b.Len() == 0 {
			return
		}
		tokens = append(tokens, b.String())
		b.Reset()
	}

	for i := 0; i < len(sql); {
		ch := sql[i]

		// Line comment: -- ... (\n or \r; PostgreSQL terminates line comments on CR too).
		if ch == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			flush()
			i += 2
			for i < len(sql) && sql[i] != '\n' && sql[i] != '\r' {
				i++
			}
			continue
		}

		// Block comment (PostgreSQL supports nesting): /* ... /* ... */ ... */
		if ch == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			flush()
			i += 2
			commentDepth := 1
			for i < len(sql) && commentDepth > 0 {
				if i+1 < len(sql) && sql[i] == '/' && sql[i+1] == '*' {
					commentDepth++
					i += 2
					continue
				}
				if i+1 < len(sql) && sql[i] == '*' && sql[i+1] == '/' {
					commentDepth--
					i += 2
					continue
				}
				i++
			}
			if commentDepth != 0 {
				return nil, false, fmt.Errorf("unterminated block comment")
			}
			continue
		}

		// Reject Unicode-escaped quoted identifiers U&"..." (e.g. U&"set\005fconfig")
		// and preserve U&'...' unicode string literal prefix before operator handling.
		if ch == '&' && b.Len() == 1 && (b.String() == "U" || b.String() == "u") && i+1 < len(sql) {
			if sql[i+1] == '"' {
				return nil, false, fmt.Errorf("unicode-escaped quoted identifiers are not allowed")
			}
			if sql[i+1] == '\'' {
				b.WriteByte('&')
				i++
				continue
			}
		}

		// Double-quoted identifier: "..." (with "" escapes).
		// Keeps schema.table attached when preceded or followed by '.'.
		if ch == '"' {
			keepAttached := b.Len() > 0 && b.String()[b.Len()-1] == '.'
			if !keepAttached {
				flush()
			}
			b.WriteByte('"')
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == '"' {
					if i+1 < len(sql) && sql[i+1] == '"' {
						b.WriteString(`""`)
						i += 2
						continue
					}
					b.WriteByte('"')
					i++
					closed = true
					break
				}
				b.WriteByte(sql[i])
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unterminated quoted identifier")
			}
			if i >= len(sql) || sql[i] != '.' {
				flush()
			}
			continue
		}

		// Single-quoted string literal (standard '...', E'...', B'...', X'...', N'...', U&'...').
		if ch == '\'' {
			prefix := b.String()
			isEscape := len(prefix) == 1 && (prefix == "E" || prefix == "e")
			isTypedPrefix := isEscape ||
				(len(prefix) == 1 && (prefix == "B" || prefix == "b" || prefix == "X" || prefix == "x" || prefix == "N" || prefix == "n")) ||
				strings.EqualFold(prefix, "U&")
			if isTypedPrefix {
				b.Reset()
			} else {
				flush()
			}
			i++
			closed := false
			for i < len(sql) {
				if isEscape && sql[i] == '\\' {
					if i+1 >= len(sql) {
						return nil, false, fmt.Errorf("unterminated string literal")
					}
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < len(sql) && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unterminated string literal")
			}
			continue
		}

		// Dollar-quoted string: $$...$$ or $tag$...$tag$.
		// Only valid when NOT continuing an identifier (b.Len() == 0).
		if ch == '$' && b.Len() == 0 {
			if tag, ok := parseDollarQuoteTag(sql, i); ok {
				restStart := i + len(tag)
				endOffset := strings.Index(sql[restStart:], tag)
				if endOffset < 0 {
					return nil, false, fmt.Errorf("unterminated dollar quote")
				}
				i = restStart + endOffset + len(tag)
				continue
			}
		}

		if ch == ';' {
			flush()
			multi = true
			i++
			continue
		}

		if ch == '(' || ch == ')' || ch == ',' {
			flush()
			tokens = append(tokens, string(ch))
			i++
			continue
		}

		if isSQLOperatorPunct(ch) {
			flush()
			tokens = append(tokens, string(ch))
			i++
			continue
		}

		r, width := utf8.DecodeRuneInString(sql[i:])
		if unicode.IsSpace(r) {
			flush()
			i += width
			continue
		}

		b.WriteString(sql[i : i+width])
		i += width
	}
	flush()
	return tokens, multi, nil
}

func parseDollarQuoteTag(sql string, pos int) (string, bool) {
	if pos >= len(sql) || sql[pos] != '$' {
		return "", false
	}
	if pos+1 < len(sql) && sql[pos+1] == '$' {
		return "$$", true
	}
	if pos+1 >= len(sql) {
		return "", false
	}
	first := sql[pos+1]
	if !isDollarTagStartByte(first) {
		return "", false
	}
	j := pos + 2
	for j < len(sql) && isDollarTagContByte(sql[j]) {
		j++
	}
	if j < len(sql) && sql[j] == '$' {
		return sql[pos : j+1], true
	}
	return "", false
}

func isDollarTagStartByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_' || b >= 0x80
}

func isDollarTagContByte(b byte) bool {
	return isDollarTagStartByte(b) || (b >= '0' && b <= '9')
}

func isSQLOperatorPunct(ch byte) bool {
	switch ch {
	case '+', '-', '*', '/', '=', '<', '>', '!', '|', '&', '^', '%', '~', '@', '#', ':', '?', '[', ']':
		return true
	default:
		return false
	}
}

func isKeyword(token, keyword string) bool {
	return pgFoldASCII(token) == keyword
}

// pgFoldASCII mirrors PostgreSQL's downcase_identifier: folds only ASCII A-Z
// to a-z and leaves all non-ASCII runes (such as U+212A Kelvin) untouched.
func pgFoldASCII(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte(c + ('a' - 'A'))
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// pgNormalizeIdentifier normalizes an SQL identifier the way PostgreSQL does:
// unquoted parts fold ASCII A-Z -> a-z; double-quoted parts preserve exact case
// and unescape doubled quotes ("").
func pgNormalizeIdentifier(token string) string {
	token = strings.TrimSpace(token)
	if token == "" || token == "(" || token == ")" || token == "," {
		return ""
	}
	if len(token) == 1 && isSQLOperatorPunct(token[0]) {
		return ""
	}
	var parts []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(token); i++ {
		ch := token[i]
		if ch == '"' {
			if inQuote && i+1 < len(token) && token[i+1] == '"' {
				cur.WriteByte('"')
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if ch == '.' && !inQuote {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		if !inQuote && ch >= 'A' && ch <= 'Z' {
			cur.WriteByte(ch + ('a' - 'A'))
		} else {
			cur.WriteByte(ch)
		}
	}
	parts = append(parts, cur.String())
	return strings.Join(parts, ".")
}
