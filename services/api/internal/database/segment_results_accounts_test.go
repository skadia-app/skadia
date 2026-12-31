package database

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The results of a segment come from the efforts of all accounts, also of
// those whose recordings the account at work does not see.
func TestSegmentResultsKeepTheEffortsOfOtherAccounts(t *testing.T) {
	zones := newSegmentZoneFixture(t)
	owner, other := zones.ownerID, insertObjectAccessTestUser(t, zones.db)
	segment := zones.create(t, "public", segmentZoneOutside)
	pool, _ := strict.Open(t)
	db := &DB{Pool: pool}

	version := latestSegmentVersionID(t, zones.db, segment)
	effort := func(user, version string) string {
		start := time.Now().UTC().Add(-time.Hour)
		activity := insertVersioningTestActivity(t, zones.db, user, start)
		t.Cleanup(func() {
			_, _ = zones.db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activity)
		})
		var id string
		if err := zones.db.Pool.QueryRow(t.Context(), `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s,
				is_reverse, sport_type, sub_type, leaderboard_sport_type, in_leaderboard)
			VALUES ($1, $2, $3, $4, $5, 120, false, 'cycling', '', 'cycling', false) RETURNING id::text`,
			segment, version, activity, user, start).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	current := func(effort string) (stored, noted bool) {
		if err := zones.db.Pool.QueryRow(t.Context(), `SELECT
			EXISTS (SELECT FROM segment_efforts WHERE id = $1::uuid AND superseded_at IS NULL),
			EXISTS (SELECT FROM target_activity_observations WHERE source_id = $1::text AND superseded_at IS NULL)`,
			effort).Scan(&stored, &noted); err != nil {
			t.Fatal(err)
		}
		return stored, noted
	}
	want := func(when, effort string, wanted bool) {
		t.Helper()
		if stored, noted := current(effort); stored != wanted || noted != wanted {
			t.Errorf("%s: effort %t, observation %t, want both %t", when, stored, noted, wanted)
		}
	}

	theirs := effort(other, version)
	if err := db.RefreshSegmentResults(dbaccount.As(t.Context(), other), segment); err != nil {
		t.Fatal(err)
	}
	mine := effort(owner, version)
	if err := db.RefreshSegmentResults(dbaccount.As(t.Context(), owner), segment); err != nil {
		t.Fatal(err)
	}
	want("after the refresh, of the owner", mine, true)
	want("after the refresh, of the other account", theirs, true)

	updated, err := updateSegmentWithState(t, zones.db, segment, owner, false, model.SegmentUpdate{
		SegmentTypeMeta: new(json.RawMessage(`{"surface":"Asphalt"}`)), VersionChange: changedSinceDaysAgo(2, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	second := latestSegmentVersionID(t, zones.db, segment)
	later := effort(other, second)
	if err := db.RefreshSegmentResults(dbaccount.As(t.Context(), other), segment); err != nil {
		t.Fatal(err)
	}
	want("before the removal", later, true)
	if _, err := db.RemoveSegmentVersion(dbaccount.As(t.Context(), owner), segment, second, owner,
		model.SegmentVersionRemovalRequest{State: updated.State}); err != nil {
		t.Fatal(err)
	}
	want("of the removed version", later, false)
}
