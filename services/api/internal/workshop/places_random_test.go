package workshop

import (
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// mountAccount records equipment with and without a layout of its own.
type mountAccount struct {
	t       *testing.T
	history []Operation
}

func (a *mountAccount) add(kind string, at time.Time, target Target, e Effects) {
	a.t.Helper()
	n := int64(len(a.history) + 1)
	a.history = append(a.history, mergeTestOp(a.t, n, fmt.Sprint(kind, n), at, kind, target, e))
}

func (a *mountAccount) identity(kind string, at time.Time, target Target, typeKey, template string) {
	a.t.Helper()
	d := LegacyDefinition(sharedAccountCatalog(), target, typeKey, "", nil)
	if layout, ok := gear.Schema.WorkshopCatalog().Templates[template]; ok {
		d.Template = &layout
	}
	a.add(kind, at, target, Effects{Identity: &Identity{Name: target.ID, TypeKey: typeKey, Condition: "used", Definition: d}})
}
