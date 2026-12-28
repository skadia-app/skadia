package handler

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestCoursePasses(t *testing.T) {
	overlap := [][2]float64{{0, 0}, {200, 0}, {200, 200}, {0, 200}, {0, 20}}
	gap := [][2]float64{{0, 0}, {200, 0}, {200, 200}, {0, 200}, {0, 100}}
	short := [][2]float64{{0, 0}, {60, 0}}
	way := [][2]float64{{0, 0}, {200, 0}}
	shortcut := [][2]float64{{0, 0}, {0, 100}}
	for _, tc := range []struct {
		name         string
		course, ride [][2]float64
		want         []float64
	}{
		{"closed", lapSquare400, lapSquare400, []float64{400}},
		{"overlap", overlap, overlap, []float64{780}},
		{"overlap three", overlap, threePassesAlong(overlap), []float64{780, 780, 780}},
		{"overlap reverse", overlap, overlap, []float64{-780}},
		{"gap", gap, gap, []float64{700}},
		{"gap three", gap, threePassesAlong(gap), []float64{700, 700, 700}},
		{"gap reverse", gap, gap, []float64{-700}},
		{"short", short, short, []float64{60}},
		{"return", way, [][2]float64{{0, 0}, {200, 0}, {0, 0}}, []float64{200, -200}},
		{"shortcut", gap, shortcut, []float64{100}},
		{"closed reverse", lapSquare400, lapSquare400, []float64{-400}},
		{"one end", way, short, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			course := lapStream(lapRide(tc.course), time.Second)
			stream := lapRide(tc.ride)
			if len(tc.want) > 0 && tc.want[0] < 0 {
				slices.Reverse(stream)
			}
			line := measurePassLine(gpsStreamToLineString(course))
			last := course[len(course)-1]
			ep := database.SegmentEndpoints{EndLat: last.Lat, EndLng: last.Lng, LengthM: line.metres[len(course)-1]}
			got := coursePasses(lapStream(stream, time.Second), ep, line)
			if len(got) != len(tc.want) {
				t.Fatalf("passes %+v, want %v", got, tc.want)
			}
			for i, p := range got {
				if math.Abs(p.DistanceM-math.Abs(tc.want[i])) > 0.1 || p.Reversed != (tc.want[i] < 0) || !p.EndedAt.After(p.StartedAt) {
					t.Fatalf("pass %+v, want %v", p, tc.want[i])
				}
			}
		})
	}
}

func threePassesAlong(way [][2]float64) [][2]float64 {
	return slices.Concat(way, way, way)
}

func (s *lapTestServer) readCoursePage(t *testing.T, path, cursor string) coursePage {
	t.Helper()
	var page coursePage
	if err := json.Unmarshal(s.request(t, "GET", path+"?cursor="+url.QueryEscape(cursor), s.userID, "", 200), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestCoursePublishedRoute_DB(t *testing.T) {
	s := courseServer(t)
	routes := routePublicationRouter(s.h)
	routeID := insertTestRoute(t, s.h, s.userID)
	snapshot := createRouteSnapshotViaHandler(t, routes, routeID, s.userID, "published-course")
	result := performRoutePublicationRequest(t, routes, "POST", "/api/v1/routes/"+routeID+"/publish-course", `{
 "route_snapshot_id":"`+snapshot+`","source_route_version":1,"equivalence_decision":"version_specific","visibility":"private",
 "publish_policy":"new_course","compatibility_preset":"standard","operation_id":"publish-ride-test"}`, s.userID)
	var pub PublishRouteCourseResponse
	if result.Code != 201 || json.Unmarshal(result.Body.Bytes(), &pub) != nil {
		t.Fatalf("publish: %d %s", result.Code, result.Body.String())
	}
	checkCourseProblem(t, s.request(t, "GET", "/api/v1/segments/"+pub.CourseSegmentID+"/course-activities", s.userID, "", 422), "segment_course_not_editable", "from_route")
}

func TestCourseActivityList_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "private")
	path := "/api/v1/segments/" + id + "/course-activities"
	s.request(t, "GET", path+"?cursor=bad", s.userID, "", 400)
	at := time.Now().UTC().Truncate(time.Second)
	points := [][2]float64{{0, 0.0009}, {0, 0.0015}, {0, 0.002}, {0, 0.0027}}
	ride := func() string { return s.rideAt(t, points, at) }
	foreign := s.rideForUserAt(t, insertTestUser(t, s.pool), "cycling", "public", points, at.Add(time.Hour))
	ep, wkb, err := s.h.DB.EditableCourse(t.Context(), id, s.userID)
	if err != nil || len(wkb) == 0 {
		t.Fatal(err)
	}
	candidates, err := s.h.DB.CourseCandidates(t.Context(), s.userID, "", ep, 61)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("foreign candidates: %+v, %v", candidates, err)
	}
	if _, err := s.h.DB.OwnedCoursePositions(t.Context(), s.userID, foreign); !errors.Is(err, database.ErrActivityNotFound) {
		t.Fatalf("unexpected owner result %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE activities SET is_indoor=true WHERE id=$1", ride())
	exec("UPDATE activities SET is_virtual=true WHERE id=$1", ride())
	exec("UPDATE activities SET ended_at=started_at+interval '10 seconds' WHERE id=$1", ride())
	s.rideAt(t, points[:2], at)
	leg, merged, first, second := ride(), ride(), ride(), ride()
	exec("UPDATE activities SET parent_id=$1 WHERE id=$2", ride(), leg)
	exec("INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id) VALUES($1,$2,'gps',$3)", merged, ride(), s.userID)
	s.groupActivities(t, s.userID, first, second)
	rev := slices.Clone(points)
	slices.Reverse(rev)
	back := s.rideForUserAt(t, s.userID, "running", "private", rev, at)
	both := s.rideAt(t, lapRide([][2]float64{{0, 0}, {400, 0}, {0, 0}}), at)
	want := []string{leg, merged, first, second, back, both}
	for len(want) < 25 {
		want = append(want, ride())
	}
	slices.Sort(want)
	slices.Reverse(want)
	one := s.readCoursePage(t, path, "")
	if len(one.Activities) != 20 || one.Next == "" {
		t.Fatalf("first page %d, next=%q", len(one.Activities), one.Next)
	}
	two := s.readCoursePage(t, path, one.Next)
	if len(two.Activities) != 5 || two.Next != "" {
		t.Fatalf("second page %d, next=%q", len(two.Activities), two.Next)
	}
	for i, a := range slices.Concat(one.Activities, two.Activities) {
		if a.ID != want[i] || len(a.Passes) == 0 || a.Passes[0].Reversed != (a.ID == back) || (a.ID == both && len(a.Passes) != 2) {
			t.Fatalf("ride %d: %+v, want %s", i, a, want[i])
		}
	}
}

func TestCourseActivityCursor_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "private")
	s.saveCourse(t, id, courseLine("[0,0],[0.00054,0]"), courseCorrection)
	path := "/api/v1/segments/" + id + "/course-activities"
	at := time.Now().UTC().Truncate(time.Second)
	for range 61 {
		s.rideAt(t, [][2]float64{{0, 0.00027}, {0, 0.00027}}, at)
	}
	last := s.rideAt(t, [][2]float64{{0, 0}, {0, 0.00054}}, at.Add(-time.Hour))
	first := s.readCoursePage(t, path, "")
	if len(first.Activities) != 0 || first.Next == "" {
		t.Fatalf("empty page %+v", first)
	}
	more := s.readCoursePage(t, path, first.Next)
	if len(more.Activities) != 1 || more.Activities[0].ID != last || more.Next != "" {
		t.Fatalf("last page %+v", more)
	}
	ep, wkb, err := s.h.DB.EditableCourse(t.Context(), id, s.userID)
	if err != nil || len(wkb) == 0 {
		t.Fatal(err)
	}
	candidates, err := s.h.DB.CourseCandidates(t.Context(), s.userID, "", ep, 62)
	if err != nil || len(candidates) != 62 || first.Next != candidates[59].Cursor() {
		t.Fatalf("wrong boundary: %v", err)
	}
	page, err := s.h.coursePage(t.Context(), s.userID, "", ep, passLine{}, time.Now().Add(-time.Second))
	if err != nil || page.Next != candidates[0].Cursor() {
		t.Fatalf("expired page: %+v %v", page, err)
	}
}

func TestCourseActivityScopes(t *testing.T) {
	rule := middleware.DefaultAPIScopePolicy()[middleware.RouteKey{Method: "GET", Pattern: "/api/v1/segments/{id}/course-activities"}]
	both := []string{middleware.ScopeActivitiesRead, middleware.ScopeRoutesRead}
	if !rule.SatisfiedBy(both) || rule.SatisfiedBy(both[:1]) || rule.SatisfiedBy(both[1:]) {
		t.Fatalf("need both read scopes, got %+v", rule)
	}
}

func TestCourseSpatialCandidates_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "private")
	path := "/api/v1/segments/" + id + "/course-activities"
	at := time.Now().UTC().Truncate(time.Second)
	points := [][2]float64{{0, .0009}, {0, .0018}, {0, .0027}}
	good := s.rideAt(t, points, at)
	missing := s.rideAt(t, points, at.Add(-time.Hour))
	empty := s.rideAt(t, points, at.Add(-2*time.Hour))
	if _, err := s.pool.Exec(t.Context(), "DELETE FROM activity_tracks WHERE activity_id=$1", missing); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(t.Context(), "UPDATE activity_tracks SET track_full=NULL WHERE activity_id=$1", empty); err != nil {
		t.Fatal(err)
	}
	// Reach just the start, even though the bounding box spans both ends.
	s.rideAt(t, [][2]float64{{0, .0009}, {1, .0009}, {1, 1}}, at.Add(time.Minute))
	for i := range 61 {
		s.rideAt(t, [][2]float64{{1, 1}, {1, 2}}, at.Add(time.Duration(i+2)*time.Minute))
	}
	ep, _, err := s.h.DB.EditableCourse(t.Context(), id, s.userID)
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := s.h.DB.CourseCandidates(t.Context(), s.userID, "", ep, 61)
	if err != nil || len(candidates) != 3 {
		t.Fatalf("candidates: %d, %v", len(candidates), err)
	}
	page := s.readCoursePage(t, path, "")
	if len(page.Activities) != 3 || page.Next != "" || page.Activities[0].ID != good || page.Activities[1].ID != missing || page.Activities[2].ID != empty {
		t.Fatalf("first page %+v", page)
	}
	s.saveCourse(t, id, courseLine("[179.9999,0],[179.9999,0.002]"), courseCorrection)
	wrapped := s.rideAt(t, [][2]float64{{0, -179.9999}, {.001, -179.9999}, {.002, -179.9999}}, at)
	page = s.readCoursePage(t, path, "")
	if len(page.Activities) != 1 || page.Activities[0].ID != wrapped {
		t.Fatalf("wrapped page %+v", page)
	}
}

func TestCoursePageInterruptedLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now()
		candidates := []database.CourseActivity{{ID: "a", StartedAt: at}, {ID: "b", StartedAt: at}, {ID: "c", StartedAt: at}}
		ep := database.SegmentEndpoints{EndLng: 0.002, LengthM: 200}
		points := []database.GPSStreamPoint{{Time: at}, {Time: at.Add(time.Second), Lng: 0.002}}
		line := measurePassLine(gpsStreamToLineString(points))
		var loaded []string
		load := func(ctx context.Context, id string) ([]database.GPSStreamPoint, error) {
			loaded = append(loaded, id)
			if len(loaded) == 2 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return points, nil
		}
		read := func(rows []database.CourseActivity) coursePage {
			page, err := scanCoursePage(t.Context(), rows, ep, line, time.Now().Add(3*time.Second), load)
			if err != nil {
				t.Fatal(err)
			}
			return page
		}
		first := read(candidates)
		if first.Next != candidates[0].Cursor() || len(first.Activities) != 1 {
			t.Fatalf("first %+v", first)
		}
		second := read(candidates[1:])
		if second.Next != "" || len(second.Activities) != 2 || !slices.Equal(loaded, []string{"a", "b", "b", "c"}) {
			t.Fatalf("second %+v, loaded %v", second, loaded)
		}
	})
}

func TestOwnedCoursePositions_DB(t *testing.T) {
	s := courseServer(t)
	at := time.Now().UTC().Truncate(time.Second)
	id := s.rideAt(t, [][2]float64{{1, 1}, {2, 2}, {3, 3}, {4, 4}}, at)
	ctx := t.Context()
	if _, err := s.pool.Exec(ctx, `UPDATE activity_streams SET lat=CASE WHEN lat=1 THEN NULL ELSE lat END,lng=CASE WHEN lng=2 THEN NULL ELSE lng END,
 distance_m=50-lat,time=CASE WHEN lat=4 THEN time-interval '10 seconds' ELSE time END WHERE activity_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		start, end, want int
	}{
		{"empty", 0, 0, 2}, {"missed", 60, 70, 2}, {"null coordinates", 0, 10, 0}, {"equal timestamps", 20, 30, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.pool.Exec(ctx, "UPDATE activities SET started_at=$2,ended_at=$3 WHERE id=$1", id, at.Add(time.Duration(tc.start)*time.Second), at.Add(time.Duration(tc.end)*time.Second)); err != nil {
				t.Fatal(err)
			}
			want, _, err := s.h.DB.GetEffectiveGPSStream(ctx, id)
			if err != nil || len(want) != tc.want {
				t.Fatalf("timing stream %+v %v", want, err)
			}
			got, err := s.h.DB.OwnedCoursePositions(ctx, s.userID, id)
			if err != nil || !slices.EqualFunc(got, want, func(a, b database.GPSStreamPoint) bool {
				return a.Time.Equal(b.Time) && a.Lat == b.Lat && a.Lng == b.Lng
			}) {
				t.Fatalf("positions %+v, want %+v: %v", got, want, err)
			}
		})
	}
}
