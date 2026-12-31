package dbrole

import (
	"strings"
	"testing"
)

func TestForDatabase(t *testing.T) {
	if got := ForDatabase(Tiles, "skadia"); got != "skadia_tiles_skadia" {
		t.Errorf("default Compose tile role = %q", got)
	}
	names := map[string]bool{}
	for _, database := range []string{
		"skadia", "Skadia", "skadia_test_abcdef123456", "test's \"db\"", "münchen",
		strings.Repeat("x", 46), strings.Repeat("x", 47), strings.Repeat("x", 62) + "b",
		strings.Repeat("x", 62) + "a", "_" + strings.Repeat("a", 40),
	} {
		for _, base := range []string{Tiles, Readonly, SQLAgent, Request, API, MapWork, ML} {
			name := ForDatabase(base, database)
			if len(name) > 63 || names[name] || name == base {
				t.Errorf("database %q yielded an invalid or duplicate role %q", database, name)
			}
			names[name] = true
		}
	}
}
