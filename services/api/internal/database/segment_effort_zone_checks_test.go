package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// newZone saves a zone like the settings page does.
func (f *effortCountingFixture) newZone(userID string, lat, lng float64, radiusM int) string {
	f.t.Helper()
	zone, _, err := f.db.CreatePrivacyZone(f.t.Context(), userID, "Zone", lat, lng, radiusM, model.DefaultPrivacyZoneColor, "circle", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})
	return zone.ID
}

func (f *effortCountingFixture) updateZone(userID, zoneID string, update model.PrivacyZoneUpdate) {
	f.t.Helper()
	if zone, _, err := f.db.UpdatePrivacyZone(f.t.Context(), zoneID, userID, &update); err != nil || zone == nil {
		f.t.Fatalf("zone %v, error %v", zone, err)
	}
}

// queued returns how many checks wait, and how many of them hold back the
// efforts of the user.
func (f *effortCountingFixture) queued(userID string) (checks, holding int) {
	f.t.Helper()
	if err := f.db.Pool.QueryRow(f.t.Context(), `
		SELECT count(*), count(*) FILTER (WHERE hold) FROM segment_effort_zone_checks WHERE user_id = $1`, userID).
		Scan(&checks, &holding); err != nil {
		f.t.Fatal(err)
	}
	return checks, holding
}

func (f *effortCountingFixture) claimChecks(userID string) []EffortZoneCheck {
	f.t.Helper()
	checks, err := f.db.ClaimEffortZoneChecks(f.t.Context(), userID, 100, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return checks
}

func (f *effortCountingFixture) runChecks(userID string) {
	f.t.Helper()
	for _, check := range f.claimChecks(userID) {
		if err := f.db.RunEffortZoneCheck(f.t.Context(), check); err != nil {
			f.t.Fatal(err)
		}
	}
	if checks, _ := f.queued(userID); checks != 0 {
		f.t.Fatalf("%d checks left", checks)
	}
}

// wantLeaderboard checks a leaderboard whose riders have one time each.
func (f *effortCountingFixture) wantLeaderboard(when string, want ...string) {
	f.t.Helper()
	f.wantShown(when, want, want)
}

// wantShown checks which activities are on the leaderboard and which of them an
// admin sees among the observations. These list every time, not one per person.
func (f *effortCountingFixture) wantShown(when string, board, observed []string) {
	f.t.Helper()
	if got := f.leaderboard(); !slices.Equal(got, board) {
		f.t.Fatalf("%s: leaderboard shows %v, want %v", when, got, board)
	}
	if got := f.observations(f.ownerID, true); !slices.Equal(got, sortedIDs(slices.Clone(observed)...)) {
		f.t.Fatalf("%s: observations of %v, want %v", when, got, observed)
	}
}

func TestNewZoneHoldsBackEffortsUntilTheyAreChecked(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID, otherID := f.user(), f.user()
	detour := f.ride(riderID, effortTestStart, effortDetour)
	direct := f.ride(riderID, effortTestStart.Add(time.Hour), effortOnCourse)
	other := f.ride(otherID, effortTestStart, effortDetour)
	f.effort(detour, effortTestStart, 60)
	f.effort(other, effortTestStart, 65)
	f.effort(direct, effortTestStart.Add(time.Hour), 70)
	f.rank()
	f.observe()
	f.wantShown("without a zone", []string{detour, other}, []string{detour, other, direct})

	zoneID := f.newZone(riderID, effortZoneLat, effortZoneLng, 100)
	f.wantLeaderboard("before the check", other)
	own, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "", nil, "", riderID)
	if err != nil || len(own) != 2 {
		t.Fatalf("%d own efforts, error %v; want 2", len(own), err)
	}
	if got := f.observations(riderID, false); len(got) != 3 {
		t.Errorf("the rider sees observations of %v, want all", got)
	}
	if n, err := f.db.EnsureEffortZoneJobs(t.Context()); err != nil {
		t.Fatal(n, err)
	}
	if _, err := f.db.GetRunningBackgroundJobID(t.Context(), riderID, JobTypeSegmentEffortZones); err != nil {
		t.Errorf("no job for the checks: %v", err)
	}
	f.runChecks(riderID)
	f.wantLeaderboard("after the check", other, direct)
	f.wantCounts(f.ownerID, 2, 2, 0)

	// Nothing to check, nothing to hold back.
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{Name: new("Other name")})
	if checks, _ := f.queued(riderID); checks != 0 {
		t.Errorf("%d checks after a new name", checks)
	}
	// A smaller zone can only show more.
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{RadiusM: new(60)})
	if checks, holding := f.queued(riderID); checks != 1 || holding != 0 {
		t.Errorf("smaller zone: %d checks, %d holding", checks, holding)
	}
	f.wantLeaderboard("smaller zone", other, direct)
	// The second change does not end the wait for the first.
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{RadiusM: new(200)})
	if err := f.db.DeletePrivacyZone(t.Context(), zoneID, riderID); err != nil {
		t.Fatal(err)
	}
	if checks, holding := f.queued(riderID); checks != 1 || holding != 1 {
		t.Errorf("larger zone deleted: %d checks, %d holding", checks, holding)
	}
	f.runChecks(riderID)
	f.wantShown("zone deleted", []string{detour, other}, []string{detour, other, direct})
	f.wantCounts(f.ownerID, 3, 2, 0)
}

// A zone that changes between two steps of the job counts in the end.
func TestZoneChangeDuringTheCheckOfEfforts(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	detour := f.ride(riderID, effortTestStart, effortDetour)
	inside := f.effort(detour, effortTestStart, 60)
	zoneID := f.newZone(riderID, 1, 11, 100)
	first := f.claimChecks(riderID)
	if len(first) != 1 {
		t.Fatalf("checks = %+v", first)
	}
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{Lat: new(effortZoneLat), Lng: new(effortZoneLng)})
	if err := f.db.RunEffortZoneCheck(t.Context(), first[0]); err != nil {
		t.Fatal(err)
	}
	if checks, _ := f.queued(riderID); checks != 1 || !f.flagged(inside) {
		t.Errorf("%d checks, marked %t; want the later request and the later zone", checks, f.flagged(inside))
	}
	f.runChecks(riderID)
	f.wantLeaderboard("after both")

	// A step that ends after the marks leaves the ranks to the next one.
	if err := f.db.DeletePrivacyZone(t.Context(), zoneID, riderID); err != nil {
		t.Fatal(err)
	}
	blocker, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background()) //nolint:errcheck
	if _, err := blocker.Exec(t.Context(), `SELECT 1 FROM segments WHERE id = $1 FOR UPDATE`, f.segmentID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := f.db.RunEffortZoneCheck(ctx, f.claimChecks(riderID)[0]); !errors.Is(err, errEffortZoneRanks) {
		t.Fatalf("error %v, want one of the ranks", err)
	}
	if f.flagged(inside) {
		t.Error("the marks have to be stored before the ranks")
	}
	if err := blocker.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.wantCounts(f.ownerID, 0, 0, 0)
	f.runChecks(riderID)
	f.wantCounts(f.ownerID, 1, 1, 0)
}

func TestFailedEffortZoneChecks(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	direct := f.ride(riderID, effortTestStart, effortOnCourse)
	effort := f.effort(direct, effortTestStart, 60)
	f.rank()
	f.observe()
	zoneID := f.newZone(riderID, effortZoneLat, effortZoneLng, 100)
	fail := func(cause error) {
		t.Helper()
		if err := f.db.FailEffortZoneCheck(t.Context(), f.claimChecks(riderID)[0], cause); err != nil {
			t.Fatal(err)
		}
	}

	for range 5 {
		fail(fmt.Errorf("check: %w", &pgconn.PgError{Code: "40P01"}))
		fail(&pgconn.PgError{Code: "55P03"})
	}
	if checks, holding := f.queued(riderID); checks != 1 || holding != 1 || f.flagged(effort) {
		t.Fatalf("after conflicts: %d checks, %d holding, marked %t", checks, holding, f.flagged(effort))
	}
	for range effortZoneCheckMaxAttempts - 1 {
		fail(errors.New("broken"))
	}
	if _, holding := f.queued(riderID); holding != 1 || f.flagged(effort) {
		t.Fatal("given up too early")
	}
	fail(errors.New("broken"))
	if checks, _ := f.queued(riderID); checks != 0 || !f.flagged(effort) {
		t.Fatalf("given up: %d checks, marked %t; want an effort nobody else sees", checks, f.flagged(effort))
	}

	// The marks are right if only the ranks failed.
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{RadiusM: new(120)})
	check := f.claimChecks(riderID)[0]
	if err := pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error {
		if _, err := markEffortsInZonesTx(t.Context(), tx, `se.segment_id = $1`, f.segmentID); err != nil {
			return err
		}
		_, err := releaseEffortZoneCheckTx(t.Context(), tx, check, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.wantLeaderboard("marks stored", direct)
	for range effortZoneCheckMaxAttempts {
		fail(fmt.Errorf("%w: broken", errEffortZoneRanks))
	}
	if checks, _ := f.queued(riderID); checks != 0 || f.flagged(effort) {
		t.Fatalf("ranks given up: %d checks, marked %t", checks, f.flagged(effort))
	}
	f.wantLeaderboard("ranks given up", direct)

	// The segment is gone, its row must not stay.
	f.updateZone(riderID, zoneID, model.PrivacyZoneUpdate{RadiusM: new(140)})
	f.exec(`DELETE FROM segment_efforts WHERE segment_id = $1`, f.segmentID)
	f.exec(`DELETE FROM segments WHERE id = $1`, f.segmentID)
	f.runChecks(riderID)
}

// Moving GPS points into a zone or out of it changes the marks in the same
// transaction.
func TestEffortZoneFollowsGPSEdits(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	f.zone(riderID, effortZoneLat, effortZoneLng, 100)
	id := f.ride(riderID, effortTestStart, effortOnCourse)
	effort := f.effort(id, effortTestStart, 60)
	f.rank()
	f.observe()
	f.wantLeaderboard("outside", id)

	track := func(points []effortPoint) (out []model.TrackPoint) {
		for _, p := range points {
			out = append(out, model.TrackPoint{Lat: p.lat, Lng: p.lng})
		}
		return out
	}
	for name, store := range map[string]func(points []effortPoint) error{
		"insert":  func(points []effortPoint) error { return f.db.InsertTrack(t.Context(), id, track(points)) },
		"ensure":  func([]effortPoint) error { return f.db.EnsureActivityTrack(t.Context(), id) },
		"rebuild": func([]effortPoint) error { _, err := f.db.RebuildActivityTrack(t.Context(), id); return err },
	} {
		f.points(id, effortTestStart, effortDetour)
		if err := store(effortDetour); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !f.flagged(effort) {
			t.Errorf("%s: the points lie in the zone now", name)
		}
		f.wantLeaderboard(name + " inside")
		if checks, holding := f.queued(riderID); checks != 1 || holding != 0 {
			t.Errorf("%s: %d checks, %d holding; want the ranks to follow", name, checks, holding)
		}
		f.runChecks(riderID)
		f.wantCounts(f.ownerID, 0, 0, 0)

		f.points(id, effortTestStart, effortOnCourse)
		if err := store(effortOnCourse); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.wantLeaderboard(name+" outside", id)
		f.runChecks(riderID)
		f.wantCounts(f.ownerID, 1, 1, 0)
	}

	// Without any points the shape of the segment decides, here outside.
	f.points(id, effortTestStart, effortDetour)
	if err := f.db.EnsureActivityTrack(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM activity_streams WHERE activity_id = $1`, id)
	if _, err := f.db.RebuildActivityTrack(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if f.flagged(effort) {
		t.Error("marked without points and with the course outside")
	}
}

// Whichever of a zone change and a new effort comes second sees the first.
func TestZoneChangeAndNewEffortAtTheSameTime(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID := f.user()
	detour := f.ride(riderID, effortTestStart, effortDetour)
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := f.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	waits := func(name string, done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("%s did not wait (error %v)", name, err)
		case <-time.After(200 * time.Millisecond):
		}
	}
	insert := func(q Querier, start time.Time) error {
		_, err := q.Exec(t.Context(), `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at,
				elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard, eligibility_policy_key,
				eligibility_source_hash, activity_trait_bucket_key, eligibility_policy_version)
			VALUES ($1, $2, $3, $4, $5, 60, false, 'cycling', 'mountain', true, 'legacy_leaderboard_bypass', 'test', 'test', 1)`,
			f.segmentID, f.versionID, detour, riderID, start)
		return err
	}
	zone := func(tx pgx.Tx, lat, lng float64) error {
		_, err := ChangePrivacyZonesTx(t.Context(), tx, riderID, func(tx pgx.Tx) error {
			_, err := createPrivacyZoneOn(t.Context(), tx, riderID, "Zone", lat, lng, 100, model.DefaultPrivacyZoneColor, "circle", nil)
			return err
		})
		return err
	}

	// The effort first: the zone change queues it.
	effortTx := begin()
	if err := insert(effortTx, effortTestStart); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error { return zone(tx, 1, 11) })
	}()
	waits("the zone change", done)
	if err := effortTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if checks, holding := f.queued(riderID); checks != 1 || holding != 1 {
		t.Errorf("%d checks, %d holding; want the effort that was just stored", checks, holding)
	}

	// The zone first: the effort is stored with its mark.
	zoneTx := begin()
	if err := zone(zoneTx, effortZoneLat, effortZoneLng); err != nil {
		t.Fatal(err)
	}
	go func() { done <- insert(f.db.Pool, effortTestStart.Add(time.Second)) }()
	waits("the effort", done)
	if err := zoneTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var marks []bool
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT array_agg(in_privacy_zone ORDER BY started_at) FROM segment_efforts WHERE activity_id = $1`, detour).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(marks, []bool{false, true}) {
		t.Errorf("marks %v, want the second effort only until the check runs", marks)
	}
}

// Zone changes, GPS edits, new matches, ranks and checks of the same efforts
// run at the same time. None of them fails, and the last state is right.
func TestEffortZonesUnderLoad(t *testing.T) {
	f := newEffortCountingFixture(t)
	riderID, otherID := f.user(), f.user()
	otherSegment, otherVersion := f.segment()
	segments := [][2]string{{f.segmentID, f.versionID}, {otherSegment, otherVersion}}
	var rides []string
	for i := range 3 {
		start := effortTestStart.Add(time.Duration(i) * time.Hour)
		id := f.ride(riderID, start, effortOnCourse)
		rides = append(rides, id)
		for _, s := range segments {
			f.effortOn(s[0], s[1], id, start, 60)
			f.effortOn(s[0], s[1], id, start.Add(10*time.Second), 50+i)
		}
	}
	other := f.ride(otherID, effortTestStart, effortOnCourse)
	f.effort(other, effortTestStart, 55)
	zoneID := f.newZone(riderID, 1, 11, 100)

	const rounds = 15
	ctx := t.Context()
	steps := map[string]func(i int) error{
		"zone": func(i int) error {
			lat, lng := effortZoneLat, effortZoneLng
			if i%2 == 1 {
				lat, lng = 1, 11
			}
			_, _, err := f.db.UpdatePrivacyZone(ctx, zoneID, riderID, &model.PrivacyZoneUpdate{Lat: &lat, Lng: &lng})
			return err
		},
		"gps": func(i int) error {
			ride := rides[i%len(rides)]
			start := effortTestStart.Add(time.Duration(i%len(rides)) * time.Hour)
			lat, lng := 0.0, 10.01
			if i%2 == 0 {
				lat, lng = effortZoneLat, effortZoneLng
			}
			return f.db.WithActivityStreamsLock(ctx, ride, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE activity_streams SET lat = $3, lng = $4 WHERE activity_id = $1 AND time = $2`,
					ride, start.Add(30*time.Second), lat, lng); err != nil {
					return err
				}
				_, err := rebuildActivityTrackTx(ctx, tx, ride)
				return err
			})
		},
		"match": func(i int) error {
			ride := rides[(i+1)%len(rides)]
			start := effortTestStart.Add(time.Duration((i+1)%len(rides)) * time.Hour)
			e := &model.SegmentEffort{
				SegmentID: otherSegment, SegmentVersionID: otherVersion, ActivityID: ride, UserID: riderID,
				StartedAt: start, ElapsedTimeS: 60 + i, SportType: "cycling", SubType: "mountain",
			}
			PrepareCourseGPSV1EffortMetadata(e, SegmentMatchActivityContext{})
			_, err := replaceTestEfforts(ctx, f.db, ride, riderID, otherSegment, nil, e)
			return err
		},
		"ranks": func(i int) error { return f.db.UpdateSegmentEffortRanks(ctx, segments[i%2][0]) },
		"ranks of the other rider": func(i int) error {
			return f.db.UpdateSegmentEffortRanks(ctx, segments[(i+1)%2][0])
		},
		"check": func(int) error {
			checks, err := f.db.ClaimEffortZoneChecks(ctx, riderID, 100, nil)
			for _, check := range checks {
				err = errors.Join(err, f.db.RunEffortZoneCheck(ctx, check))
			}
			return err
		},
	}
	var wg sync.WaitGroup
	for name, step := range steps {
		wg.Go(func() {
			for i := range rounds {
				if err := step(i); err != nil {
					t.Errorf("%s, round %d: %v", name, i, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	f.runChecks(riderID)

	var wrong int
	if err := f.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM segment_efforts
		WHERE user_id = $1 AND superseded_at IS NULL
		  AND in_privacy_zone <> skadia_effort_in_privacy_zone(activity_id, user_id, segment_version_id, started_at, elapsed_time_s)`,
		riderID).Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	if wrong != 0 {
		t.Errorf("%d wrong marks", wrong)
	}
	stored := func() (state string) {
		if err := f.db.Pool.QueryRow(ctx, `
			SELECT string_agg(concat_ws(',', id, rank_overall, is_personal_best, personal_rank, is_segment_record), ';' ORDER BY id)
			       || (SELECT string_agg(concat_ws(',', id, effort_count, athlete_count), ';' ORDER BY id) FROM segments WHERE id = ANY($1::uuid[]))
			FROM segment_efforts WHERE segment_id = ANY($1::uuid[]) AND superseded_at IS NULL`,
			[]string{f.segmentID, otherSegment}).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := stored()
	for _, s := range segments {
		if err := f.db.UpdateSegmentEffortRanks(ctx, s[0]); err != nil {
			t.Fatal(err)
		}
	}
	if after := stored(); after != before {
		t.Errorf("stored ranks were\n%s\nwant\n%s", before, after)
	}
}
