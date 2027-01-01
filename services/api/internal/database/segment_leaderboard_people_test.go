package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// crowd adds n people with one public time each: first, first+1 and so on.
func (f *effortCountingFixture) crowd(n, first int) {
	f.t.Helper()
	tag := "crowd-" + uuid.NewString()[:8]
	f.t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM segment_efforts WHERE user_id IN (SELECT id FROM users WHERE username LIKE $1)`, tag+"%")
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM users WHERE username LIKE $1`, tag+"%")
	})
	f.exec(`INSERT INTO users (username, email, registration_source)
		SELECT $1 || '-' || i, $1 || '-' || i || '@test.localhost', 'test' FROM generate_series(1, $2::int) i`, tag, n)
	f.exec(`INSERT INTO activities (user_id, sport_type, sub_type, title, started_at, moving_time_s, elapsed_time_s, file_hash, visibility, enrichment_status)
		SELECT id, 'cycling', 'mountain', 'Test ride', $2, 600, 600, username, 'public', 'complete' FROM users WHERE username LIKE $1`, tag+"%", effortTestStart)
	f.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard)
		SELECT $2, $3, a.id, a.user_id, a.started_at, $4::int + split_part(a.file_hash, '-', 3)::int - 1, false, 'cycling', 'mountain', true
		FROM activities a WHERE a.file_hash LIKE $1`, tag+"%", f.segmentID, f.versionID, first)
}

// peopleFixture is a segment with the riders A, B and C.
type peopleFixture struct {
	*effortCountingFixture
	a, b, c string
	// viewer is signed in, or empty for a guest.
	viewer string
}

func newPeopleFixture(t *testing.T) *peopleFixture {
	t.Helper()
	f := &peopleFixture{effortCountingFixture: newEffortCountingFixture(t)}
	f.a, f.b, f.c = f.user(), f.user(), f.user()
	return f
}

type rideOptions struct {
	private  bool
	electric bool
	// subType is mountain unless given.
	subType *string
	// at is effortTestStart unless given.
	at time.Time
	// zone is NULL unless given.
	zone *string
}

// rode stores an activity with one time and returns it.
func (f *peopleFixture) rode(rider string, elapsed int, o rideOptions) string {
	f.t.Helper()
	visibility := "public"
	if o.private {
		visibility = "private"
	}
	if o.at.IsZero() {
		o.at = effortTestStart
	}
	id := f.activity(rider, visibility, o.at)
	if o.subType == nil {
		o.subType = new("mountain")
	}
	f.exec(`UPDATE activities SET sub_type = $2, is_electric = $3, timezone = $4 WHERE id = $1`, id, *o.subType, o.electric, o.zone)
	f.effort(id, o.at.Add(time.Minute), elapsed)
	return id
}

// filter is the leaderboard the window asks for: one sport, one direction.
func filter(change func(q *model.SegmentLeaderboardQuery)) model.SegmentLeaderboardQuery {
	forward := false
	q := model.SegmentLeaderboardQuery{SportType: "cycling", IsReverse: &forward}
	if change != nil {
		change(&q)
	}
	return q
}

func (f *peopleFixture) rows(q model.SegmentLeaderboardQuery) []model.SegmentEffort {
	f.t.Helper()
	q.SegmentID, q.ViewerID = f.segmentID, f.viewer
	efforts, err := f.db.GetSegmentLeaderboardWithQuery(f.t.Context(), q)
	if err != nil {
		f.t.Fatal(err)
	}
	return efforts
}

// describe writes a row as "<rider> <time> <place>/<people>", with the personal
// rank if there is one.
func (f *peopleFixture) describe(e model.SegmentEffort) string {
	name := map[string]string{f.a: "A", f.b: "B", f.c: "C"}[e.UserID]
	place := "-"
	if e.RankOverall != nil {
		place = fmt.Sprint(*e.RankOverall)
	}
	row := fmt.Sprintf("%s %d %s/%d", name, e.ElapsedTimeS, place, *e.ParticipantCount)
	if e.PersonalRank != nil {
		row += fmt.Sprintf(" own %d", *e.PersonalRank)
	}
	return row
}

func (f *peopleFixture) want(what string, q model.SegmentLeaderboardQuery, want ...string) {
	f.t.Helper()
	got := []string{}
	for _, e := range f.rows(q) {
		got = append(got, f.describe(e))
	}
	if !slices.Equal(got, want) {
		f.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// offer returns the filters of the only leaderboard, forward, or nil.
func (f *peopleFixture) offer(viewer string) (public, own *model.SegmentLeaderboardChoices) {
	f.t.Helper()
	versions, err := f.db.GetSegmentVersions(f.t.Context(), f.segmentID, viewer, false, false)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(versions.Sports) == 0 {
		return nil, nil
	}
	if len(versions.Sports) != 1 || len(versions.Sports[0].Groups) != 1 {
		f.t.Fatalf("sports: %+v", versions.Sports)
	}
	filters := versions.Sports[0].Groups[0].Filters
	if filters.Own != nil {
		own = filters.Own.Forward
	}
	return filters.Public.Forward, own
}

func (f *peopleFixture) wantOffer(what string, got *model.SegmentLeaderboardChoices, want *model.SegmentLeaderboardChoices) {
	f.t.Helper()
	if !reflect.DeepEqual(got, want) {
		f.t.Errorf("%s: offer %+v, want %+v", what, got, want)
	}
}

func onlyOwn(q *model.SegmentLeaderboardQuery)  { q.OnlyOwn = true }
func mountain(q *model.SegmentLeaderboardQuery) { q.SubType = "mountain" }

func TestEachPersonHasOnePlace(t *testing.T) {
	t.Run("several times", func(t *testing.T) {
		f := newPeopleFixture(t)
		for i, elapsed := range []int{50, 48, 50} {
			f.rode(f.a, elapsed, rideOptions{at: minutes(i * 60)})
		}
		f.rode(f.b, 49, rideOptions{})
		f.want("guest", filter(nil), "A 48 1/2", "B 49 2/2")
		f.viewer = f.a
		f.want("A", filter(nil), "A 48 1/2 own 1", "B 49 2/2")
		f.want("only A", filter(onlyOwn), "A 48 1/2 own 1", "A 50 -/2 own 2", "A 50 -/2 own 3")
	})
	t.Run("a faster private time", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 45, rideOptions{private: true})
		f.rode(f.a, 48, rideOptions{at: minutes(60)})
		f.rode(f.b, 49, rideOptions{})
		f.want("guest", filter(nil), "A 48 1/2", "B 49 2/2")
		f.viewer = f.b
		f.want("B", filter(nil), "A 48 1/2", "B 49 2/2 own 1")
		f.viewer = f.a
		f.want("A", filter(nil), "A 48 1/2 own 2", "B 49 2/2")
		f.want("only A", filter(onlyOwn), "A 45 -/2 own 1", "A 48 1/2 own 2")
	})
	t.Run("only private times", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 45, rideOptions{private: true})
		f.rode(f.b, 49, rideOptions{})
		f.viewer = f.a
		f.want("A", filter(nil), "B 49 1/1")
		f.want("only A", filter(onlyOwn), "A 45 -/1 own 1")
	})
	t.Run("equal times", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{at: minutes(60)})
		f.rode(f.b, 48, rideOptions{})
		f.want("guest", filter(nil), "B 48 1/2", "A 48 2/2")
	})
	t.Run("private segment", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.exec(`UPDATE segments SET visibility = 'private', created_by = $2 WHERE id = $1`, f.segmentID, f.a)
		for i := range 5 {
			f.rode(f.a, 50+i, rideOptions{at: minutes(i * 60)})
		}
		f.viewer = f.a
		f.want("all", filter(nil), "A 50 1/1 own 1")
		if own := f.rows(filter(onlyOwn)); len(own) != 5 {
			t.Errorf("%d own times, want 5", len(own))
		}
	})
	t.Run("deleted account", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.deleteAccount(f.a)
		f.want("deleted", filter(nil), "B 49 1/1")
		f.restoreAccount(f.a)
		f.want("restored", filter(nil), "A 48 1/2", "B 49 2/2")
	})
}

func TestLeaderboardFilters(t *testing.T) {
	days := func(from, to string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) { q.Days = calendar.Range{From: from, To: to} })
	}
	motor := func(mode string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) { q.ElectricMode = mode })
	}
	subType := func(id string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) { q.SubType = id })
	}
	t.Run("period", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{at: effortTestStart.AddDate(-1, 0, 0)})
		f.rode(f.a, 52, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.want("this year", days("2026-01-01", "2026-12-31"), "B 49 1/2", "A 52 2/2")
		f.want("from", days("2026-01-01", ""), "B 49 1/2", "A 52 2/2")
		f.want("one day", days("2026-05-14", "2026-05-14"), "B 49 1/2", "A 52 2/2")
		f.want("to", days("", "2025-05-14"), "A 48 1/1")
		f.want("nothing", days("2026-05-15", ""))
		f.viewer = f.a
		f.want("personal rank", days("2026-01-01", ""), "B 49 1/2", "A 52 2/2 own 1")
	})
	t.Run("subtype", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{})
		f.rode(f.a, 47, rideOptions{subType: new("gravel_cycling"), at: minutes(60)})
		f.want("mountain", filter(mountain), "A 48 1/1")
		f.want("any", filter(nil), "A 47 1/1")
		public, _ := f.offer("")
		f.wantOffer("both", public, &model.SegmentLeaderboardChoices{SubTypes: public.SubTypes, NonElectric: true})
		if !slices.Equal(sortedIDs(public.SubTypes...), []string{"gravel_cycling", "mountain"}) {
			t.Errorf("subtypes %v", public.SubTypes)
		}
	})
	t.Run("no subtype", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{subType: new("")})
		f.exec(`UPDATE activities SET sub_type = NULL WHERE id = $1`, f.rode(f.b, 49, rideOptions{}))
		f.rode(f.c, 47, rideOptions{})
		f.want("none", subType("generic"), "A 48 1/2", "B 49 2/2")
		public, _ := f.offer("")
		f.wantOffer("none last", public, &model.SegmentLeaderboardChoices{SubTypes: []string{"mountain", "generic"}, NonElectric: true})
		if row := f.rows(subType("generic"))[0]; row.SubType != "generic" {
			t.Errorf("subtype of the row %q", row.SubType)
		}
	})
	t.Run("motor", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 45, rideOptions{electric: true})
		f.rode(f.a, 50, rideOptions{at: minutes(60)})
		f.rode(f.b, 47, rideOptions{electric: true})
		f.rode(f.c, 49, rideOptions{})
		f.want("without", motor("exclude_electric"), "C 49 1/2", "A 50 2/2")
		f.want("only", motor("only_electric"), "A 45 1/2", "B 47 2/2")
		public, _ := f.offer("")
		f.wantOffer("both", public, &model.SegmentLeaderboardChoices{SubTypes: []string{"mountain"}, Electric: true, NonElectric: true})
	})
	t.Run("another device does not move up", func(t *testing.T) {
		f := newPeopleFixture(t)
		counting, second := f.rode(f.a, 48, rideOptions{subType: new("gravel_cycling")}), f.rode(f.a, 47, rideOptions{electric: true})
		f.group(f.a, counting, second)
		f.want("mountain", filter(mountain))
		f.want("only electric", motor("only_electric"))
		f.want("any", filter(nil), "A 48 1/1")
		public, own := f.offer(f.a)
		choices := &model.SegmentLeaderboardChoices{SubTypes: []string{"gravel_cycling"}, NonElectric: true}
		f.wantOffer("public", public, choices)
		f.wantOffer("own", own, choices)
	})
	t.Run("one traversal on two legs", func(t *testing.T) {
		f := newPeopleFixture(t)
		whole := f.activity(f.a, "public", effortTestStart)
		legs := []string{f.rode(f.a, 48, rideOptions{}), f.rode(f.a, 48, rideOptions{subType: new("gravel_cycling"), electric: true})}
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, legs)
		f.viewer = f.a
		for what, q := range map[string]model.SegmentLeaderboardQuery{
			"any": filter(nil), "mountain": filter(mountain), "gravel": subType("gravel_cycling"), "electric": motor("only_electric"),
		} {
			f.want(what, q, "A 48 1/1 own 1")
			onlyOwn(&q)
			f.want("own "+what, q, "A 48 1/1 own 1")
		}
		public, _ := f.offer(f.a)
		if len(public.SubTypes) != 2 || !public.Electric || !public.NonElectric {
			t.Errorf("offer %+v", public)
		}
		// The numbers the window chooses by count it once.
		versions, err := f.db.GetSegmentVersions(t.Context(), f.segmentID, f.a, false, false)
		if err != nil || versions.Sports[0].Groups[0].Own.Forward != 1 {
			t.Errorf("own times: %+v, %v", versions.Sports, err)
		}
	})
	t.Run("subtype of a private time", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{})
		f.rode(f.b, 40, rideOptions{private: true, subType: new("gravel_cycling"), electric: true})
		mine := &model.SegmentLeaderboardChoices{SubTypes: []string{"mountain"}, NonElectric: true}
		for _, viewer := range []string{"", f.a} {
			f.viewer = viewer
			public, _ := f.offer(viewer)
			f.wantOffer("public", public, mine)
			f.want("gravel", subType("gravel_cycling"))
			f.want("a subtype without times", subType("road"))
			f.want("electric", motor("only_electric"))
		}
		f.viewer = f.b
		public, own := f.offer(f.b)
		f.wantOffer("public for B", public, mine)
		f.wantOffer("own for B", own, &model.SegmentLeaderboardChoices{SubTypes: []string{"gravel_cycling"}, Electric: true})
	})
	t.Run("times waiting for a zone check", func(t *testing.T) {
		f := newPeopleFixture(t)
		f.rode(f.a, 48, rideOptions{subType: new("gravel_cycling")})
		f.rode(f.b, 49, rideOptions{})
		f.exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold) VALUES ($1, $2, true)`, f.a, f.segmentID)
		f.want("waiting", filter(nil), "B 49 1/1")
		f.want("waiting, filtered", subType("gravel_cycling"))
		public, _ := f.offer("")
		f.wantOffer("waiting", public, &model.SegmentLeaderboardChoices{SubTypes: []string{"mountain"}, NonElectric: true})
		f.exec(`DELETE FROM segment_effort_zone_checks WHERE user_id = $1`, f.a)
		f.want("checked", filter(nil), "A 48 1/2", "B 49 2/2")
		if public, _ = f.offer(""); len(public.SubTypes) != 2 {
			t.Errorf("offer after the check: %+v", public)
		}
	})
	t.Run("unknown values", func(t *testing.T) {
		f := newPeopleFixture(t)
		unknown := subType("no_such_subtype")
		anySport := unknown
		anySport.SportType = ""
		otherSport := mountainOf("running")
		for _, q := range []model.SegmentLeaderboardQuery{unknown, anySport, otherSport} {
			q.SegmentID = f.segmentID
			if _, err := f.db.GetSegmentLeaderboardWithQuery(t.Context(), q); !errors.Is(err, ErrSegmentValidation) {
				t.Errorf("%q of %q: %v", q.SubType, q.SportType, err)
			}
		}
	})
}

func mountainOf(sportType string) model.SegmentLeaderboardQuery {
	q := filter(mountain)
	q.SportType = sportType
	return q
}

func TestViewerFollowsTheFirstHundred(t *testing.T) {
	f := newPeopleFixture(t)
	f.crowd(139, 100)
	ride := f.rode(f.a, 218, rideOptions{at: minutes(1)})
	f.viewer = f.a

	rows := f.rows(filter(nil))
	if len(rows) != 101 || f.describe(rows[100]) != "A 218 120/140 own 1" {
		t.Fatalf("%d rows, the last %s", len(rows), f.describe(rows[len(rows)-1]))
	}
	for i, row := range rows[:100] {
		if *row.RankOverall != i+1 || row.UserID == f.a {
			t.Fatalf("row %d: %s", i, f.describe(row))
		}
	}
	// Several leaderboards at once share the limit and leave out the extra row.
	all := filter(nil)
	all.IsReverse = nil
	if rows := f.rows(all); len(rows) != 100 || *rows[99].ParticipantCount != 140 {
		t.Errorf("both directions: %d rows", len(rows))
	}
	f.viewer = ""
	if rows := f.rows(filter(nil)); len(rows) != 100 {
		t.Errorf("guest: %d rows", len(rows))
	}

	f.viewer = f.a
	f.exec(`UPDATE segment_efforts SET elapsed_time_s = 138 WHERE activity_id = $1`, ride)
	rows = f.rows(filter(nil))
	if len(rows) != 100 || f.describe(rows[39]) != "A 138 40/140 own 1" {
		t.Errorf("%d rows, row 40 %s", len(rows), f.describe(rows[39]))
	}
}

// sorted asks for the leaderboard in another order.
func sorted(by, order string, limit int) model.SegmentLeaderboardQuery {
	return filter(func(q *model.SegmentLeaderboardQuery) { q.Sort, q.Order, q.Limit = by, order, limit })
}

func TestLeaderboardOrder(t *testing.T) {
	f := newPeopleFixture(t)
	f.rode(f.a, 50, rideOptions{at: minutes(24 * 60)})
	f.rode(f.b, 50, rideOptions{at: minutes(60)})
	f.rode(f.c, 55, rideOptions{at: minutes(30)})
	f.want("slowest first", sorted("time", "desc", 0), "C 55 3/3", "A 50 2/3", "B 50 1/3")
	f.want("only the order", sorted("", "desc", 0), "C 55 3/3", "A 50 2/3", "B 50 1/3")
	f.want("earliest first", sorted("date", "asc", 0), "C 55 3/3", "B 50 1/3", "A 50 2/3")
	f.want("latest first", sorted("date", "desc", 0), "A 50 2/3", "B 50 1/3", "C 55 3/3")
	f.want("two", sorted("date", "desc", 2), "A 50 2/3", "B 50 1/3")
	f.viewer = f.b
	f.want("the viewer follows", sorted("time", "desc", 1), "C 55 3/3", "B 50 1/3 own 1")
	f.want("the viewer is there", sorted("date", "asc", 2), "C 55 3/3", "B 50 1/3 own 1")

	// The day is the one where the ride began, whatever the order of the instants.
	f.exec(`UPDATE activities SET started_at = '2026-05-15T23:30:00Z', timezone = 'Pacific/Auckland' WHERE user_id = $1`, f.c)
	f.want("latest day first", sorted("date", "desc", 0), "C 55 3/3", "A 50 2/3", "B 50 1/3 own 1")

	for _, change := range []func(q *model.SegmentLeaderboardQuery){
		func(q *model.SegmentLeaderboardQuery) { q.Sort = "name" },
		func(q *model.SegmentLeaderboardQuery) { q.Order = "random" },
		func(q *model.SegmentLeaderboardQuery) { q.Limit = -1 },
		func(q *model.SegmentLeaderboardQuery) { q.Limit = model.MaxLeaderboardRows + 1 },
		func(q *model.SegmentLeaderboardQuery) { q.Sort, q.SportType = "date", "" },
		func(q *model.SegmentLeaderboardQuery) { q.Order, q.IsReverse = "desc", nil },
		func(q *model.SegmentLeaderboardQuery) { q.Limit, q.OnlyOwn = 10, true },
	} {
		q := filter(change)
		q.SegmentID, q.ViewerID = f.segmentID, f.a
		if _, err := f.db.GetSegmentLeaderboardWithQuery(t.Context(), q); !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("sort %q, order %q, limit %d: %v", q.Sort, q.Order, q.Limit, err)
		}
	}
}

// A longer list repeats the shorter one, and descending is the exact reverse of
// ascending, also with many equal times on one day.
func TestLeaderboardPages(t *testing.T) {
	f := newPeopleFixture(t)
	f.crowd(247, 100)
	f.exec(`UPDATE segment_efforts SET elapsed_time_s = 100 + elapsed_time_s % 7, started_at = started_at + elapsed_time_s % 5 * interval '1 minute' WHERE segment_id = $1`, f.segmentID)
	f.exec(`UPDATE activities a SET started_at = a.started_at + se.elapsed_time_s % 3 * interval '1 day' FROM segment_efforts se WHERE se.activity_id = a.id AND se.segment_id = $1`, f.segmentID)
	f.rode(f.a, 99, rideOptions{})
	f.rode(f.b, 100, rideOptions{private: true})
	f.rode(f.b, 200, rideOptions{at: minutes(60)})
	f.rode(f.c, 201, rideOptions{at: minutes(60)})
	f.viewer = f.b
	ids := func(q model.SegmentLeaderboardQuery) []string {
		t.Helper()
		ids := []string{}
		for _, e := range f.rows(q) {
			if *e.ParticipantCount != 250 || e.BestTimeS == nil || *e.BestTimeS != 99 {
				t.Fatalf("row %s names the best time %v", f.describe(e), e.BestTimeS)
			}
			ids = append(ids, e.ID)
		}
		return ids
	}
	for _, by := range []string{"time", "date"} {
		asc, desc := ids(sorted(by, "asc", 1000)), ids(sorted(by, "desc", 1000))
		if len(asc) != 250 || len(desc) != 250 {
			t.Fatalf("%s: %d and %d rows", by, len(asc), len(desc))
		}
		reversed := slices.Clone(desc)
		slices.Reverse(reversed)
		if !slices.Equal(asc, reversed) {
			t.Errorf("%s: descending is not the reverse of ascending", by)
		}
		for order, all := range map[string][]string{"asc": asc, "desc": desc} {
			for _, limit := range []int{0, 1, 100, 200, 249} {
				got, shown := ids(sorted(by, order, limit)), max(limit, 1)
				if limit == 0 {
					shown = 100
				}
				if !slices.Equal(got[:shown], all[:shown]) || len(got) > shown+1 {
					t.Errorf("%s %s: the first %d rows differ from the whole list", by, order, shown)
				}
				own := slices.IndexFunc(f.rows(sorted(by, order, limit)), func(e model.SegmentEffort) bool { return e.UserID == f.b })
				if own < 0 || own > shown || len(got) == shown+1 != (own == shown) {
					t.Errorf("%s %s %d: the viewer is in row %d of %d", by, order, limit, own, len(got))
				}
			}
		}
	}
	places := f.rows(sorted("time", "asc", 1000))
	for i, e := range places {
		if *e.RankOverall != i+1 {
			t.Fatalf("row %d has place %d", i, *e.RankOverall)
		}
	}
	f.viewer = ""
	if guest := ids(sorted("date", "desc", 7)); len(guest) != 7 {
		t.Errorf("guest: %d rows", len(guest))
	}
}

// Without a sport or direction, each row has its place on its own leaderboard.
func TestSeveralLeaderboardsAtOnce(t *testing.T) {
	f := newPeopleFixture(t)
	f.rode(f.a, 48, rideOptions{})
	f.rode(f.b, 49, rideOptions{})
	running, reverse := f.rode(f.a, 60, rideOptions{at: minutes(60)}), f.rode(f.c, 70, rideOptions{})
	f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, running)
	f.exec(`UPDATE segment_efforts SET is_reverse = true WHERE activity_id = $1`, reverse)
	f.want("all", model.SegmentLeaderboardQuery{}, "A 48 1/2", "B 49 2/2", "A 60 1/1", "C 70 1/1")
	f.want("cycling", model.SegmentLeaderboardQuery{SportType: "cycling"}, "A 48 1/2", "B 49 2/2", "C 70 1/1")

	// Two legs hold the same traversal in two sports: it has a place in both.
	whole := f.activity(f.c, "public", effortTestStart)
	legs := []string{f.rode(f.c, 50, rideOptions{}), f.rode(f.c, 50, rideOptions{})}
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, whole, legs)
	f.exec(`UPDATE segment_efforts SET leaderboard_sport_type = 'running' WHERE activity_id = $1`, legs[1])
	got := map[string]string{}
	for _, row := range f.rows(model.SegmentLeaderboardQuery{}) {
		if row.UserID == f.c && row.ElapsedTimeS == 50 {
			got[row.ActivityID] = f.describe(row)
		}
	}
	if want := map[string]string{legs[0]: "C 50 3/3", legs[1]: "C 50 1/2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("legs: %v, want %v", got, want)
	}
}

func TestVersionsThatCannotBeCompared(t *testing.T) {
	f := newPeopleFixture(t)
	later := uuid.NewString()
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 2, ST_GeomFromText('LINESTRING(10 0, 10.03 0)', 4326), CURRENT_DATE, '2026-01-01', $3)`, later, f.segmentID, f.ownerID)
	f.rode(f.a, 48, rideOptions{})
	f.rode(f.b, 47, rideOptions{})
	f.effortOn(f.segmentID, later, f.activity(f.a, "public", minutes(60)), minutes(60), 46)
	version := func(id string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) {
			q.Scope, q.LeaderboardEquivalenceGroupID = "equivalence_group", leaderboardGroupForVersion(t, f.db, id)
		})
	}
	f.want("earlier", version(f.versionID), "B 47 1/2", "A 48 2/2")
	f.want("later", version(later), "A 46 1/1")
	f.want("all versions", filter(func(q *model.SegmentLeaderboardQuery) { q.Scope = "sport_overall" }), "A 46 1/2", "B 47 2/2")

	// The subtypes of all versions come in the order of the sport list, and one
	// that only the viewer has times for is not named to others.
	def, _ := sport.GetSportDef("cycling")
	ordered := []string{}
	for _, subType := range sport.OrderedSubTypes(def) {
		if slices.Contains([]string{"mountain", "road"}, subType.SubType) {
			ordered = append(ordered, subType.SubType)
		}
	}
	f.rode(f.a, 60, rideOptions{subType: new(""), at: minutes(120)})
	f.rode(f.a, 61, rideOptions{subType: new("gravel_cycling"), private: true, at: minutes(240)})
	other := f.activity(f.a, "public", minutes(360))
	f.exec(`UPDATE activities SET sub_type = 'road' WHERE id = $1`, other)
	f.effortOn(f.segmentID, later, other, minutes(360), 62)
	public := append(slices.Clone(ordered), sport.ParentOnlySubTypeSentinel)
	for viewer, want := range map[string][]string{"": public, f.b: public, f.a: nil} {
		versions, err := f.db.GetSegmentVersions(t.Context(), f.segmentID, viewer, false, false)
		if err != nil || len(versions.Sports) != 1 || len(versions.Sports[0].Groups) != 2 {
			t.Fatalf("versions: %+v, %v", versions, err)
		}
		got := versions.Sports[0].SubTypes
		if viewer == f.a {
			if len(got) != 4 || !slices.Contains(got, "gravel_cycling") || got[3] != sport.ParentOnlySubTypeSentinel {
				t.Errorf("own subtypes %v", got)
			}
		} else if !slices.Equal(got, want) {
			t.Errorf("subtypes %v, want %v", got, want)
		}
	}
}

// The day is the one where the ride began. Zones the database cannot convert
// count as UTC and do not keep others from seeing the leaderboard.
func TestLeaderboardDaysFollowTheRide(t *testing.T) {
	f := newPeopleFixture(t)
	night := time.Date(2026, 5, 15, 6, 30, 0, 0, time.UTC)
	f.rode(f.a, 48, rideOptions{at: night, zone: new("America/Los_Angeles")}) // 23:30 on the day before
	f.rode(f.b, 49, rideOptions{at: night, zone: new("Mars/Base")})
	f.rode(f.c, 50, rideOptions{at: night, zone: new("")})
	unset := f.user()
	f.rode(unset, 51, rideOptions{at: night})
	// Nobody sees this ride, but its zone takes part in the query.
	f.rode(f.ownerID, 40, rideOptions{at: night, zone: new("Mars/Other"), private: true})

	on := func(day string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) { q.Days = calendar.Range{From: day, To: day} })
	}
	check := func(what string) {
		t.Helper()
		days := []string{}
		for _, row := range f.rows(filter(nil)) {
			days = append(days, row.LocalDate)
		}
		if want := []string{"2026-05-14", "2026-05-15", "2026-05-15", "2026-05-15"}; !slices.Equal(days, want) {
			t.Errorf("%s: days %v, want %v", what, days, want)
		}
		f.want(what+", the day before", on("2026-05-14"), "A 48 1/1")
		if rows := f.rows(on("2026-05-15")); len(rows) != 3 || *rows[0].ParticipantCount != 3 {
			t.Errorf("%s: %d rows on the day in UTC", what, len(rows))
		}
	}
	check("as the owner of the database")
	// Under the roles of the application, the zones are read with the rights of
	// the leaderboard.
	efforts, err := strictDB(t).GetSegmentLeaderboardWithQuery(dbaccount.As(t.Context(), f.a), model.SegmentLeaderboardQuery{
		SegmentID: f.segmentID, ViewerID: f.a, SportType: "cycling", Days: calendar.Range{From: "2026-05-15"},
	})
	if err != nil || len(efforts) != 3 {
		t.Errorf("application roles: %d rows, %v", len(efforts), err)
	}
}
