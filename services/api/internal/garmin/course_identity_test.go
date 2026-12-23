package garmin

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func TestCourseFITIdentityAndCreatedResult(t *testing.T) {
	db, user := garminCoursesTestDB(t)
	makeFIT := func(offset int32, points int) []byte {
		t.Helper()
		messages := []proto.Message{
			syntheticFileID(typedef.FileCourse, time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)),
			mesgdef.NewCourse(nil).SetName("Shared course name").SetSport(typedef.SportCycling).ToMesg(nil),
		}
		for i := range points {
			messages = append(messages, mesgdef.NewRecord(nil).SetPositionLat(1_000_000+offset+int32(i*10_000)).SetPositionLong(2_000_000+offset+int32(i*10_000)).ToMesg(nil))
		}
		messages = append(messages, mesgdef.NewCoursePoint(nil).SetName("Saved spring").SetType(typedef.CoursePointWater).SetPositionLat(1_010_000+offset).SetPositionLong(2_010_000+offset).ToMesg(nil))
		raw, err := encodeSyntheticFIT(messages)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, offset := range []int32{0, 10_000_000} {
		raw := makeFIT(offset, 3)
		created, err := processCourseFITWithResult(t.Context(), db, &archiveOnly{}, raw, user)
		if err != nil || !created {
			t.Fatalf("first FIT: created=%t err=%v", created, err)
		}
		created, err = processCourseFITWithResult(t.Context(), db, &archiveOnly{}, raw, user)
		if err != nil || created {
			t.Fatalf("repeated FIT: created=%t err=%v", created, err)
		}
		if err := processCourseFIT(t.Context(), db, &archiveOnly{}, raw, user); err != nil {
			t.Fatalf("legacy caller repeat: %v", err)
		}
	}
	for _, points := range []int{0, 1} {
		created, err := processCourseFITWithResult(t.Context(), db, &archiveOnly{}, makeFIT(0, points), user)
		if err != nil || created {
			t.Fatalf("%d-point FIT: created=%t err=%v", points, created, err)
		}
	}
	routes, err := db.ListRoutes(t.Context(), user, 10, 0)
	if err != nil || len(routes) != 2 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	for _, row := range routes {
		route, err := db.GetRoute(t.Context(), row.ID, user)
		if err != nil {
			t.Fatal(err)
		}
		if len(route.Waypoints) != 3 || ptrStringValue(route.Waypoints[1].POIName) != "Saved spring" {
			t.Fatalf("course markers changed: %+v", route.Waypoints)
		}
	}
}

func TestCoursesImporterShortPathsAndRepeat(t *testing.T) {
	db, user := garminCoursesTestDB(t)
	dir := t.TempDir()
	writeGarminCourseFixture(t, dir, filepath.Join("DI_CONNECT", "DI-Connect-Routing", "athlete_courses_1.json"), `[
		{"courseName":"Short course","courseType":"cycling","geoPoints":[{"latitude":47,"longitude":11},{"latitude":47.000001,"longitude":11.000001}]},
		{"courseName":"Short course","courseType":"cycling","geoPoints":[{"latitude":48,"longitude":12},{"latitude":48.000001,"longitude":12.000001}]},
		{"courseId":900123,"courseName":"Named course","courseType":"hiking","geoPoints":[{"latitude":49,"longitude":13},{"latitude":49.01,"longitude":13.01}]}
	]`)
	params := ImportParams{Source: NewDirSource(dir), DB: db, UserID: user}
	imp := &CoursesImporter{}
	first, err := imp.Import(t.Context(), params)
	if err != nil || first.Imported != 3 || first.Skipped != 0 || len(first.Errors) != 0 {
		t.Fatalf("first import: %+v err=%v", first, err)
	}
	repeat, err := imp.Import(t.Context(), params)
	if err != nil || repeat.Imported != 0 || repeat.Skipped != 3 || len(repeat.Errors) != 0 {
		t.Fatalf("repeat import: %+v err=%v", repeat, err)
	}
	var numericIDs, generatedIDs int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FILTER(WHERE source_id='900123'),count(*) FILTER(WHERE source_id LIKE 'geometry:v1:%') FROM planned_routes WHERE user_id=$1`, user).Scan(&numericIDs, &generatedIDs); err != nil || numericIDs != 1 || generatedIDs != 2 {
		t.Fatalf("numeric/generated IDs=%d/%d err=%v", numericIDs, generatedIDs, err)
	}
}
