package geonotice

import (
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// installation is an empty installation; each database test gets a copy.
var installation = testdb.NewPrepared(migrate.Run)

func TestMain(m *testing.M) { os.Exit(installation.Run(m)) }
