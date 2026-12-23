package migrations_test

import "testing"

func TestMigration_SegmentEffortZoneChecks_OnlyTheTableOwnerReads(t *testing.T) {
	checkOnlyTheTableOwnerReads(t, "segment_effort_zone_checks")
}
