package migrate

import "testing"

func TestMigration_DeletedRecordings_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"deleted_recordings"}, "deleted_recordings")
}
