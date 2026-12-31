package agent

import (
	"slices"
	"strings"
)

// sqlEdit replaces sql[start:end]; start == end inserts.
type sqlEdit struct {
	start, end int
	text       string
}

// autofixSQL corrects two known mistakes. It works on the words of the query,
// so that values, comments and quoted names stay as they are, and it leaves
// its own result unchanged. A query it cannot read stays as it is.
func autofixSQL(sql string) string {
	scan, err := scanSQL(sql)
	if err != nil {
		return sql
	}
	edits := append(roundEdits(scan), elevationEdits(scan)...)
	if len(edits) == 0 {
		return sql
	}
	slices.SortStableFunc(edits, func(a, b sqlEdit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return a.end - b.end
	})
	var fixed strings.Builder
	at := 0
	for _, edit := range edits {
		fixed.WriteString(sql[at:edit.start])
		fixed.WriteString(edit.text)
		at = edit.end
	}
	fixed.WriteString(sql[at:])
	return fixed.String()
}

// roundEdits casts the value of ROUND(value, digits) to numeric. PostgreSQL
// rounds other numbers only without a number of digits.
func roundEdits(scan sqlScan) []sqlEdit {
	tokens := scan.words()
	var edits []sqlEdit
	for i := range tokens {
		if !isKeyword(tokens[i], "round") || i+1 >= len(tokens) || tokens[i+1] != "(" {
			continue
		}
		closing := findMatchingParen(tokens, i+1, len(tokens))
		comma := closing - 2
		if comma <= i+2 || tokens[comma] != "," || strings.Trim(tokens[comma+1], "0123456789") != "" {
			continue
		}
		if castToNumeric(tokens[i+2 : comma]) {
			continue
		}
		open, end := scan.tokens[i+1].end, scan.tokens[comma].start
		edits = append(edits, sqlEdit{open, open, "("}, sqlEdit{end, end, ")::numeric"})
	}
	return edits
}

func castToNumeric(tokens []string) bool {
	for i := 2; i < len(tokens); i++ {
		if tokens[i-2] == ":" && tokens[i-1] == ":" && isKeyword(tokens[i], "numeric") {
			return true
		}
	}
	return false
}

// elevationEdits replaces the column elevation, which activity_geo_tags does
// not have, by the elevation that place queries use. Only the three usual
// aliases count, and only if every use of the name in the query stands for
// activity_geo_tags itself.
func elevationEdits(scan sqlScan) []sqlEdit {
	var edits []sqlEdit
	var sources *sqlTableCollector
	tokens := scan.words()
	for i, token := range tokens {
		alias, column, ok := strings.Cut(token, ".")
		if !ok || column != "elevation" || alias != "ag" && alias != "agt" && alias != "gt" {
			continue
		}
		if sources == nil {
			var err error
			if sources, err = extractTablesAndCTEs(tokens); err != nil {
				return nil
			}
		}
		if sources.tableIdx[i] || !sources.onlyNames(alias, "activity_geo_tags") {
			continue
		}
		value := "COALESCE(" + alias + ".ele, " + alias + ".ele_m)"
		if isWholeSelectItem(tokens, i) {
			value += " AS elevation"
		}
		edits = append(edits, sqlEdit{scan.tokens[i].start, scan.tokens[i].end, value})
	}
	return edits
}

// onlyNames reports whether alias is given to table and to nothing else.
func (c *sqlTableCollector) onlyNames(alias, table string) bool {
	if slices.Contains(c.ctes, table) {
		return false
	}
	named := false
	for i, token := range c.tokens {
		if pgNormalizeIdentifier(token) != alias {
			continue
		}
		source := i - 1
		if source > 0 && isKeyword(c.tokens[source], "as") {
			source--
		}
		if source < 0 || !c.tableIdx[source] || pgNormalizeIdentifier(c.tokens[source]) != table ||
			i+1 < len(c.tokens) && c.tokens[i+1] == "(" {
			return false
		}
		named = true
	}
	return named
}

// isWholeSelectItem reports whether the word at index is a complete, unnamed
// entry of a SELECT list. Such an entry gives the result column its name.
func isWholeSelectItem(tokens []string, index int) bool {
	if next := index + 1; next < len(tokens) && tokens[next] != "," && tokens[next] != ")" &&
		!isKeyword(tokens[next], "from") && !endsFromClause(tokens[next]) {
		return false
	}
	depth := 0
	first := true // no other word of the same entry seen so far
	for i := index - 1; i >= 0; i-- {
		switch token := pgFoldASCII(tokens[i]); {
		case token == ")" || token == "]":
			depth++
		case (token == "(" || token == "[") && depth == 0:
			return false
		case token == "(" || token == "[":
			depth--
			continue
		}
		if depth > 0 {
			continue
		}
		switch token := pgFoldASCII(tokens[i]); {
		case token == "select":
			return true
		case token == ",":
			first = false
		case !first:
			if token == "from" || endsFromClause(token) {
				return false
			}
		case token != "distinct" && token != "all" && token != "on":
			return false
		}
	}
	return false
}
