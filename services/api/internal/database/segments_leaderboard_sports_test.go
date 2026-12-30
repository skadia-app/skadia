package database

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f *outingFixture) sports(viewer string) []model.SegmentLeaderboardSport {
	f.t.Helper()
	periods, err := f.db.GetSegmentVersions(f.t.Context(), f.segmentID, viewer, false, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return periods.Sports
}

func TestLeaderboardSportsVisibilityAndOrder(t *testing.T) {
	for _, reason := range []string{"private", "zone", "held", "deleted", "ineligible"} {
		t.Run(reason, func(t *testing.T) {
			f := newOutingFixture(t)
			other := f.activity(f.ownerID, "public", minutes(0))
			f.ride(other, 0, 60)
			f.exec(`UPDATE segment_efforts SET leaderboard_sport_type='running' WHERE id=$1`, f.ride(other, 1, 65))
			// The rider adds a third sport and would move running ahead of cycling.
			ride := f.device("public", 0)
			f.exec(`UPDATE segment_efforts SET leaderboard_sport_type='running', is_reverse=true WHERE id=$1`, f.ride(ride, 2, 63))
			f.exec(`UPDATE segment_efforts SET leaderboard_sport_type='walking' WHERE id=$1`, f.ride(ride, 3, 64))
			before := f.sports("")
			if len(before) != 3 || before[0].SportType != "running" || !before[0].Groups[0].Public.Reverse || before[2].SportType != "walking" {
				t.Fatalf("public control: %+v", before)
			}
			switch reason {
			case "private":
				f.exec(`UPDATE activities SET visibility='private' WHERE id=$1`, ride)
			case "zone":
				f.exec(`UPDATE segment_efforts SET in_privacy_zone=true WHERE activity_id=$1`, ride)
			case "held":
				f.exec(`INSERT INTO segment_effort_zone_checks(user_id,segment_id,hold) VALUES($1,$2,true)`, f.riderID, f.segmentID)
			case "deleted":
				f.deleteAccount(f.riderID)
			case "ineligible":
				f.exec(`UPDATE segment_efforts SET in_leaderboard=false WHERE activity_id=$1`, ride)
			}
			for _, viewer := range []string{"", f.ownerID} {
				got := f.sports(viewer)
				if len(got) != 2 || got[0].SportType != "cycling" || got[1].SportType != "running" {
					t.Fatalf("visible sports: %+v", got)
				}
				for _, sport := range got {
					if len(sport.Groups) != 1 {
						t.Fatalf("groups: %+v", sport)
					}
					g := sport.Groups[0]
					if !g.Public.Forward || g.Public.Reverse {
						t.Errorf("public directions: %+v", g)
					}
					if viewer == "" {
						// Only subtypes of the sport are on offer.
						subTypes := map[string]string{"cycling": `"mountain"`}[sport.SportType]
						wire, err := json.Marshal(g)
						if err != nil || string(wire) != `{"leaderboard_group_id":"`+g.LeaderboardGroupID+`","public":{"forward":true,"reverse":false},`+
							`"filters":{"public":{"forward":{"sub_types":[`+subTypes+`],"electric":false,"non_electric":true}}}}` {
							t.Errorf("anonymous fields: %s, %v", wire, err)
						}
					} else if g.Own == nil || g.Own.Forward != 1 || g.Own.Reverse != 0 {
						t.Errorf("own counts: %+v", g.Own)
					}
				}
			}
		})
	}
}

func TestLeaderboardSportsPrivateAndSecondaryRecordings(t *testing.T) {
	f := newOutingFixture(t)
	first, second := f.device("private", 0), f.device("public", 1)
	f.group(f.riderID, first, second)
	f.ride(first, 2, 71)
	f.exec(`UPDATE segment_efforts SET leaderboard_sport_type='running' WHERE id=$1`, f.ride(second, 2, 70))
	if got := f.sports(""); len(got) != 0 {
		t.Fatalf("public: %+v", got)
	}
	own := f.sports(f.riderID)
	if len(own) != 1 || own[0].SportType != "cycling" || len(own[0].Groups) != 1 {
		t.Fatalf("own sports: %+v", own)
	}
	g := own[0].Groups[0]
	if g.Own == nil || g.Own.Forward != 1 || g.Public.Forward || g.Public.Reverse {
		t.Fatalf("private group: %+v", g)
	}
	efforts, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "cycling", nil, "", f.riderID)
	if err != nil || len(efforts) != 1 || efforts[0].RankOverall != nil {
		t.Fatalf("private leaderboard: %+v, %v", efforts, err)
	}
}

func TestLeaderboardSportsEachDirectionHasItsOwnLimit(t *testing.T) {
	f := newOutingFixture(t)
	ride := f.device("public", 0)
	f.exec(`INSERT INTO segment_efforts (segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s,is_reverse,sport_type,sub_type,in_leaderboard)
 SELECT $1,$2,$3,$4,now()+i*interval '1 minute',i,i<=150,'cycling','road',true FROM generate_series(1,153) i`, f.segmentID, f.versionID, ride, f.riderID)
	group := f.sports(f.riderID)[0].Groups[0]
	if group.Own == nil || group.Own.Reverse != 150 || group.Own.Forward != 3 || !group.Public.Reverse || !group.Public.Forward {
		t.Fatalf("group: %+v", group)
	}
	for reverse, want := range map[bool]int{true: 100, false: 3} {
		times := f.times(model.SegmentLeaderboardQuery{Scope: "sport_overall", SportType: "cycling", IsReverse: &reverse, ViewerID: f.riderID, OnlyOwn: true})
		if len(times) != want || (!reverse && !slices.Equal(times, []int{151, 152, 153})) {
			t.Errorf("reverse %v: %v", reverse, times)
		}
	}
}
