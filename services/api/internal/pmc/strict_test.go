package pmc

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func strictDB(t *testing.T, observers ...pgx.QueryTracer) *database.DB {
	t.Helper()
	pool, sw := strict.Open(t, observers...)
	return &database.DB{Pool: pool, Accounts: sw}
}
