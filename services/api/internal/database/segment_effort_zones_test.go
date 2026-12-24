package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The course of effortCountingFixture runs along latitude 0. A detour leaves
// it for the zone around zoneLat, zoneLng, which does not touch the course.
const (
	effortZoneLat = 0.01
	effortZoneLng = 10.01
)

type effortPoint struct {
	second   int
	lat, lng float64
}

var (
	effortOnCourse = []effortPoint{{0, 0, 10}, {30, 0, 10.01}, {60, 0, 10.02}}
	effortDetour   = []effortPoint{{0, 0, 10}, {30, effortZoneLat, effortZoneLng}, {60, 0, 10.02}}
)

// zone stores a zone without any of the steps of a zone change.
func (f *effortCountingFixture) zone(userID string, lat, lng float64, radiusM int) {
	f.t.Helper()
	f.exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), $4, true)`, userID, lng, lat, radiusM)
	f.t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM user_privacy_zones WHERE user_id = $1`, userID)
	})
}

// ride is a public activity with GPS points that start with it.
func (f *effortCountingFixture) ride(userID string, startedAt time.Time, points []effortPoint) string {
	f.t.Helper()
	id := f.activity(userID, "public", startedAt)
	f.points(id, startedAt, points)
	if err := f.db.EnsureActivityTrack(f.t.Context(), id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *effortCountingFixture) points(activityID string, startedAt time.Time, points []effortPoint) {
	f.t.Helper()
	f.exec(`DELETE FROM activity_streams WHERE activity_id = $1`, activityID)
	for _, p := range points {
		f.exec(`INSERT INTO activity_streams (activity_id, time, lat, lng) VALUES ($1, $2, $3, $4)`,
			activityID, startedAt.Add(time.Duration(p.second)*time.Second), p.lat, p.lng)
	}
	f.t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM activity_streams WHERE activity_id = $1`, activityID)
	})
}

func (f *effortCountingFixture) flagged(effortID string) bool {
	f.t.Helper()
	var flagged bool
	if err := f.db.Pool.QueryRow(f.t.Context(), `SELECT in_privacy_zone FROM segment_efforts WHERE id = $1`, effortID).Scan(&flagged); err != nil {
		f.t.Fatal(err)
	}
	return flagged
}

// observations returns the activities whose rides the viewer sees among the
// observations of the course.
func (f *effortCountingFixture) observations(viewerID string, admin bool) []string {
	f.t.Helper()
	observations, err := f.db.ListTargetActivityObservations(f.t.Context(), model.ListTargetActivityObservationsParams{
		UserID: viewerID, Admin: admin, SubjectKind: "course", SubjectID: f.segmentID, TargetVersionID: &f.versionID, Limit: 100,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	ids := []string{}
	for _, o := range observations {
		ids = append(ids, *o.ActivityID)
	}
	slices.Sort(ids)
	return ids
}

func (f *effortCountingFixture) observe() {
	f.t.Helper()
	if _, err := f.db.RebuildTargetObservationsFromSegmentEfforts(f.t.Context(), f.segmentID, 1000); err != nil {
		f.t.Fatal(err)
	}
}

func sortedIDs(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

func TestEffortInPrivacyZoneIsNotShownToOthers(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID, otherID, adminID := f.user(), f.user(), f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)

	detour := f.ride(riderID, effortTestStart, effortDetour)
	direct := f.ride(riderID, effortTestStart.Add(time.Hour), effortOnCourse)
	other := f.ride(otherID, effortTestStart, effortDetour)
	inside := f.effort(detour, effortTestStart, 60)
	outside := f.effort(direct, effortTestStart.Add(time.Hour), 70)
	f.effort(other, effortTestStart, 80)
	f.rank()
	f.observe()

	if !f.flagged(inside) || f.flagged(outside) {
		t.Fatal("the zone has to mark the detour and nothing else")
	}
	if got, want := f.leaderboard(), []string{direct, other}; !slices.Equal(got, want) {
		t.Fatalf("leaderboard shows %v, want %v", got, want)
	}
	f.wantCounts(f.ownerID, 2, 2, 0)
	f.wantCounts(riderID, 3, 2, 2)

	var rank *int
	var personalBest bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT rank_overall, is_personal_best FROM segment_efforts WHERE id = $1`, inside).
		Scan(&rank, &personalBest); err != nil {
		t.Fatal(err)
	}
	if rank != nil || !personalBest {
		t.Errorf("stored rank %v, personal best %t; want no rank and the personal best", rank, personalBest)
	}
	own, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "", nil, "", riderID)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 2 || own[0].ActivityID != detour || own[0].RankOverall != nil || !own[0].IsPersonalBest {
		t.Errorf("own leaderboard = %+v", own)
	}
	performances, err := f.db.GetSegmentPerformances(t.Context(), f.segmentID, riderID, nil)
	if err != nil || len(performances) != 2 {
		t.Errorf("%d own performances, error %v; want 2", len(performances), err)
	}

	for _, viewer := range []struct {
		name  string
		id    string
		admin bool
		want  []string
	}{
		{"rider", riderID, false, sortedIDs(detour, direct, other)},
		{"other rider", otherID, false, sortedIDs(direct, other)},
		{"admin", adminID, true, sortedIDs(direct, other)},
		{"admin who rode in the zone", riderID, true, sortedIDs(detour, direct, other)},
	} {
		if got := f.observations(viewer.id, viewer.admin); !slices.Equal(got, viewer.want) {
			t.Errorf("%s sees observations of %v, want %v", viewer.name, got, viewer.want)
		}
	}

	// An import of the account does not bring the effort along.
	f.exec(`UPDATE target_activity_observations SET source_effort_id = NULL WHERE activity_id = $1`, detour)
	if got := f.observations(riderID, false); !slices.Equal(got, sortedIDs(detour, direct, other)) {
		t.Errorf("the rider sees observations of %v after an import", got)
	}
	if got := f.observations(adminID, true); !slices.Equal(got, sortedIDs(direct, other)) {
		t.Errorf("an admin sees observations of %v after an import", got)
	}

	// An observation without its effort says nothing anymore.
	f.exec(`UPDATE segment_efforts SET superseded_at = NOW(), superseded_reason = 'admin_correction' WHERE id = $1`, outside)
	for _, admin := range []bool{false, true} {
		if got := f.observations(adminID, admin); !slices.Equal(got, []string{other}) {
			t.Errorf("observations after replacing the effort: %v, want %s", got, other)
		}
	}
}

// Each recording of a ride counts by its own points, and so does each time a
// rider passes the segment in one activity.
func TestEffortZoneCountsEachRecordingByItsOwnPoints(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)
	watch := f.ride(riderID, effortTestStart, effortDetour)
	bikeStart := effortTestStart.Add(2 * time.Second)
	bike := f.ride(riderID, bikeStart, effortOnCourse)
	f.effort(watch, effortTestStart, 60)
	first := f.effort(bike, bikeStart, 57)
	// The same course again, long after the first time.
	later := f.effort(bike, bikeStart.Add(20*time.Second+time.Minute), 58)
	f.exec(`INSERT INTO activity_streams (activity_id, time, lat, lng) VALUES ($1, $2, 0, 10), ($1, $3, 0, 10.02)`,
		bike, bikeStart.Add(80*time.Second), bikeStart.Add(130*time.Second))
	f.exec(`UPDATE segment_efforts SET started_at = started_at WHERE id = $1`, later)
	f.observe()
	for _, link := range []struct {
		name string
		link func()
	}{
		{"separate", func() {}},
		{"source of a merged activity", func() { f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, bike, watch) }},
		{"group", func() {
			f.exec(`UPDATE activities SET parent_id = NULL WHERE id = $1`, bike)
			f.group(riderID, bike, watch)
		}},
	} {
		link.link()
		f.rank()
		efforts, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(efforts) != 2 || efforts[0].ID != first || efforts[1].ID != later {
			t.Fatalf("%s: leaderboard = %+v, want both times of the recording outside the zone", link.name, efforts)
		}
		f.wantCounts(f.ownerID, 2, 1, 0)
		if got := f.observations(f.ownerID, true); !slices.Equal(got, []string{bike, bike}) {
			t.Errorf("%s: observations of %v, want two of %s", link.name, got, bike)
		}
	}
}

func TestEffortZoneWithoutGPSPoints(t *testing.T) {
	f := newEffortCountingFixture(t)
	onCourse, offCourse := f.user(), f.user()
	f.zone(onCourse, 0, 10.01, 50)
	f.zone(offCourse, effortZoneLat, effortZoneLng, 100)
	hour := effortTestStart.Add(time.Hour)

	none := f.activity(offCourse, "public", effortTestStart)
	empty := f.activity(offCourse, "public", effortTestStart)
	f.exec(`INSERT INTO activity_tracks (activity_id, track_full, point_count) VALUES ($1, NULL, 0)`, empty)
	for _, tc := range []struct {
		name     string
		activity string
		start    time.Time
		want     bool
	}{
		{"track and course outside", f.ride(offCourse, effortTestStart, effortOnCourse), hour, false},
		{"track elsewhere inside", f.ride(offCourse, effortTestStart, effortDetour), hour, true},
		{"no track, course outside", none, effortTestStart, false},
		{"empty track, course outside", empty, effortTestStart, false},
		{"no track, course inside", f.activity(onCourse, "public", effortTestStart), effortTestStart, true},
		{"track outside, course inside", f.ride(onCourse, effortTestStart, []effortPoint{{0, 1, 10}, {60, 1, 10.02}}), hour, true},
	} {
		if got := f.flagged(f.effort(tc.activity, tc.start, 60)); got != tc.want {
			t.Errorf("%s: marked %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestEffortZoneUsesTheDrivenSection(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)
	// Two rounds in one activity, only the second one leaves the course. No
	// point lies in the zone; the line between two of them crosses it.
	second := effortTestStart.Add(100 * time.Second)
	id := f.ride(riderID, effortTestStart, []effortPoint{
		{0, 0, 10}, {60, 0, 10.02}, {70, 0, 10}, {100, 0, 10}, {120, effortZoneLat, effortZoneLng - 0.005}, {140, effortZoneLat, effortZoneLng + 0.005}, {160, 0, 10.02},
	})
	if f.flagged(f.effort(id, effortTestStart, 60)) {
		t.Error("the first round stays outside")
	}
	if !f.flagged(f.effort(id, second, 60)) {
		t.Error("the second round crosses the zone")
	}
	// A single point at the end, one second after the rounded duration.
	single := f.ride(riderID, effortTestStart, []effortPoint{{0, 0, 10}, {61, effortZoneLat, effortZoneLng}})
	if !f.flagged(f.effort(single, effortTestStart.Add(30*time.Second), 30)) {
		t.Error("the last point lies in the zone")
	}
	// A device that stands still, or repeats the last point.
	still := f.ride(riderID, effortTestStart, []effortPoint{{0, effortZoneLat, effortZoneLng}, {30, effortZoneLat, effortZoneLng}, {60, effortZoneLat, effortZoneLng}})
	if !f.flagged(f.effort(still, effortTestStart, 60)) {
		t.Error("all points are the same and lie in the zone")
	}
	// An inactive zone means nothing.
	f.exec(`UPDATE user_privacy_zones SET is_active = false WHERE user_id = $1`, riderID)
	f.exec(`DELETE FROM segment_efforts WHERE activity_id = $1`, id)
	if f.flagged(f.effort(id, second, 60)) {
		t.Error("marked by an inactive zone")
	}
}

func TestEffortZoneBrokenGeometry(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)
	broken := f.ride(riderID, effortTestStart, effortOnCourse)
	f.exec(`UPDATE activity_streams SET lat = 'NaN' WHERE activity_id = $1 AND time > $2`, broken, effortTestStart)
	if !f.flagged(f.effort(broken, effortTestStart, 60)) {
		t.Error("an effort that cannot be checked has to count as inside")
	}
	intact := f.ride(riderID, effortTestStart, effortOnCourse)
	if f.flagged(f.effort(intact, effortTestStart, 60)) {
		t.Error("a broken activity affects another one")
	}

	// An error of the geometry library counts as inside. A conflict says
	// nothing about the effort and has to reach the caller.
	for code, wantErr := range map[string]bool{"XX000": false, "22023": false, "40P01": true, "55P03": true, "57014": true} {
		tx, err := f.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `
			CREATE OR REPLACE FUNCTION skadia_privacy_zones_geom(p_user_id uuid) RETURNS geometry LANGUAGE plpgsql STABLE AS
			$$ BEGIN RAISE EXCEPTION 'test' USING ERRCODE = '`+code+`'; END $$`); err != nil {
			t.Fatal(err)
		}
		var inside bool
		err = tx.QueryRow(t.Context(), `SELECT skadia_effort_in_privacy_zone($1, $2, $3, $4, 60)`,
			intact, riderID, f.versionID, effortTestStart).Scan(&inside)
		if (err != nil) != wantErr || err == nil && !inside {
			t.Errorf("error %s: inside %t, error %v", code, inside, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// The mark comes from a trigger on the table, whichever statement stores or
// moves an effort.
func TestEffortWritersSetTheZoneMark(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)
	newEffort := func(activityID string, start time.Time) *model.SegmentEffort {
		e := &model.SegmentEffort{
			SegmentID: f.segmentID, SegmentVersionID: f.versionID, ActivityID: activityID, UserID: riderID,
			StartedAt: start, ElapsedTimeS: 60, SportType: "cycling", SubType: "mountain",
		}
		PrepareCourseGPSV1EffortMetadata(e, SegmentMatchActivityContext{})
		return e
	}
	marks := func(activityID string) (marks []bool) {
		rows, err := f.db.Pool.Query(t.Context(), `
			SELECT in_privacy_zone FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL ORDER BY started_at`, activityID)
		if err != nil {
			t.Fatal(err)
		}
		if marks, err = pgx.CollectRows(rows, pgx.RowTo[bool]); err != nil {
			t.Fatal(err)
		}
		return marks
	}
	for name, write := range map[string]func(*model.SegmentEffort) error{
		"insert": func(e *model.SegmentEffort) error { return f.db.InsertSegmentEffort(t.Context(), e) },
		"replace": func(e *model.SegmentEffort) error {
			_, err := f.db.SupersedeSegmentEffortsForActivitySegments(t.Context(), e.ActivityID, riderID, []string{f.segmentID}, []*model.SegmentEffort{e}, nil, nil, nil)
			return err
		},
		"checkpoints": func(e *model.SegmentEffort) error {
			e.LeaderboardEquivalenceGroupID = ""
			return pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error {
				return InsertCheckpointMatchedEffortsTx(t.Context(), tx, []model.CheckpointMatchedEffort{{Effort: e}})
			})
		},
	} {
		inside, outside := f.ride(riderID, effortTestStart, effortDetour), f.ride(riderID, effortTestStart, effortOnCourse)
		for _, id := range []string{inside, outside} {
			if err := write(newEffort(id, effortTestStart)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if got := marks(inside); !slices.Equal(got, []bool{true}) {
			t.Errorf("%s: marks inside = %v", name, got)
		}
		if got := marks(outside); !slices.Equal(got, []bool{false}) {
			t.Errorf("%s: marks outside = %v", name, got)
		}
		f.exec(`UPDATE segment_efforts SET activity_id = $2 WHERE activity_id = $1`, outside, inside)
		if got := marks(inside); slices.Contains(got, false) {
			t.Errorf("%s: marks after moving the effort = %v", name, got)
		}
	}
	var writers int
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT count(*) FROM unnest(ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[]) base
		JOIN pg_roles r ON r.rolname = skadia_db_role(base)
		WHERE has_table_privilege(r.oid, 'segment_efforts', 'INSERT, UPDATE, DELETE')`).Scan(&writers); err != nil {
		t.Fatal(err)
	}
	if writers != 0 {
		t.Errorf("%d restricted roles may write efforts", writers)
	}
}
