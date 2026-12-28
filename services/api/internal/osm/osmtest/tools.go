package osmtest

import (
	"os"
	"os/exec"
	"testing"
)

// RequireTools skips the test unless all command line tools are installed.
func RequireTools(t testing.TB, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			SkipOrFail(t, err)
		}
	}
}

// SkipOrFail skips a test whose external requirements are not met. With
// SKADIA_REQUIRE_OSM_TOOLS=1, set where the tools must be present, it fails
// the test instead, so a missing tool cannot go unnoticed.
func SkipOrFail(t testing.TB, reason any) {
	t.Helper()
	if os.Getenv("SKADIA_REQUIRE_OSM_TOOLS") == "1" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}
