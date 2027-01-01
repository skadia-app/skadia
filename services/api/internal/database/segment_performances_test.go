package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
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

// describePerformance writes a time as "<time> <own rank>/<own best time>",
// without the second part if it has no rank. The sport follows if it is not
// cycling, then "reverse", "not ranked" and "other course" where they apply.
func describePerformance(p model.SegmentPerformance) string {
	row := fmt.Sprint(p.ElapsedTimeS)
	if p.OwnRank != nil || p.OwnBestTimeS != nil {
		row += fmt.Sprintf(" %s/%s", placeText(p.OwnRank), placeText(p.OwnBestTimeS))
	}
	if p.LeaderboardSportType != "cycling" {
		row += " " + p.LeaderboardSportType
	}
	if p.IsReverse {
		row += " reverse"
	}
	if !p.Ranked {
		row += " not ranked"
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

// between limits the times to the days from and to.
func between(from, to string) func(q *model.SegmentPerformanceQuery) {
	return func(q *model.SegmentPerformanceQuery) { q.Days = calendar.Range{From: from, To: to} }
}

// The latest activity comes first in all of these.
func TestPerformancesHaveOwnRanks(t *testing.T) {
	t.Run("equal times", func(t *testing.T) {
		f := newRiderPages(t)
		for i, elapsed := range []int{50, 48, 50} {
			f.rode(f.a, elapsed, rideOptions{at: minutes(i * 60)})
		}
		f.rode(f.b, 40, rideOptions{})
		f.wantPerformances("all", f.a, nil, "50 3/48", "48 1/48", "50 2/48")
	})
	t.Run("private and public times", func(t *testing.T) {
		f := newRiderPages(t)
		f.rode(f.a, 45, rideOptions{private: true})
		f.rode(f.a, 48, rideOptions{at: minutes(60)})
		f.wantPerformances("all", f.a, nil, "48 2/45", "45 1/45")
		f.want("leaderboard", filter(nil), "A 48 1/1")
	})
	t.Run("a period", func(t *testing.T) {
		f := newRiderPages(t)
		f.rode(f.a, 48, rideOptions{at: effortTestStart.AddDate(-1, 0, 0)})
		f.rode(f.a, 52, rideOptions{})
		f.wantPerformances("all", f.a, nil, "52 2/48", "48 1/48")
		f.wantPerformances("this year", f.a, between("2026-01-01", "2026-12-31"), "52 1/52")
		f.wantPerformances("until last year", f.a, between("", "2025-12-31"), "48 1/48")
		f.wantPerformances("one day", f.a, between("2026-05-14", "2026-05-14"), "52 1/52")
		f.wantPerformances("no ride", f.a, between("2026-05-15", ""))
	})
	t.Run("the fastest time is not ranked", func(t *testing.T) {
		f := newRiderPages(t)
		fast := f.rode(f.a, 45, rideOptions{})
		f.rode(f.a, 48, rideOptions{at: minutes(60)})
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE activity_id = $1`, fast)
		f.wantPerformances("all", f.a, nil, "48 1/48", "45 not ranked")
	})
	t.Run("an earlier course", func(t *testing.T) {
		f := newRiderPages(t)
		later, _ := f.laterVersion()
		f.rode(f.a, 40, rideOptions{})
		unranked := f.rode(f.a, 39, rideOptions{at: minutes(60)})
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE activity_id = $1`, unranked)
		f.effortOn(f.segmentID, later, f.activity(f.a, "public", minutes(120)), minutes(121), 48)
		f.wantPerformances("does not compare", f.a, nil, "48 1/48", "39 not ranked other course", "40 other course")
		group := leaderboardGroupForVersion(t, f.db, later)
		f.exec(`UPDATE segment_leaderboard_equivalence_groups SET equivalence_kind = 'same_course' WHERE id = $1`, group)
		f.exec(`UPDATE segment_leaderboard_equivalence_group_versions SET group_id = $2 WHERE segment_version_id = $1`, f.versionID, group)
		f.wantPerformances("compares", f.a, nil, "48 2/40", "39 not ranked", "40 1/40")
	})
	t.Run("laps in one activity", func(t *testing.T) {
		f := newRiderPages(t)
		ride := f.activity(f.a, "public", effortTestStart)
		for i, elapsed := range []int{50, 48, 51, 47, 50} {
			f.effort(ride, minutes(10*i), elapsed)
		}
		f.wantPerformances("the last lap first", f.a, nil, "50 4/47", "47 1/47", "51 5/47", "48 2/47", "50 3/47")
		for i, p := range f.performances(f.a, nil) {
			if want := minutes(10 * (4 - i)); !p.TraversalStartedAt.Equal(want) || !p.StartedAt.Equal(effortTestStart) {
				t.Errorf("lap %d began at %v, want %v", i, p.TraversalStartedAt, want)
			}
		}
	})
	t.Run("private segment", func(t *testing.T) {
		f := newRiderPages(t)
		f.exec(`UPDATE segments SET visibility = 'private', created_by = $2 WHERE id = $1`, f.segmentID, f.a)
		f.rode(f.a, 50, rideOptions{})
		f.wantPerformances("own", f.a, nil, "50 1/50")
	})
	t.Run("lift", func(t *testing.T) {
		f := newRiderPages(t)
		f.exec(`UPDATE segments SET segment_type = 'lift', osm_lift_id = 4712 WHERE id = $1`, f.segmentID)
		f.rode(f.a, 50, rideOptions{})
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE segment_id = $1`, f.segmentID)
		f.wantPerformances("lift", f.a, nil, "50 not ranked")
	})
}

func TestPerformanceValues(t *testing.T) {
	f := newRiderPages(t)
	f.rode(f.a, 50, rideOptions{})
	measured := f.rode(f.a, 48, rideOptions{electric: true, at: minutes(60)})
	f.exec(`UPDATE segment_efforts SET avg_heart_rate = 151.5, avg_power_w = 210 WHERE activity_id = $1`, measured)
	rows := f.performances(f.a, nil)
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	if p := rows[0]; p.AvgHeartRate == nil || *p.AvgHeartRate != 151.5 || p.AvgPowerW == nil || *p.AvgPowerW != 210 || !p.IsElectric {
		t.Errorf("measured: %+v", p)
	}
	if p := rows[1]; p.AvgHeartRate != nil || p.AvgPowerW != nil || p.IsElectric {
		t.Errorf("not measured: %+v", p)
	}
}

// The day is the one on the leaderboard: where the ride began, or in UTC if the
// zone is unknown.
func TestPerformanceDaysFollowTheRide(t *testing.T) {
	f := newRiderPages(t)
	night := time.Date(2026, 5, 15, 6, 30, 0, 0, time.UTC)
	f.rode(f.a, 48, rideOptions{at: night, zone: new("America/Los_Angeles")}) // 23:30 on the day before
	f.rode(f.a, 49, rideOptions{at: night.Add(time.Minute), zone: new("Mars/Base")})
	f.rode(f.a, 50, rideOptions{at: night.Add(2 * time.Minute), zone: new("")})
	f.rode(f.a, 51, rideOptions{at: night.Add(3 * time.Minute)})
	f.viewer = f.a
	onBoard := map[string]string{}
	for _, e := range f.rows(filter(onlyOwn)) {
		onBoard[e.ID] = e.LocalDate
	}
	days := []string{}
	for _, p := range f.performances(f.a, nil) {
		days = append(days, p.Day)
		if p.Day != onBoard[p.SegmentEffortID] {
			t.Errorf("day %s, the leaderboard says %s", p.Day, onBoard[p.SegmentEffortID])
		}
	}
	f.wantRows("days", days, "2026-05-15", "2026-05-15", "2026-05-15", "2026-05-14")
	f.wantPerformances("the day before", f.a, between("2026-05-14", "2026-05-14"), "48 1/48")
	f.wantPerformances("the day in UTC", f.a, between("2026-05-15", ""), "51 3/49", "50 2/49", "49 1/49")
}

// Whoever sees the segment gets their own times there and nobody else's.
func TestPerformancesAreOnlyOnesOwn(t *testing.T) {
	f := newRiderPages(t)
	f.rode(f.a, 50, rideOptions{})
	f.rode(f.b, 49, rideOptions{})
	f.exec(`UPDATE segment_efforts SET avg_heart_rate = 150 WHERE segment_id = $1`, f.segmentID)
	f.wantPerformances("A", f.a, nil, "50 1/50")
	f.wantPerformances("B", f.b, nil, "49 1/49")
	f.wantPerformances("never ridden", f.c, nil)
	f.admin = true
	f.exec(`UPDATE users SET is_admin = true WHERE id = $1`, f.c)
	f.wantPerformances("administrator", f.c, nil)
	f.wantPerformances("administrator with a time", f.a, nil, "50 1/50")

	f.admin = false
	scope := f.share(f.b)
	f.link = "sha256:" + strings.Repeat("cd", 32)
	f.exec(`INSERT INTO object_access_grants (access_scope_id, principal_kind, link_token_hash) VALUES ($1, 'link_token', $2)`, scope, f.link)
	f.wantPerformances("opened share link", f.a, nil, "50 1/50")
}

// Random times in two sports, both directions and on courses that do not
// compare, some stored for two courses: the own ranks are those of an activity
// and of the list of best times, and with a period those counted by hand.
func TestPerformancesAgreeWithTheRiderPages(t *testing.T) {
	f := newRiderPages(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	later, _ := f.laterVersion()
	activities, traversals := []string{}, map[[2]any]bool{}
	for day := range 6 {
		activities = append(activities, f.activity(f.a, []string{"public", "private"}[day%2], effortTestStart.AddDate(0, 0, day)))
	}
	for n := range 150 {
		ride, reverse, sportType := rng.IntN(len(activities)), rng.IntN(3) == 0, []string{"cycling", "cycling", "running"}[rng.IntN(3)]
		versions := [][]string{{f.versionID}, {later}, {later}, {f.versionID, later}}[rng.IntN(4)]
		start, elapsed, inLeaderboard := minutes(ride*24*60+n), 40+rng.IntN(20), rng.IntN(8) > 0
		for _, versionID := range versions {
			f.exec(`UPDATE segment_efforts SET is_reverse = $2, leaderboard_sport_type = $3, in_leaderboard = $4 WHERE id = $1`,
				f.effortOn(f.segmentID, versionID, activities[ride], start, elapsed), reverse, sportType, inLeaderboard)
		}
		traversals[[2]any{start, elapsed}] = true
	}

	all := f.performances(f.a, nil)
	if len(all) != len(traversals) {
		t.Fatalf("%d rows for %d traversals", len(all), len(traversals))
	}
	podium, got := map[string]string{}, map[string]string{}
	for _, p := range all {
		if p.OwnRank != nil {
			got[p.SegmentEffortID] = fmt.Sprintf("%d/%d", *p.OwnRank, *p.OwnBestTimeS)
			if *p.OwnRank <= 3 {
				podium[p.SegmentEffortID] = got[p.SegmentEffortID]
			}
		}
	}
	onActivities := map[string]string{}
	for _, activityID := range activities {
		for _, e := range f.efforts(f.a, activityID) {
			if e.Course == nil || !e.Course.Current {
				continue
			}
			if own := got[e.ID]; (e.OwnBestTimeS == nil) != (own == "") || own != "" && !strings.HasSuffix(own, fmt.Sprintf("/%d", *e.OwnBestTimeS)) {
				t.Errorf("effort %s: rank %q, the activity names the best time %s", e.ID, own, placeText(e.OwnBestTimeS))
			}
			if e.PersonalRank != nil {
				onActivities[e.ID] = fmt.Sprintf("%d/%d", *e.PersonalRank, *e.OwnBestTimeS)
			}
		}
	}
	best := map[string]string{}
	for _, e := range f.personalEfforts(f.a) {
		if e.Course.Current {
			best[e.ID] = fmt.Sprintf("%d/%d", *e.PersonalRank, *e.OwnBestTimeS)
		}
	}
	if len(podium) == 0 || !maps.Equal(podium, onActivities) || !maps.Equal(podium, best) {
		t.Errorf("ranks %v, the activities say %v and the best times %v", podium, onActivities, best)
	}

	// Within a period, count by hand.
	period := calendar.Range{From: "2026-05-15", To: "2026-05-18"}
	want := map[string]string{}
	ranked := map[string][]model.SegmentPerformance{}
	for _, p := range all {
		if p.Day < period.From || p.Day > period.To {
			continue
		}
		want[p.SegmentEffortID] = "-"
		if p.Comparable && p.Ranked {
			ranking := fmt.Sprint(p.LeaderboardSportType, p.IsReverse)
			ranked[ranking] = append(ranked[ranking], p)
		}
	}
	for _, times := range ranked {
		slices.SortFunc(times, func(a, b model.SegmentPerformance) int {
			return cmp.Or(cmp.Compare(a.ElapsedTimeS, b.ElapsedTimeS), a.TraversalStartedAt.Compare(b.TraversalStartedAt))
		})
		for i, p := range times {
			want[p.SegmentEffortID] = fmt.Sprintf("%d/%d", i+1, times[0].ElapsedTimeS)
		}
	}
	inPeriod := map[string]string{}
	for _, p := range f.performances(f.a, between(period.From, period.To)) {
		inPeriod[p.SegmentEffortID] = "-"
		if p.OwnRank != nil {
			inPeriod[p.SegmentEffortID] = fmt.Sprintf("%d/%d", *p.OwnRank, *p.OwnBestTimeS)
		}
	}
	if len(want) == 0 || !maps.Equal(inPeriod, want) {
		t.Errorf("within the period %v, want %v", inPeriod, want)
	}
}

func TestPerformancesShowEachTraversalOnce(t *testing.T) {
	t.Run("two devices", func(t *testing.T) {
		f := newRiderPages(t)
		first, second := f.rode(f.a, 50, rideOptions{}), f.rode(f.a, 49, rideOptions{})
		f.group(f.a, first, second)
		f.rode(f.b, 40, rideOptions{})
		f.wantPerformances("counting recording", f.a, nil, "50 1/50")
		// No other device moves up if the counting recording is out of the period.
		f.exec(`UPDATE activities SET started_at = started_at + interval '1 day' WHERE id = $1`, second)
		f.wantPerformances("day of the other device", f.a, between("2026-05-15", ""))
	})
	t.Run("two parts of an activity with several sports", func(t *testing.T) {
		f := newRiderPages(t)
		whole := f.activity(f.a, "public", effortTestStart)
		parts := []string{f.rode(f.a, 50, rideOptions{}), f.rode(f.a, 50, rideOptions{})}
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, parts)
		f.wantPerformances("one sport", f.a, nil, "50 1/50")
		// Of two copies on the same course, one with a place comes first.
		for i, id := range parts {
			f.exec(`UPDATE segment_efforts SET in_leaderboard = activity_id = $1 WHERE activity_id = ANY($2::uuid[])`, id, parts)
			f.wantPerformances("one with a place", f.a, nil, "50 1/50")
			if got := f.performances(f.a, nil)[0].ActivityID; got != id {
				t.Errorf("shows the copy of %s, want part %d", got, i)
			}
		}
		f.exec(`UPDATE segment_efforts SET in_leaderboard = true WHERE activity_id = ANY($1::uuid[])`, parts)
		f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, parts[1])
		rows := f.performances(f.a, nil)
		got := map[string]string{}
		for _, p := range rows {
			got[p.ActivityID] = describePerformance(p)
		}
		if want := map[string]string{parts[0]: "50 1/50", parts[1]: "50 1/50 running"}; len(rows) != 2 || !reflect.DeepEqual(got, want) {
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
			shown(fmt.Sprintf("earlier course reversed %v", reversed), laterCopy, "50 1/50")
		}
		// The course of today comes first even if its copy has no place.
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE id = $1`, laterCopy)
		shown("without a place", laterCopy, "50 not ranked")
		f.exec(`UPDATE segment_efforts SET superseded_at = now(), superseded_reason = 'recalculated_replaced' WHERE id = $1`, laterCopy)
		shown("only the earlier course", earlierCopy, "50 other course")
	})
}

// Every page names the gear the activity has now. The copy stored with the time
// is the one from when it was matched.
func TestTimesHaveTheGearOfTheActivity(t *testing.T) {
	f := newRiderPages(t)
	ride := f.rode(f.a, 48, rideOptions{})
	f.rode(f.b, 49, rideOptions{})
	earlier, later := f.gear(f.a, "First test bike"), f.gear(f.a, "Second test bike")
	f.exec(`UPDATE segment_efforts SET gear_id = $2 WHERE activity_id = $1`, ride, earlier)
	name := func(id, gearName *string) string {
		if id == nil || gearName == nil {
			return fmt.Sprint(id != nil, gearName != nil)
		}
		return *gearName + " " + *id
	}
	check := func(what, gearID, gearName string) {
		t.Helper()
		want := "false false"
		if gearID != "" {
			want = gearName + " " + gearID
		}
		history, err := f.bound.GetActivitySegmentEffortHistory(f.request(f.a), ride, f.segmentID)
		if err != nil || len(history) != 1 {
			t.Fatal(history, err)
		}
		own := f.performances(f.a, nil)[0]
		efforts := map[string]model.SegmentEffort{
			"activity": f.efforts(f.a, ride)[0], "own best times": f.personalEfforts(f.a)[0],
			"top places": f.globalEfforts(f.a)[0].SegmentEffort, "history": history[0],
		}
		got := map[string]string{"own times": name(own.GearID, own.GearName)}
		for _, user := range []string{f.a, f.b} {
			board := mustReadPages(f, user, func(ctx context.Context, db *DB) ([]model.SegmentEffort, error) {
				q := filter(nil)
				q.SegmentID, q.ViewerID = f.segmentID, user
				return db.GetSegmentLeaderboardWithQuery(ctx, q)
			})
			efforts["leaderboard for "+map[string]string{f.a: "A", f.b: "B"}[user]] = board[0]
			if board[1].GearID != nil || board[1].GearName != nil {
				t.Errorf("%s: gear of B is %s", what, name(board[1].GearID, board[1].GearName))
			}
		}
		for page, e := range efforts {
			got[page] = name(e.GearID, e.GearName)
		}
		for page, gear := range got {
			if gear != want {
				t.Errorf("%s, %s: gear %q, want %q", what, page, gear, want)
			}
		}
		for _, id := range []string{earlier, later} {
			board, own := []string{}, []string{}
			if id == gearID {
				board, own = []string{"A 48 1/1"}, []string{"48 1/48"}
			}
			f.want(what+", filtered", filter(func(q *model.SegmentLeaderboardQuery) { q.GearID = id }), board...)
			f.wantPerformances(what+", filtered", f.a, func(q *model.SegmentPerformanceQuery) { q.GearID = id }, own...)
		}
	}
	check("none assigned", "", "")
	f.assignGear(ride, earlier)
	check("assigned", earlier, "First test bike")
	f.exec(`UPDATE gear SET name = 'Renamed test bike' WHERE id = $1`, earlier)
	check("renamed", earlier, "Renamed test bike")
	f.assignGear(ride, later)
	check("replaced", later, "Second test bike")
	f.exec(`UPDATE activity_gear_assignments SET role_key = 'secondary' WHERE activity_id = $1`, ride)
	check("no primary gear", "", "")
}

func TestPerformanceFilters(t *testing.T) {
	type query = *model.SegmentPerformanceQuery
	subType := func(id string) func(query) { return func(q query) { q.SubType = id } }
	gear := func(id string) func(query) { return func(q query) { q.GearID = id } }
	electric := func(mode string) func(query) { return func(q query) { q.ElectricMode = mode } }
	t.Run("one at a time and together", func(t *testing.T) {
		f := newRiderPages(t)
		first, second := f.gear(f.a, "First test bike"), f.gear(f.a, "Second test bike")
		f.assignGear(f.rode(f.a, 50, rideOptions{}), first)
		f.assignGear(f.rode(f.a, 47, rideOptions{subType: new("gravel_cycling"), at: minutes(60)}), second)
		f.assignGear(f.rode(f.a, 45, rideOptions{electric: true, at: minutes(120)}), first)
		f.rode(f.a, 51, rideOptions{subType: new(""), at: minutes(180)})
		foreign := f.gear(f.b, "Test bike of B")
		f.assignGear(f.rode(f.b, 40, rideOptions{}), foreign)

		f.wantPerformances("none", f.a, nil, "51 4/45", "45 1/45", "47 2/45", "50 3/45")
		f.wantPerformances("subtype", f.a, subType("mountain"), "45 1/45", "50 2/45")
		f.wantPerformances("no subtype", f.a, subType("generic"), "51 1/51")
		f.wantPerformances("without a motor", f.a, electric("exclude_electric"), "51 3/47", "47 1/47", "50 2/47")
		f.wantPerformances("with a motor", f.a, electric("only_electric"), "45 1/45")
		f.wantPerformances("gear", f.a, gear(first), "45 1/45", "50 2/45")
		f.wantPerformances("gear in capitals", f.a, gear(strings.ToUpper(first)), "45 1/45", "50 2/45")
		f.wantPerformances("no gear", f.a, gear(model.NoGear), "51 1/51")
		f.wantPerformances("together", f.a, func(q query) { q.GearID, q.ElectricMode = first, "exclude_electric" }, "50 1/50")
		for _, id := range []string{foreign, uuid.NewString(), "no such id"} {
			f.wantPerformances("gear "+id, f.a, gear(id))
			f.want("leaderboard, gear "+id, filter(func(q *model.SegmentLeaderboardQuery) { q.GearID = id }), map[string][]string{foreign: {"B 40 1/1"}}[id]...)
		}
		f.want("leaderboard, no gear", filter(func(q *model.SegmentLeaderboardQuery) { q.GearID = model.NoGear }), "A 51 1/1")
	})
	t.Run("another device does not move up", func(t *testing.T) {
		f := newRiderPages(t)
		counting, second := f.rode(f.a, 48, rideOptions{}), f.rode(f.a, 47, rideOptions{electric: true})
		f.group(f.a, counting, second)
		f.wantPerformances("with a motor", f.a, electric("only_electric"))
		if copies := f.performances(f.a, nil)[0].OtherCopies; copies != nil {
			t.Errorf("another device is no copy: %+v", copies)
		}
	})
	t.Run("one traversal on several legs", func(t *testing.T) {
		f := newRiderPages(t)
		bike := f.gear(f.a, "Test bike")
		whole := f.activity(f.a, "public", effortTestStart)
		legs := []string{
			f.rode(f.a, 48, rideOptions{}), f.rode(f.a, 48, rideOptions{subType: new("gravel_cycling"), electric: true}),
			f.rode(f.a, 48, rideOptions{subType: new("gravel_cycling"), electric: true}), f.rode(f.a, 48, rideOptions{}),
		}
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, legs)
		f.assignGear(legs[1], bike)
		f.assignGear(legs[2], bike)
		f.exec(`UPDATE segment_efforts SET created_at = created_at - interval '1 day' WHERE activity_id = $1`, legs[0])
		f.wantPerformances("any", f.a, nil, "48 1/48")
		for what, change := range map[string]func(query){
			"mountain": subType("mountain"), "gravel": subType("gravel_cycling"), "motor": electric("only_electric"),
			"gear": gear(bike), "no gear": gear(model.NoGear),
		} {
			f.wantPerformances(what, f.a, change, "48 1/48")
		}
		// No leg is a mountain bike ride with this bike.
		f.wantPerformances("traits of two legs", f.a, func(q query) { q.SubType, q.GearID = "mountain", bike })
		want := []model.SegmentPerformanceCopy{{SubType: "gravel_cycling", IsElectric: true, GearID: &bike, GearName: new("Test bike")}}
		if got := f.performances(f.a, nil)[0]; got.ActivityID != legs[0] || !reflect.DeepEqual(got.OtherCopies, want) {
			t.Errorf("other copies of %+v, want %+v", got, want)
		}
	})
	t.Run("invalid values", func(t *testing.T) {
		f := newRiderPages(t)
		for _, change := range []func(query){subType("no_such_subtype"), electric("sometimes")} {
			q := model.SegmentPerformanceQuery{SegmentID: f.segmentID, UserID: f.a}
			change(&q)
			if _, err := f.db.GetSegmentPerformances(t.Context(), q); !errors.Is(err, ErrSegmentValidation) {
				t.Errorf("%+v: %v", q, err)
			}
		}
	})
}

func TestPerformancesOfAChosenCourse(t *testing.T) {
	f := newRiderPages(t)
	later, _ := f.laterVersion()
	group := func(id string) func(q *model.SegmentPerformanceQuery) {
		return func(q *model.SegmentPerformanceQuery) {
			q.Scope, q.LeaderboardEquivalenceGroupID = "equivalence_group", id
		}
	}
	all := func(q *model.SegmentPerformanceQuery) { q.Scope = "sport_overall" }
	earlierGroup, laterGroup := leaderboardGroupForVersion(t, f.db, f.versionID), leaderboardGroupForVersion(t, f.db, later)

	// The earlier course was stored the other way round.
	f.exec(`UPDATE segment_versions SET reversed = true WHERE id = $1`, f.versionID)
	f.rode(f.a, 50, rideOptions{})
	both := f.activity(f.a, "public", minutes(60))
	earlierCopy := f.effort(both, minutes(61), 48)
	f.exec(`UPDATE segment_efforts SET is_reverse = true WHERE segment_id = $1`, f.segmentID)
	laterCopy := f.effortOn(f.segmentID, later, both, minutes(61), 48)
	f.effortOn(f.segmentID, later, f.activity(f.a, "public", minutes(120)), minutes(121), 49)
	f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE id = $1`,
		f.effortOn(f.segmentID, later, f.activity(f.a, "public", minutes(180)), minutes(181), 40))

	shows := func(what string, change func(q *model.SegmentPerformanceQuery), id string) {
		t.Helper()
		if got := f.performances(f.a, change)[2].SegmentEffortID; got != id {
			t.Errorf("%s: shows the copy %s, want %s", what, got, id)
		}
	}
	f.wantPerformances("today", f.a, nil, "40 not ranked", "49 2/48", "48 1/48", "50 other course")
	f.wantPerformances("the group of today", f.a, group(laterGroup), "40 not ranked", "49 2/48", "48 1/48", "50 other course")
	shows("today", nil, laterCopy)
	f.wantPerformances("the earlier course", f.a, group(earlierGroup), "40 not ranked other course", "49 other course", "48 1/48", "50 2/48")
	shows("the earlier course", group(earlierGroup), earlierCopy)
	f.wantPerformances("all versions", f.a, all, "40 not ranked", "49 2/48", "48 1/48", "50 3/48")

	other, _ := f.segment()
	var foreign string
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT id FROM segment_leaderboard_equivalence_groups WHERE segment_id = $1 LIMIT 1`, other).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope, group string
		want         error
	}{
		{"equivalence_group", foreign, ErrSegmentNotFound}, {"equivalence_group", uuid.NewString(), ErrSegmentNotFound},
		{"equivalence_group", "no such id", ErrSegmentValidation}, {"equivalence_group", "", ErrSegmentValidation},
		{"current_version", "", ErrSegmentValidation}, {"version", "", ErrSegmentValidation}, {"else", "", ErrSegmentValidation},
	} {
		if _, err := f.db.GetSegmentPerformances(t.Context(), model.SegmentPerformanceQuery{
			SegmentID: f.segmentID, UserID: f.a, Scope: tc.scope, LeaderboardEquivalenceGroupID: tc.group,
		}); !errors.Is(err, tc.want) {
			t.Errorf("scope %q %q: %v, want %v", tc.scope, tc.group, err, tc.want)
		}
	}
	// Without a course that is valid today, the last one counts.
	f.exec(`UPDATE segment_versions SET valid_until_at = now() - interval '1 hour' WHERE id = $1`, later)
	f.wantPerformances("no course of today", f.a, nil, "40 not ranked", "49 2/48", "48 1/48", "50 other course")
}
