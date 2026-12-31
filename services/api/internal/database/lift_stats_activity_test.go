package database_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// A lift says something about the rides of its own activity only, whatever
// effort ID it holds.
func TestLiftStatsUseTheLiftsOfTheirActivity(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		ownLift, ownConfirmed         bool
		secondConfirmed, secondReject bool
		wantCount                     int64
	}{
		{name: "rejected on another day", secondReject: true, wantCount: 1},
		{name: "open on another day", wantCount: 1},
		{name: "own confirmed, rejected on another day", ownLift: true, ownConfirmed: true, secondReject: true, wantCount: 1},
		{name: "own open, confirmed on another day", ownLift: true, secondConfirmed: true, wantCount: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newLiftDedupFixture(t)
			secondActivity := fx.addActivity(t)
			effortID := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 0, 300, 600, 100, false, false)
			if tc.ownLift {
				fx.liftCandidate(t, fx.activityID, 0, effortID, "osm", tc.ownConfirmed, false, 300, 100, 0, 600)
			}
			fx.liftCandidate(t, secondActivity, 0, effortID, "osm", tc.secondConfirmed, tc.secondReject, 300, 100, 0, 600)

			db := &database.DB{Pool: fx.pool}
			if err := db.RecomputeLiftStats(t.Context(), fx.userID, fx.activityID); err != nil {
				t.Fatal(err)
			}
			if got := fx.storedLiftTotals(t, fx.activityID).count; got != tc.wantCount {
				t.Errorf("%d lifts count, want %d", got, tc.wantCount)
			}
			tx, err := fx.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context()) //nolint:errcheck
			ranges, err := database.CountedLiftRangesTx(t.Context(), tx, fx.activityID)
			if err != nil {
				t.Fatal(err)
			}
			if int64(len(ranges)) != tc.wantCount {
				t.Errorf("%d counted lift intervals, want %d", len(ranges), tc.wantCount)
			}
		})
	}
}

// addActivity adds a second activity of the same user, a day later.
func (fx liftDedupFixture) addActivity(t *testing.T) (id string) {
	t.Helper()
	id = uuid.NewString()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash)
		SELECT $1, user_id, sport_type, started_at + interval '1 day', ended_at + interval '1 day', 'second activity of ' || $2::text
		FROM activities WHERE id = $2::uuid`, id, fx.activityID); err != nil {
		t.Fatalf("second activity: %v", err)
	}
	return id
}
