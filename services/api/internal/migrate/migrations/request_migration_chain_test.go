package migrations_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// requestMigrationChain lists, oldest first, the migrations that must be
// taken back before the request rules of the first one can be: they give the
// request role rights or rules, or build on a view that does. A migration
// that does so goes at the end of this list; tests that return to an earlier
// state then take it back as well.
var requestMigrationChain = []string{
	"activity_request_rules", "activity_detail_stream", "enrichment_status_errors", "activity_title_settings",
	"activity_measurement_reads", "activity_gear_removals", "activity_zone_profile", "best_effort_request_rules",
	"activity_recordings_view", "activity_lift_reads", "workout_request_reads", "notification_request_reads",
	"counted_activities_view", "summits_of_counting_activities", "deleted_account_segments", "contribution_outings",
	"stored_analytics_request_reads", "request_account_scope", "request_account_profile", "route_request_reads",
	"push_device_request_rules", "share_view_grants", "health_request_reads", seriesTopic,
	"activity_sport_changes", "assistant_title_preferences",
}

// requestMigrationsFrom returns the chain from topic on, oldest first, and
// fails when the chain does not follow the order of the migration files.
func requestMigrationsFrom(t *testing.T, topic string) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, chained := range requestMigrationChain {
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), "_"+chained+".up.sql") {
				files = append(files, entry.Name())
			}
		}
	}
	if len(files) != len(requestMigrationChain) || !slices.IsSorted(files) {
		t.Fatalf("requestMigrationChain must name existing migrations in the order of their files, got %v", files)
	}
	from := slices.Index(requestMigrationChain, topic)
	if from < 0 {
		t.Fatalf("%q is not in requestMigrationChain", topic)
	}
	return requestMigrationChain[from:]
}

// rollBackLaterRequestMigrations takes back, newest first, the migrations of
// the chain that follow topic.
func rollBackLaterRequestMigrations(t *testing.T, tx pgx.Tx, topic string) {
	t.Helper()
	later := requestMigrationsFrom(t, topic)[1:]
	for _, chained := range slices.Backward(later) {
		_, down := migrationSQLFilesByTopic(t, chained)
		if _, err := tx.Exec(t.Context(), down); err != nil {
			t.Fatalf("roll back %s: %v", chained, err)
		}
	}
}
