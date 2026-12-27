package database

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Exercise the actual writes of a server that predates sport decisions.
// It updates the group before the recordings, even for an unchanged sport.
func (f recordingFixture) legacySportChoice(group string, sub *string) {
	f.t.Helper()
	ctx := f.t.Context()
	err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		args := []any{group, "cycling", sub, nil, nil, nil}
		if _, err := tx.Exec(ctx, `UPDATE recording_groups
		 SET sport_type = COALESCE($2, sport_type),
		     sub_type = CASE WHEN $2 IS NULL THEN sub_type ELSE $3 END,
		     is_electric = COALESCE($4, is_electric),
		     is_indoor = COALESCE($5, is_indoor),
		     is_virtual = COALESCE($6, is_virtual)
		 WHERE id = $1`, args...); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE activities a
		 SET sport_type = COALESCE($2, a.sport_type),
		     sub_type = CASE WHEN $2 IS NULL THEN a.sub_type ELSE $3 END,
		     is_electric = COALESCE($4, a.is_electric),
		     is_indoor = COALESCE($5, a.is_indoor),
		     is_virtual = COALESCE($6, a.is_virtual),
		     exclude_from_heatmap = `+HeatmapExclusionSQL("a.", "$6::boolean")+`,
		     sport_type_is_manual = CASE
		       WHEN $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL THEN a.sport_type_is_manual
		       ELSE TRUE
		     END,
		     has_edits = CASE
		       WHEN $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL THEN a.has_edits
		       ELSE TRUE
		     END,
		     sport_conflict_pending = a.sport_conflict_pending
		       AND $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL
		 FROM recording_group_members rgm
		 JOIN recording_groups rg ON rg.id = rgm.group_id
		 WHERE rgm.group_id = $1
		   AND rgm.activity_id = a.id
		   AND rg.user_id = a.user_id
		   AND a.sport_type <> 'multisport'
		   AND a.parent_id IS NULL`, args...)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// Both primaries were chosen by the user. The older writer moves the
// source first and copies the winning sport without the decision column.
func (f recordingFixture) legacySportMerge(target, source string) {
	f.t.Helper()
	ctx := f.t.Context()
	err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		keep, err := getRecordingGroup(ctx, tx, target)
		if err != nil {
			return err
		}
		remove, err := getRecordingGroup(ctx, tx, source)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE recording_group_members SET group_id = $1 WHERE group_id = $2`, target, source); err != nil {
			return err
		}
		previous := []string{*keep.PrimaryActivityID, *remove.PrimaryActivityID}
		var primary string
		if err := tx.QueryRow(ctx, `SELECT fn_recording_group_pick_primary($1::uuid[])::text`, previous).Scan(&primary); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT public.counting_carry_exclusions($1, $2, $3::uuid[])`, f.user, primary, previous); err != nil {
			return err
		}
		sport := keep
		if primary == *remove.PrimaryActivityID {
			sport = remove
		}
		if _, err := tx.Exec(ctx, `UPDATE recording_groups SET primary_activity_id = $3, primary_choice = $4,
		sport_type = $5, sub_type = $6, is_electric = $7, is_indoor = $8, is_virtual = $9
		WHERE id = $1 AND user_id = $2`, target, f.user, primary, PrimaryChoiceUser,
			sport.SportType, sport.SubType, sport.IsElectric, sport.IsIndoor, sport.IsVirtual); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM recording_groups WHERE id = $1 AND user_id = $2`, source, f.user)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestRecordingSportsLegacyConfirmation(t *testing.T) {
	for _, swap := range []bool{false, true} {
		t.Run(fmt.Sprintf("change_primary_%t", swap), func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b := f.recording("unknown", "", 2), f.recording("cycling", "", 1)
			c, d := f.recording("cycling", "mountain", 5), f.recording("cycling", "mountain", 0)
			old, other := f.group(a, b), f.group(c, d)
			f.syncSports(old)
			f.syncSports(other)
			f.checkSport(`SELECT sport_from_rule FROM recording_group_members WHERE activity_id=$1`, a)
			f.legacySportChoice(old, nil)
			target, source := other, old
			if swap {
				target, source = source, target
			}
			f.legacySportMerge(target, source)
			if f.syncSports(target).primary != c {
				t.Fatal("wrong primary")
			}
			f.checkSport(`SELECT bool_and(sub_type IS NULL AND sport_type_is_manual AND NOT sport_from_rule)
				FROM activities JOIN recording_group_members ON activity_id=id WHERE id IN ($1,$2)`, a, b)
		})
	}
	t.Run("reset to file", func(t *testing.T) {
		f := newRecordingFixture(t)
		a, b := f.recording("cycling", "", 2), f.recording("cycling", "", 1)
		f.exec(`UPDATE activities SET parsed_sport_type='cycling',parsed_sub_type=NULL WHERE id=$1`, b)
		group := f.group(a, b)
		f.syncSports(group)
		f.legacySportChoice(group, new("mountain"))
		f.restoreFileSport(b)
		f.joinSport(group, f.recording("cycling", "", 0), false)
		f.syncSports(group)
		f.checkSport(`SELECT sub_type IS NULL FROM activities WHERE id=$1`, b)
	})
}

func TestRecordingSportsLegacyMerge(t *testing.T) {
	choices := []string{"auto", "chosen", "keep"}
	for _, target := range choices {
		for _, source := range choices {
			for _, swap := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/change_primary_%t", target, source, swap), func(t *testing.T) {
					f := newRecordingFixture(t)
					first, second := 4, 1
					winner := target
					if swap {
						first, second = second, first
						winner = source
					}
					makeGroup := func(choice string, rank int) (string, string) {
						a, b := f.recording("cycling", "", rank), f.recording("cycling", "", 0)
						group := f.group(a, b)
						f.exec(`UPDATE recording_groups SET sport_choice=$2,sport_type=CASE WHEN $2='chosen' THEN 'cycling' END WHERE id=$1`, group, choice)
						f.syncSports(group)
						return group, a
					}
					g, a := makeGroup(target, first)
					h, b := makeGroup(source, second)
					f.legacySportMerge(g, h)
					f.checkSport(`SELECT count(*)=2 AND bool_or(activity_id=$2) FROM recording_group_members
						WHERE group_id=$1 AND sport_sync='new'`, g, b)
					want := target
					if target == "chosen" && winner != "chosen" {
						want = "auto"
					}
					result := f.syncSports(g)
					if result.choice != want || result.primary != map[bool]string{false: a, true: b}[swap] {
						t.Fatalf("choice=%s, primary changed=%t", result.choice, result.primary == b)
					}
					f.checkSport(`SELECT count(*)=4 AND bool_and(sport_sync='matched') FROM recording_group_members WHERE group_id=$1`, g)
				})
			}
		}
	}
}

func TestRecordingSportsLegacyMergeOpenTarget(t *testing.T) {
	f := newRecordingFixture(t)
	g := f.group(f.recording("cycling", "road", 5), f.recording("cycling", "mountain", 0))
	h := f.group(f.recording("cycling", "", 1), f.recording("cycling", "", 0))
	f.syncSports(g)
	f.syncSports(h)
	f.legacySportMerge(g, h)
	f.checkSport(`SELECT count(*)=4 AND bool_and(sport_sync='new') FROM recording_group_members WHERE group_id=$1`, g)
	if len(f.syncSports(g).compare().Choices) != 2 {
		t.Fatal("open question lost")
	}
}

// The old merge copies the winning sport over both groups. Its default
// electric setting happens to agree with the user's individual correction.
func TestRecordingSportsLegacyMergeAfterCorrection(t *testing.T) {
	for _, action := range []string{"move edited", "keep edited", "no stored sport", "current writer"} {
		t.Run(action, func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b := f.recording("cycling", "", 5), f.recording("cycling", "", 0)
			c, d := f.recording("cycling", "", 2), f.recording("cycling", "", 1)
			f.exec(`UPDATE activities SET is_electric=true WHERE id IN ($1,$2)`, c, d)
			target, source := f.group(a, b), f.group(c, d)
			f.syncSports(target)
			f.syncSports(source)
			if action != "no stored sport" {
				f.legacySportChoice(target, nil)
			}
			if _, err := f.db.UpdateActivity(t.Context(), d, f.user, &model.ActivityUpdate{IsElectric: new(false)}); err != nil {
				t.Fatal(err)
			}
			f.checkSport(`SELECT NOT is_electric AND sport_type_is_manual IS NOT TRUE AND sport_baseline='["cycling",null,true,false]'::jsonb
				FROM activities JOIN recording_group_members ON activity_id=id WHERE id=$1`, d)
			if action == "keep edited" {
				target, source = source, target
			}
			if action == "current writer" {
				if _, err := f.db.MergeRecordingGroups(t.Context(), f.user, target, source, []string{a, b, c, d}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.legacySportMerge(target, source)
			}
			if f.syncSports(target).primary != a {
				t.Fatal("wrong primary after merge")
			}
			f.checkSport(`SELECT NOT is_electric FROM activities WHERE id=$1`, d)
			if action == "move edited" || action == "keep edited" {
				f.checkSport(`SELECT sport_baseline='[]'::jsonb AND NOT sport_from_rule FROM recording_group_members WHERE activity_id=$1`, d)
			}
		})
	}
}

func TestRecordingSportsLegacyChoiceAfterCorrection(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 2), f.recording("cycling", "", 1)
	f.exec(`UPDATE activities SET parsed_sport_type='cycling',parsed_sub_type=NULL WHERE id=$1`, b)
	group := f.group(a, b)
	f.syncSports(group)
	if _, err := f.db.UpdateActivity(t.Context(), b, f.user, &model.ActivityUpdate{SportType: new("cycling"), SubType: new("road")}); err != nil {
		t.Fatal(err)
	}
	f.checkSport(`SELECT sub_type='road' FROM activities WHERE id=$1`, b)
	f.legacySportChoice(group, new("mountain"))
	f.checkSport(`SELECT sub_type='mountain' AND sport_type_is_manual FROM activities WHERE id=$1`, b)
	f.restoreFileSport(b)
	c, d := f.recording("cycling", "mountain", 4), f.recording("cycling", "mountain", 0)
	target := f.group(c, d)
	f.syncSports(target)
	if _, err := f.db.MergeRecordingGroups(t.Context(), f.user, target, group, []string{a, b, c, d}); err != nil {
		t.Fatal(err)
	}
	f.syncSports(target)
	f.checkSport(`SELECT sub_type IS NULL AND NOT sport_from_rule AND sport_baseline='[]'::jsonb
		FROM activities JOIN recording_group_members ON activity_id=id WHERE id=$1`, b)
	if _, err := f.db.SetRecordingGroupSportType(t.Context(), f.user, target, RecordingGroupSportTuple{SportType: "cycling", SubType: new("road")}); err != nil {
		t.Fatal(err)
	}
	f.checkSport(`SELECT bool_and(sport_baseline='["cycling","road",false,false]'::jsonb AND NOT sport_from_rule)
		FROM recording_group_members WHERE group_id=$1`, target)
}
