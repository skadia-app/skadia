package database

import (
	"strings"
	"testing"
)

func TestCheckServerLogins(t *testing.T) {
	const (
		owner  = "postgres://owner:one-secret@localhost/sample"
		server = "postgres://skadia_api_sample:two-secret@localhost/sample"
		maps   = "postgres://skadia_mapwork_sample:three-secret@localhost/sample"
	)
	for _, tc := range []struct{ name, owner, server, maps, want string }{
		{"complete", owner, server, maps, ""},
		{"owner unknown", "", server, maps, ""},
		{"short name", owner, strings.Replace(server, "_sample", "", 1), maps, "API_DATABASE_URL has to name the login skadia_api_sample"},
		{"swapped", owner, maps, server, "API_DATABASE_URL has to name the login skadia_api_sample"},
		{"other database", owner, server, strings.ReplaceAll(maps, "sample", "other"), "MAPWORK_DATABASE_URL names another database"},
		{"owner of another database", strings.Replace(owner, "sample", "other", 1), server, maps, "DATABASE_URL names another database"},
		{"no password", owner, server, strings.Replace(maps, ":three-secret", "", 1), "MAPWORK_DATABASE_URL has no password"},
		{"shared password", owner, server, strings.Replace(maps, "three", "two", 1), "API_DATABASE_URL and MAPWORK_DATABASE_URL need different passwords"},
		{"password of the owner", owner, strings.Replace(server, "two", "one", 1), maps, "API_DATABASE_URL and DATABASE_URL need different passwords"},
		{"invalid", owner, "postgres://skadia_api_sample:two-secret@localhost:port/sample", maps, "API_DATABASE_URL is not a valid database address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServerLogins(tc.owner, tc.server, tc.maps)
			if (err == nil) != (tc.want == "") || err != nil && (!strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret")) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
