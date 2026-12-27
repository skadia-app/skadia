package testdb

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Querier is the query subset the chunk lookups need.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Chunk is one chunk of a hypertable. Its compressed batches are stored in a
// table of their own.
type Chunk struct {
	Table, Name           string // quoted with schema, plain name
	BatchTable, BatchName string // same for the compressed batches, empty without them
	Start, End            time.Time
	Partial               bool // compressed, with further rows outside the batches
}

// Contains reports whether rows of that time are stored in the chunk.
func (c Chunk) Contains(at time.Time) bool {
	return !at.Before(c.Start) && at.Before(c.End)
}

// Overlaps reports whether the chunk covers a part of lo..hi.
func (c Chunk) Overlaps(lo, hi time.Time) bool {
	return c.Start.Before(hi) && c.End.After(lo)
}

// Chunks lists the chunks of a hypertable in schema public by time.
//
// Tests that need the status of a chunk or its compressed table go through this
// function. The columns of _timescaledb_catalog.chunk differ between TimescaleDB
// versions; the internals read here were checked with 2.25 and 2.32. Status bit
// 8 marks a partially compressed chunk.
func Chunks(t testing.TB, ctx context.Context, q Querier, hypertable string) []Chunk {
	t.Helper()
	rows, err := q.Query(ctx, `
		SELECT format('%I.%I', i.chunk_schema, i.chunk_name), i.chunk_name::text,
		       COALESCE(quote_ident(bn.nspname) || '.' || quote_ident(b.relname), ''), COALESCE(b.relname::text, ''),
		       i.range_start, i.range_end,
		       _timescaledb_functions.chunk_status(r.oid::regclass) & 8 = 8
		FROM timescaledb_information.chunks i
		JOIN pg_namespace n ON n.nspname = i.chunk_schema
		JOIN pg_class r ON r.relnamespace = n.oid AND r.relname = i.chunk_name
		LEFT JOIN _timescaledb_catalog.compression_settings s ON s.relid = r.oid
		LEFT JOIN pg_class b ON b.oid = s.compress_relid
		LEFT JOIN pg_namespace bn ON bn.oid = b.relnamespace
		WHERE i.hypertable_schema = 'public' AND i.hypertable_name = $1
		ORDER BY i.range_start`, hypertable)
	if err != nil {
		t.Fatalf("list %s chunks: %v", hypertable, err)
	}
	chunks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Chunk])
	if err != nil {
		t.Fatalf("list %s chunks: %v", hypertable, err)
	}
	return chunks
}
