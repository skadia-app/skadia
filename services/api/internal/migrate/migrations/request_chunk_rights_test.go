package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// requestChunks returns the chunks and other child tables of parents, which
// are names of tables in the public schema.
func requestChunks(t *testing.T, tx pgx.Tx, parents []string) []string {
	t.Helper()
	return testdb.ChunkNames(t, tx, parents, nil)
}

// requestChunkRights returns the children of parents on which the request
// role holds any right, directly, through PUBLIC or through another role. A
// migration that grants on a hypertable must leave this list empty.
func requestChunkRights(t *testing.T, tx pgx.Tx, parents []string) []string {
	t.Helper()
	return testdb.ChunkNames(t, tx, parents, []string{dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)})
}
