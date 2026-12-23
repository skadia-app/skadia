package database

import (
	"context"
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
	f.exec(`INSERT INTO recording_groups (id, user_id, primary_activity_id, sport_type, sub_type)
		VALUES ($1, $2, $3, 'cycling', 'mountain')`, id, userID, activityIDs[0])
	f.exec(`UPDATE activities SET is_group_secondary = id <> $1 WHERE id = ANY($2::uuid[])`, activityIDs[0], activityIDs)
	f.exec(`INSERT INTO recording_group_members (group_id, activity_id) SELECT $1, unnest($2::uuid[])`, id, activityIDs)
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
	if err := f.db.UpdateSegmentEffortRanks(context.Background(), f.segmentID); err != nil {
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
