package database

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f recordingFixture) recording(s, sub string, richness int) string {
	f.t.Helper()
	id := insertPrimaryRuleActivity(f.t, f.db, f.user, primaryRuleActivity{spanS: 3600, richness: richness})
	f.exec(`UPDATE activities SET sport_type=$2,sub_type=nullif($3,'') WHERE id=$1`, id, s, sub)
	return id
}

func (f recordingFixture) checkSport(sql string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.db.Pool.QueryRow(f.t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		f.t.Fatalf("check %s: %v, %v", sql, ok, err)
	}
}

func (f recordingFixture) syncSports(id string) *recordingSports {
	f.t.Helper()
	if err := f.db.ReconcileRecordingSports(f.t.Context(), f.user, id); err != nil {
		f.t.Fatal(err)
	}
	g, err := loadRecordingSports(f.t.Context(), f.db.Pool, f.user, []string{id})
	if err != nil || g[id] == nil {
		f.t.Fatalf("reload: %v", err)
	}
	return g[id]
}

func (f recordingFixture) joinSport(group, id string, newPrimary bool) {
	f.t.Helper()
	if added, err := f.db.JoinRecordingGroup(f.t.Context(), f.user, group, id); err != nil || !added {
		f.t.Fatalf("join: %v %v", added, err)
	}
	if newPrimary {
		if err := f.db.SetRecordingGroupPrimary(f.t.Context(), f.user, group, id); err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestRecordingSportsRefineAndQueue(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 1), f.recording("cycling", "mountain", 0)
	g := f.group(a, b)
	s := f.syncSports(g)
	if len(s.compare().Choices) != 0 || s.chosen.Sport != "" {
		t.Fatalf("group: %+v", s)
	}
	f.checkSport(`SELECT count(*)=2 AND bool_and(a.sub_type='mountain' AND m.sport_sync='matched'
		AND m.sport_from_rule=(a.id=$2) AND (a.sport_type_is_manual IS TRUE)=(a.id=$2)
		AND NOT a.has_edits AND (c.activity_id IS NOT NULL)=(a.id=$2))
		FROM recording_group_members m JOIN activities a ON a.id=m.activity_id
		LEFT JOIN activity_sport_changes c ON c.activity_id=a.id WHERE group_id=$1`, g, a)
	f.syncSports(g)
	f.checkSport(`SELECT count(*)=1 FROM activity_sport_changes WHERE activity_id IN ($1,$2)`, a, b)
}

func TestRecordingSportsElectric(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 1), f.recording("cycling", "", 0)
	f.exec(`UPDATE activities SET is_electric=true,is_virtual=true WHERE id=$1`, b)
	f.syncSports(f.group(a, b))
	f.checkSport(`SELECT bool_and(is_electric AND is_virtual=(id=$1)) FROM activities WHERE id IN ($1,$2)`, b, a)
}

func TestRecordingSportsConflictAndDeparture(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.recording("cycling", "", 1), f.recording("cycling", "mountain", 0), f.recording("cycling", "road", 0)
	g := f.group(a, b, c)
	result := f.syncSports(g).compare()
	if len(result.Choices) != 3 || result.Sport.SubType != "" {
		t.Fatalf("question: %+v", result)
	}
	f.checkSport(`SELECT bool_and(sport_sync='open' AND NOT sport_from_rule) FROM recording_group_members WHERE group_id=$1`, g)
	f.checkSport(`SELECT sub_type IS NULL FROM activities WHERE id=$1`, a)
	if err := f.db.RemoveRecordingGroupMember(t.Context(), g, c); err != nil {
		t.Fatal(err)
	}
	f.syncSports(g)
	f.checkSport(`SELECT sub_type='mountain' FROM activities WHERE id=$1`, a)
	f.checkSport(`SELECT sub_type='road' FROM activities WHERE id=$1`, c)
}

func TestRecordingSportsNewConflict(t *testing.T) {
	for _, newPrimary := range []bool{false, true} {
		f := newRecordingFixture(t)
		a, b, c := f.recording("cycling", "", 2), f.recording("cycling", "mountain", 0), f.recording("cycling", "road", 3)
		g := f.group(a, b)
		f.syncSports(g)
		f.joinSport(g, c, newPrimary)
		result := f.syncSports(g).compare()
		want := "mountain"
		if newPrimary {
			want = "road"
		}
		if len(result.Choices) != 2 || result.Sport.SubType != want {
			t.Fatalf("new primary=%v: %+v", newPrimary, result)
		}
		f.exec(`UPDATE activities SET sub_type=NULL WHERE id=$1`, c)
		if len(f.syncSports(g).compare().Choices) != 0 {
			t.Fatal("obsolete question")
		}
		f.checkSport(`SELECT sub_type IS NULL FROM activities WHERE id=$1`, c)
	}
}

func TestRecordingSportsPreserveLaterEdits(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.recording("cycling", "mountain", 2), f.recording("cycling", "", 0), f.recording("cycling", "mountain", 0)
	f.exec(`UPDATE activities SET is_electric=true WHERE id=$1`, a)
	g := f.group(a, b, c)
	f.syncSports(g)
	f.exec(`UPDATE activities SET sub_type=NULL WHERE id=$1`, b)
	f.exec(`UPDATE activities SET is_electric=false WHERE id=$1`, c)
	d := f.recording("cycling", "", 0)
	f.joinSport(g, d, false)
	f.syncSports(g)
	f.checkSport(`SELECT sub_type IS NULL AND is_electric FROM activities WHERE id=$1`, b)
	f.checkSport(`SELECT sub_type='mountain' AND NOT is_electric FROM activities WHERE id=$1`, c)
	f.checkSport(`SELECT sub_type='mountain' AND is_electric FROM activities WHERE id=$1`, d)
}

func TestRecordingSportsChosenArrival(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 2), f.recording("cycling", "", 0)
	g := f.group(a, b)
	if _, err := f.db.SetRecordingGroupSportType(t.Context(), f.user, g, RecordingGroupSportTuple{SportType: "cycling", SubType: new("road")}); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE activities SET sub_type='mountain' WHERE id=$1`, b)
	c := pendingSportQuestion(t, f.db, f.user)
	f.exec(`UPDATE activities SET sub_type='mountain',sport_type_is_manual=true WHERE id=$1`, c)
	f.joinSport(g, c, true)
	f.syncSports(g)
	f.checkSport(`SELECT sub_type='road' AND sport_type_is_manual AND NOT sport_conflict_pending FROM activities WHERE id=$1`, c)
	f.checkSport(`SELECT sub_type='mountain' FROM activities WHERE id=$1`, b)
	if pending, n := sportQuestionState(t, f.db.Pool, f.user, c); pending || n != 0 {
		t.Fatal("still pending")
	}
}

func TestRecordingSportsKeep(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("hiking", "", 2), f.recording("walking", "", 0)
	g := f.group(a, b)
	q := f.syncSports(g).question()
	if q == nil {
		t.Fatal("expected a question before keeping the sports")
	}
	f.exec(`UPDATE recording_group_members SET sport_baseline='[]'::jsonb WHERE activity_id=$1`, a)
	if err := f.db.KeepRecordingSports(t.Context(), f.user, g, q.Choices); err != nil {
		t.Fatal(err)
	}
	f.joinSport(g, f.recording("hiking", "", 0), false)
	if len(f.syncSports(g).compare().Choices) > 0 {
		t.Fatal("known sport reopened question")
	}
	f.joinSport(g, f.recording("running", "", 0), true)
	if len(f.syncSports(g).compare().Choices) != 3 {
		t.Fatal("new sport did not reopen question")
	}
	f.checkSport(`SELECT sport_baseline='[]'::jsonb FROM recording_group_members WHERE activity_id=$1`, a)
}

func TestRecordingSportsMultisportPrimary(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.recording("multisport", "", 3), f.recording("cycling", "", 2), f.recording("cycling", "mountain", 0)
	g := f.group(a, b, c)
	s := f.syncSports(g)
	if s.primary != b {
		t.Fatalf("unexpected comparable primary: %s", s.primary)
	}
	f.checkSport(`SELECT sport_type='multisport' AND sport_sync='matched' FROM activities JOIN recording_group_members ON activity_id=id WHERE id=$1`, a)
	f.checkSport(`SELECT sub_type='mountain' FROM activities WHERE id=$1`, b)
}

func TestRecordingSportsImportQuestions(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := pendingSportQuestion(t, f.db, f.user), pendingSportQuestion(t, f.db, f.user)
	f.exec(`UPDATE activities SET sub_type='mountain' WHERE id=$1`, b)
	g := f.group(a, b)
	if len(f.syncSports(g).compare().Choices) != 2 {
		t.Fatal("missing question")
	}
	for _, id := range []string{a, b} {
		if pending, n := sportQuestionState(t, f.db.Pool, f.user, id); !pending || n != 1 {
			t.Fatal("import answer lost")
		}
	}
	f.checkSport(`SELECT bool_and(sport_sync='open') FROM recording_group_members WHERE group_id=$1`, g)
}

func TestRecordingSportsIgnoreEditedSecondary(t *testing.T) {
	for _, newPrimary := range []bool{false, true} {
		f := newRecordingFixture(t)
		a, b, c := f.recording("cycling", "mountain", 2), f.recording("cycling", "mountain", 0), f.recording("cycling", "", 3)
		g := f.group(a, b)
		f.syncSports(g)
		f.exec(`UPDATE activities SET sub_type='road' WHERE id=$1`, b)
		f.joinSport(g, c, newPrimary)
		if len(f.syncSports(g).compare().Choices) > 0 {
			t.Fatal("secondary triggered question")
		}
		f.checkSport(`SELECT sub_type='mountain' FROM activities WHERE id=$1`, c)
		f.checkSport(`SELECT sub_type='road' FROM activities WHERE id=$1`, b)
	}
}

func TestRecordingSportsProtectedPrimary(t *testing.T) {
	for _, manualPrimary := range []bool{true, false} {
		f := newRecordingFixture(t)
		a, b, c := f.recording("cycling", "", 2), f.recording("cycling", "", 0), f.recording("cycling", "mountain", 3)
		f.exec(`UPDATE activities SET sport_type_is_manual=true WHERE id=$1`, a)
		g := f.group(a, b)
		f.syncSports(g)
		f.joinSport(g, c, !manualPrimary)
		f.syncSports(g)
		f.checkSport(`SELECT sub_type IS NULL FROM activities WHERE id=$1`, a)
		f.checkSport(`SELECT (sub_type IS NULL)=$2 FROM activities WHERE id=$1`, b, manualPrimary)
		f.checkSport(`SELECT sub_type='mountain' FROM activities WHERE id=$1`, c)
	}
}

func TestRecordingSportsBusy(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 2), f.recording("cycling", "mountain", 0)
	g := f.group(a, b)
	ctx := t.Context()
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `UPDATE activities SET sub_type='road',sport_type_is_manual=true WHERE id=$1`, a); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := f.db.ReconcileRecordingSports(ctx, f.user, g); !IsRecordingGroupBusy(err) {
				t.Errorf("want busy, got %v", err)
			}
		})
	}
	wg.Wait()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.checkSport(`SELECT bool_and(sport_sync='new') FROM recording_group_members WHERE group_id=$1`, g)
	if len(f.syncSports(g).compare().Choices) != 2 {
		t.Fatal("edit not read")
	}
	f.checkSport(`SELECT sub_type='road' FROM activities WHERE id=$1`, a)
}

func TestRecordingSportsLocks(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 2), f.recording("cycling", "mountain", 0)
	g := f.group(a, b)
	ctx := t.Context()
	for _, lock := range []func(pgx.Tx) error{
		func(tx pgx.Tx) error { return LockUserTagAutomationLifecycleTx(ctx, tx, f.user) },
		func(tx pgx.Tx) error { return requireFusionLockTx(ctx, tx, f.user) },
		func(tx pgx.Tx) error { return lockOwnedRecordingGroupsTx(ctx, tx, f.user, []string{g}, "FOR UPDATE") },
		func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT FROM recording_group_members WHERE group_id=$1 FOR UPDATE`, g)
			return err
		},
		func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT FROM activity_derived_recompute_queue WHERE activity_id=$1 FOR UPDATE`, a)
			return err
		},
	} {
		err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
			if err := lock(tx); err != nil {
				return err
			}
			start := time.Now()
			if err := f.db.ReconcileRecordingSports(ctx, f.user, g); !IsRecordingGroupBusy(err) || time.Since(start) > 3*time.Second {
				t.Fatalf("expected bounded contention, got %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	release, err := f.db.HoldWorkshopRestore(ctx, f.user)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := f.db.ReconcileRecordingSports(ctx, f.user, g); !errors.Is(err, ErrFusionOperationInProgress) {
		t.Fatalf("restore: %v", err)
	}
	f.checkSport(`SELECT sub_type IS NULL FROM activities WHERE id=$1`, a)
	f.checkSport(`SELECT NOT EXISTS(SELECT FROM activity_sport_changes WHERE activity_id=$1)`, a)
}

func TestRecordingSportsMergePreservesEdits(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "mountain", 5), f.recording("cycling", "", 1)
	c, d := f.recording("cycling", "mountain", 2), f.recording("cycling", "mountain", 0)
	f.exec(`UPDATE activities SET is_electric=true WHERE id IN ($1,$2,$3)`, a, c, d)
	source, target := f.group(a, b), f.group(c, d)
	f.syncSports(source)
	f.syncSports(target)
	f.exec(`UPDATE activities SET is_electric=false WHERE id=$1`, d)
	if _, err := f.db.MergeRecordingGroups(t.Context(), f.user, target, source, []string{a, b, c, d}); err != nil {
		t.Fatal(err)
	}
	f.checkSport(`SELECT bool_and((sport_sync='matched')=(activity_id IN ($2,$3)) AND sport_from_rule=(activity_id=$3)
		AND sport_baseline IS NOT DISTINCT FROM '["cycling","mountain",true,false]'::jsonb) FROM recording_group_members WHERE group_id=$1`, target, a, b)
	f.syncSports(target)
	f.checkSport(`SELECT NOT is_electric AND sport_type_is_manual IS NOT TRUE FROM activities WHERE id=$1`, d)
}

func TestRecordingSportsMergeInheritsWinningChoice(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("walking", "", 5), f.recording("walking", "", 0)
	c, d := f.recording("cycling", "", 1), f.recording("cycling", "", 0)
	source, target := f.group(a, b), f.group(c, d)
	if _, err := f.db.SetRecordingGroupSportType(t.Context(), f.user, source, RecordingGroupSportTuple{SportType: "running"}); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE recording_groups SET sport_choice='keep' WHERE id=$1`, target)
	if _, err := f.db.MergeRecordingGroups(t.Context(), f.user, target, source, []string{a, b, c, d}); err != nil {
		t.Fatal(err)
	}
	if s := f.syncSports(target); s.choice != "chosen" || s.primary != a {
		t.Fatalf("choice: %+v", s)
	}
	f.checkSport(`SELECT count(*)=4 AND bool_and(sport_type='running' AND sport_sync='matched')
		FROM activities JOIN recording_group_members ON activity_id=id WHERE group_id=$1`, target)
}

func TestRecordingSportsOlderChoiceAfterRefinement(t *testing.T) {
	f := newRecordingFixture(t)
	a, b := f.recording("cycling", "", 3), f.recording("cycling", "mountain", 1)
	g := f.group(a, b)
	f.syncSports(g)
	f.checkSport(`SELECT sport_from_rule FROM recording_group_members WHERE activity_id=$1`, a)
	f.legacySportChoice(g, nil)
	f.joinSport(g, f.recording("cycling", "mountain", 0), false)
	if s := f.syncSports(g); s.choice != "auto" {
		t.Fatal("old choice changed group state")
	}
	f.checkSport(`SELECT bool_and(sub_type IS NULL) FROM activities WHERE id IN ($1,$2)`, a, b)
}

func TestRecordingSportsCountPendingOnly(t *testing.T) {
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	other.group(other.recording("running", "", 1), other.recording("walking", "", 0))
	a, b := f.recording("cycling", "mountain", 1), f.recording("cycling", "road", 0)
	g := f.group(a, b)
	f.syncSports(g)
	h := f.group(f.recording("hiking", "", 1), f.recording("walking", "", 0))
	f.exec(`UPDATE recording_groups SET sport_retry_at=now()+interval '1 hour' WHERE id=$1`, h)
	f.group(f.recording("cycling", "", 1), f.recording("cycling", "road", 0))
	count := func(want int) {
		t.Helper()
		for _, limit := range []int{0, 10} {
			p := f.cases(limit)
			if p.SportQuestionCount != want || p.Total != 0 || len(p.Cases) != 0 {
				t.Fatalf("limit %d: %+v, want %d questions", limit, p, want)
			}
		}
	}
	count(2)
	f.exec(`UPDATE activities SET sub_type='mountain' WHERE id=$1`, b)
	count(1)
	f.exec(`UPDATE recording_group_members SET sport_sync='matched' WHERE group_id=$1`, h)
	count(0)
}

// An edit from before the first comparison is not in any baseline. The group
// still completes the sport, but not a modifier that was set by hand.
func TestRecordingSportsKeepModifiersSetByHand(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.recording("cycling", "mountain", 2), f.recording("cycling", "", 1), f.recording("cycling", "", 0)
	f.exec(`UPDATE activities SET is_electric=true,is_indoor=true WHERE id=$1`, a)
	if _, err := f.db.UpdateActivity(t.Context(), b, f.user, &model.ActivityUpdate{IsElectric: new(false)}); err != nil {
		t.Fatal(err)
	}
	g := f.group(a, b, c)
	f.syncSports(g)
	f.checkSport(`SELECT sub_type='mountain' AND is_indoor AND NOT is_electric AND manual_fields='{is_electric}' FROM activities WHERE id=$1`, b)
	f.checkSport(`SELECT sub_type='mountain' AND is_indoor AND is_electric AND manual_fields='{}' FROM activities WHERE id=$1`, c)

	// Another arrival compares again.
	d := f.recording("cycling", "mountain", 3)
	f.exec(`UPDATE activities SET is_electric=true WHERE id=$1`, d)
	f.joinSport(g, d, true)
	f.syncSports(g)
	f.checkSport(`SELECT NOT is_electric AND manual_fields='{is_electric}' FROM activities WHERE id=$1`, b)
}
