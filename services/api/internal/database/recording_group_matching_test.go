package database

import (
	"context"
	"errors"
	"slices"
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

// A tag edit already holds one activity. Once a join waits for it, the edit
// must still be able to lock every higher ID. In a batch, candidates can
// fall on either side of an existing member.
func TestRecordingGroupJoinLockOrder(t *testing.T) {
	db := primaryChoiceTestDB(t)
	for _, tc := range []struct {
		name     string
		matching bool
		held     int
	}{
		{"direct join waits for candidate", false, 0},
		{"batch waits for candidate", true, 0},
		{"batch waits for member", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			userID := insertGroupRefreshTestUser(t, db)
			ids := make([]string, 4)
			for i := range ids {
				ids[i] = insertPrimaryRuleActivity(t, db, userID, longPoor)
			}
			slices.Sort(ids)
			if tc.matching {
				// The batch omits ids[1], but both candidates must match it too.
				seedRecordingMatches(t, db, userID, ids...)
			}
			group, err := db.CreateRecordingGroup(ctx, userID, []string{ids[1], ids[3]}, "", "")
			if err != nil {
				t.Fatal(err)
			}
			tags, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tags.Rollback(context.Background()) //nolint:errcheck
			if _, err := tags.Exec(ctx, `SELECT id FROM activities WHERE id = $1 FOR NO KEY UPDATE`, ids[tc.held]); err != nil {
				t.Fatal(err)
			}

			var done <-chan groupMatchingResult
			if tc.matching {
				done = startGroupMatching(ctx, db, userID, [][]string{{ids[2], ids[3], ids[0]}})
			} else {
				result := make(chan groupMatchingResult, 1)
				done = result
				go func() {
					joined, err := db.JoinRecordingGroup(ctx, userID, group.ID, ids[0])
					r := groupMatchingResult{err: err}
					if joined {
						r.changed = 1
					}
					result <- r
				}()
			}
			waitForBlockedBackend(t, db, tags.Conn().PgConn().PID())
			_, lockErr := tags.Exec(ctx, `SELECT id FROM activities WHERE id = ANY($1::uuid[])
				ORDER BY id FOR NO KEY UPDATE NOWAIT`, ids[tc.held+1:])
			if err := tags.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			r := <-done
			if lockErr != nil {
				t.Fatalf("join locked a higher ID first: %v", lockErr)
			}
			if r.err != nil || r.changed != 1 {
				t.Fatalf("expected one successful join, got %+v", r)
			}
			if got := loadGroupPrimaryState(t, db, group.ID); got.primary != ids[0] {
				t.Fatalf("primary = %s, want new member %s", got.primary, ids[0])
			}
			if tc.matching {
				assertGroupFlags(t, db, ids[0], ids...)
			}
		})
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

func twoRecordingGroups(t *testing.T, db *DB) (user, target, source string, ids []string) {
	t.Helper()
	ctx := t.Context()
	user = insertGroupRefreshTestUser(t, db)
	record := func() string { return insertPrimaryRuleActivity(t, db, user, longPoor) }
	ids = []string{record(), record(), record(), record()}
	create := func(pair []string) string {
		g, err := db.CreateRecordingGroup(ctx, user, pair, pair[0], "")
		if err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	target, source = create(ids[:2]), create(ids[2:])
	return user, target, source, ids
}

// A reverse merge normally fails at the fusion lock. Use the waiting form
// of the same row lock query here to observe which group it reaches first.
func TestRecordingGroupMergeLockOrder(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := t.Context()
	user, a, b, _ := twoRecordingGroups(t, db)
	low, high := min(a, b), max(a, b)
	first, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background()) //nolint:errcheck
	if _, err := first.Exec(ctx, `SELECT FROM recording_groups WHERE id=$1 FOR UPDATE`, low); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			return lockOwnedRecordingGroupsTx(ctx, tx, user, []string{high, low}, "FOR UPDATE")
		})
	}()
	waitForBlockedBackend(t, db, first.Conn().PgConn().PID())
	_, lockErr := first.Exec(ctx, `SELECT FROM recording_groups WHERE id=$1 FOR UPDATE NOWAIT`, high)
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || lockErr != nil {
		t.Fatalf("higher group locked first: %v, group lock: %v", lockErr, err)
	}
}

// A comparison that read the source before the merge must re-read the group
// under the fusion lock and check the new peers before adding a recording.
func TestGroupMatchingRecordings_MergeDuringWait(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := t.Context()
	user, target, source, ids := twoRecordingGroups(t, db)
	addition := insertPrimaryRuleActivity(t, db, user, longPoor)
	seedRecordingMatches(t, db, user, append(slices.Clone(ids), addition)...)
	tx := holdFusionLock(t, db, user)
	done := startGroupMatching(ctx, db, user, [][]string{{ids[2], addition}})
	assertGroupMatchingWaits(t, done)
	if _, err := mergeRecordingGroupsTx(ctx, tx, user, target, source, ids); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.changed != 1 {
		t.Fatalf("expected one group to gain a member: %+v", r)
	}
	groups, err := db.GetRecordingGroupsForUser(ctx, user, 10, 0)
	if err != nil || len(groups) != 1 || groups[0].ID != target || len(groups[0].Members) != 5 {
		t.Fatalf("after comparison: %+v, %v", groups, err)
	}
}
