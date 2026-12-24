package migrations_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// segmentRiddenBy adds a segment with two efforts of the activity.
func (f *countingChangesFixture) segmentRiddenBy(activityID string) string {
	f.t.Helper()
	segment, version := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type) VALUES ($1, $2, 'climb', 'bike', 'standard')`, segment, f.user)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $3)`, version, segment, f.user)
	f.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		SELECT $1, $2, id, user_id, started_at + n * interval '10 minutes', 100, 'cycling', 'road'
		FROM activities, generate_series(1, 2) n WHERE id = $3`, segment, version, activityID)
	return segment
}

// everySegment is a change of the account itself: all its segments are due.
const everySegment = "every segment"

// due returns what was queued without an activity since the last call.
func (f *countingChangesFixture) due() []string {
	f.t.Helper()
	rows, err := f.tx.Query(f.t.Context(), `
		WITH gone AS (DELETE FROM counting_changes WHERE user_id = $1 AND COALESCE(activity_id, $2) = $2 RETURNING segment_ids)
		SELECT COALESCE(segment::text, $3) FROM gone LEFT JOIN LATERAL unnest(segment_ids) segment ON true ORDER BY 1`,
		f.user, uuid.Nil, everySegment)
	if err != nil {
		f.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return ids
}

func TestMigration_AccountDeletionCounting_QueuesTheAccount(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.due()
	for _, step := range []struct {
		sql  string
		want []string
	}{
		{`UPDATE users SET deleted_at = now() WHERE id = $1`, []string{everySegment}},
		{`UPDATE users SET deleted_at = now() - interval '40 days' WHERE id = $1`, nil},
		{`UPDATE users SET deleted_at = NULL WHERE id = $1`, []string{everySegment}},
		{`UPDATE users SET deleted_at = now() WHERE id = $1`, []string{everySegment}},
		{`UPDATE users SET is_active = false, purge_started_at = now() WHERE id = $1`, nil},
		{`UPDATE users SET purge_started_at = purge_started_at, display_name = 'Name' WHERE id = $1`, nil},
	} {
		f.exec(step.sql, f.user)
		if got := f.due(); !slices.Equal(got, step.want) {
			t.Errorf("%s queued %v, want %v", step.sql, got, step.want)
		}
	}
}

// Up, down and up again: accounts that are marked as deleted already are
// refreshed once, others not. Going back queues the segments of accounts that
// are deleted or whose change is pending, since no trigger does so later.
func TestMigration_AccountDeletionCounting_RoundTrip(t *testing.T) {
	f := newCountingChangesFixture(t)
	segment := f.segmentRiddenBy(f.first)
	up, down := zoneMigrationSQL(t, "account_deletion_counting.up"), zoneMigrationSQL(t, "account_deletion_counting.down")

	f.exec(`SET CONSTRAINTS ALL IMMEDIATE`)
	f.exec(down)
	f.exec(up)
	if got := f.due(); len(got) != 0 {
		t.Errorf("an active account has %v queued", got)
	}
	// Only efforts that count are due.
	f.exec(`UPDATE segment_efforts SET superseded_at = now(), superseded_reason = 'recalculated_removed' WHERE segment_id = $1`, f.segmentRiddenBy(f.second))
	goBack := func(when string, want ...string) {
		t.Helper()
		f.exec(down)
		if got := f.due(); !slices.Equal(got, want) {
			t.Errorf("%s: going back queued %v, want %v", when, got, want)
		}
		f.exec(up)
		f.due()
	}
	goBack("active account")
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.user)
	goBack("deleted, change pending", segment)
	goBack("deleted and refreshed", segment)
	f.exec(`UPDATE users SET deleted_at = NULL WHERE id = $1`, f.user)
	goBack("restored, change pending", segment)
	f.exec(`INSERT INTO counting_changes (user_id, segment_ids) VALUES ($1, ARRAY[$2::uuid])`, f.user, segment)
	goBack("restored, segments looked up", segment)
	f.exec(down)
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.user)
	if got := f.due(); len(got) != 0 {
		t.Errorf("without the migration, %v is queued", got)
	}
	f.exec(up)
	if got := f.due(); !slices.Equal(got, []string{everySegment}) {
		t.Errorf("the account deleted before has %v queued", got)
	}
}
