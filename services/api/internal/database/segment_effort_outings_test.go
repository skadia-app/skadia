package database

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// outingFixture is a segment with one rider whose outings have several
// recordings.
type outingFixture struct {
	*effortCountingFixture
	riderID string
}

func newOutingFixture(t *testing.T) *outingFixture {
	t.Helper()
	f := &outingFixture{effortCountingFixture: newEffortCountingFixture(t)}
	f.riderID = f.user()
	return f
}

// minutes is a time after the start of the outing.
func minutes(n int) time.Time { return effortTestStart.Add(time.Duration(n) * time.Minute) }

func (f *outingFixture) device(visibility string, startMinute int) string {
	f.t.Helper()
	return f.activity(f.riderID, visibility, minutes(startMinute))
}

// multisport is a device that recorded two public legs.
func (f *outingFixture) multisport() (whole string, legs [2]string) {
	f.t.Helper()
	whole = f.device("public", 0)
	for i := range legs {
		legs[i] = f.device("public", i*60)
		f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, legs[i], whole)
	}
	return whole, legs
}

func (f *outingFixture) ride(activityID string, minute, elapsed int) string {
	f.t.Helper()
	return f.effort(activityID, minutes(minute), elapsed)
}

func (f *outingFixture) times(q model.SegmentLeaderboardQuery) []int {
	f.t.Helper()
	q.SegmentID = f.segmentID
	efforts, err := f.db.GetSegmentLeaderboardWithQuery(f.t.Context(), q)
	if err != nil {
		f.t.Fatal(err)
	}
	times := []int{}
	for _, e := range efforts {
		times = append(times, e.ElapsedTimeS)
	}
	slices.Sort(times)
	return times
}

func (f *outingFixture) observedTimes(viewerID string, admin bool, versionID string) []int {
	f.t.Helper()
	observations, err := f.db.ListTargetActivityObservations(f.t.Context(), model.ListTargetActivityObservationsParams{
		UserID: viewerID, Admin: admin, SubjectKind: "course", SubjectID: f.segmentID, TargetVersionID: &versionID, Limit: 100,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	times := []int{}
	for _, o := range observations {
		var elapsed int
		if err := f.db.Pool.QueryRow(f.t.Context(), `SELECT elapsed_time_s FROM segment_efforts WHERE id = $1`, *o.SourceEffortID).Scan(&elapsed); err != nil {
			f.t.Fatal(err)
		}
		times = append(times, elapsed)
	}
	slices.Sort(times)
	return times
}

func (f *outingFixture) wantTimes(place string, got, want []int) {
	f.t.Helper()
	if !slices.Equal(got, want) {
		f.t.Errorf("%s: times %v, want %v", place, got, want)
	}
}

// wantEverywhere compares every place that shows only efforts that count: what
// others see, what the only rider sees and what an admin sees.
func (f *outingFixture) wantEverywhere(public, own, admin []int) {
	f.t.Helper()
	f.rank()
	f.observe()
	f.wantTimes("rider", f.ownTimes(f.riderID), own)
	f.wantTimes("observations for others", f.observedTimes(f.ownerID, false, f.versionID), public)
	f.wantTimes("observations for the rider", f.observedTimes(f.riderID, false, f.versionID), own)
	f.wantTimes("observations for an admin", f.observedTimes(f.ownerID, true, f.versionID), admin)
	f.wantCounts(f.ownerID, len(public), min(1, len(public)), 0)
	// The rider's number of efforts includes those that others do not see.
	f.wantCounts(f.riderID, len(own), min(1, len(public)), len(own))
	var stored, best []int
	if err := f.db.Pool.QueryRow(f.t.Context(), `SELECT array_agg(elapsed_time_s ORDER BY elapsed_time_s),
			array_agg(elapsed_time_s ORDER BY elapsed_time_s) FILTER (WHERE rank_overall = 1)
		FROM segment_efforts WHERE segment_id = $1 AND rank_overall IS NOT NULL`, f.segmentID).Scan(&stored, &best); err != nil {
		f.t.Fatal(err)
	}
	f.wantTimes("stored ranks", stored, public)
	// The rider has one place in each direction, with the best of these times.
	f.wantTimes("leaderboard", f.times(model.SegmentLeaderboardQuery{}), best)
}

// One recording stands for an outing on a segment, and all its times count.
func TestOneRecordingOfAnOutingCounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		// public is what others see and own what the rider sees. An admin sees
		// the same as the rider unless admin says otherwise.
		public, own, admin []int
		setup              func(f *outingFixture)
	}{
		{"the second device was a second faster", []int{61}, []int{61}, nil, func(f *outingFixture) {
			primary, second := f.device("public", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			f.ride(primary, 0, 61)
			f.ride(second, 0, 60)
		}},
		{"three laps, and a fourth only on the second device", []int{61, 62, 63}, []int{61, 62, 63}, nil, func(f *outingFixture) {
			primary, second := f.device("public", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			for lap := range 4 {
				if lap < 3 {
					f.ride(primary, lap*10, 61+lap)
				}
				f.ride(second, lap*10, 51+lap)
			}
		}},
		{"the primary did not ride it, the third device started first", []int{70}, []int{70}, nil, func(f *outingFixture) {
			primary, second, third := f.device("public", 0), f.device("public", 2), f.device("public", 1)
			f.group(f.riderID, primary, second, third)
			f.ride(second, 5, 60)
			f.ride(third, 5, 70)
		}},
		{"two devices started together, the primary did not ride it", []int{60}, []int{60}, nil, func(f *outingFixture) {
			devices := sortedIDs(f.device("public", 1), f.device("public", 1))
			f.group(f.riderID, f.device("public", 0), devices[1], devices[0])
			f.ride(devices[1], 5, 70)
			f.ride(devices[0], 5, 60)
		}},
		{"two legs hold the same traversal", []int{60}, []int{60}, nil, func(f *outingFixture) {
			_, legs := f.multisport()
			f.ride(legs[0], 5, 60)
			f.ride(legs[1], 5, 60)
		}},
		{"the primary rode it in one direction", []int{61, 80}, []int{61, 80}, nil, func(f *outingFixture) {
			primary, second := f.device("public", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			f.ride(primary, 0, 61)
			f.ride(second, 0, 60)
			f.exec(`UPDATE segment_efforts SET is_reverse = true WHERE id = $1`, f.ride(second, 10, 80))
		}},
		{"two legs", []int{61, 71}, []int{61, 71}, nil, func(f *outingFixture) {
			_, legs := f.multisport()
			f.ride(legs[0], 0, 61)
			f.ride(legs[1], 60, 71)
		}},
		{"two legs and a second device", []int{61, 71}, []int{61, 71}, nil, func(f *outingFixture) {
			whole, legs := f.multisport()
			second := f.device("public", 0)
			f.group(f.riderID, whole, second)
			f.ride(legs[0], 0, 61)
			f.ride(legs[1], 60, 71)
			f.ride(second, 0, 60)
			f.ride(second, 60, 70)
		}},
		{"the leg on the segment is excluded", nil, nil, nil, func(f *outingFixture) {
			whole, legs := f.multisport()
			second := f.device("public", 0)
			f.group(f.riderID, whole, second)
			f.ride(legs[0], 0, 61)
			f.ride(second, 0, 60)
			f.setExcluded(true, legs[0])
		}},
		{"the second device is excluded, the primary did not ride it", []int{70}, []int{70}, nil, func(f *outingFixture) {
			primary, second, third := f.device("public", 0), f.device("public", 0), f.device("public", 1)
			f.group(f.riderID, primary, second, third)
			f.ride(second, 5, 60)
			f.ride(third, 5, 70)
			f.setExcluded(true, second)
		}},
		{"the only leg of the second device is excluded", []int{70}, []int{70}, nil, func(f *outingFixture) {
			primary, third := f.device("public", 0), f.device("public", 1)
			whole, legs := f.multisport()
			f.group(f.riderID, primary, whole, third)
			f.ride(legs[0], 5, 60)
			f.ride(third, 5, 70)
			f.setExcluded(true, legs[0])
		}},
		{"one of two legs of the second device is excluded", []int{65}, []int{65}, nil, func(f *outingFixture) {
			primary, third := f.device("public", 0), f.device("public", 1)
			whole, legs := f.multisport()
			f.group(f.riderID, primary, whole, third)
			f.ride(legs[0], 5, 60)
			f.ride(legs[1], 60, 65)
			f.ride(third, 5, 70)
			f.setExcluded(true, legs[0])
		}},
		{"the primary is private", nil, []int{61}, nil, func(f *outingFixture) {
			primary, second := f.device("private", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			f.ride(primary, 0, 61)
			f.ride(second, 0, 60)
		}},
		{"the primary is private and did not ride it", nil, []int{60}, nil, func(f *outingFixture) {
			primary, second := f.device("private", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			f.ride(second, 0, 60)
		}},
		{"the second device is private, the primary did not ride it", nil, []int{60}, nil, func(f *outingFixture) {
			primary, second, third := f.device("public", 0), f.device("private", 0), f.device("public", 1)
			f.group(f.riderID, primary, second, third)
			f.ride(second, 5, 60)
			f.ride(third, 5, 70)
		}},
		{"only the time of the primary lies in a privacy zone", nil, []int{61}, []int{}, func(f *outingFixture) {
			primary, second := f.device("public", 0), f.device("public", 0)
			f.group(f.riderID, primary, second)
			f.exec(`UPDATE segment_efforts SET in_privacy_zone = true WHERE id = $1`, f.ride(primary, 0, 61))
			f.ride(second, 0, 60)
		}},
		{"a fused activity is the primary", []int{70}, []int{70}, nil, func(f *outingFixture) {
			fused, first, second := f.fusion()
			f.group(f.riderID, fused, first, second)
		}},
		{"a source of the fused activity is the primary", []int{61}, []int{61}, nil, func(f *outingFixture) {
			fused, first, second := f.fusion()
			f.group(f.riderID, first, second, fused)
		}},
		{"a device that did not ride it is the primary, the first source started first", []int{61}, []int{61}, nil, func(f *outingFixture) {
			fused, first, second := f.fusion()
			f.group(f.riderID, f.device("public", 0), first, second, fused)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutingFixture(t)
			tc.setup(f)
			admin := tc.own
			if tc.admin != nil {
				admin = tc.admin
			}
			f.wantEverywhere(tc.public, tc.own, admin)
		})
	}
}

// fusion is an activity of 70 s merged from two of 61 s and 62 s that started
// before it.
func (f *outingFixture) fusion() (fused, first, second string) {
	f.t.Helper()
	fused, first, second = f.device("public", 2), f.device("public", 0), f.device("public", 1)
	for _, source := range []string{first, second} {
		f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, fused, source, f.riderID)
	}
	f.ride(first, 5, 61)
	f.ride(second, 5, 62)
	f.ride(fused, 5, 70)
	return fused, first, second
}

// A primary that stopped early costs the laps of the other device. Another
// primary brings them back.
func TestSwitchingThePrimaryBringsItsLaps(t *testing.T) {
	f := newOutingFixture(t)
	primary, second := f.device("public", 0), f.device("public", 0)
	f.group(f.riderID, primary, second)
	f.ride(primary, 0, 61)
	for lap := range 4 {
		f.ride(second, lap*10, 51+lap)
	}
	f.wantEverywhere([]int{61}, []int{61}, []int{61})
	var groupID string
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT group_id FROM recording_group_members WHERE activity_id = $1`, primary).Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetRecordingGroupPrimary(t.Context(), f.riderID, groupID, second); err != nil {
		t.Fatal(err)
	}
	laps := []int{51, 52, 53, 54}
	f.wantEverywhere(laps, laps, laps)
}

// While the efforts of a rider wait for a check against a new zone, others see
// none of any device. The stored ranks and counts do not change for that.
func TestHeldEffortsOfAnOuting(t *testing.T) {
	f := newOutingFixture(t)
	primary, second := f.device("public", 0), f.device("public", 0)
	f.group(f.riderID, primary, second)
	first, other := f.ride(primary, 0, 61), f.ride(second, 0, 60)
	f.observe()
	f.exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold) VALUES ($1, $2, true)`, f.riderID, f.segmentID)
	f.rank()
	f.wantTimes("leaderboard", f.times(model.SegmentLeaderboardQuery{}), nil)
	f.wantTimes("observations for others", f.observedTimes(f.ownerID, false, f.versionID), nil)
	f.wantTimes("observations for the rider", f.observedTimes(f.riderID, false, f.versionID), []int{61})
	f.wantTimes("rider", f.ownTimes(f.riderID), []int{61})
	f.wantCounts(f.ownerID, 1, 1, 0)
	f.wantStored("while held", map[string]storedEffortRank{first: {1, true, 1, true}, other: {}})
}

// If the recording that counts does not fit a filter, the outing is missing. No
// other device takes its place.
func TestLeaderboardFiltersDoNotChooseAnotherDevice(t *testing.T) {
	f := newOutingFixture(t)
	primary, second := f.device("public", 0), f.device("public", 0)
	f.group(f.riderID, primary, second)
	first, faster := f.ride(primary, 0, 61), f.ride(second, 0, 60)
	gearIDs := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range gearIDs {
		f.exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Test bike', 'bike', 'bike')`, id, f.riderID)
	}
	f.exec(`UPDATE activities SET is_electric = true WHERE id = $1`, primary)
	f.exec(`UPDATE segment_efforts SET gear_id = $2, leaderboard_sport_type = 'running' WHERE id = $1`, first, gearIDs[0])
	f.exec(`UPDATE segment_efforts SET gear_id = $2 WHERE id = $1`, faster, gearIDs[1])
	for _, tc := range []struct {
		name  string
		query model.SegmentLeaderboardQuery
		want  []int
	}{
		{"no filter", model.SegmentLeaderboardQuery{}, []int{61}},
		{"sport of the primary", model.SegmentLeaderboardQuery{SportType: "running"}, []int{61}},
		{"sport of the other device", model.SegmentLeaderboardQuery{SportType: "cycling"}, nil},
		{"gear of the primary", model.SegmentLeaderboardQuery{GearID: gearIDs[0]}, []int{61}},
		{"gear of the other device", model.SegmentLeaderboardQuery{GearID: gearIDs[1]}, nil},
		{"only electric", model.SegmentLeaderboardQuery{ElectricMode: "only_electric"}, []int{61}},
		{"without electric", model.SegmentLeaderboardQuery{ElectricMode: "exclude_electric"}, nil},
	} {
		f.wantTimes(tc.name, f.times(tc.query), tc.want)
	}
}

// Without a place on the leaderboard, the recording that counts still keeps
// other devices from it. The rider keeps the time.
func TestRecordingWithoutPlaceKeepsOthersOff(t *testing.T) {
	f := newOutingFixture(t)
	primary, second := f.device("public", 0), f.device("public", 0)
	f.group(f.riderID, primary, second)
	first, faster := f.ride(primary, 0, 61), f.ride(second, 0, 60)
	f.exec(`UPDATE segment_efforts SET rank_overall = 1, personal_rank = 1, is_personal_best = true, is_segment_record = true,
		in_leaderboard = id <> $1 WHERE id IN ($1, $2)`, first, faster)
	f.rank()
	f.observe()
	f.wantTimes("leaderboard", f.times(model.SegmentLeaderboardQuery{}), nil)
	f.wantTimes("leaderboard of the rider", f.times(model.SegmentLeaderboardQuery{ViewerID: f.riderID, OnlyOwn: true}), nil)
	f.wantTimes("observations", f.observedTimes(f.ownerID, false, f.versionID), []int{61})
	f.wantCounts(f.riderID, 1, 1, 1)
	var ranked int
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM segment_efforts WHERE segment_id = $1
		AND (rank_overall IS NOT NULL OR personal_rank IS NOT NULL OR is_personal_best OR is_segment_record)`, f.segmentID).Scan(&ranked); err != nil {
		t.Fatal(err)
	}
	if ranked != 0 {
		t.Errorf("%d efforts keep a rank", ranked)
	}
}

// A traversal stored for two versions of a segment has one place, on each
// version and among all of them, even if only one copy may have a place.
func TestTraversalStoredForTwoVersions(t *testing.T) {
	f := newOutingFixture(t)
	laterID := uuid.NewString()
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 2, ST_GeomFromText('LINESTRING(10 0, 10.03 0)', 4326), CURRENT_DATE, '2026-01-01', $3)`, laterID, f.segmentID, f.ownerID)
	ride := f.device("public", 0)
	earlier := f.ride(ride, 0, 60)
	f.effortOn(f.segmentID, laterID, ride, minutes(0), 60)
	f.rank()
	f.observe()
	var ranked int
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM segment_efforts WHERE segment_id = $1 AND rank_overall = 1`, f.segmentID).Scan(&ranked); err != nil {
		t.Fatal(err)
	}
	if ranked != 2 {
		t.Errorf("%d copies hold the first place of their version, want 2", ranked)
	}
	f.wantCounts(f.ownerID, 1, 1, 0)
	all := model.SegmentLeaderboardQuery{Scope: "sport_overall", SportType: "cycling"}
	f.wantTimes("all versions", f.times(all), []int{60})
	for _, version := range []string{f.versionID, laterID} {
		f.wantTimes("version", f.times(model.SegmentLeaderboardQuery{Scope: "version", VersionID: version}), []int{60})
		f.wantTimes("observations of the version", f.observedTimes(f.ownerID, false, version), []int{60})
	}
	f.exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE id = $1`, earlier)
	f.wantTimes("all versions without the earlier copy", f.times(all), []int{60})
}

// A repeated match can store a traversal twice. If only the later copy may have a
// place, that one counts, also where the assistant asks for efforts with a place.
func TestLaterCopyOfTraversalKeepsThePlace(t *testing.T) {
	f := newOutingFixture(t)
	ride := f.device("public", 0)
	f.exec(`UPDATE segment_efforts SET match_identity_key = match_identity_key || ':earlier', in_leaderboard = false,
		created_at = created_at - interval '1 minute' WHERE id = $1`, f.ride(ride, 0, 60))
	later := f.ride(ride, 0, 60)
	f.wantEverywhere([]int{60}, []int{60}, []int{60})
	var counted string
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT id FROM `+CountedEffortsOfUserSQL("$1::uuid")+` se`, f.riderID).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	if counted != later {
		t.Errorf("the copy without a place counts")
	}
	shown, err := f.db.GetActivitySegmentEfforts(t.Context(), f.riderID, ride)
	if err != nil {
		t.Fatal(err)
	}
	if len(shown) != 1 || shown[0].ID != later || !shown[0].IsPersonalBest {
		t.Errorf("the page of the activity shows %+v", shown)
	}
}

// Checkpoint courses rank each version by itself, with the same choice.
func TestOneRecordingCountsOnCheckpointCourse(t *testing.T) {
	f := newOutingFixture(t)
	primary, second := f.device("public", 0), f.device("public", 0)
	f.group(f.riderID, primary, second)
	f.ride(primary, 0, 61)
	f.ride(second, 0, 60)
	f.exec(`UPDATE segments SET course_kind = 'checkpoint_sequence' WHERE id = $1`, f.segmentID)
	f.exec(`UPDATE segment_efforts SET matching_contract_key = 'checkpoint_sequence_v1', leaderboard_contract_key = 'checkpoint_sequence_v1',
		leaderboard_version_policy_key = 'checkpoint_sequence_current_version' WHERE segment_id = $1`, f.segmentID)
	f.exec(`UPDATE activities SET is_electric = true WHERE id = $1`, primary)
	scope := segmentLeaderboardScope{versionID: f.versionID}
	for mode, want := range map[string][]int{"all": {61}, "exclude_electric": nil} {
		query, args := scope.leaderboardSQL(model.SegmentLeaderboardQuery{SegmentID: f.segmentID, ElectricMode: mode}, OutingCalendar{})
		got := []int{}
		rows, err := f.db.Pool.Query(t.Context(), `SELECT elapsed_time_s FROM (`+query+`) board`, args...)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var elapsed int
			if err := rows.Scan(&elapsed); err != nil {
				t.Fatal(err)
			}
			got = append(got, elapsed)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		f.wantTimes(mode, got, want)
	}
}
