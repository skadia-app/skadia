package main

import (
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// installation is an empty installation with all migrations, for tests that
// need the instance to themselves.
var installation = testdb.NewPrepared(migrate.Run)

func TestMain(m *testing.M) {
	os.Exit(installation.Run(m, slices.Collect(maps.Values(modeDatabases))...))
}
