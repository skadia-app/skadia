package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var matchingShort = primaryRuleActivity{spanS: 3600, distanceM: 145000, richness: 6}

// seedRecordingMatches gives the proposed set complete pair evidence.
func seedRecordingMatches(t *testing.T, db *DB, userID string, ids ...string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b)
		SELECT $1, a, b, 99, 1, 1 FROM unnest($2::uuid[]) a CROSS JOIN unnest($2::uuid[]) b WHERE a < b`, userID, ids); err != nil {
		t.Fatal(err)
	}
}

// holdFusionLock keeps the fusion lock of the user as a running merge does.
func holdFusionLock(t *testing.T, db *DB, userID string) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if locked, err := TryFusionLockTx(t.Context(), tx, userID); err != nil || !locked {
		t.Fatalf("lock = %v, err %v", locked, err)
	}
	return tx
}

type groupMatchingResult struct {
	changed int
	err     error
}

func startGroupMatching(ctx context.Context, db *DB, userID string, sets [][]string) <-chan groupMatchingResult {
	done := make(chan groupMatchingResult, 1)
	go func() {
		changed, err := db.GroupMatchingRecordings(ctx, userID, sets, NewRecordingMatchRules(75, model.DefaultFusionTimeWindowMin, nil))
		done <- groupMatchingResult{changed, err}
	}()
	return done
}

func assertGroupMatchingWaits(t *testing.T, done <-chan groupMatchingResult) {
	t.Helper()
	select {
	case r := <-done:
		t.Fatalf("finished while the fusion lock was held: %+v", r)
	case <-time.After(400 * time.Millisecond):
	}
}

// The sets were found before another operation of the user ended. What that
// changed counts, not what the sets say.
func TestGroupMatchingRecordings_WaitsAndChecksAgain(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := t.Context()
	userID := insertGroupRefreshTestUser(t, db)
	pair := func() []string {
		return []string{insertPrimaryRuleActivity(t, db, userID, matchingShort), insertPrimaryRuleActivity(t, db, userID, longPoor)}
	}
	merged, joined, deleted, dismissed, unchanged := pair(), pair(), pair(), pair(), pair()
	result, partner := insertPrimaryRuleActivity(t, db, userID, longest), insertPrimaryRuleActivity(t, db, userID, longest)
	// A set of three keeps the two that can still be grouped.
	merged = append(merged, insertPrimaryRuleActivity(t, db, userID, longPoor))

	seedRecordingMatches(t, db, userID, joined[0], joined[1], partner)
	for _, set := range [][]string{merged, deleted, dismissed, unchanged} {
		seedRecordingMatches(t, db, userID, set...)
	}
	tx := holdFusionLock(t, db, userID)
	done := startGroupMatching(ctx, db, userID, [][]string{merged, joined, deleted, dismissed, unchanged})
	assertGroupMatchingWaits(t, done)

	if _, err := tx.Exec(ctx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, result, merged[0], userID); err != nil {
		t.Fatal(err)
	}
	joinedGroup, err := createRecordingGroupTx(ctx, tx, userID, []string{joined[1], partner}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, deleted[0]); err != nil {
		t.Fatal(err)
	}
	if err := DismissFusionCandidates(ctx, tx, userID, dismissed); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if r := <-done; r.err != nil || r.changed != 3 {
		t.Fatalf("changed = %d, err %v; want 3 groups", r.changed, r.err)
	}
	groups, err := db.GetRecordingGroupsForActivities(ctx, []string{
		merged[0], merged[1], merged[2], joined[0], joined[1], deleted[1], dismissed[0], dismissed[1], unchanged[0], unchanged[1],
	})
	if err != nil {
		t.Fatal(err)
	}
	groupOf := func(id string) string {
		if g := groups[id]; g != nil {
			return g.ID
		}
		return ""
	}
	if groupOf(merged[0]) != "" || groupOf(merged[1]) == "" || groupOf(merged[1]) != groupOf(merged[2]) {
		t.Errorf("groups of the merged set = %q, %q, %q; want the two others together",
			groupOf(merged[0]), groupOf(merged[1]), groupOf(merged[2]))
	}
	if groupOf(joined[0]) != joinedGroup || groupOf(joined[1]) != joinedGroup {
		t.Errorf("groups = %q, %q; want both in the group %q that was created meanwhile", groupOf(joined[0]), groupOf(joined[1]), joinedGroup)
	}
	if g := groupOf(deleted[1]) + groupOf(dismissed[0]) + groupOf(dismissed[1]); g != "" {
		t.Errorf("grouped the rest of a deleted or a dismissed pair: %q", g)
	}
	if groupOf(unchanged[0]) == "" || groupOf(unchanged[0]) != groupOf(unchanged[1]) {
		t.Errorf("groups of the unchanged pair = %q, %q", groupOf(unchanged[0]), groupOf(unchanged[1]))
	} else if s := loadGroupPrimaryState(t, db, groupOf(unchanged[0])); s != (groupPrimaryState{unchanged[1], PrimaryChoiceAuto}) {
		t.Errorf("state = %+v, want the longer recording chosen by the rule", s)
	}

	// Nothing is left to do for the same sets.
	if changed, err := db.GroupMatchingRecordings(ctx, userID, [][]string{merged[1:], joined, unchanged}, NewRecordingMatchRules(75, model.DefaultFusionTimeWindowMin, nil)); err != nil || changed != 0 {
		t.Errorf("second run: changed = %d, err %v", changed, err)
	}
}

// A set whose change was the victim of a deadlock is not given up.
func TestGroupMatchingRecordings_RepeatsAfterDeadlock(t *testing.T) {
	db := primaryChoiceTestDB(t)
	userID := insertGroupRefreshTestUser(t, db)
	set := []string{insertPrimaryRuleActivity(t, db, userID, matchingShort), insertPrimaryRuleActivity(t, db, userID, longPoor)}
	seedRecordingMatches(t, db, userID, set...)
	exec := func(ctx context.Context, sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		exec(context.Background(), `DROP TRIGGER IF EXISTS test_deadlock_once ON recording_groups;
			DROP FUNCTION IF EXISTS test_deadlock_once(); DROP SEQUENCE IF EXISTS test_deadlock_once_seq`)
	})
	// A sequence keeps its value when the transaction is rolled back.
	exec(t.Context(), `CREATE SEQUENCE test_deadlock_once_seq`)
	exec(t.Context(), `CREATE FUNCTION test_deadlock_once() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('test_deadlock_once_seq') = 1 THEN
				RAISE EXCEPTION 'deadlock' USING ERRCODE = '40P01';
			END IF;
			RETURN NEW;
		END $$`)
	exec(t.Context(), `CREATE TRIGGER test_deadlock_once BEFORE INSERT ON recording_groups
		FOR EACH ROW EXECUTE FUNCTION test_deadlock_once()`)
	if changed, err := db.GroupMatchingRecordings(t.Context(), userID, [][]string{set}, NewRecordingMatchRules(75, model.DefaultFusionTimeWindowMin, nil)); err != nil || changed != 1 {
		t.Errorf("changed = %d, err %v; want the group after a second attempt", changed, err)
	}
}

func TestGroupMatchingRecordings_StopsWithContext(t *testing.T) {
	db := primaryChoiceTestDB(t)
	userID := insertGroupRefreshTestUser(t, db)
	set := []string{insertPrimaryRuleActivity(t, db, userID, matchingShort), insertPrimaryRuleActivity(t, db, userID, longPoor)}
	holdFusionLock(t, db, userID)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startGroupMatching(ctx, db, userID, [][]string{set})
	assertGroupMatchingWaits(t, done)
	cancel()
	select {
	case r := <-done:
		if r.changed != 0 || !errors.Is(r.err, context.Canceled) {
			t.Errorf("changed = %d, err %v; want context.Canceled", r.changed, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after the cancellation")
	}
}

// Recordings of another user in a set are left out.
func TestGroupMatchingRecordings_OtherUser(t *testing.T) {
	db := primaryChoiceTestDB(t)
	userID, other := insertGroupRefreshTestUser(t, db), insertGroupRefreshTestUser(t, db)
	set := []string{insertPrimaryRuleActivity(t, db, userID, matchingShort), insertPrimaryRuleActivity(t, db, other, longPoor)}
	seedRecordingMatches(t, db, userID, set...)
	if changed, err := db.GroupMatchingRecordings(t.Context(), userID, [][]string{set}, NewRecordingMatchRules(75, model.DefaultFusionTimeWindowMin, nil)); err != nil || changed != 0 {
		t.Errorf("changed = %d, err %v; want nothing grouped", changed, err)
	}
}

// A manual group can gain another member between finding the pairs and
// acquiring the lock. Check each addition against that member independently.
func TestGroupMatchingRecordings_NewPeerDuringWait(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := t.Context()
	userID := insertGroupRefreshTestUser(t, db)
	record := func() string { return insertPrimaryRuleActivity(t, db, userID, longPoor) }
	a, b, c, d := record(), record(), record(), record()
	seedRecordingMatches(t, db, userID, a, c, d)
	seedRecordingMatches(t, db, userID, b, d)

	tx := holdFusionLock(t, db, userID)
	done := startGroupMatching(ctx, db, userID, [][]string{{a, c, d}})
	assertGroupMatchingWaits(t, done)
	groupID, err := createRecordingGroupTx(ctx, tx, userID, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.changed != 1 {
		t.Fatalf("want one group extended, got %+v", r)
	}
	groups, err := db.GetRecordingGroupsForActivities(ctx, []string{c, d})
	if err != nil || groups[c] != nil || groups[d] == nil || groups[d].ID != groupID {
		t.Fatalf("only D should join the manual group: %v, err %v", groups, err)
	}
}

func TestGroupMatchingRecordings_SettingsChangedWhileWaiting(t *testing.T) {
	db := primaryChoiceTestDB(t)
	for name, change := range map[string]func(*model.ImportSettings){
		"GPS threshold": func(s *model.ImportSettings) { s.GPSDuplicateThreshold = 90 },
		"time window":   func(s *model.ImportSettings) { s.FusionTimeWindowMin = 5 },
	} {
		t.Run(name, func(t *testing.T) { testGroupMatchingSettingsChange(t, db, change) })
	}
}

func testGroupMatchingSettingsChange(t *testing.T, db *DB, change func(*model.ImportSettings)) {
	t.Helper()
	ctx := t.Context()
	userID := insertGroupRefreshTestUser(t, db)
	set := []string{insertPrimaryRuleActivity(t, db, userID, longPoor), insertPrimaryRuleActivity(t, db, userID, longest)}
	seedRecordingMatches(t, db, userID, set...)
	tx := holdFusionLock(t, db, userID)
	done := startGroupMatching(ctx, db, userID, [][]string{set})
	assertGroupMatchingWaits(t, done)
	settings, err := db.GetImportSettings(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	change(settings)
	if err := db.UpdateImportSettings(ctx, userID, settings); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.changed != 0 {
		t.Fatalf("the old settings must not group this pair: %+v", r)
	}
}
