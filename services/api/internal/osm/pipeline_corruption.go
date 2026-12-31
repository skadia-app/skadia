package osm

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// isCorruptionError returns true if the error indicates PostgreSQL data corruption
// (SQLSTATE class XX — Internal Error, e.g. XX001 "data_corrupted").
func isCorruptionError(err error) bool {
	if err == nil {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pgErr.Code, "XX")
	}
	return false
}

// corruptedRelationFileRe matches the data file a PostgreSQL corruption
// error names ("invalid page in block 7 of relation base/16384/24576").
// PostgreSQL 18 puts the file in quotes.
var corruptedRelationFileRe = regexp.MustCompile(`relation "?(?:base/\d+|pg_tblspc/(\d+)/[^/\s]+/\d+)/(\d+)`)

// relationFile is a data file named by a corruption error: the filenode in
// a tablespace (0 is the database's default tablespace).
type relationFile struct{ tablespace, filenode uint32 }

// extractCorruptedRelation reads from a corruption error what it can about
// the corrupted table without asking the database: the schema and table of
// the error fields, else the filenode of the named data file, else the
// table of a clearing step of regionUpdate ("clear <table>: ..."), which only
// touches public tables. Its loading steps ("import <table>: ...") read the
// staging table and write the public one, so they do not identify the
// corrupted table.
func extractCorruptedRelation(err error) (schema, table string, file relationFile) {
	if err == nil {
		return "", "", file
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.TableName != "" && pgErr.SchemaName != "" {
		return pgErr.SchemaName, pgErr.TableName, file
	}
	msg := err.Error()
	if m := corruptedRelationFileRe.FindStringSubmatch(msg); m != nil {
		n, convErr := strconv.ParseUint(m[2], 10, 32)
		var tbs uint64
		if m[1] != "" && convErr == nil {
			tbs, convErr = strconv.ParseUint(m[1], 10, 32)
		}
		if convErr == nil {
			return "", "", relationFile{tablespace: uint32(tbs), filenode: uint32(n)}
		}
	}
	if rest, ok := strings.CutPrefix(msg, "clear "); ok {
		if idx := strings.Index(rest, ":"); idx > 0 && validSchemaRe.MatchString(rest[:idx]) {
			return "public", rest[:idx], file
		}
	}
	return "", "", file
}

// identifyCorruptedRelation returns the schema and table a corruption error
// is about, or empty strings when it cannot tell. A data file is resolved
// through the catalog; a corrupted index stands for its table.
func identifyCorruptedRelation(ctx context.Context, pool *pgxpool.Pool, err error) (schema, table string) {
	schema, table, file := extractCorruptedRelation(err)
	if file.filenode == 0 {
		return schema, table
	}
	if qErr := pool.QueryRow(ctx, `
		SELECT n.nspname, t.relname
		FROM pg_class c
		LEFT JOIN pg_index i ON i.indexrelid = c.oid
		JOIN pg_class t ON t.oid = COALESCE(i.indrelid, c.oid)
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE c.oid = pg_filenode_relation($1::oid, $2::oid)`, file.tablespace, file.filenode).Scan(&schema, &table); qErr != nil {
		slog.Warn("osm import: corrupted data file not resolved", "tablespace", file.tablespace, "filenode", file.filenode, "error", qErr)
		return "", ""
	}
	return schema, table
}
