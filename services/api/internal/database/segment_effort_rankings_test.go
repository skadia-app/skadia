package database

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// riderPages reads what the pages of a rider show of the segment of a
// peopleFixture: the table of an activity and the two lists of best times.
type riderPages struct {
	*peopleFixture
	// bound reads with the roles of the application, each request bound to its
	// account.
	bound *DB
	// admin and link are the rights of the requests besides the account.
	admin bool
	link  string
	// labelled adds the sport, the direction and the course of the ranking to
	// the rows of the lists.
	labelled bool
}

func newRiderPages(t *testing.T) *riderPages {
	t.Helper()
	return &riderPages{peopleFixture: newPeopleFixture(t), bound: strictDB(t)}
}

func (f *riderPages) request(user string) context.Context {
	ctx := dbaccount.Authenticated(f.t.Context(), user, f.admin, f.admin)
	if f.link != "" {
		ctx = dbaccount.WithLink(ctx, f.link)
	}
	return ctx
}

// readPages reads as the server does today and with every request bound to its
// account. Both must show the same.
func readPages[T any](f *riderPages, user string, read func(ctx context.Context, db *DB) (T, error)) (T, error) {
	f.t.Helper()
	free, err := read(f.t.Context(), f.db)
	bound, boundErr := read(f.request(user), f.bound)
	if fmt.Sprint(boundErr) != fmt.Sprint(err) || !reflect.DeepEqual(free, bound) {
		f.t.Fatalf("bound to the account: %+v, %v; else %+v, %v", bound, boundErr, free, err)
	}
	return free, err
}

func mustReadPages[T any](f *riderPages, user string, read func(ctx context.Context, db *DB) (T, error)) T {
	f.t.Helper()
	got, err := readPages(f, user, read)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *riderPages) efforts(user, activityID string) []model.SegmentEffort {
	f.t.Helper()
	efforts := mustReadPages(f, user, func(ctx context.Context, db *DB) ([]model.SegmentEffort, error) {
		return db.GetActivitySegmentEfforts(ctx, user, activityID)
	})
	for _, e := range efforts {
		best := e.PersonalRank != nil && *e.PersonalRank == 1
		if e.RankOverall != nil || e.ParticipantCount != nil || e.IsSegmentRecord || e.IsPersonalBest != best || e.UserID != user {
			f.t.Errorf("effort of the activity: %+v", e)
		}
	}
	return efforts
}

func (f *riderPages) compared(user, activityID string) map[string]model.SegmentEffortComparison {
	f.t.Helper()
	compared := map[string]model.SegmentEffortComparison{}
	for _, c := range mustReadPages(f, user, func(ctx context.Context, db *DB) ([]model.SegmentEffortComparison, error) {
		return db.GetActivitySegmentComparison(ctx, user, activityID)
	}) {
		compared[c.EffortID] = c
	}
	return compared
}

func placeText(place *int) string {
	if place == nil {
		return "-"
	}
	return strconv.Itoa(*place)
}

// describeEffort writes an effort as the table of an activity shows it:
// "<time> own <rank>/<own best time>, place <place>/<people> best <best time>".
// The first part is missing for a time that counts in no ranking, the second
// without a comparison.
func describeEffort(e model.SegmentEffort, compared map[string]model.SegmentEffortComparison) string {
	row := strconv.Itoa(e.ElapsedTimeS)
	if e.OwnBestTimeS != nil {
		row += fmt.Sprintf(" own %s/%d", placeText(e.PersonalRank), *e.OwnBestTimeS)
	}
	if c, ok := compared[e.ID]; ok {
		row += fmt.Sprintf(", place %s/%d best %d", placeText(c.Place), c.ParticipantCount, c.BestTimeS)
	}
	return row
}

func (f *riderPages) activityRows(user, activityID string) []string {
	f.t.Helper()
	compared := f.compared(user, activityID)
	rows := []string{}
	for _, e := range f.efforts(user, activityID) {
		rows = append(rows, describeEffort(e, compared))
	}
	return rows
}

func (f *riderPages) wantActivity(user, activityID string, want ...string) {
	f.t.Helper()
	f.wantRows("activity", f.activityRows(user, activityID), want...)
}

func (f *riderPages) wantRows(what string, got []string, want ...string) {
	f.t.Helper()
	if len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
		f.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// ranking names the ranking of a row of the lists.
func (f *riderPages) ranking(e model.SegmentEffort) string {
	if !f.labelled {
		return ""
	}
	label := " " + e.LeaderboardSportType + " forward"
	if e.IsReverse {
		label = " " + e.LeaderboardSportType + " reverse"
	}
	if e.Course == nil {
		return label + " without a course"
	}
	if !e.Course.Current {
		label += " earlier"
	}
	return label
}

func (f *riderPages) personalEfforts(user string) []model.SegmentEffort {
	f.t.Helper()
	return mustReadPages(f, user, func(ctx context.Context, db *DB) ([]model.SegmentEffort, error) {
		return db.GetUserSegmentPRs(ctx, user)
	})
}

// personal writes the list of the rider's own best times as "<time> own <rank>".
func (f *riderPages) personal(user string) []string {
	f.t.Helper()
	rows := []string{}
	for _, e := range f.personalEfforts(user) {
		best := e.PersonalRank != nil && *e.PersonalRank == 1
		if e.RankOverall != nil || e.ParticipantCount != nil || e.IsSegmentRecord || e.IsPersonalBest != best ||
			e.OwnBestTimeS == nil || e.SegmentHidden || e.UserID != user {
			f.t.Errorf("own best time: %+v", e)
		}
		rows = append(rows, fmt.Sprintf("%d own %s", e.ElapsedTimeS, placeText(e.PersonalRank))+f.ranking(e))
	}
	return rows
}

func (f *riderPages) globalEfforts(user string) []GlobalTopSegmentEffort {
	f.t.Helper()
	return mustReadPages(f, user, func(ctx context.Context, db *DB) ([]GlobalTopSegmentEffort, error) {
		return db.GetUserGlobalTopSegmentEfforts(ctx, user)
	})
}

// global writes the list of top places as "<time> place <place>/<people>".
func (f *riderPages) global(user string) []string {
	f.t.Helper()
	rows := []string{}
	for _, e := range f.globalEfforts(user) {
		if e.RankOverall == nil || e.ParticipantCount == nil || e.AthleteCount != *e.ParticipantCount ||
			e.IsSegmentRecord != (*e.RankOverall == 1) || e.SegmentHidden || e.UserID != user {
			f.t.Fatalf("top place: %+v", e)
		}
		rows = append(rows, fmt.Sprintf("%d place %d/%d", e.ElapsedTimeS, *e.RankOverall, *e.ParticipantCount)+f.ranking(e.SegmentEffort))
	}
	return rows
}

func TestRiderPagesGiveEachPersonOnePlace(t *testing.T) {
	t.Run("several times", func(t *testing.T) {
		f := newRiderPages(t)
		slow := f.rode(f.a, 50, rideOptions{})
		fast := f.rode(f.a, 48, rideOptions{at: minutes(60)})
		again := f.rode(f.a, 50, rideOptions{at: minutes(120)})
		f.rode(f.b, 49, rideOptions{})
		// What the run in the background stores does not show.
		f.rank()
		f.wantActivity(f.a, fast, "48 own 1/48, place 1/2 best 48")
		f.wantActivity(f.a, slow, "50 own 2/48, place -/2 best 48")
		f.wantActivity(f.a, again, "50 own 3/48, place -/2 best 48")
		f.wantRows("top of A", f.global(f.a), "48 place 1/2")
		f.wantRows("top of B", f.global(f.b), "49 place 2/2")
		f.wantRows("own of A", f.personal(f.a), "48 own 1", "50 own 2", "50 own 3")
	})
	t.Run("a faster private time", func(t *testing.T) {
		f := newRiderPages(t)
		private := f.rode(f.a, 45, rideOptions{private: true})
		public := f.rode(f.a, 48, rideOptions{at: minutes(60)})
		f.rode(f.b, 46, rideOptions{})
		f.wantActivity(f.a, private, "45 own 1/45, place -/2 best 46")
		f.wantActivity(f.a, public, "48 own 2/45, place 2/2 best 46")
		f.wantRows("top", f.global(f.a), "48 place 2/2")
		f.wantRows("own", f.personal(f.a), "45 own 1", "48 own 2")
	})
	t.Run("equal times", func(t *testing.T) {
		f := newRiderPages(t)
		first := f.rode(f.a, 48, rideOptions{})
		other := f.rode(f.b, 48, rideOptions{at: minutes(60)})
		later := f.rode(f.a, 48, rideOptions{at: minutes(120)})
		f.wantActivity(f.a, first, "48 own 1/48, place 1/2 best 48")
		f.wantActivity(f.b, other, "48 own 1/48, place 2/2 best 48")
		f.wantActivity(f.a, later, "48 own 2/48, place -/2 best 48")
	})
	t.Run("several traversals in one activity", func(t *testing.T) {
		f := newRiderPages(t)
		ride := f.activity(f.a, "public", effortTestStart)
		for i, elapsed := range []int{50, 48, 49} {
			f.effort(ride, minutes(10*i), elapsed)
		}
		f.rode(f.b, 47, rideOptions{})
		f.wantActivity(f.a, ride,
			"50 own 3/48, place -/2 best 47", "48 own 1/48, place 2/2 best 47", "49 own 2/48, place -/2 best 47")
	})
	t.Run("beyond the first ten", func(t *testing.T) {
		f := newRiderPages(t)
		f.crowd(10, 40)
		eleventh := f.rode(f.a, 60, rideOptions{})
		f.wantActivity(f.a, eleventh, "60 own 1/60, place -/11 best 40")
		f.wantRows("top of A", f.global(f.a))
		// As fast as the sixth, but later.
		seventh := f.rode(f.b, 45, rideOptions{at: minutes(60)})
		f.wantActivity(f.b, seventh, "45 own 1/45, place 7/12 best 40")
		f.wantRows("top of B", f.global(f.b), "45 place 7/12")
	})
	t.Run("nobody else", func(t *testing.T) {
		f := newRiderPages(t)
		ride := f.rode(f.a, 50, rideOptions{})
		f.wantActivity(f.a, ride, "50 own 1/50")
		f.wantRows("top", f.global(f.a))
		f.wantRows("own", f.personal(f.a), "50 own 1")
	})
	t.Run("only private times", func(t *testing.T) {
		f := newRiderPages(t)
		private := f.rode(f.a, 45, rideOptions{private: true})
		other := f.rode(f.b, 49, rideOptions{})
		f.wantActivity(f.a, private, "45 own 1/45, place -/1 best 49")
		f.wantRows("top of A", f.global(f.a))
		f.wantActivity(f.b, other, "49 own 1/49")
		f.wantRows("top of B", f.global(f.b))
	})
	t.Run("the activity becomes private", func(t *testing.T) {
		f := newRiderPages(t)
		fast := f.rode(f.a, 48, rideOptions{})
		slow := f.rode(f.a, 50, rideOptions{at: minutes(60)})
		f.rode(f.b, 49, rideOptions{})
		f.wantActivity(f.a, fast, "48 own 1/48, place 1/2 best 48")
		f.exec(`UPDATE activities SET visibility = 'private' WHERE id = $1`, fast)
		f.wantActivity(f.a, fast, "48 own 1/48, place -/2 best 49")
		f.wantActivity(f.a, slow, "50 own 2/48, place 2/2 best 49")
		f.wantRows("top of A", f.global(f.a), "50 place 2/2")
		f.wantRows("top of B", f.global(f.b), "49 place 1/2")
	})
}

// Who is left out of the leaderboard is left out here in the same way.
func TestRiderPagesCountLikeTheLeaderboard(t *testing.T) {
	three := func(t *testing.T) (f *riderPages, ride string) {
		f = newRiderPages(t)
		ride = f.rode(f.a, 49, rideOptions{})
		f.rode(f.b, 48, rideOptions{})
		f.rode(f.c, 50, rideOptions{})
		f.wantActivity(f.a, ride, "49 own 1/49, place 2/3 best 48")
		f.wantRows("top", f.global(f.a), "49 place 2/3")
		return f, ride
	}
	t.Run("deleted account", func(t *testing.T) {
		f, ride := three(t)
		f.deleteAccount(f.b)
		f.wantActivity(f.a, ride, "49 own 1/49, place 1/2 best 49")
		f.wantRows("top", f.global(f.a), "49 place 1/2")
		f.want("leaderboard", filter(nil), "A 49 1/2", "C 50 2/2")
		f.restoreAccount(f.b)
		f.wantActivity(f.a, ride, "49 own 1/49, place 2/3 best 48")
	})
	t.Run("check against a new zone", func(t *testing.T) {
		f, ride := three(t)
		f.exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold) VALUES ($1, $2, true)`, f.b, f.segmentID)
		f.wantActivity(f.a, ride, "49 own 1/49, place 1/2 best 49")
		f.wantRows("top", f.global(f.a), "49 place 1/2")
		f.want("leaderboard", filter(nil), "A 49 1/2", "C 50 2/2")
		f.wantRows("top of the checked rider", f.global(f.b))
		f.wantRows("own of the checked rider", f.personal(f.b), "48 own 1")
		f.exec(`DELETE FROM segment_effort_zone_checks WHERE user_id = $1`, f.b)
		f.wantRows("top of the checked rider", f.global(f.b), "48 place 1/3")
	})
	t.Run("time of another kind of course", func(t *testing.T) {
		f, ride := three(t)
		other := f.rode(f.b, 47, rideOptions{at: minutes(60)})
		// The efforts of B were matched as those of a checkpoint course.
		f.exec(`UPDATE segment_efforts SET matching_contract_key = $2, leaderboard_contract_key = $2,
			leaderboard_version_policy_key = 'checkpoint_sequence_current_version' WHERE user_id = $1`, f.b, CheckpointSequenceV1Key)
		f.wantActivity(f.a, ride, "49 own 1/49, place 1/2 best 49")
		f.wantRows("top", f.global(f.a), "49 place 1/2")
		f.want("leaderboard", filter(nil), "A 49 1/2", "C 50 2/2")
		f.wantActivity(f.b, other, "47")
		f.wantRows("own of the other rider", f.personal(f.b))
		f.wantRows("top of the other rider", f.global(f.b))
	})
	t.Run("two devices", func(t *testing.T) {
		f := newRiderPages(t)
		first, second := f.activity(f.a, "public", effortTestStart), f.activity(f.a, "public", effortTestStart)
		f.group(f.a, first, second)
		f.effort(first, minutes(1), 50)
		f.effort(second, minutes(1), 51)
		f.rode(f.b, 49, rideOptions{})
		f.wantActivity(f.a, first, "50 own 1/50, place 2/2 best 49")
		f.wantActivity(f.a, second, "51")
		f.wantRows("own", f.personal(f.a), "50 own 1")
		f.wantRows("top", f.global(f.a), "50 place 2/2")
	})
	t.Run("two parts of an activity with several sports", func(t *testing.T) {
		f := newRiderPages(t)
		whole := f.activity(f.a, "public", effortTestStart)
		parts := []string{f.rode(f.a, 50, rideOptions{}), f.rode(f.a, 50, rideOptions{})}
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, parts)
		f.rode(f.b, 49, rideOptions{})
		// The same traversal in the same sport counts once.
		f.wantRows("own", f.personal(f.a), "50 own 1")
		got := append(f.activityRows(f.a, parts[0]), f.activityRows(f.a, parts[1])...)
		if !reflect.DeepEqual(got, []string{"50 own 1/50, place 2/2 best 49", "50"}) &&
			!reflect.DeepEqual(got, []string{"50", "50 own 1/50, place 2/2 best 49"}) {
			t.Errorf("parts in one sport: %q", got)
		}
		f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, parts[1])
		f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, f.rode(f.c, 60, rideOptions{}))
		f.wantActivity(f.a, parts[0], "50 own 1/50, place 2/2 best 49")
		f.wantActivity(f.a, parts[1], "50 own 1/50, place 1/2 best 50")
		f.labelled = true
		f.wantRows("own", f.personal(f.a), "50 own 1 cycling forward", "50 own 1 running forward")
	})
}

// laterVersion gives the segment a second version whose times do not compare
// with those of the first. It is the course of today.
func (f *riderPages) laterVersion() (versionID string, start time.Time) {
	f.t.Helper()
	return f.laterVersionOf(f.segmentID, f.versionID)
}

func (f *riderPages) laterVersionOf(segmentID, earlier string) (versionID string, start time.Time) {
	f.t.Helper()
	versionID, start = uuid.NewString(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.exec(`UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, earlier, start)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 2, ST_GeomFromText('LINESTRING(10 0, 10.03 0)', 4326), CURRENT_DATE, $3, $4)`,
		versionID, segmentID, start, f.ownerID)
	return versionID, start
}

func TestRiderPagesKeepRankingsApart(t *testing.T) {
	t.Run("directions and sports", func(t *testing.T) {
		f := newRiderPages(t)
		f.labelled = true
		for rider, slower := range map[string]int{f.a: 0, f.b: 1} {
			f.rode(rider, 50-slower, rideOptions{})
			reverse := f.rode(rider, 60+slower, rideOptions{at: minutes(60)})
			running := f.rode(rider, 70+slower, rideOptions{at: minutes(120)})
			f.exec(`UPDATE segment_efforts SET is_reverse = true WHERE activity_id = $1`, reverse)
			f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, running)
		}
		f.wantRows("top", f.global(f.a),
			"60 place 1/2 cycling reverse", "70 place 1/2 running forward", "50 place 2/2 cycling forward")
		f.wantRows("own", f.personal(f.a),
			"50 own 1 cycling forward", "60 own 1 cycling reverse", "70 own 1 running forward")
	})
	t.Run("a traversal stored for two courses", func(t *testing.T) {
		f := newRiderPages(t)
		later, _ := f.laterVersion()
		ride := f.activity(f.a, "public", effortTestStart)
		earlierCopy := f.effort(ride, minutes(1), 50)
		laterCopy := f.effortOn(f.segmentID, later, ride, minutes(1), 50)
		earlierOther := f.rode(f.b, 49, rideOptions{})
		f.effortOn(f.segmentID, later, f.activity(f.c, "public", effortTestStart), minutes(1), 51)
		shown := func(want, copyID string) {
			t.Helper()
			efforts := f.efforts(f.a, ride)
			if len(efforts) != 1 || efforts[0].ID != copyID {
				t.Fatalf("shown: %+v, want the copy %s", efforts, copyID)
			}
			f.wantActivity(f.a, ride, want)
		}
		f.labelled = true
		for _, reversed := range []bool{false, true} {
			// The earlier course may be stored the other way round.
			f.exec(`UPDATE segment_versions SET reversed = $2 WHERE id = $1`, f.versionID, reversed)
			f.exec(`UPDATE segment_efforts SET is_reverse = $2 WHERE id = $1 OR activity_id = $3`, earlierCopy, reversed, earlierOther)
			shown("50 own 1/50, place 1/2 best 50", laterCopy)
			f.wantRows("top", f.global(f.a), "50 place 1/2 cycling forward", "50 place 2/2 cycling forward earlier")
			f.wantRows("own", f.personal(f.a), "50 own 1 cycling forward", "50 own 1 cycling forward earlier")
		}
		// Only the copy of the earlier course counts.
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE id = $1`, laterCopy)
		shown("50 own 1/50, place 2/2 best 49", earlierCopy)
	})
	t.Run("an earlier course", func(t *testing.T) {
		f := newRiderPages(t)
		_, start := f.laterVersion()
		ride := f.rode(f.a, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		want := &model.SegmentEffortCourse{
			Periods:       []model.SegmentCoursePeriod{{Until: &start}},
			VersionStarts: []*time.Time{nil, &start},
		}
		check := func(where string, course *model.SegmentEffortCourse) {
			t.Helper()
			if course == nil || course.Current || len(course.Periods) != 1 || course.Periods[0].From != nil ||
				course.Periods[0].Until == nil || !course.Periods[0].Until.Equal(start) ||
				len(course.VersionStarts) != 2 || course.VersionStarts[0] != nil || !course.VersionStarts[1].Equal(start) {
				t.Errorf("%s: course %+v, want %+v", where, course, want)
			}
		}
		efforts, own, top := f.efforts(f.a, ride), f.personalEfforts(f.a), f.globalEfforts(f.a)
		if len(efforts) != 1 || len(own) != 1 || len(top) != 1 {
			t.Fatalf("%d, %d and %d rows, want one each", len(efforts), len(own), len(top))
		}
		check("activity", efforts[0].Course)
		check("own", own[0].Course)
		check("top", top[0].Course)
		f.wantActivity(f.a, ride, "50 own 1/50, place 2/2 best 49")

		// A course that is no longer listed has no period.
		f.exec(`UPDATE segment_versions SET validity_basis = 'rollback_retired' WHERE id = $1`, f.versionID)
		efforts = f.efforts(f.a, ride)
		if len(efforts) != 1 || efforts[0].Course == nil || efforts[0].Course.Current || len(efforts[0].Course.Periods) != 0 {
			t.Errorf("course that is not listed: %+v", efforts)
		}
	})
}

// A new match can replace the efforts between the two requests of an activity.
// The comparison then names efforts the table does not have, and the table rows
// stay without one.
func TestComparisonAfterANewMatch(t *testing.T) {
	f := newRiderPages(t)
	ride := f.activity(f.a, "public", effortTestStart)
	old := f.effort(ride, minutes(1), 50)
	f.rode(f.b, 49, rideOptions{})
	efforts := f.efforts(f.a, ride)
	f.exec(`UPDATE segment_efforts SET superseded_at = now(), superseded_reason = 'recalculated_replaced' WHERE id = $1`, old)
	matched := f.effort(ride, minutes(1), 47)
	f.exec(`UPDATE segment_efforts SET superseded_by_effort_id = $2 WHERE id = $1`, old, matched)
	compared := f.compared(f.a, ride)
	if _, ok := compared[old]; ok || len(compared) != 1 || compared[matched].Place == nil {
		t.Fatalf("comparison %+v, want only the new effort", compared)
	}
	if len(efforts) != 1 || describeEffort(efforts[0], compared) != "50 own 1/50" {
		t.Errorf("rows read before: %+v", efforts)
	}
	f.wantActivity(f.a, ride, "47 own 1/47, place 1/2 best 47")
}
