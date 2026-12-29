package osm

import (
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// installation is an empty installation with all migrations. The tests that
// replace tables or need them empty get a copy each.
var installation = testdb.NewPrepared(migrate.Run)

func TestMain(m *testing.M) { os.Exit(installation.Run(m)) }
