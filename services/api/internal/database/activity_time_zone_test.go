package database

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Browsers report and offer many zones under an older name, which the zone
// files of a host often lack.
func TestCheckTimeZone(t *testing.T) {
	pool := testdb.Open(t)
	t.Setenv("GOROOT", t.TempDir())
	for _, zone := range []string{
		"UTC", "Europe/Berlin", "Asia/Kolkata", "Asia/Calcutta", "Europe/Kiev", "Asia/Saigon", "Asia/Katmandu",
		"Asia/Rangoon", "America/Buenos_Aires", "America/Cordoba", "America/Indianapolis", "America/Louisville", "America/Godthab",
	} {
		if err := CheckTimeZone(t.Context(), pool, zone); err != nil {
			t.Errorf("%s: %v", zone, err)
		}
	}
	for _, zone := range []string{"", "Local", "localtime", "posixrules", "Mars/Base", "+02:00", "UTC+3", "Foo+3"} {
		if err := CheckTimeZone(t.Context(), pool, zone); !errors.Is(err, ErrUnknownTimeZone) {
			t.Errorf("%q: %v, want ErrUnknownTimeZone", zone, err)
		}
	}
}

// The database alone would accept "Foo+3" as a zone of its own making.
func TestKnowsTimeZone(t *testing.T) {
	pool := testdb.Open(t)
	for zone, want := range map[string]bool{
		"Europe/Berlin": true, "Asia/Calcutta": true, "+05:30": true, "UTC-03:00": true,
		"Foo+3": false, "localtime": false, "Local": false, "Mars/Base": false, "": false, "+15:00": false,
	} {
		if got, err := KnowsTimeZone(t.Context(), pool, zone); err != nil || got != want {
			t.Errorf("%q: %t, %v; want %t", zone, got, err, want)
		}
	}
}
