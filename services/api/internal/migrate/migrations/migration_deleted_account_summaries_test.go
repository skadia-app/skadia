package migrations_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

// Up, down and up again: accounts that are marked as deleted already are
// refreshed once, others not. Going back leaves no change that would be read
// as one of the whole account.
func TestMigration_DeletedAccountSummaries_RoundTrip(t *testing.T) {
	f := newCountingChangesFixture(t)
	up, down := zoneMigrationSQL(t, "deleted_account_summaries.up"), zoneMigrationSQL(t, "deleted_account_summaries.down")
	again := func(when string, want ...string) {
		t.Helper()
		f.exec(`INSERT INTO counting_changes (user_id, summary_kind, summary_id) VALUES ($1, 'place', $2)`, f.user, uuid.NewString())
		f.exec(down)
		if got := f.due(); len(got) != 0 {
			t.Errorf("%s: going back left %v", when, got)
		}
		f.exec(up)
		if got := f.due(); !slices.Equal(got, want) {
			t.Errorf("%s: %v queued, want %v", when, got, want)
		}
	}
	f.exec(`SET CONSTRAINTS ALL IMMEDIATE`)
	f.due()
	again("active account")
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.user)
	f.due()
	again("deleted account", everySegment)
}
