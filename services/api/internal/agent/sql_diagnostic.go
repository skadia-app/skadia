package agent

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// SQL diagnostics are safe for the model. Never include SQL, identifiers,
// server messages or information about whether a rejected source exists.
type sqlFailure string

const (
	ErrSQLArguments sqlFailure = "sql_arguments"
	sqlSource       sqlFailure = "sql_source"
	sqlCatalog      sqlFailure = "sql_catalog"
	sqlField        sqlFailure = "sql_field"
	sqlGrouping     sqlFailure = "sql_grouping"
	sqlOperation    sqlFailure = "sql_operation"
	sqlStatement    sqlFailure = "sql_statement"
	sqlTimeout      sqlFailure = "timeout"
	// sqlColumnNames is reported as sql_field with a hint of its own.
	sqlColumnNames sqlFailure = "sql_column_names"
)

func (e sqlFailure) Error() string {
	switch e {
	case ErrSQLArguments:
		return "Supply a non-empty SQL string in the sql argument."
	case sqlSource:
		return "Unknown or unavailable source. Use a documented source or a dedicated tool."
	case sqlCatalog:
		return "System catalogs are unavailable. Use the supplied schema."
	case sqlField:
		return "Invalid column. Check the field name and its table."
	case sqlGrouping:
		return "Invalid grouping. Name every column that is not inside an aggregate in GROUP BY, also next to an id, and use aggregates only in SELECT, HAVING and ORDER BY."
	case sqlColumnNames:
		return "Choose a unique name for every result column."
	case sqlOperation:
		return "Operation not allowed. Use a read-only SELECT on permitted data."
	case sqlStatement:
		return "Check the syntax and send one query without a trailing semicolon."
	case sqlTimeout:
		return "The query timed out or was cancelled. Try a narrower query."
	default:
		return "The query failed."
	}
}

// SQLDiagnostic returns a fixed reason and hint and whether this attempt
// counts toward the current message's SQL failure limit.
func SQLDiagnostic(err error) (code, hint string, deterministic bool) {
	if errors.Is(err, context.DeadlineExceeded) {
		return string(sqlTimeout), sqlTimeout.Error(), false
	}
	failure, ok := errors.AsType[sqlFailure](err)
	if !ok {
		return "", "", false
	}
	reason := failure
	if failure == sqlColumnNames {
		reason = sqlField
	}
	return string(reason), failure.Error(), failure != sqlTimeout
}

// Classify only errors from executing the supplied query. The same SQLSTATE
// during setup or audit persistence says nothing about the query.
func sqlQueryError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "42703", "42702": // undefined or ambiguous column
			return sqlField
		case "42803": // ungrouped column or misplaced aggregate
			return sqlGrouping
		case "42P01": // undefined table
			return sqlSource
		case "42601": // syntax error
			return sqlStatement
		case "57014": // query cancelled, including statement timeout
			return sqlTimeout
		}
	}
	return err
}
