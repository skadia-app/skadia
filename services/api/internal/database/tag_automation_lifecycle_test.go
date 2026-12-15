package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newTagLifecycleTestEnv(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "taglc-"+userID[:8], "taglc-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM activity_tag_removals WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM activity_tags WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM route_tags WHERE route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM planned_routes WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM automation_rules WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM tags WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}

func insertTagLifecycleActivity(t *testing.T, db *DB, userID, sportType string) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	act, err := db.InsertActivity(context.Background(), userID, &model.ActivityData{
		SportType: sportType,
		StartedAt: now,
		EndedAt:   now.Add(20 * time.Minute),
		FileHash:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	return act.ID
}

func TestDeleteTagLifecycleAndRuleWarning(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	// System tags cannot be deleted.
	sysID, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "is_indoor", "Indoor", "#3B82F6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx: %v", err)
	}
	if err := db.DeleteTag(ctx, sysID, userID); !errors.Is(err, ErrSystemTagProtected) {
		t.Fatalf("DeleteTag system tag err = %v, want ErrSystemTagProtected", err)
	}

	customTag, err := db.CreateTag(ctx, userID, "Tempo", "#FF5500", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	actID := insertTagLifecycleActivity(t, db, userID, "running")
	if _, err := db.AssignActivitiesToTag(ctx, customTag.ID, userID, []string{actID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}
	ruleA, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Add Tempo",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + customTag.ID + `"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule A: %v", err)
	}
	ruleB, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Branch Tempo",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[]`),
		Branches: json.RawMessage(`[
			{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_gps","op":"eq","value":true}]}],"actions":[{"action":"remove_tag","params":{"tag_id":"` + customTag.ID + `"}}]}
		]`),
	})
	if err != nil {
		t.Fatalf("CreateRule B: %v", err)
	}

	impact, err := db.GetTagDeleteImpact(ctx, userID, customTag.ID)
	if err != nil {
		t.Fatalf("GetTagDeleteImpact: %v", err)
	}
	if impact.ActivityAssignments != 1 || impact.AutomationRuleRefs != 2 {
		t.Fatalf("impact = %+v, want ActivityAssignments=1 AutomationRuleRefs=2", impact)
	}

	if err := db.DeleteTag(ctx, customTag.ID, userID); err != nil {
		t.Fatalf("DeleteTag custom tag: %v", err)
	}

	// Denormalized activities.tags must be cleaned.
	var tags []string
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`, actID).Scan(&tags); err != nil {
		t.Fatalf("read activity tags: %v", err)
	}
	if slices.Contains(tags, "Tempo") {
		t.Fatalf("deleted tag name still present in activities.tags: %v", tags)
	}

	// Both referencing rules must be stamped with invalid_reference.
	for _, rID := range []string{ruleA.ID, ruleB.ID} {
		r, err := db.GetRule(ctx, rID, userID)
		if err != nil || r == nil {
			t.Fatalf("GetRule %s: %v", rID, err)
		}
		if r.LastWarningCode == nil || *r.LastWarningCode != "invalid_reference" {
			t.Fatalf("rule %s last_warning_code = %v, want invalid_reference", rID, r.LastWarningCode)
		}
	}
}

func TestUpdateTagSystemPresentationOnlyProtection(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	rainID, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "weather_rain", "Regen", "#3B82F6", "#FFFFFF", "weather", "Weather rain")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx weather_rain: %v", err)
	}

	// Rename rejected.
	if _, err := db.UpdateTag(ctx, rainID, userID, "Starkregen", "", "", nil, nil, nil, nil, nil, nil, nil, false); !errors.Is(err, ErrSystemTagNameImmutable) {
		t.Fatalf("rename system tag err = %v, want ErrSystemTagNameImmutable", err)
	}

	// Setting location (which would change category from weather -> standort) rejected.
	lat, lng := 47.2, 11.4
	if _, err := db.UpdateTag(ctx, rainID, userID, "", "", "", nil, nil, nil, nil, nil, &lat, &lng, true); !errors.Is(err, ErrSystemTagFieldImmutable) {
		t.Fatalf("set location on system tag err = %v, want ErrSystemTagFieldImmutable", err)
	}

	// Clearing location (locationPresent=true, nil lat/lng) also rejected on system tags.
	if _, err := db.UpdateTag(ctx, rainID, userID, "", "", "", nil, nil, nil, nil, nil, nil, nil, true); !errors.Is(err, ErrSystemTagFieldImmutable) {
		t.Fatalf("clear location on system tag err = %v, want ErrSystemTagFieldImmutable", err)
	}

	// Setting is_auto / conditions / conditions_logic rejected on system tags.
	isAuto := true
	if _, err := db.UpdateTag(ctx, rainID, userID, "", "", "", &isAuto, nil, nil, nil, nil, nil, nil, false); !errors.Is(err, ErrSystemTagFieldImmutable) {
		t.Fatalf("set is_auto on system tag err = %v, want ErrSystemTagFieldImmutable", err)
	}
	conds := []byte(`[{"field":"has_gps","op":"eq","value":true}]`)
	if _, err := db.UpdateTag(ctx, rainID, userID, "", "", "", nil, &conds, nil, nil, nil, nil, nil, false); !errors.Is(err, ErrSystemTagFieldImmutable) {
		t.Fatalf("set conditions on system tag err = %v, want ErrSystemTagFieldImmutable", err)
	}

	// Presentation fields (color, text_color, description) succeed and preserve category + system_code.
	desc := "Rainy sessions"
	updated, err := db.UpdateTag(ctx, rainID, userID, "Regen", "#1D4ED8", "#FFFFFF", nil, nil, nil, nil, &desc, nil, nil, false)
	if err != nil {
		t.Fatalf("presentation update on system tag failed: %v", err)
	}
	if updated.Color != "#1D4ED8" || updated.Description == nil || *updated.Description != desc {
		t.Fatalf("updated presentation fields = %+v", updated)
	}
	if updated.Category != "weather" || !updated.IsSystem || updated.SystemCode == nil || *updated.SystemCode != "weather_rain" {
		t.Fatalf("protected metadata mutated: category=%q is_system=%v system_code=%v", updated.Category, updated.IsSystem, updated.SystemCode)
	}
}

func TestListRulesReadonlySyncStatsUseSystemCodeWithDisambiguatedName(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	// Create a user custom tag named "Indoor" FIRST so the system tag is disambiguated to "Indoor (System)".
	customIndoor, err := db.CreateTag(ctx, userID, "Indoor", "#AAAAAA", "#000000", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag custom Indoor: %v", err)
	}
	sysIndoorID, sysIndoorName, err := EnsureSystemTagTx(ctx, db.Pool, userID, "is_indoor", "Indoor", "#3B82F6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_indoor: %v", err)
	}
	if sysIndoorName == "Indoor" {
		t.Fatalf("expected disambiguated system tag name, got %q", sysIndoorName)
	}

	// Assign 1 activity to custom "Indoor" and 3 activities to system "is_indoor".
	a1 := insertTagLifecycleActivity(t, db, userID, "running")
	a2 := insertTagLifecycleActivity(t, db, userID, "running")
	a3 := insertTagLifecycleActivity(t, db, userID, "running")
	a4 := insertTagLifecycleActivity(t, db, userID, "running")
	if _, err := db.AssignActivitiesToTag(ctx, customIndoor.ID, userID, []string{a1}); err != nil {
		t.Fatalf("assign custom Indoor: %v", err)
	}
	if _, err := db.AssignActivitiesToTag(ctx, sysIndoorID, userID, []string{a2, a3, a4}); err != nil {
		t.Fatalf("assign system is_indoor: %v", err)
	}

	if err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, trigger_event)
			VALUES ($1, 'Indoor', true, 'indoor_sync', true, -100, '[]'::jsonb, 'and', '[]'::jsonb, 'on_import')`,
			userID)
		return err
	}); err != nil {
		t.Fatalf("insert indoor_sync rule: %v", err)
	}

	rulesList, err := db.ListRules(ctx, userID)
	if err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	found := false
	for _, r := range rulesList {
		if r.SystemType != nil && *r.SystemType == "indoor_sync" {
			found = true
			if r.TimesApplied != 3 {
				t.Fatalf("indoor_sync TimesApplied = %d, want 3 (system tag count, not custom tag count 1)", r.TimesApplied)
			}
		}
	}
	if !found {
		t.Fatal("indoor_sync rule not found in ListRules")
	}
}

func TestUpdateActivityCanonicalTagsAndRemovalHistory(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	tag, err := db.CreateTag(ctx, userID, "MigratedTag", "#6366F1", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	actID := insertTagLifecycleActivity(t, db, userID, "running")

	// Seed with assigned_by='migration' so removal must record activity_tag_removals.
	if err := db.LinkActivityTag(ctx, actID, tag.ID, "migration"); err != nil {
		t.Fatalf("LinkActivityTag migration: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, actID, tag.Name); err != nil {
		t.Fatalf("seed activity tags: %v", err)
	}

	// UpdateActivity with a brand-new unknown raw tag name MUST drop the unknown name
	// AND record activity_tag_removals for the removed migration-assigned tag.
	updated, err := db.UpdateActivity(ctx, actID, userID, &model.ActivityUpdate{Tags: []string{"NonExistentRawTag"}})
	if err != nil {
		t.Fatalf("UpdateActivity: %v", err)
	}
	if len(updated.Tags) != 0 {
		t.Fatalf("unknown raw tag persisted in activities.tags: %v", updated.Tags)
	}
	var linked, removed bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
		actID, tag.ID,
	).Scan(&linked, &removed); err != nil {
		t.Fatalf("query post-removal state: %v", err)
	}
	if linked || !removed {
		t.Fatalf("after removal of migration-assigned tag: linked=%v removed=%v, want false/true", linked, removed)
	}

	// Re-adding via UpdateActivity links activity_tags AND clears activity_tag_removals.
	updated, err = db.UpdateActivity(ctx, actID, userID, &model.ActivityUpdate{Tags: []string{tag.Name, "StillUnknown"}})
	if err != nil {
		t.Fatalf("UpdateActivity re-add: %v", err)
	}
	if !slices.Equal(updated.Tags, []string{tag.Name}) {
		t.Fatalf("activities.tags after re-add = %v, want [%s]", updated.Tags, tag.Name)
	}
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
		actID, tag.ID,
	).Scan(&linked, &removed); err != nil {
		t.Fatalf("query post-readd state: %v", err)
	}
	if !linked || removed {
		t.Fatalf("after re-add: linked=%v removed=%v, want true/false", linked, removed)
	}
}

// TestConcurrentRuleMutationsAndTagLifecycleSerialization verifies that
// competing rule creates/updates/deletes and tag renames/deletes on the same
// user serialize cleanly without deadlocks, dangling un-warned rules, or stale
// tags.has_automation state.
func TestConcurrentRuleMutationsAndTagLifecycleSerialization(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	stableTag, err := db.CreateTag(ctx, userID, "StableAuto", "#10B981", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag stableTag: %v", err)
	}

	const iterations = 12
	for i := range iterations {
		victim, err := db.CreateTag(ctx, userID, fmt.Sprintf("RaceVictim-%d", i), "#EF4444", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatalf("iter %d CreateTag victim: %v", i, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var (
			createErr error
			deleteErr error
			created   *model.AutomationRule
		)

		// Goroutine 1: create rule targeting victim tag.
		wg.Go(func() {
			<-start
			created, createErr = db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
				Name:            fmt.Sprintf("RaceRule-%d", i),
				TriggerEvent:    "on_import",
				Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
				ConditionsLogic: "and",
				Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + victim.ID + `"}}]`),
			})
		})

		// Goroutine 2: delete victim tag concurrently.
		wg.Go(func() {
			<-start
			deleteErr = db.DeleteTag(ctx, victim.ID, userID)
		})

		// Goroutine 3: toggle a rule targeting stableTag concurrently to exercise has_automation refresh.
		wg.Go(func() {
			<-start
			r, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
				Name:            fmt.Sprintf("StableRule-%d", i),
				TriggerEvent:    "on_import",
				Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
				ConditionsLogic: "and",
				Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + stableTag.ID + `"}}]`),
			})
			if err != nil {
				t.Errorf("iter %d CreateRule stable: %v", i, err)
				return
			}
			if err := db.DeleteRule(ctx, r.ID, userID); err != nil {
				t.Errorf("iter %d DeleteRule stable: %v", i, err)
			}
		})

		close(start)
		wg.Wait()

		if deleteErr != nil {
			t.Fatalf("iter %d DeleteTag failed: %v", i, deleteErr)
		}
		if createErr == nil && created != nil {
			// If CreateRule committed BEFORE DeleteTag, DeleteTag MUST have stamped invalid_reference.
			reloaded, err := db.GetRule(ctx, created.ID, userID)
			if err != nil || reloaded == nil {
				t.Fatalf("iter %d GetRule: %v", i, err)
			}
			if reloaded.LastWarningCode == nil || *reloaded.LastWarningCode != "invalid_reference" {
				t.Fatalf("iter %d rule created before tag delete lacks invalid_reference warning: %+v", i, reloaded.LastWarningCode)
			}
		} else if createErr != nil && !errors.Is(createErr, ErrInvalidRuleReference) {
			t.Fatalf("iter %d unexpected CreateRule error (e.g. deadlock): %v", i, createErr)
		}
	}

	// After all StableRule creates+deletes finish, stableTag.has_automation MUST be false.
	var hasAuto bool
	if err := db.Pool.QueryRow(ctx, `SELECT has_automation FROM tags WHERE id = $1`, stableTag.ID).Scan(&hasAuto); err != nil {
		t.Fatalf("read stableTag.has_automation: %v", err)
	}
	if hasAuto {
		t.Fatal("stableTag.has_automation = true after all referencing rules deleted")
	}
}

// TestConcurrentTagRenameAndActivityTagWrites verifies that concurrent custom
// tag renames racing with AssignActivitiesToTag, UnassignActivitiesFromTag,
// and ApplyRuleChange(add_tag) on the same tag and activities never deadlock
// or leave stale pre-rename names in activities.tags.
func TestConcurrentTagRenameAndActivityTagWrites(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	tag, err := db.CreateTag(ctx, userID, "RenameBase-0", "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	const numActs = 6
	actIDs := make([]string, numActs)
	for i := range numActs {
		actIDs[i] = insertTagLifecycleActivity(t, db, userID, "running")
	}

	const rounds = 15
	errCh := make(chan error, rounds*4)
	var wg sync.WaitGroup

	// Writer 1: repeatedly renames the tag.
	wg.Go(func() {
		for r := 1; r <= rounds; r++ {
			newName := fmt.Sprintf("RenameBase-%d", r)
			if _, err := db.UpdateTag(ctx, tag.ID, userID, newName, "", "", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
				errCh <- fmt.Errorf("UpdateTag(%s): %w", newName, err)
				return
			}
		}
	})

	// Writer 2: repeatedly assigns and unassigns the tag on activities.
	wg.Go(func() {
		for r := range rounds {
			if _, err := db.AssignActivitiesToTag(ctx, tag.ID, userID, actIDs[:3]); err != nil {
				errCh <- fmt.Errorf("AssignActivitiesToTag round %d: %w", r, err)
				return
			}
			if r%2 == 1 {
				if _, err := db.UnassignActivitiesFromTag(ctx, tag.ID, userID, actIDs[:1]); err != nil {
					errCh <- fmt.Errorf("UnassignActivitiesFromTag round %d: %w", r, err)
					return
				}
			}
		}
	})

	// Writer 3: repeatedly applies rule add_tag on overlapping activities.
	wg.Go(func() {
		for r := range rounds {
			actID := actIDs[3+(r%3)]
			if _, err := db.ApplyRuleChange(ctx, userID, actID, "add_tag", tag.ID); err != nil {
				errCh <- fmt.Errorf("ApplyRuleChange round %d: %w", r, err)
				return
			}
		}
	})

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent rename/tag write error: %v", err)
	}

	// Verify final consistency: every activity linked in activity_tags carries
	// ONLY the final tag name in activities.tags, and NO stale "RenameBase-*"
	// name remains on any activity.
	var finalName string
	if err := db.Pool.QueryRow(ctx, `SELECT name FROM tags WHERE id = $1`, tag.ID).Scan(&finalName); err != nil {
		t.Fatalf("load final tag name: %v", err)
	}
	for _, actID := range actIDs {
		var linked bool
		var actTags []string
		if err := db.Pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
			       COALESCE(tags, '{}')
			FROM activities WHERE id = $1`,
			actID, tag.ID,
		).Scan(&linked, &actTags); err != nil {
			t.Fatalf("inspect activity %s: %v", actID, err)
		}
		for _, n := range actTags {
			if strings.HasPrefix(n, "RenameBase-") && n != finalName {
				t.Fatalf("activity %s retained stale tag name %q (final=%q, tags=%v)", actID, n, finalName, actTags)
			}
		}
		if linked != slices.Contains(actTags, finalName) {
			t.Fatalf("activity %s drift: linked=%v finalName=%q tags=%v", actID, linked, finalName, actTags)
		}
	}
}

// TestUpdateTagNonRenameColorEditConcurrentWithAssignment verifies that a normal
// frontend edit payload sending the unchanged name alongside a changed color
// omits name from the SQL SET list (so rename triggers do not fire) and never
// deadlocks against concurrent activity tag assignments.
func TestUpdateTagNonRenameColorEditConcurrentWithAssignment(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	tag, err := db.CreateTag(ctx, userID, "PaletteTag", "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	actIDs := []string{
		insertTagLifecycleActivity(t, db, userID, "running"),
		insertTagLifecycleActivity(t, db, userID, "running"),
		insertTagLifecycleActivity(t, db, userID, "running"),
	}

	colors := []string{"#EF4444", "#10B981", "#F59E0B", "#8B5CF6"}
	const rounds = 20
	errCh := make(chan error, rounds*3)
	var wg sync.WaitGroup

	wg.Go(func() {
		for r := range rounds {
			col := colors[r%len(colors)]
			if _, err := db.UpdateTag(ctx, tag.ID, userID, "PaletteTag", col, "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
				errCh <- fmt.Errorf("UpdateTag non-rename round %d: %w", r, err)
				return
			}
		}
	})

	wg.Go(func() {
		for r := range rounds {
			if _, err := db.AssignActivitiesToTag(ctx, tag.ID, userID, actIDs); err != nil {
				errCh <- fmt.Errorf("AssignActivitiesToTag round %d: %w", r, err)
				return
			}
			if _, err := db.UnassignActivitiesFromTag(ctx, tag.ID, userID, actIDs[:1]); err != nil {
				errCh <- fmt.Errorf("UnassignActivitiesFromTag round %d: %w", r, err)
				return
			}
		}
	})

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent non-rename edit / assignment failed: %v", err)
	}

	reloaded, err := db.GetTagByID(ctx, tag.ID, userID)
	if err != nil || reloaded == nil {
		t.Fatalf("GetTagByID: %v", err)
	}
	if reloaded.Name != "PaletteTag" {
		t.Fatalf("tag name mutated to %q, want PaletteTag", reloaded.Name)
	}
}

// TestConcurrentRuleModifierWritesReversedUUIDOrderNoDeadlock verifies that two
// concurrent ApplyRuleChange writers on distinct activities touching different
// modifier tags whose UUIDs are ordered in opposite directions never deadlock.
func TestConcurrentRuleModifierWritesReversedUUIDOrderNoDeadlock(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	// Insert modifier system tags with explicit ordered UUIDs so one is strictly
	// lower and one is strictly higher.
	lowID := "00000000-0000-4000-8000-000000000001"
	highID := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	for _, spec := range []struct {
		id, code, name string
	}{
		{lowID, "is_indoor", "Indoor"},
		{highID, "is_electric", "E-Bike"},
		{uuid.NewString(), "is_commute", "Pendeln"},
		{uuid.NewString(), "is_virtual", "virtuell"},
	} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO tags (id, user_id, name, color, text_color, category, is_system, is_auto, system_code)
			VALUES ($1, $2, $3, '#3B82F6', '#FFFFFF', 'system', true, false, $4)
		`, spec.id, userID, spec.name, spec.code); err != nil {
			t.Fatalf("insert modifier tag %s: %v", spec.code, err)
		}
	}

	actA := insertTagLifecycleActivity(t, db, userID, "cycling")
	actB := insertTagLifecycleActivity(t, db, userID, "cycling")

	const rounds = 20
	for r := range rounds {
		start := make(chan struct{})
		errc := make(chan error, 2)
		var wg sync.WaitGroup

		op := "add_tag"
		if r%2 == 1 {
			op = "remove_tag"
		}

		// Worker 1 targets the higher-UUID modifier tag on actA.
		wg.Go(func() {
			<-start
			if _, err := db.ApplyRuleChange(ctx, userID, actA, op, highID); err != nil {
				errc <- fmt.Errorf("worker1 %s(high): %w", op, err)
				return
			}
			errc <- nil
		})

		// Worker 2 targets the lower-UUID modifier tag on actB.
		wg.Go(func() {
			<-start
			if _, err := db.ApplyRuleChange(ctx, userID, actB, op, lowID); err != nil {
				errc <- fmt.Errorf("worker2 %s(low): %w", op, err)
				return
			}
			errc <- nil
		})

		close(start)
		wg.Wait()
		close(errc)
		for err := range errc {
			if err != nil {
				t.Fatalf("round %d concurrent rule modifier writes failed: %v", r, err)
			}
		}
	}

	for _, tid := range []string{lowID, highID} {
		var stored, actual int
		if err := db.Pool.QueryRow(ctx, `
			SELECT t.activity_count, (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = t.id)
			FROM tags t WHERE t.id = $1
		`, tid).Scan(&stored, &actual); err != nil {
			t.Fatalf("verify count %s: %v", tid, err)
		}
		if stored != actual {
			t.Fatalf("modifier %s count drift: stored=%d actual=%d", tid, stored, actual)
		}
	}
}

// TestConcurrentDeleteTagFromEmptySetAndMergeTagWithAssign verifies that
// DeleteTag (starting from an initially empty affected activity set) and
// MergeTag racing with concurrent AssignActivitiesToTag never deadlock, leave
// zero orphan tag names in activities.tags, and lose zero merged assignments.
func TestConcurrentDeleteTagFromEmptySetAndMergeTagWithAssign(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	// Part A: DeleteTag starting from initially empty affected set racing with AssignActivitiesToTag.
	const deleteRounds = 12
	for r := range deleteRounds {
		tagName := fmt.Sprintf("EmptyDeleteRace-%d", r)
		tag, err := db.CreateTag(ctx, userID, tagName, "#EF4444", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatalf("CreateTag delete round %d: %v", r, err)
		}
		actID := insertTagLifecycleActivity(t, db, userID, "running")

		start := make(chan struct{})
		var wg sync.WaitGroup
		var delErr, assignErr error

		wg.Go(func() {
			<-start
			delErr = db.DeleteTag(ctx, tag.ID, userID)
		})
		wg.Go(func() {
			<-start
			_, assignErr = db.AssignActivitiesToTag(ctx, tag.ID, userID, []string{actID})
		})

		close(start)
		wg.Wait()

		if delErr != nil {
			t.Fatalf("delete round %d DeleteTag error: %v", r, delErr)
		}
		// Assign either ran before DeleteTag (succeeded and DeleteTag cleaned it up)
		// or ran after DeleteTag (returned pgx.ErrNoRows). Both are valid; deadlock is not.
		if assignErr != nil && !errors.Is(assignErr, pgx.ErrNoRows) {
			t.Fatalf("delete round %d unexpected AssignActivitiesToTag error: %v", r, assignErr)
		}

		// Invariant: after DeleteTag commits, tagName MUST NOT remain orphaned in activities.tags.
		var actTags []string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`, actID).Scan(&actTags); err != nil {
			t.Fatalf("read activity tags round %d: %v", r, err)
		}
		if slices.Contains(actTags, tagName) {
			t.Fatalf("delete round %d left orphan tag name %q in activities.tags: %v", r, tagName, actTags)
		}
	}

	// Part B: MergeTag racing with AssignActivitiesToTag on the source tag.
	targetTag, err := db.CreateTag(ctx, userID, "MergeRaceTarget", "#10B981", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag target: %v", err)
	}
	const mergeRounds = 12
	for r := range mergeRounds {
		srcName := fmt.Sprintf("MergeRaceSrc-%d", r)
		srcTag, err := db.CreateTag(ctx, userID, srcName, "#6366F1", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatalf("CreateTag src round %d: %v", r, err)
		}
		actID := insertTagLifecycleActivity(t, db, userID, "running")

		start := make(chan struct{})
		var wg sync.WaitGroup
		var mergeErr, assignErr error
		var mergeRes *MergeTagResult

		wg.Go(func() {
			<-start
			mergeRes, mergeErr = db.MergeTagWithResult(ctx, targetTag.ID, srcTag.ID, userID)
		})
		wg.Go(func() {
			<-start
			_, assignErr = db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{actID})
		})

		close(start)
		wg.Wait()

		if mergeErr != nil {
			t.Fatalf("merge round %d MergeTagWithResult error: %v", r, mergeErr)
		}
		if assignErr != nil && !errors.Is(assignErr, pgx.ErrNoRows) {
			t.Fatalf("merge round %d unexpected AssignActivitiesToTag error: %v", r, assignErr)
		}

		var linkedTarget bool
		var actTags []string
		if err := db.Pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
			       COALESCE(tags, '{}')
			FROM activities WHERE id = $1
		`, actID, targetTag.ID).Scan(&linkedTarget, &actTags); err != nil {
			t.Fatalf("inspect merged activity round %d: %v", r, err)
		}
		if slices.Contains(actTags, srcName) {
			t.Fatalf("merge round %d left stale source name %q in activities.tags: %v", r, srcName, actTags)
		}
		if assignErr == nil {
			// Assign committed BEFORE MergeTag -> MergeTag MUST have migrated it to targetTag and captured it in AffectedIDs.
			if !linkedTarget || !slices.Contains(actTags, targetTag.Name) || !slices.Contains(mergeRes.AffectedIDs, actID) {
				t.Fatalf("merge round %d lost concurrent assignment: linkedTarget=%v tags=%v affected=%v",
					r, linkedTarget, actTags, mergeRes.AffectedIDs)
			}
		}
	}
}

// TestUpdateTagRenameDoesNotBlockOtherUserActivityUpdate verifies that Go tag
// renames acquire only per-user lifecycle + row locks (skipping table-wide
// EXCLUSIVE lock on activities), so User A renaming a tag never blocks User B
// updating an unrelated activity, while direct SQL renames remain deadlock-free.
func TestUpdateTagRenameDoesNotBlockOtherUserActivityUpdate(t *testing.T) {
	db, userA := newTagLifecycleTestEnv(t)
	_, userB := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	tagA, err := db.CreateTag(ctx, userA, "UserAOld", "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag userA: %v", err)
	}
	actA := insertTagLifecycleActivity(t, db, userA, "running")
	if _, err := db.AssignActivitiesToTag(ctx, tagA.ID, userA, []string{actA}); err != nil {
		t.Fatalf("assign tagA: %v", err)
	}
	actB := insertTagLifecycleActivity(t, db, userB, "running")

	// Start User A's rename transaction and keep it open before commit.
	txA, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(ctx) }()

	if _, err := db.UpdateTagTx(ctx, txA, tagA.ID, userA, "UserANew", "", "", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
		t.Fatalf("UpdateTagTx userA: %v", err)
	}

	// While txA is uncommitted, User B updates an unrelated activity with a tight lock_timeout.
	txB, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	defer func() { _ = txB.Rollback(ctx) }()
	if _, err := txB.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
		t.Fatalf("set lock_timeout: %v", err)
	}
	if _, err := txB.Exec(ctx, `UPDATE activities SET title = 'userB-unblocked' WHERE id = $1 AND user_id = $2`, actB, userB); err != nil {
		t.Fatalf("User B activity update was blocked by User A tag rename: %v", err)
	}
	if err := txB.Commit(ctx); err != nil {
		t.Fatalf("commit txB: %v", err)
	}
	if err := txA.Commit(ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}

	// Verify User A's activity tags array was updated to UserANew.
	var tagsA []string
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`, actA).Scan(&tagsA); err != nil {
		t.Fatalf("read actA tags: %v", err)
	}
	if !slices.Equal(tagsA, []string{"UserANew"}) {
		t.Fatalf("actA tags = %v, want [UserANew]", tagsA)
	}
}

// TestListSelectableTagsExcludesOrphansAndUpdateActivityPreservesLegacyOrphans
// verifies that selectable tag queries never expose empty-ID orphan rows and
// that UpdateActivity preserves pre-existing unresolved legacy tag names on save
// until explicitly removed, while still dropping brand-new unknown raw tag names.
func TestListSelectableTagsExcludesOrphansAndUpdateActivityPreservesLegacyOrphans(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	ownedTag, err := db.CreateTag(ctx, userID, "OwnedTag", "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	actID := insertTagLifecycleActivity(t, db, userID, "running")
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tags = ARRAY['LegacyOrphan']::text[] WHERE id = $1`, actID); err != nil {
		t.Fatalf("seed legacy orphan tag: %v", err)
	}

	selectable, err := db.ListSelectableTags(ctx, userID)
	if err != nil {
		t.Fatalf("ListSelectableTags: %v", err)
	}
	for _, tg := range selectable {
		if tg.ID == "" || tg.Category == "orphan" {
			t.Fatalf("ListSelectableTags exposed orphan/empty-ID row: %+v", tg)
		}
	}
	if len(selectable) != 1 || selectable[0].ID != ownedTag.ID {
		t.Fatalf("ListSelectableTags = %+v, want only OwnedTag", selectable)
	}

	allWithOrphans, err := db.ListTags(ctx, userID)
	if err != nil {
		t.Fatalf("ListTags: %v", err)
	}
	foundOrphan := false
	for _, tg := range allWithOrphans {
		if tg.Category == "orphan" && tg.Name == "LegacyOrphan" && tg.ID == "" {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("ListTags did not surface LegacyOrphan for management cleanup: %+v", allWithOrphans)
	}

	// Save activity keeping LegacyOrphan, adding OwnedTag, and attempting a brand-new unknown raw tag.
	updated, err := db.UpdateActivity(ctx, actID, userID, &model.ActivityUpdate{
		Tags: []string{"LegacyOrphan", "OwnedTag", "BrandNewUnknown"},
	})
	if err != nil {
		t.Fatalf("UpdateActivity save with legacy orphan: %v", err)
	}
	if !slices.Contains(updated.Tags, "LegacyOrphan") || !slices.Contains(updated.Tags, "OwnedTag") || slices.Contains(updated.Tags, "BrandNewUnknown") {
		t.Fatalf("UpdateActivity tags = %v, want [LegacyOrphan, OwnedTag] without BrandNewUnknown", updated.Tags)
	}

	// Explicitly removing LegacyOrphan clears it on save.
	updated, err = db.UpdateActivity(ctx, actID, userID, &model.ActivityUpdate{
		Tags: []string{"OwnedTag"},
	})
	if err != nil {
		t.Fatalf("UpdateActivity remove legacy orphan: %v", err)
	}
	if !slices.Equal(updated.Tags, []string{"OwnedTag"}) {
		t.Fatalf("UpdateActivity after explicit removal = %v, want [OwnedTag]", updated.Tags)
	}
}

// TestBulkModifierAssignRechecksSportTypeInsideLockedTx verifies that bulk
// modifier assignment/removal rechecks ownership and sport_type eligibility
// INSIDE the locked transaction and returns only the actually eligible/updated
// activity IDs.
func TestBulkModifierAssignRechecksSportTypeInsideLockedTx(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	_, otherUserID := newTagLifecycleTestEnv(t)
	ctx := context.Background()

	ebikeID, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "is_electric", "E-Bike", "#16A34A", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}

	cycChanging := insertTagLifecycleActivity(t, db, userID, "cycling")
	cycStable := insertTagLifecycleActivity(t, db, userID, "cycling")
	otherUserCyc := insertTagLifecycleActivity(t, db, otherUserID, "cycling")

	// Start a transaction that acquires the lifecycle lock and changes cycChanging
	// from cycling -> running before committing.
	txSport, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txSport: %v", err)
	}
	defer func() { _ = txSport.Rollback(ctx) }()
	if err := LockUserTagAutomationLifecycleTx(ctx, txSport, userID); err != nil {
		t.Fatalf("lock lifecycle: %v", err)
	}
	if _, err := txSport.Exec(ctx, `UPDATE activities SET sport_type = 'running' WHERE id = $1 AND user_id = $2`, cycChanging, userID); err != nil {
		t.Fatalf("change sport_type: %v", err)
	}

	// Launch AssignActivitiesToTag concurrently while cycChanging is STILL cycling
	// to external readers — it must block on the lifecycle lock, recheck sport_type
	// under lock after txSport commits, skip cycChanging + otherUserCyc, and return
	// ONLY cycStable.
	var (
		accepted  []string
		assignErr error
		done      = make(chan struct{})
	)
	go func() {
		defer close(done)
		accepted, assignErr = db.AssignActivitiesToTag(ctx, ebikeID, userID, []string{cycChanging, cycStable, otherUserCyc})
	}()

	time.Sleep(50 * time.Millisecond)
	if err := txSport.Commit(ctx); err != nil {
		t.Fatalf("commit txSport: %v", err)
	}
	<-done

	if assignErr != nil {
		t.Fatalf("AssignActivitiesToTag: %v", assignErr)
	}
	if !slices.Equal(accepted, []string{cycStable}) {
		t.Fatalf("accepted = %v, want only [%s]", accepted, cycStable)
	}

	var changingElec, stableElec, otherElec bool
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(is_electric, false) FROM activities WHERE id = $1`, cycChanging).Scan(&changingElec); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(is_electric, false) FROM activities WHERE id = $1`, cycStable).Scan(&stableElec); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(is_electric, false) FROM activities WHERE id = $1`, otherUserCyc).Scan(&otherElec); err != nil {
		t.Fatal(err)
	}
	if changingElec || !stableElec || otherElec {
		t.Fatalf("is_electric = (changing=%v stable=%v other=%v), want (false, true, false)", changingElec, stableElec, otherElec)
	}
}

func TestTagSeedAndAgentLookupRespectIdentity(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()
	activityID := insertTagLifecycleActivity(t, db, userID, "running")
	systemID, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "frost", "Frost", "#2563EB", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	custom, err := db.CreateTag(ctx, userID, "frost", "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Frost": systemID, "frost": custom.ID} {
		got, err := db.FindTagByNameForAgent(ctx, userID, name)
		if err != nil || got == nil || got.ID != want {
			t.Fatalf("lookup %q = %+v, want %s, err=%v", name, got, want, err)
		}
	}
	if got, err := db.FindTagByNameForAgent(ctx, userID, "FROST"); err == nil || got != nil {
		t.Fatalf("ambiguous lookup returned %+v, err=%v", got, err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tags=ARRAY['frost','Seeded'] WHERE id=$1`, activityID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES ($1,$2)`, activityID, custom.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.SeedSystemDefaults(ctx, userID); err != nil {
			t.Fatal(err)
		}
		var names []string
		if err := db.Pool.QueryRow(ctx, `SELECT ARRAY(SELECT t.name FROM activity_tags j JOIN tags t ON j.tag_id=t.id WHERE j.activity_id=$1)`, activityID).Scan(&names); err != nil || !slices.Equal(names, []string{"Seeded"}) {
			t.Fatalf("seeded assignments = %v, err=%v", names, err)
		}
	}
}

func TestTagAssignmentCapturesLockedModifierState(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := context.Background()
	id := insertTagLifecycleActivity(t, db, userID, "running")
	tag, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "is_indoor", "Indoor", "#2563EB", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, assign := range []bool{true, false} {
		accepted, before, err := db.ChangeTagAssignmentsWithSnapshots(ctx, tag, userID, []string{id}, assign)
		if err != nil || !slices.Equal(accepted, []string{id}) || before[id] == nil || before[id].IsIndoor == assign {
			t.Fatalf("assign=%v: accepted=%v before=%+v err=%v", assign, accepted, before[id], err)
		}
	}
}
