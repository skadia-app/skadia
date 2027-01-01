package database

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// effortCountingFixture is a segment east along latitude 0 from longitude
// 10.00 to 10.02 with an owner who has not ridden it.
type effortCountingFixture struct {
	t         *testing.T
	db        *DB
	ownerID   string
	segmentID string
	versionID string
}

func newEffortCountingFixture(t *testing.T) *effortCountingFixture {
	t.Helper()
	f := &effortCountingFixture{t: t, db: &DB{Pool: testdb.Open(t)}}
	f.ownerID = f.user()
	f.segmentID, f.versionID = f.segment()
	return f
}

func (f *effortCountingFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *effortCountingFixture) user() string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`,
		id, "effort-"+id[:8], "effort-"+id[:8]+"@test.localhost")
	f.t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM segment_efforts WHERE user_id = $1`, id)
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func (f *effortCountingFixture) segment() (segmentID, versionID string) {
	f.t.Helper()
	segmentID, versionID = uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
		VALUES ($1, $2, $3, 'bike', 'standard', 'public')`, segmentID, f.ownerID, "Test course "+segmentID)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, NULL, $3)`,
		versionID, segmentID, f.ownerID)
	f.t.Cleanup(func() {
		if _, err := f.db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID); err != nil {
			f.t.Errorf("delete test course: %v", err)
		}
	})
	return segmentID, versionID
}

var effortTestStart = time.Date(2026, 5, 14, 9, 30, 0, 0, time.UTC)

func (f *effortCountingFixture) activity(userID, visibility string, startedAt time.Time) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, moving_time_s, elapsed_time_s,
			file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'cycling', 'mountain', 'Test ride', $3, 600, 600, $4, $5, 'complete')`,
		id, userID, startedAt, "effort-"+id, visibility)
	return id
}

// group makes the activities recordings of one ride, the first one its
// primary recording.
func (f *effortCountingFixture) group(userID string, activityIDs ...string) {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice, sport_type, sub_type)
		VALUES ($1, $2, $3, 'user', 'cycling', 'mountain')`, id, userID, activityIDs[0])
	f.exec(`UPDATE activities SET is_group_secondary = id <> $1 WHERE id = ANY($2::uuid[])`, activityIDs[0], activityIDs)
	f.exec(`INSERT INTO recording_group_members (group_id, activity_id) SELECT $1, unnest($2::uuid[])`, id, activityIDs)
}

func (f *effortCountingFixture) gear(userID, name string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, $3, 'bike', 'bike')`, id, userID, name)
	return id
}

// assignGear makes gear the primary gear of the activity, instead of any other.
func (f *effortCountingFixture) assignGear(activityID, gearID string) {
	f.t.Helper()
	f.exec(`DELETE FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID)
	f.exec(`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		SELECT user_id, id, $2, 'primary', 'test' FROM activities WHERE id = $1`, activityID, gearID)
}

func (f *effortCountingFixture) effort(activityID string, startedAt time.Time, elapsed int) string {
	f.t.Helper()
	return f.effortOn(f.segmentID, f.versionID, activityID, startedAt, elapsed)
}

func (f *effortCountingFixture) effortOn(segmentID, versionID, activityID string, startedAt time.Time, elapsed int) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO segment_efforts (id, segment_id, segment_version_id, activity_id, user_id, started_at,
			elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard, eligibility_policy_key,
			eligibility_source_hash, activity_trait_bucket_key, eligibility_policy_version)
		SELECT $1, $2, $3, a.id, a.user_id, $5, $6, false, 'cycling', 'mountain', true, 'legacy_leaderboard_bypass',
			'test', 'test', 1
		FROM activities a WHERE a.id = $4`, id, segmentID, versionID, activityID, startedAt, elapsed)
	return id
}

func (f *effortCountingFixture) rank() {
	f.t.Helper()
	if err := f.db.UpdateSegmentCounts(context.Background(), f.segmentID); err != nil {
		f.t.Fatal(err)
	}
}

// leaderboard returns the activities on the public leaderboard in order.
func (f *effortCountingFixture) leaderboard() []string {
	f.t.Helper()
	efforts, err := f.db.GetSegmentLeaderboard(context.Background(), f.segmentID, "", nil, "", "")
	if err != nil {
		f.t.Fatal(err)
	}
	ids := []string{}
	for i, effort := range efforts {
		if effort.RankOverall == nil || *effort.RankOverall != i+1 {
			f.t.Fatalf("leaderboard row %d has rank %v", i+1, effort.RankOverall)
		}
		ids = append(ids, effort.ActivityID)
	}
	return ids
}

// counts returns what a user sees on the segment page and checks that the
// segment list shows the same.
func (f *effortCountingFixture) counts(viewerID string) (efforts, athletes, own int) {
	f.t.Helper()
	ctx := context.Background()
	segment, err := f.db.GetSegment(ctx, f.segmentID, viewerID, false, false)
	if err != nil || segment == nil {
		f.t.Fatalf("segment %v, error %v", segment, err)
	}
	for _, params := range []model.ListSegmentsParams{{}, {RiddenOrOwn: true}} {
		params.UserID, params.Name, params.Limit = viewerID, "Test course "+f.segmentID, -1
		list, err := f.db.ListSegments(ctx, params)
		if err != nil {
			f.t.Fatal(err)
		}
		if len(list.Segments) == 0 && params.RiddenOrOwn && segment.RiddenCount == 0 {
			continue
		}
		if len(list.Segments) != 1 {
			f.t.Fatalf("%d segments in the list, want 1", len(list.Segments))
		}
		if s := list.Segments[0]; s.EffortCount != segment.EffortCount || s.AthleteCount != segment.AthleteCount || s.RiddenCount != segment.RiddenCount {
			f.t.Fatalf("list shows %d/%d/%d, segment page %d/%d/%d", s.EffortCount, s.AthleteCount, s.RiddenCount,
				segment.EffortCount, segment.AthleteCount, segment.RiddenCount)
		}
	}
	return segment.EffortCount, segment.AthleteCount, segment.RiddenCount
}

func (f *effortCountingFixture) wantCounts(viewerID string, efforts, athletes, own int) {
	f.t.Helper()
	if e, a, o := f.counts(viewerID); e != efforts || a != athletes || o != own {
		f.t.Fatalf("counts are %d efforts, %d athletes, %d own; want %d, %d, %d", e, a, o, efforts, athletes, own)
	}
}

func TestSegmentCountsFollowTheCountingRecording(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	primary := f.activity(riderID, "private", effortTestStart)
	secondary := f.activity(riderID, "public", effortTestStart)
	f.group(riderID, primary, secondary)
	f.effort(primary, effortTestStart, 60)
	f.effort(secondary, effortTestStart, 60)
	f.rank()

	if got := f.leaderboard(); len(got) != 0 {
		t.Fatalf("leaderboard shows %v", got)
	}
	f.wantCounts(f.ownerID, 0, 0, 0)
	// One ride, not two.
	f.wantCounts(riderID, 1, 0, 1)

	f.exec(`UPDATE activities SET visibility = 'public' WHERE id = $1`, primary)
	f.rank()
	if got := f.leaderboard(); len(got) != 1 || got[0] != primary {
		t.Fatalf("leaderboard shows %v, want %s", got, primary)
	}
	f.wantCounts(f.ownerID, 1, 1, 0)
	f.wantCounts(riderID, 1, 1, 1)
}

// Others see the time of another device only if the primary recording is public
// too, whether or not that has a time of its own.
func TestPrimaryDecidesWhoSeesOtherRecordings(t *testing.T) {
	for _, primaryRode := range []bool{true, false} {
		t.Run(fmt.Sprintf("primary rode %v", primaryRode), func(t *testing.T) {
			f := newEffortCountingFixture(t)
			riderID := f.user()
			primary, second := f.activity(riderID, "private", effortTestStart), f.activity(riderID, "public", effortTestStart)
			f.group(riderID, primary, second)
			if primaryRode {
				f.effort(primary, effortTestStart, 61)
			}
			f.effort(second, effortTestStart, 60)
			f.observe()
			f.rank()
			if got := f.leaderboard(); len(got) != 0 {
				t.Errorf("leaderboard shows %v", got)
			}
			if efforts, athletes, _ := f.counts(f.ownerID); efforts != 0 || athletes != 0 {
				t.Errorf("counts show %d efforts of %d athletes", efforts, athletes)
			}
			if got := f.observations(f.ownerID, false); len(got) != 0 {
				t.Errorf("observations show %v", got)
			}
			if len(f.observations(riderID, false)) == 0 || len(f.observations(f.ownerID, true)) == 0 || len(f.ownTimes(riderID)) == 0 {
				t.Error("the rider or an admin sees nothing")
			}

			f.exec(`UPDATE activities SET visibility = 'public' WHERE id = $1`, primary)
			f.rank()
			if len(f.leaderboard()) == 0 || len(f.observations(f.ownerID, false)) == 0 {
				t.Error("a public primary still hides its group")
			}
		})
	}
}

// The leaderboard agrees with counting by hand, per direction: each rider has a
// place for their best effort that everyone may see, and a rider's own ranks
// cover all their efforts. The run in the background stores the counts of the
// segment and leaves alone what an earlier version stored with the efforts.
func TestEffortRanks(t *testing.T) {
	type effort struct {
		id, rider       string
		reverse, public bool
		elapsed         int
		ownRank, place  int
	}
	f := newEffortCountingFixture(t)
	riders := []string{f.user(), f.user(), f.user()}
	var efforts []*effort
	for i := range 36 {
		e := &effort{rider: riders[i%3], reverse: i%4 == 1, public: i%5 != 0 && i%7 != 0, elapsed: 60 + i*23%11}
		visibility := "public"
		if i%5 == 0 {
			visibility = "private"
		}
		start := effortTestStart.Add(time.Duration(i) * time.Hour)
		e.id = f.effort(f.activity(e.rider, visibility, start), start, e.elapsed)
		f.exec(`UPDATE segment_efforts SET is_reverse = $2, in_privacy_zone = $3 WHERE id = $1`, e.id, e.reverse, i%7 == 0)
		efforts = append(efforts, e)
	}
	// Several have the same time. The earlier ones come first.
	slices.SortStableFunc(efforts, func(a, b *effort) int { return cmp.Compare(a.elapsed, b.elapsed) })
	public, own, people, seen := 0, map[string]int{}, map[bool][]string{}, map[string]bool{}
	for _, e := range efforts {
		if e.public {
			public++
			seen[e.rider] = true
			if !slices.Contains(people[e.reverse], e.rider) {
				people[e.reverse] = append(people[e.reverse], e.rider)
				e.place = len(people[e.reverse])
			}
		}
		direction := e.rider + map[bool]string{true: "reverse", false: "forward"}[e.reverse]
		own[direction]++
		e.ownRank = own[direction]
	}

	f.exec(`UPDATE segment_efforts SET rank_overall = 77, personal_rank = 2, is_personal_best = true, is_segment_record = true
		WHERE segment_id = $1`, f.segmentID)
	f.rank()
	var kept, effortCount, athleteCount int
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM segment_efforts WHERE segment_id = s.id
		        AND rank_overall = 77 AND personal_rank = 2 AND is_personal_best AND is_segment_record),
		       s.effort_count, s.athlete_count
		FROM segments s WHERE s.id = $1`, f.segmentID).Scan(&kept, &effortCount, &athleteCount); err != nil {
		t.Fatal(err)
	}
	if kept != len(efforts) {
		t.Errorf("the run changed what is stored with %d of %d efforts", len(efforts)-kept, len(efforts))
	}
	if effortCount != public || athleteCount != len(seen) {
		t.Errorf("stored counts: %d efforts of %d people, want %d of %d", effortCount, athleteCount, public, len(seen))
	}
	rank := func(value *int) int {
		if value == nil {
			return 0
		}
		return *value
	}
	podium := func(ownRank int) int {
		if ownRank > 3 {
			return 0
		}
		return ownRank
	}
	for _, viewer := range append([]string{""}, riders...) {
		var want []*effort
		for _, e := range efforts {
			if viewer == e.rider || viewer == "" && e.place > 0 {
				want = append(want, e)
			}
		}
		shown, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "", nil, "", viewer)
		if err != nil {
			t.Fatal(err)
		}
		if len(shown) != len(want) {
			t.Fatalf("%d rows shown to %q, want %d", len(shown), viewer, len(want))
		}
		for i, e := range want {
			got := shown[i]
			ownRank := e.ownRank
			if viewer != e.rider {
				ownRank = 0
			}
			if got.ID != e.id || rank(got.RankOverall) != e.place || rank(got.PersonalRank) != podium(ownRank) ||
				got.IsSegmentRecord != (e.place == 1) || got.IsPersonalBest != (ownRank == 1) ||
				got.ParticipantCount == nil || *got.ParticipantCount != len(people[e.reverse]) {
				t.Errorf("row %d of %q: %+v, want %+v", i, viewer, got, *e)
			}
		}
	}
}
