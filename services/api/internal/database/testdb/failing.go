package testdb

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FailQueries is a pgx tracer that lets every Query, QueryRow and Exec whose
// statement contains its text end with context.Canceled, while the context of
// the caller stays alive. Batches and copies are not affected.
type FailQueries string

func (text FailQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, string(text)) {
		return ctx
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (FailQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// OpenFailing is Open with a pool on which the statements containing text fail
// (FailQueries). All others work.
func OpenFailing(t testing.TB, text string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("testdb.OpenFailing: %v", err)
	}
	cfg.ConnConfig.Tracer = FailQueries(text)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("testdb.OpenFailing: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}
