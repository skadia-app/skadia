package workshop

import (
	"sync"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

var sharedAccountCatalog = sync.OnceValue(func() gear.AccountCatalog { return gear.NewAccountCatalog(gear.Schema) })
