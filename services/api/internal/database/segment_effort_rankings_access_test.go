package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// share shares the segment with the riders and returns the scope.
func (f *riderPages) share(riders ...string) string {
	f.t.Helper()
	grants := []model.ObjectAccessGrantInput{}
	for i := range riders {
		grants = append(grants, model.ObjectAccessGrantInput{PrincipalKind: "user", PrincipalUserID: &riders[i], Permission: "view"})
	}
	scope, err := f.db.CreateObjectAccessScope(f.t.Context(), model.ObjectAccessScopeInput{OwnerUserID: f.ownerID, Grants: grants})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE segments SET visibility = 'shared', access_scope_id = $2 WHERE id = $1`, f.segmentID, scope.ID)
	return scope.ID
}

// wantHidden expects that the activity has one effort, on a segment its rider
// does not see: with name, time and the ranks among the rider's own times, and
// with nothing of the course.
func (f *riderPages) wantHidden(user, activityID, want string) {
	f.t.Helper()
	efforts := f.efforts(user, activityID)
	if len(efforts) != 1 {
		f.t.Fatalf("%d efforts, want 1", len(efforts))
	}
	e := efforts[0]
	if !e.SegmentHidden || e.SegmentName == nil || e.SegmentTypeMeta != nil || e.ControlSummary != nil || e.Course != nil {
		f.t.Errorf("effort on a hidden segment: %+v", e)
	}
	if got := describeEffort(e, f.compared(user, activityID)); got != want {
		f.t.Errorf("effort on a hidden segment: %q, want %q", got, want)
	}
	f.wantRows("top", f.global(user))
	f.wantRows("own", f.personal(user))
}

// wantShown expects the one effort of the activity with what the course says
// about itself.
func (f *riderPages) wantShown(user, activityID, want string) {
	f.t.Helper()
	efforts := f.efforts(user, activityID)
	if len(efforts) != 1 || efforts[0].SegmentHidden || efforts[0].SegmentTypeMeta == nil || efforts[0].Course == nil {
		f.t.Fatalf("efforts %+v, want one on a segment the rider sees", efforts)
	}
	f.wantActivity(user, activityID, want)
}

func TestRiderPagesShowTheSegmentsTheRiderSees(t *testing.T) {
	// The segment says how difficult it is, which only those who see it learn.
	difficult := func(t *testing.T) *riderPages {
		f := newRiderPages(t)
		f.exec(`UPDATE segment_versions SET segment_type_meta = '{"mtb_scale": "2"}' WHERE id = $1`, f.versionID)
		return f
	}
	t.Run("private segment", func(t *testing.T) {
		f := difficult(t)
		f.exec(`UPDATE segments SET created_by = $2 WHERE id = $1`, f.segmentID, f.a)
		ride := f.rode(f.a, 50, rideOptions{})
		// Somebody else rode it while it was public.
		other := f.rode(f.b, 49, rideOptions{})
		f.wantShown(f.a, ride, "50 own 1/50, place 2/2 best 49")
		f.exec(`UPDATE segments SET visibility = 'private' WHERE id = $1`, f.segmentID)
		f.wantShown(f.a, ride, "50 own 1/50")
		f.wantRows("top", f.global(f.a))
		f.wantRows("own", f.personal(f.a), "50 own 1")
		f.wantHidden(f.b, other, "49 own 1/49")
	})
	t.Run("share withdrawn", func(t *testing.T) {
		f := difficult(t)
		scope := f.share(f.a, f.b)
		ride := f.rode(f.a, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.wantShown(f.a, ride, "50 own 1/50, place 2/2 best 49")
		f.wantRows("top", f.global(f.a), "50 place 2/2")
		f.wantRows("own", f.personal(f.a), "50 own 1")
		f.exec(`UPDATE object_access_grants SET revoked_at = now() WHERE access_scope_id = $1 AND principal_user_id = $2`, scope, f.a)
		f.wantHidden(f.a, ride, "50 own 1/50")
		f.wantRows("top of the other", f.global(f.b), "49 place 1/2")
	})
	t.Run("account of the owner deleted", func(t *testing.T) {
		f := difficult(t)
		ride := f.rode(f.a, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.deleteAccount(f.ownerID)
		f.wantActivity(f.a, ride)
		f.wantRows("top", f.global(f.a))
		f.wantRows("own", f.personal(f.a))
		f.restoreAccount(f.ownerID)
		f.wantShown(f.a, ride, "50 own 1/50, place 2/2 best 49")
		f.wantRows("top", f.global(f.a), "50 place 2/2")
		f.wantRows("own", f.personal(f.a), "50 own 1")
	})
	t.Run("lift from the map", func(t *testing.T) {
		f := newRiderPages(t)
		f.exec(`UPDATE segments SET segment_type = 'lift', osm_lift_id = 4711 WHERE id = $1`, f.segmentID)
		ride := f.rode(f.a, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE segment_id = $1`, f.segmentID)
		for range 2 {
			efforts := f.efforts(f.a, ride)
			if len(efforts) != 1 || efforts[0].SegmentHidden {
				t.Fatalf("lift: %+v", efforts)
			}
			f.wantActivity(f.a, ride, "50")
			f.wantRows("top", f.global(f.a))
			f.wantRows("own", f.personal(f.a))
			// It stays when the account that first rode it is deleted.
			f.deleteAccount(f.ownerID)
		}
	})
	t.Run("activity of somebody else", func(t *testing.T) {
		f := newRiderPages(t)
		ride := f.rode(f.a, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		for _, admin := range []bool{false, true} {
			f.admin = admin
			_, err := readPages(f, f.b, func(ctx context.Context, db *DB) ([]model.SegmentEffortComparison, error) {
				return db.GetActivitySegmentComparison(ctx, f.b, ride)
			})
			if !errors.Is(err, ErrActivityNotFound) {
				t.Errorf("comparison, admin %v: %v", admin, err)
			}
			_, err = readPages(f, f.b, func(ctx context.Context, db *DB) ([]model.SegmentEffort, error) {
				return db.GetActivitySegmentEfforts(ctx, f.b, ride)
			})
			if !errors.Is(err, ErrActivityNotFound) {
				t.Errorf("efforts, admin %v: %v", admin, err)
			}
		}
	})
}

// Rights beyond those of a rider show a segment elsewhere. The pages of a rider
// stay as they are.
func TestRiderPagesIgnoreFurtherRights(t *testing.T) {
	const want = "50 own 1/50"
	private := func(t *testing.T) (f *riderPages, ride string) {
		f = newRiderPages(t)
		ride = f.rode(f.c, 50, rideOptions{})
		f.rode(f.b, 49, rideOptions{})
		f.exec(`UPDATE segments SET visibility = 'private' WHERE id = $1`, f.segmentID)
		f.wantHidden(f.c, ride, want)
		return f, ride
	}
	t.Run("administrator", func(t *testing.T) {
		f, ride := private(t)
		f.admin = true
		f.exec(`UPDATE users SET is_admin = true WHERE id = $1`, f.c)
		if segment, err := f.bound.GetSegment(f.request(f.c), f.segmentID, f.c, true, false); err != nil || segment == nil {
			t.Fatalf("an administrator does not see the segment: %v", err)
		}
		f.wantHidden(f.c, ride, want)
	})
	t.Run("right to manage the segment", func(t *testing.T) {
		f, ride := private(t)
		ctx := t.Context()
		scope, err := f.db.CreateGovernanceScope(ctx, f.ownerID, model.GovernanceScopeCreate{Kind: "user_space", OwnerScope: "user", OriginKey: "manual"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AddGovernanceActorRole(ctx, f.ownerID, scope.ID, model.GovernanceActorRoleCreate{
			ActorType: "user", ActorUserID: &f.c, Role: "maintainer", Permissions: []string{"edit_metadata"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AddGovernanceScopeTargetBinding(ctx, f.ownerID, scope.ID, model.GovernanceScopeTargetBindingCreate{
			TargetKind: "course", TargetID: f.segmentID, BindingReason: "manual_delegation", PermissionsScope: "metadata", Source: "owner_assignment",
		}); err != nil {
			t.Fatal(err)
		}
		var can bool
		if err := f.db.Pool.QueryRow(ctx, `SELECT `+accesssql.GovernancePermissionSQL("course", "$1::uuid", "$2::uuid", "$3::text"),
			f.segmentID, f.c, "edit_metadata").Scan(&can); err != nil || !can {
			t.Fatalf("the right is missing: %v", err)
		}
		f.wantHidden(f.c, ride, want)
	})
	t.Run("opened share link", func(t *testing.T) {
		f, ride := private(t)
		scope := f.share(f.b)
		f.link = "sha256:" + strings.Repeat("ab", 32)
		f.exec(`INSERT INTO object_access_grants (access_scope_id, principal_kind, link_token_hash) VALUES ($1, 'link_token', $2)`, scope, f.link)
		segment, err := f.bound.GetSegmentWithOptions(f.request(f.c), f.segmentID, f.c, false, GetSegmentOptions{VisibleAccessScopeIDs: []string{scope}})
		if err != nil || segment == nil {
			t.Fatalf("the link does not show the segment: %v", err)
		}
		f.wantHidden(f.c, ride, want)
	})
}

// The columns of an earlier version still hold ranks. Whatever they say, the
// pages show what is computed.
func TestRiderPagesIgnoreStoredRanks(t *testing.T) {
	f := newRiderPages(t)
	rides := []string{}
	for i, elapsed := range []int{48, 50, 51, 52} {
		rides = append(rides, f.rode(f.a, elapsed, rideOptions{at: minutes(60 * i)}))
	}
	f.rode(f.b, 47, rideOptions{})
	f.exec(`UPDATE segment_efforts SET rank_overall = 77, personal_rank = 1, is_personal_best = true, is_segment_record = true
		WHERE segment_id = $1`, f.segmentID)
	for i, want := range []string{
		"48 own 1/48, place 2/2 best 47", "50 own 2/48, place -/2 best 47",
		"51 own 3/48, place -/2 best 47", "52 own -/48, place -/2 best 47",
	} {
		f.wantActivity(f.a, rides[i], want)
	}
	f.wantRows("top", f.global(f.a), "48 place 2/2")
	f.wantRows("own", f.personal(f.a), "48 own 1", "50 own 2", "51 own 3")
	f.want("leaderboard", filter(nil), "B 47 1/2", "A 48 2/2")
	f.viewer = f.a
	f.want("own leaderboard", filter(onlyOwn), "A 48 2/2 own 1", "A 50 -/2 own 2", "A 51 -/2 own 3", "A 52 -/2")
	history, err := f.bound.GetActivitySegmentEffortHistory(f.request(f.a), rides[0], f.segmentID)
	if err != nil || len(history) != 1 || history[0].RankOverall != nil || history[0].PersonalRank != nil ||
		history[0].IsPersonalBest || history[0].IsSegmentRecord {
		t.Errorf("history %+v, %v; want one effort without ranks", history, err)
	}
}

// Random times on several segments, in two sports, both directions and on
// courses that do not compare, some stored for two courses: an activity, the
// list of top places and the leaderboards name the same place and the same
// number of people for every ranking.
func TestRiderPagesAgreeWithTheLeaderboards(t *testing.T) {
	f := newRiderPages(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 0))

	riders := []string{f.a, f.b, f.c, f.user(), f.user()}
	type course struct {
		segmentID string
		versions  []string
	}
	courses := []course{{f.segmentID, []string{f.versionID}}}
	for i := range 3 {
		segmentID, versionID := f.segment()
		c := course{segmentID, []string{versionID}}
		if i == 0 {
			later, _ := f.laterVersionOf(segmentID, versionID)
			c.versions = append(c.versions, later)
		}
		courses = append(courses, c)
	}
	later, _ := f.laterVersion()
	courses[0].versions = append(courses[0].versions, later)

	activities, traversals := map[string][]string{}, map[string]int{}
	for _, rider := range riders {
		for i, visibility := range []string{"public", "public", "private"} {
			activities[rider] = append(activities[rider], f.activity(rider, visibility, minutes(600*i)))
		}
	}
	for n := range 240 {
		rider, c := riders[rng.IntN(len(riders))], courses[rng.IntN(len(courses))]
		activityID, start, elapsed := activities[rider][rng.IntN(3)], minutes(n), 40+rng.IntN(12)
		reverse, zone := rng.IntN(4) == 0, rng.IntN(12) == 0
		sportType := []string{"cycling", "cycling", "running"}[rng.IntN(3)]
		versions := []string{c.versions[rng.IntN(len(c.versions))]}
		if len(c.versions) > 1 && rng.IntN(5) == 0 {
			versions = c.versions
		}
		for _, versionID := range versions {
			f.exec(`UPDATE segment_efforts SET is_reverse = $2, leaderboard_sport_type = $3, in_privacy_zone = $4 WHERE id = $1`,
				f.effortOn(c.segmentID, versionID, activityID, start, elapsed), reverse, sportType, zone)
		}
		traversals[rider]++
	}

	// What the leaderboards say about each effort that counts for its rider.
	type ranked struct {
		place, ownRank        *int
		people, best, ownBest int
		listed                bool
	}
	want, shared := map[string]map[string]ranked{}, 0
	for _, rider := range riders {
		want[rider] = map[string]ranked{}
	}
	for _, c := range courses {
		for _, versionID := range c.versions {
			q := model.SegmentLeaderboardQuery{
				SegmentID: c.segmentID, Scope: "equivalence_group",
				LeaderboardEquivalenceGroupID: leaderboardGroupForVersion(t, f.db, versionID),
			}
			for _, sportType := range []string{"cycling", "running"} {
				for _, reverse := range []bool{false, true} {
					q.SportType, q.IsReverse, q.ViewerID, q.OnlyOwn = sportType, &reverse, "", false
					board, err := f.bound.GetSegmentLeaderboardWithQuery(dbaccount.AsGuest(t.Context()), q)
					if err != nil {
						t.Fatal(err)
					}
					if len(board) > 1 {
						shared++
					}
					for _, rider := range riders {
						q.ViewerID, q.OnlyOwn = rider, true
						own, err := f.bound.GetSegmentLeaderboardWithQuery(f.request(rider), q)
						if err != nil {
							t.Fatal(err)
						}
						listed := false
						for _, e := range own {
							listed = listed || e.RankOverall != nil
						}
						for _, e := range own {
							r := ranked{place: e.RankOverall, ownRank: e.PersonalRank, people: len(board), ownBest: own[0].ElapsedTimeS, listed: listed}
							if len(board) > 0 {
								r.best = board[0].ElapsedTimeS
							}
							if *e.ParticipantCount != len(board) {
								t.Fatalf("leaderboard of %d people names %d", len(board), *e.ParticipantCount)
							}
							want[rider][e.ID] = r
						}
					}
				}
			}
		}
	}
	if shared < 8 {
		t.Fatalf("only %d rankings with several people", shared)
	}

	for _, rider := range riders {
		wantCompared, wantTop, wantOwn := map[string]string{}, map[string]string{}, map[string]string{}
		for id, r := range want[rider] {
			if r.people > 1 && r.place != nil && *r.place <= 10 {
				wantTop[id] = fmt.Sprintf("%d/%d", *r.place, r.people)
			}
			if r.ownRank != nil {
				wantOwn[id] = placeText(r.ownRank)
			}
			if r.people == 0 || r.people == 1 && r.listed {
				continue
			}
			wantCompared[id] = fmt.Sprintf("%s/%d best %d", placeText(r.place), r.people, r.best)
		}
		gotCompared, rows := map[string]string{}, 0
		for _, activityID := range activities[rider] {
			for id, c := range f.compared(rider, activityID) {
				gotCompared[id] = fmt.Sprintf("%s/%d best %d", placeText(c.Place), c.ParticipantCount, c.BestTimeS)
			}
			for _, e := range f.efforts(rider, activityID) {
				rows++
				r, counts := want[rider][e.ID]
				if counts != (e.OwnBestTimeS != nil) || counts && (*e.OwnBestTimeS != r.ownBest || placeText(e.PersonalRank) != placeText(r.ownRank)) {
					t.Errorf("effort %+v, the leaderboard says %+v", e, r)
				}
			}
		}
		if rows != traversals[rider] {
			t.Errorf("%d rows for %d traversals", rows, traversals[rider])
		}
		gotTop, gotOwn := map[string]string{}, map[string]string{}
		for _, e := range f.globalEfforts(rider) {
			gotTop[e.ID] = fmt.Sprintf("%d/%d", *e.RankOverall, *e.ParticipantCount)
		}
		for _, e := range f.personalEfforts(rider) {
			gotOwn[e.ID] = placeText(e.PersonalRank)
		}
		for what, pair := range map[string][2]map[string]string{
			"comparison": {gotCompared, wantCompared}, "top places": {gotTop, wantTop}, "own best times": {gotOwn, wantOwn},
		} {
			if !maps.Equal(pair[0], pair[1]) {
				t.Errorf("%s: %v, the leaderboards say %v", what, pair[0], pair[1])
			}
		}
	}
}

func TestRiderPagesOnACheckpointCourse(t *testing.T) {
	f := newRiderPages(t)
	radius := 30.0
	course, err := f.db.CreateCheckpointCourse(t.Context(), f.ownerID, &model.CheckpointCourseCreate{
		Name: "Test checkpoint course", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 8.000, 49.000, radius),
			checkpointPoint(1, model.CheckpointControlFinish, 8.020, 49.020, radius),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, course.ID)
	})
	f.segmentID = course.ID
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT id FROM segment_versions WHERE segment_id = $1`, course.ID).Scan(&f.versionID); err != nil {
		t.Fatal(err)
	}
	later, start := uuid.NewString(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.exec(`UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, f.versionID, start)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, start_point, end_point, valid_from, valid_from_at,
			created_by, matching_contract_key, matching_contract_version, validity_basis, eligibility_segment_type,
			eligibility_sport_group, eligibility_allowed_predicates, eligibility_allowed_predicates_set,
			eligibility_bidirectional, eligibility_visibility, eligibility_elevation_kind, climb_type, terrain_type)
		SELECT $2, segment_id, 2, track, start_point, end_point, valid_from, $3,
			created_by, matching_contract_key, matching_contract_version, 'editor_asserted', eligibility_segment_type,
			eligibility_sport_group, eligibility_allowed_predicates, eligibility_allowed_predicates_set,
			eligibility_bidirectional, eligibility_visibility, eligibility_elevation_kind, climb_type, terrain_type
		FROM segment_versions WHERE id = $1`, f.versionID, later, start)
	rode := func(rider, versionID string, minute, elapsed int) string {
		activityID := f.activity(rider, "public", minutes(minute))
		insertPreparedCheckpointLeaderboardEffort(t, f.db, rider, course.ID, versionID, activityID, minutes(minute+1), elapsed)
		return activityID
	}
	earlierRide, laterRide := rode(f.a, f.versionID, 0, 50), rode(f.a, later, 60, 52)
	rode(f.b, f.versionID, 0, 49)
	rode(f.b, later, 60, 53)
	rode(f.c, later, 0, 51)

	version := func(id string) model.SegmentLeaderboardQuery {
		return filter(func(q *model.SegmentLeaderboardQuery) {
			q.Scope, q.LeaderboardEquivalenceGroupID = "equivalence_group", leaderboardGroupForVersion(t, f.db, id)
		})
	}
	f.want("earlier course", version(f.versionID), "B 49 1/2", "A 50 2/2")
	f.want("course of today", version(later), "C 51 1/3", "A 52 2/3", "B 53 3/3")
	latest := version(later)
	latest.Sort, latest.Order, latest.Limit = "date", "desc", 2
	f.want("latest two of today's course", latest, "B 53 3/3", "A 52 2/3")
	f.wantActivity(f.a, earlierRide, "50 own 1/50, place 2/2 best 49")
	f.wantActivity(f.a, laterRide, "52 own 1/52, place 2/3 best 51")
	f.wantPerformances("own times", f.a, nil, "52 1/52", "50 other course")
	if p := f.performances(f.a, nil)[0]; p.AvgHeartRate != nil || p.AvgPowerW != nil {
		t.Errorf("heart rate or power on a checkpoint course: %+v", p)
	}
	f.labelled = true
	f.wantRows("top", f.global(f.a), "52 place 2/3 cycling forward", "50 place 2/2 cycling forward earlier")
	f.wantRows("own", f.personal(f.a), "52 own 1 cycling forward", "50 own 1 cycling forward earlier")

	// The checkpoints are those of the course, which a rider who no longer sees
	// it does not learn.
	efforts := f.efforts(f.a, laterRide)
	if len(efforts) != 1 || efforts[0].ControlSummary == nil || efforts[0].CourseKind != string(model.CourseKindCheckpointSequence) {
		t.Fatalf("efforts on the course: %+v", efforts)
	}
	f.exec(`UPDATE segments SET visibility = 'private' WHERE id = $1`, course.ID)
	f.labelled = false
	f.wantHidden(f.a, laterRide, "52 own 1/52")
	if hidden := f.efforts(f.a, laterRide); len(hidden) != 1 || hidden[0].CourseKind != string(model.CourseKindCheckpointSequence) {
		t.Errorf("hidden course: %+v", hidden)
	}
}
