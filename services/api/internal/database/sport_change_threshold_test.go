package database

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSportChangeEqualThreshold(t *testing.T) {
	for _, tc := range []struct {
		name, field      string
		value            any
		heatmap, running bool
	}{
		{"electric", "is_electric", true, false, false},
		{"indoor", "is_indoor", true, false, false},
		{"virtual", "is_virtual", true, true, false},
		{"empty to null", "sport_type", "cycling", true, false},
		{"same threshold", "sport_type", "running", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecordingFixture(t)
			id := f.recording("cycling", "", 0)
			if tc.name == "empty to null" {
				f.exec(`UPDATE activities SET sub_type='' WHERE user_id=$1 AND id=$2`, f.user, id)
			}
			var flags RuleChanges
			_, changed, err := f.db.ApplyRuleChangeWithOptions(t.Context(), f.user, id, tc.field, tc.value, RuleChangeOptions{Changes: &flags})
			want := RuleChanges{Totals: true, Heatmap: tc.heatmap, BestEfforts: true, RunningForm: tc.running, Sidecar: true, FilePath: true}
			if err != nil || !changed || flags != want {
				t.Fatalf("changed=%v flags=%+v want %+v: %v", changed, flags, want, err)
			}
			recheck := tc.field != "is_electric"
			f.checkSport(`SELECT NOT EXISTS(SELECT FROM activity_sport_changes WHERE activity_id=a.id)
				AND EXISTS(SELECT FROM activity_derived_recompute_queue q WHERE q.user_id=a.user_id
					AND q.activity_id=a.id AND q.recheck_totals AND q.recompute_derived=$4)=$3
				FROM activities a WHERE a.user_id=$1 AND a.id=$2`, f.user, id, recheck, tc.running)
			f.checkSport(`SELECT NOT EXISTS(SELECT FROM background_jobs WHERE user_id=$1 AND job_type=$2)
				AND EXISTS(SELECT FROM background_jobs WHERE user_id=$1 AND job_type=$3)=$4`,
				f.user, JobTypeSportChanges, JobTypeStreamRecompute, recheck)
		})
	}
}

func TestSportChangeThresholdSet(t *testing.T) {
	ctx := t.Context()
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	a, b := f.recording("wheelchair_push", "walk_speed", 0), f.recording("wheelchair_push", "walk_speed", 0)
	c, foreign := f.recording("wheelchair_push", "run_speed", 0), other.recording("wheelchair_push", "walk_speed", 0)
	ids := []string{b, foreign, c, a, a}
	err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		users, err := watchValueCheckInputsOfTx(ctx, tx, f.user, ids, true, func() error {
			_, err := tx.Exec(ctx, `UPDATE activities SET sub_type='run_speed' WHERE user_id=$1 AND id=ANY($2::uuid[])`, f.user, ids)
			return err
		})
		if err == nil && (len(users) != 1 || users[0] != f.user) {
			t.Fatalf("recheck users: %v", users)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.checkSport(`SELECT count(*)=2 AND bool_and(q.moving_time AND a.user_id=$1 AND a.id=ANY($3::uuid[]))
		FROM activities a JOIN activity_sport_changes q ON q.activity_id=a.id
		WHERE a.user_id IN ($1,$2) AND a.id=ANY($4::uuid[])`, f.user, other.user, []string{a, b}, ids)
}

func TestSportChangeCorrectedTime(t *testing.T) {
	for _, tc := range []struct {
		name, before string
		seconds      int
	}{
		{"already claimed", "running", 600},
		{"new request", "walking", 600},
		{"no time supplied", "running", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newRecordingFixture(t)
			id := f.recording(tc.before, "", 0)
			var old *SportChange
			if tc.before == "running" {
				f.exec(`INSERT INTO activity_sport_changes(activity_id,moving_time)
					SELECT id,true FROM activities WHERE user_id=$1 AND id=$2`, f.user, id)
				var err error
				old, err = f.db.ClaimSportChange(ctx, f.user, id)
				if err != nil || old == nil {
					t.Fatalf("claim: %v %v", old, err)
				}
			}
			correction := &SportCorrection{SportType: "running", Recording: &model.ActivityData{MovingTimeS: tc.seconds}}
			if ok, err := f.db.SettleReportedSport(ctx, f.user, id, nil, correction); err != nil || !ok {
				t.Fatalf("applied=%t: %v", ok, err)
			}
			const from = ` FROM activity_sport_changes q JOIN activities a ON a.id=q.activity_id WHERE a.user_id=$1 AND a.id=$2`
			if tc.seconds == 0 {
				f.checkSport(`SELECT q.moving_time AND q.version=$3 AND q.claim_id=$4`+from, f.user, id, old.Version, old.claimID)
			} else {
				f.checkSport(`SELECT NOT q.moving_time AND q.claim_id IS NULL AND q.retry_at<=now()`+from, f.user, id)
				if old != nil {
					f.checkSport(`SELECT q.version<>$3`+from, f.user, id, old.Version)
				}
			}
		})
	}
}
