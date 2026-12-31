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

// SQLQuery is a free query in the one form that is checked, run and audited.
type SQLQuery struct {
	// Text is the supplied query after the corrections of autofixSQL.
	Text     string
	scan     sqlScan
	analysis SQLAnalysis
	err      error
}

// NewSQLQuery gives the same result for a query and for its own Text.
func NewSQLQuery(sql string) SQLQuery {
	q := SQLQuery{Text: autofixSQL(sql)}
	if q.scan, q.err = scanSQL(q.Text); q.err == nil {
		q.analysis, q.err = q.scan.analyze()
	}
	return q
}

// Tables lists the stored tables the query reads. It is empty for a query
// that cannot be read or that only computes values.
func (q SQLQuery) Tables() []string { return q.analysis.Tables }

// Hash identifies the query in the audit log and among failed attempts.
// It is empty when there is no query.
func (q SQLQuery) Hash() string {
	if q.Text == "" {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(q.Text)))
}

func SQLInputHash(args json.RawMessage) string {
	return NewSQLQuery(SQLArgument(args)).Hash()
}

// SQLInputMetadata binds both audit fields to the query that Validate sees.
func SQLInputMetadata(args json.RawMessage) (hash string, tables []string) {
	query := NewSQLQuery(SQLArgument(args))
	return query.Hash(), query.Tables()
}

// SQLHasTables distinguishes successful data reads from constant expressions.
func SQLHasTables(args json.RawMessage) bool {
	return len(NewSQLQuery(SQLArgument(args)).Tables()) != 0
}
