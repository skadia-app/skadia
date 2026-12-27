package accesssql

import (
	"go/build"
	"strings"
	"testing"
)

func TestPredicateImports(t *testing.T) {
	ctx := build.Default
	ctx.UseAllFiles = true
	pkg, err := ctx.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range pkg.Imports {
		if strings.HasPrefix(path, "github.com/skadia-app/skadia/services/api/") {
			t.Errorf("query and migration predicates must be independent of application packages, found %s", path)
		}
	}
}
