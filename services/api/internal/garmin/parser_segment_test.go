package garmin

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestFitSportToSegmentGroup prüft das Mapping von FIT-Sport zu Skadia-Segment-Gruppe.
func TestFitSportToSegmentGroup(t *testing.T) {
	cases := []struct {
		sport typedef.Sport
		want  string
	}{
		{typedef.SportCycling, "bike"},
		{typedef.SportRunning, "foot"},
		{typedef.SportHiking, "foot"},
		{typedef.SportWalking, "foot"},
		{typedef.SportSwimming, "swim"},
		{typedef.SportAlpineSkiing, "ski"},
		{typedef.SportCrossCountrySkiing, "ski"},
		{typedef.SportSnowboarding, "ski"},
		{typedef.SportSnowshoeing, "ski"},
		{typedef.SportPaddling, "paddle"},
		{typedef.SportRowing, "paddle"},
		{typedef.SportKayaking, "paddle"},
		{typedef.SportSailing, "paddle"},
		{typedef.SportCanoeing, "paddle"},
		{typedef.SportWaterSport, "generic"},
		{typedef.SportWinterSport, "generic"},
		{typedef.SportInvalid, "generic"}, // unbekannt → generic
		{typedef.Sport(255), "generic"},   // FIT Invalid → generic
		{typedef.Sport(100), "generic"},   // unbekannter Wert → generic
	}

	for _, tc := range cases {
		got := fitSportToSegmentGroup(tc.sport)
		if got != tc.want {
			t.Errorf("fitSportToSegmentGroup(%d): got %q, want %q", tc.sport, got, tc.want)
		}
	}
}

// TestSegmentSemicirclesToDegrees prüft die Koordinatenkonvertierung im Segment-Parser.
// Identische Logik wie im Course-Parser: degrees = value * (180 / 2^31)
func TestSegmentSemicirclesToDegrees(t *testing.T) {
	const epsilon = 0.00001
	factor := 180.0 / math.Pow(2, 31)

	// Nullpunkt
	lat0 := float64(int32(0)) * factor
	if math.Abs(lat0-0.0) > epsilon {
		t.Errorf("0 semicircles → %.6f, want 0.0", lat0)
	}

	// 90° Nord (Nordpol): 2^30 Semicircles
	lat90 := float64(int32(1073741824)) * factor
	if math.Abs(lat90-90.0) > epsilon {
		t.Errorf("1073741824 semicircles → %.6f, want 90.0", lat90)
	}

	// 90° Süd: -2^30 Semicircles
	latMinus90 := float64(int32(-1073741824)) * factor
	if math.Abs(latMinus90-(-90.0)) > epsilon {
		t.Errorf("-1073741824 semicircles → %.6f, want -90.0", latMinus90)
	}

	// 180° (Datumsgrenze): 2^31-1 ≈ 180°
	lat180 := float64(int32(2147483647)) * factor
	if math.Abs(lat180-180.0) > 0.001 {
		t.Errorf("2147483647 semicircles → %.6f, want ~180.0", lat180)
	}
}

// syntheticSegmentFIT encodes a segment along the given [lat, lng] degrees.
func syntheticSegmentFIT(t *testing.T, sport typedef.Sport, points ...[2]float64) []byte {
	t.Helper()
	messages := []proto.Message{
		syntheticFileID(typedef.FileSegment, time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)),
		mesgdef.NewSegmentId(nil).SetName("Test climb").SetSport(sport).SetEnabled(typedef.BoolTrue).ToMesg(nil),
	}
	semicircles := func(deg float64) int32 { return int32(math.Round(deg * math.Pow(2, 31) / 180)) }
	for i, p := range points {
		messages = append(messages, mesgdef.NewSegmentPoint(nil).SetMessageIndex(typedef.MessageIndex(i)).
			SetPositionLat(semicircles(p[0])).SetPositionLong(semicircles(p[1])).ToMesg(nil))
	}
	data, err := encodeSyntheticFIT(messages)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSegmentImport(t *testing.T) {
	db, userID := garminCoursesTestDB(t)
	_, otherID := garminCoursesTestDB(t)
	_, unrelatedUserID := garminCoursesTestDB(t)
	ctx := context.Background()
	unrelated, err := db.CreateSegment(ctx, unrelatedUserID, &model.SegmentCreate{
		Name: "Existing course", SportGroup: "bike", SegmentType: "standard",
		TerrainType: "standard", ClimbType: "standard", Visibility: "private",
		GeoJSONTrack: `{"type":"LineString","coordinates":[[20,10],[20.01,10.01]]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, unrelated.ID); err != nil {
			t.Error(err)
		}
	})
	reversed := func(points [][2]float64) [][2]float64 {
		points = slices.Clone(points)
		slices.Reverse(points)
		return points
	}
	climb := [][2]float64{{10.000, 20.000}, {10.005, 20.002}, {10.010, 20.000}}
	loop := [][2]float64{{10.000, 20.000}, {10.005, 20.000}, {10.005, 20.005}, {10.000, 20.005}, {10.000, 20.000}}
	upAndDown := append(slices.Clone(climb), reversed(climb)[1:]...)
	twoLaps := append(slices.Clone(loop), loop[1:]...)
	bike := func(points [][2]float64) []byte { return syntheticSegmentFIT(t, typedef.SportCycling, points...) }
	var fixtureIDs []string
	existing := func(user, visibility string, bidirectional bool, points [][2]float64) {
		t.Helper()
		coords := make([]string, len(points))
		for i, p := range points {
			coords[i] = fmt.Sprintf("[%f,%f]", p[1], p[0])
		}
		segment := &model.SegmentCreate{
			Name: "Existing course", SportGroup: "bike", SegmentType: "standard", TerrainType: "standard", ClimbType: "standard",
			Visibility: visibility, Bidirectional: &bidirectional,
			GeoJSONTrack: `{"type":"LineString","coordinates":[` + strings.Join(coords, ",") + `]}`,
		}
		revoke := visibility == "no longer shared"
		if visibility == "shared" || revoke {
			segment.Visibility = "shared"
			scope, err := db.CreateObjectAccessScope(ctx, model.ObjectAccessScopeInput{
				OwnerUserID: user,
				Grants:      []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &userID, Permission: "view"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			segment.AccessScopeID = &scope.ID
		}
		created, err := db.CreateSegment(ctx, user, segment)
		if err != nil {
			t.Fatal(err)
		}
		fixtureIDs = append(fixtureIDs, created.ID)
		if revoke {
			if err := db.RevokeObjectAccessScope(ctx, *segment.AccessScopeID, user); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Public segments outlive their creator and would cover the course in the
	// next run as well.
	deleteSegments := func() {
		t.Helper()
		// Imported IDs are discovered only in the two fresh fixture accounts.
		var importedIDs []string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(array_agg(id::text), ARRAY[]::text[]) FROM segments WHERE created_by = ANY($1)`, []string{userID, otherID}).Scan(&importedIDs); err != nil {
			t.Error(err)
			return
		}
		fixtureIDs = append(fixtureIDs, importedIDs...)
		if _, err := db.Pool.Exec(ctx, `DELETE FROM segments WHERE id = ANY($1::uuid[])`, fixtureIDs); err != nil {
			t.Error(err)
			return
		}
		fixtureIDs = nil
		var unrelatedExists bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM segments WHERE id = $1)`, unrelated.ID).Scan(&unrelatedExists); err != nil {
			t.Error(err)
		} else if !unrelatedExists {
			t.Error("fixture cleanup removed another account's same-named segment")
		}
	}
	t.Cleanup(deleteSegments)
	for name, tc := range map[string]struct {
		prepare func()
		files   [][]byte
		invalid string
		want    int
	}{
		"new":                         {files: [][]byte{bike(climb)}, want: 1},
		"again":                       {files: [][]byte{bike(climb), bike(climb)}, want: 1},
		"another sport":               {files: [][]byte{bike(climb), syntheticSegmentFIT(t, typedef.SportRunning, climb...)}, want: 2},
		"both ways":                   {files: [][]byte{bike(climb), bike(reversed(climb))}, want: 2},
		"own segment":                 {prepare: func() { existing(userID, "private", true, climb) }, files: [][]byte{bike(climb)}},
		"public segment":              {prepare: func() { existing(otherID, "public", true, climb) }, files: [][]byte{bike(climb)}},
		"shared segment":              {prepare: func() { existing(otherID, "shared", true, climb) }, files: [][]byte{bike(climb)}},
		"segment no longer shared":    {prepare: func() { existing(otherID, "no longer shared", true, climb) }, files: [][]byte{bike(climb)}, want: 1},
		"segment not visible":         {prepare: func() { existing(otherID, "private", true, climb) }, files: [][]byte{bike(climb)}, want: 1},
		"other way of a one-way":      {prepare: func() { existing(otherID, "public", false, climb) }, files: [][]byte{bike(reversed(climb))}, want: 1},
		"other way of a two-way":      {prepare: func() { existing(otherID, "public", true, climb) }, files: [][]byte{bike(reversed(climb))}},
		"same one-way loop":           {prepare: func() { existing(otherID, "public", false, loop) }, files: [][]byte{bike(loop)}},
		"other way of a one-way loop": {prepare: func() { existing(otherID, "public", false, loop) }, files: [][]byte{bike(reversed(loop))}, want: 1},
		"up and down of a climb":      {prepare: func() { existing(otherID, "public", true, climb) }, files: [][]byte{bike(upAndDown)}, want: 1},
		"two laps of a loop":          {prepare: func() { existing(otherID, "public", true, loop) }, files: [][]byte{bike(twoLaps)}, want: 1},
		"too few points to compare":   {files: [][]byte{bike(climb[:1])}, invalid: "invalid segment course: too_few_points"},
	} {
		t.Run(name, func(t *testing.T) {
			deleteSegments()
			if tc.prepare != nil {
				tc.prepare()
			}
			for _, file := range tc.files {
				result, err := RouteFITByType(ctx, db, &archiveOnly{}, file, userID, fitFileTypeSegment)
				if !result.Handled || importdiag.SafeErrorReason(err) != tc.invalid {
					t.Fatalf("route = %+v, %v", result, err)
				}
			}
			var ids []string
			var queued, private int
			if err := db.Pool.QueryRow(ctx, `
				SELECT array_agg(s.id::text),
				       count(*) FILTER (WHERE (SELECT count(*) FROM segment_recalculation_runs r WHERE r.segment_id = s.id) = 1),
				       count(*) FILTER (WHERE s.visibility = 'private')
				FROM segments s WHERE s.created_by = $1 AND s.route_hash IS NOT NULL`, userID).Scan(&ids, &queued, &private); err != nil {
				t.Fatal(err)
			}
			if len(ids) != tc.want || queued != tc.want || private != tc.want {
				t.Errorf("imported %d, queued once %d, private %d, want %d each", len(ids), queued, private, tc.want)
			}
			for _, id := range ids {
				checkImportedSegmentSports(t, db, userID, id)
			}
		})
	}
}

func checkImportedSegmentSports(t *testing.T, db *database.DB, userID, id string) {
	t.Helper()
	ctx := t.Context()
	var group string
	if err := db.Pool.QueryRow(ctx, "SELECT sport_group FROM segments WHERE id=$1", id).Scan(&group); err != nil {
		t.Fatal(err)
	}
	if group != "bike" && group != "foot" {
		t.Fatalf("unexpected imported sport group %s", group)
	}
	for kind, expectedGroup := range map[string]string{"cycling": "bike", "running": "foot"} {
		var activity string
		if err := db.Pool.QueryRow(ctx, `
		WITH ride AS (
			INSERT INTO activities(user_id, sport_type, started_at, file_hash)
			VALUES ($1, $2, now(), gen_random_uuid()::text) RETURNING id
		)
		INSERT INTO activity_tracks(activity_id, track_full, point_count)
		SELECT ride.id, v.track, ST_NPoints(v.track) FROM ride, segment_versions v
		WHERE v.segment_id = $3 RETURNING activity_id`, userID, kind, id).Scan(&activity); err != nil {
			t.Fatal(err)
		}
		basis, err := database.LoadSegmentMatchBasis(ctx, db.Pool, database.SegmentMatchScope{UserID: userID, ActivityID: activity, SegmentIDs: []string{id}})
		want := 0
		if group == expectedGroup {
			want = 1
		}
		if err != nil || basis == nil || len(basis.Courses) != want {
			t.Fatalf("%s on imported %s segment: %+v, %v", kind, group, basis, err)
		}
	}
}

// Two imports at the same time, such as an upload during an export import, add
// a segment once. Only the activities of the importing user are matched.
func TestSegmentImportAtTheSameTime(t *testing.T) {
	db, userID := garminCoursesTestDB(t)
	_, otherID := garminCoursesTestDB(t)
	ctx := context.Background()
	for _, rider := range []string{userID, otherID} {
		if _, err := db.Pool.Exec(ctx, `
			WITH ride AS (
				INSERT INTO activities (user_id, sport_type, sub_type, title, started_at, file_hash, visibility, enrichment_status)
				VALUES ($1::uuid, 'cycling', 'road', 'Ride', '2025-04-01 08:00:00+00', 'segment-import-' || $1, 'private', 'complete')
				RETURNING id
			)
			INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
			SELECT id, line, line, ST_Envelope(ST_Buffer(line, 0.001)), 2
			FROM ride, ST_GeomFromText('LINESTRING(20 10, 20 10.01)', 4326) line`, rider); err != nil {
			t.Fatalf("insert ride: %v", err)
		}
	}
	file := syntheticSegmentFIT(t, typedef.SportCycling, [2]float64{10, 20}, [2]float64{10.01, 20})
	var group errgroup.Group
	for range 6 {
		group.Go(func() error {
			_, err := RouteFITByType(ctx, db, &archiveOnly{}, file, userID, fitFileTypeSegment)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	var segments, runs int
	var riders []string
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(DISTINCT s.id), count(DISTINCT r.id), array_agg(ra.user_id::text) FROM segments s
		LEFT JOIN segment_recalculation_runs r ON r.segment_id = s.id
		LEFT JOIN segment_recalculation_run_activities ra ON ra.run_id = r.id
		WHERE s.created_by = $1`, userID).Scan(&segments, &runs, &riders); err != nil {
		t.Fatal(err)
	}
	if segments != 1 || runs != 1 || !slices.Equal(riders, []string{userID}) {
		t.Errorf("%d segments with %d runs for the rides of %v, want one each for the ride of %s", segments, runs, riders, userID)
	}
}

func TestSegmentImportExistingShortCourse(t *testing.T) {
	db, user := garminCoursesTestDB(t)
	ctx := t.Context()
	file := syntheticSegmentFIT(t, typedef.SportCycling, [2]float64{10, 20}, [2]float64{10.0001, 20})
	parsed, err := decodeSegment(file)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO segments (created_by, name, sport_group, segment_type, visibility, route_hash)
		VALUES ($1,'Legacy course','bike','standard','private',$2) RETURNING id`, user, parsed.RouteHash).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point, valid_from, created_by)
		SELECT $1,1,line,ST_StartPoint(line),ST_EndPoint(line),CURRENT_DATE,$2
		FROM ST_SetSRID(ST_GeomFromGeoJSON($3),4326) line`, id, user, parsed.TrackGeoJSON); err != nil {
		t.Fatal(err)
	}
	result, err := RouteFITByType(ctx, db, &archiveOnly{}, file, user, fitFileTypeSegment)
	if err != nil || result.Skipped != skippedDuplicate {
		t.Fatalf("legacy import: %+v, %v", result, err)
	}
	// Only a hash hit returns the existing ID and queues its missing run.
	var runs int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM segment_recalculation_runs WHERE segment_id=$1`, id).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("runs for original segment: %d, %v", runs, err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE segments SET route_hash=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = RouteFITByType(ctx, db, &archiveOnly{}, file, user, fitFileTypeSegment)
	if importdiag.SafeErrorReason(err) != "invalid segment course: too_short" {
		t.Fatalf("same line without the hash: %v", err)
	}
}

func TestSegmentCourseImportDiagnostics(t *testing.T) {
	db, user := garminCoursesTestDB(t)
	for reason, last := range map[string][2]float64{"too_short": {10.0001, 20}, "coordinates": {100, 20}, "too_few_points": {10, 20}} {
		file := syntheticSegmentFIT(t, typedef.SportCycling, [2]float64{10, 20}, last)
		result, err := RouteFITByType(t.Context(), db, &archiveOnly{}, file, user, fitFileTypeSegment)
		if !result.Handled || importdiag.SafeErrorReason(err) != "invalid segment course: "+reason {
			t.Errorf("%s: %+v, %v", reason, result, err)
		}
	}
}
