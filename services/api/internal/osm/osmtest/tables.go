package osmtest

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// CheckImportTables requires each import table to occur exactly once,
// either in the caller's selection or among its explicit exceptions.
func CheckImportTables(t testing.TB, selected []string, except ...string) {
	t.Helper()
	var want []string
	for _, table := range osmtables.All() {
		want = append(want, table.Name)
	}
	got := slices.Concat(selected, except)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("selected tables plus exceptions = %v, want import tables %v", got, want)
	}
}
