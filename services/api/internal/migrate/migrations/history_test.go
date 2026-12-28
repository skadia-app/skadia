package migrations_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// Historical migrations replay DDL and compare the exact grants at their
// boundaries. Undo the generated layer once in a separate database.
// The runner package exercises the installed rules and their upgrade path.
func TestMain(m *testing.M) {
	os.Exit(testdb.RunInDatabase(m, func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := migrate.Run(ctx, pool); err != nil {
			return err
		}
		return testdb.UndoAccountRules(ctx, pool, ".")
	}))
}
