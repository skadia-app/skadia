package database

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// performances reads the user's own times on the segment.
func (f *riderPages) performances(user string, change func(q *model.SegmentPerformanceQuery)) []model.SegmentPerformance {
	f.t.Helper()
	q := model.SegmentPerformanceQuery{SegmentID: f.segmentID, UserID: user}
	if change != nil {
		change(&q)
	}
	return mustReadPages(f, user, func(ctx context.Context, db *DB) ([]model.SegmentPerformance, error) {
		return db.GetSegmentPerformances(ctx, q)
	})
}

// describePerformance writes a time as "<time>", followed by the sport if it is
// not cycling, "reverse" and "other course" where they apply.
func describePerformance(p model.SegmentPerformance) string {
	row := fmt.Sprint(p.ElapsedTimeS)
	if p.LeaderboardSportType != "cycling" {
		row += " " + p.LeaderboardSportType
	}
	if p.IsReverse {
		row += " reverse"
	}
	if !p.Comparable {
		row += " other course"
	}
	return row
}

func (f *riderPages) wantPerformances(what, user string, change func(q *model.SegmentPerformanceQuery), want ...string) {
	f.t.Helper()
	rows := []string{}
	for _, p := range f.performances(user, change) {
		rows = append(rows, describePerformance(p))
	}
	f.wantRows(what, rows, want...)
}

func TestPerformancesShowEachTraversalOnce(t *testing.T) {
	t.Run("two devices", func(t *testing.T) {
		f := newRiderPages(t)
		first, second := f.rode(f.a, 50, rideOptions{}), f.rode(f.a, 49, rideOptions{})
		f.group(f.a, first, second)
		f.rode(f.b, 40, rideOptions{})
		f.wantPerformances("counting recording", f.a, nil, "50")
	})
	t.Run("two parts of an activity with several sports", func(t *testing.T) {
		f := newRiderPages(t)
		whole := f.activity(f.a, "public", effortTestStart)
		parts := []string{f.rode(f.a, 50, rideOptions{}), f.rode(f.a, 50, rideOptions{})}
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, parts)
		f.wantPerformances("one sport", f.a, nil, "50")
		f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, parts[1])
		rows := f.performances(f.a, nil)
		got := map[string]string{}
		for _, p := range rows {
			got[p.ActivityID] = describePerformance(p)
		}
		if want := map[string]string{parts[0]: "50", parts[1]: "50 running"}; len(rows) != 2 || !reflect.DeepEqual(got, want) {
			t.Errorf("two sports: %v, want %v", got, want)
		}
	})
	t.Run("stored for two courses", func(t *testing.T) {
		f := newRiderPages(t)
		later, _ := f.laterVersion()
		ride := f.activity(f.a, "public", effortTestStart)
		earlierCopy := f.effort(ride, minutes(1), 50)
		laterCopy := f.effortOn(f.segmentID, later, ride, minutes(1), 50)
		f.exec(`UPDATE segment_efforts SET created_at = created_at - interval '1 day' WHERE id = $1`, earlierCopy)
		shown := func(what, copyID, want string) {
			t.Helper()
			f.wantPerformances(what, f.a, nil, want)
			if got := f.performances(f.a, nil); got[0].SegmentEffortID != copyID {
				t.Errorf("%s: shows the copy %s, want %s", what, got[0].SegmentEffortID, copyID)
			}
		}
		for _, reversed := range []bool{false, true} {
			// The earlier course may be stored the other way round.
			f.exec(`UPDATE segment_versions SET reversed = $2 WHERE id = $1`, f.versionID, reversed)
			f.exec(`UPDATE segment_efforts SET is_reverse = $2 WHERE id = $1`, earlierCopy, reversed)
			shown(fmt.Sprintf("earlier course reversed %v", reversed), laterCopy, "50")
		}
		// The course of today comes first even if its copy has no place.
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE id = $1`, laterCopy)
		shown("without a place", laterCopy, "50")
		again := f.effortOn(f.segmentID, later, ride, minutes(1), 50)
		shown("a later copy with a place", again, "50")
		f.exec(`UPDATE segment_efforts SET superseded_at = now(), superseded_reason = 'recalculated_replaced' WHERE id = ANY($1::uuid[])`, []string{laterCopy, again})
		shown("only the earlier course", earlierCopy, "50 other course")
	})
}
