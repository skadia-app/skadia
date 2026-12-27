package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRecordingSportsDifferentIsNotEdited(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, sub, arrival string
		manual, indoor                    bool
	}{
		{"unspecified", "generic", "unknown", "", "cycling", false, false},
		{"protected primary", "cycling", "cycling", "mountain", "cycling", true, false},
		{"indoor default", "tennis", "training", "", "tennis", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b := f.recording(tc.first, "", 2), f.recording(tc.second, tc.sub, 1)
			f.exec(`UPDATE activities SET sport_type_is_manual=$2 WHERE id=$1`, a, tc.manual)
			f.exec(`UPDATE activities SET is_indoor=$2 WHERE id=$1`, b, tc.indoor)
			g := f.group(a, b)
			f.syncSports(g)
			if tc.indoor {
				f.checkSport(`SELECT sport_type='tennis' AND NOT is_indoor FROM activities WHERE id=$1`, a)
				f.checkSport(`SELECT sport_type='tennis' AND is_indoor FROM activities WHERE id=$1`, b)
			}
			c := f.recording(tc.arrival, tc.sub, 3)
			f.exec(`UPDATE activities SET is_electric=true WHERE id=$1`, c)
			f.joinSport(g, c, true)
			f.syncSports(g)
			f.checkSport(`SELECT sport_type=$2 AND is_electric AND is_indoor=$3 FROM activities WHERE id=$1`, b, tc.arrival, tc.indoor)
		})
	}
}

func (f recordingFixture) restoreFileSport(id string) {
	f.t.Helper()
	if _, err := f.db.UpdateActivity(f.t.Context(), id, f.user, &model.ActivityUpdate{SportType: new("cycling"), SubType: new("")}); err != nil {
		f.t.Fatal(err)
	}
	f.checkSport(`SELECT sub_type IS NULL AND sport_type_is_manual IS NOT TRUE FROM activities WHERE id=$1`, id)
}

func TestRecordingSportsEditDuringQuestion(t *testing.T) {
	for _, action := range []string{"leave", "merge", "merge primary"} {
		t.Run(action, func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b, c := f.recording("cycling", "mountain", 3), f.recording("cycling", "mountain", 1), f.recording("cycling", "mountain", 0)
			d := f.recording("cycling", "road", 0)
			f.exec(`UPDATE activities SET is_electric=true,parsed_sport_type='cycling',parsed_sub_type=NULL WHERE id IN ($1,$2,$3)`, a, b, c)
			group := f.group(a, b, c, d)
			if len(f.syncSports(group).compare().Choices) != 2 {
				t.Fatal("missing initial conflict")
			}
			f.restoreFileSport(b)
			if _, err := f.db.UpdateActivity(t.Context(), c, f.user, &model.ActivityUpdate{IsElectric: new(false)}); err != nil {
				t.Fatal(err)
			}
			f.checkSport(`SELECT NOT is_electric AND sport_type_is_manual IS NOT TRUE FROM activities WHERE id=$1`, c)
			if action != "leave" {
				e, h := f.recording("cycling", "mountain", 5), f.recording("cycling", "mountain", 0)
				f.exec(`UPDATE activities SET is_electric=true WHERE id IN ($1,$2)`, e, h)
				target, source := f.group(e, h), group
				f.syncSports(target)
				if action == "merge primary" {
					target, source = source, target
				}
				if _, err := f.db.MergeRecordingGroups(t.Context(), f.user, target, source, []string{a, b, c, d, e, h}); err != nil {
					t.Fatal(err)
				}
				group = target
				if len(f.syncSports(group).compare().Choices) == 0 {
					t.Fatal("merge lost question")
				}
			}
			if err := f.db.RemoveRecordingGroupMember(t.Context(), group, d); err != nil {
				t.Fatal(err)
			}
			if len(f.syncSports(group).compare().Choices) != 0 {
				t.Fatal("question survived departure")
			}
			f.joinSport(group, f.recording("cycling", "", 0), false)
			f.syncSports(group)
			f.checkSport(`SELECT count(*)=2 AND bool_and((sub_type IS NULL)=(id=$1) AND is_electric=(id=$1)
				AND sport_baseline IS NOT DISTINCT FROM '["cycling","mountain",true,false]'::jsonb)
				FROM activities JOIN recording_group_members ON activity_id=id WHERE id IN ($1,$2)`, b, c)
		})
	}
}
