package extproc

import (
	"os"
	"regexp"
	"slices"
	"strings"
)

// credential matches the variables that hold a secret of this server, or the
// path of a file with one, by the endings of their names. Connection URLs
// count because they may carry a password. No tool started here needs such a
// variable: gdal_translate reads some, but only for remote data, and it gets
// local files; osm2pgsql and psql get the address of the database as an
// argument and read the rest from the variables of libpq.
var credential = regexp.MustCompile(`(?:^|_)(?:SECRET|PASSWORD|TOKEN|KEY|KEY_PREVIOUS|DATABASE_URL|NATS_URL)(?:_FILE)?$`)

// libpq matches the variables of the PostgreSQL client library (PGHOST,
// PGPASSWORD, PGOPTIONS, …).
var libpq = regexp.MustCompile(`^PG[A-Z]`)

// environment is the only place that decides what a tool sees of this
// server's environment: everything but the names credential matches, so that
// search path, home and temporary directory, time zone, proxy (with a password
// in its address, if it has one), driver and runtime options reach it
// unchanged. The libpq variables go only to a tool that opens the
// database.
func environment(database bool) []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		if libpq.MatchString(name) {
			return !database
		}
		return credential.MatchString(name)
	})
}
