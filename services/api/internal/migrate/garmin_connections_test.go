package migrate

import "testing"

func TestMigration_GarminConnections_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"garmin_connections", "garmin_fetch"}, "garmin_connections", "garmin_entries")
}
