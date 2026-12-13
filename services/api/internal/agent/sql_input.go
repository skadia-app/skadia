package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// SQLArgument reads the exact schema key. Missing or invalid input must
// never produce a reusable hash.
func SQLArgument(args json.RawMessage) string {
	var fields map[string]json.RawMessage
	var sql string
	if json.Unmarshal(args, &fields) != nil || json.Unmarshal(fields["sql"], &sql) != nil || strings.TrimSpace(sql) == "" {
		return ""
	}
	return sql
}

func sqlHash(sql string) string {
	if sql == "" {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(sql)))
}

func SQLInputHash(args json.RawMessage) string {
	return sqlHash(AutofixSQL(SQLArgument(args)))
}

// SQLInputMetadata binds both audit fields to the query seen by ValidateSQL.
func SQLInputMetadata(args json.RawMessage) (hash string, tables []string) {
	sql := AutofixSQL(SQLArgument(args))
	analysis, _ := AnalyzeSQL(sql)
	return sqlHash(sql), analysis.Tables
}

// SQLHasTables distinguishes successful data reads from constant expressions.
func SQLHasTables(args json.RawMessage) bool {
	_, tables := SQLInputMetadata(args)
	return len(tables) != 0
}
