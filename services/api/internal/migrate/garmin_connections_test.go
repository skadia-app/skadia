package migrate

import "testing"

func TestMigration_GarminConnections_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"garmin_connections", "garmin_fetch", "garmin_health", "garmin_day_requests"}, "garmin_connections", "garmin_entries", "garmin_health")
}

func TestMigration_GarminHealth_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"garmin_health"}, "garmin_health")
}
