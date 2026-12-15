package migrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

const (
	tagSystemCodesUpFile   = "000441_tag_system_codes_and_modifier_sync.up.sql"
	tagSystemCodesDownFile = "000441_tag_system_codes_and_modifier_sync.down.sql"
)

func readTagSystemCodesSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func beginTagSystemCodesTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return ctx, tx
}

func insertTagSystemCodesUserTx(t *testing.T, ctx context.Context, tx pgx.Tx, prefix string) string {
	t.Helper()
	uid := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, uid, prefix+uid[:8], prefix+uid[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return uid
}

func TestMigration_TagSystemCodes_UpDownUpAndBackfills(t *testing.T) {
	ctx, tx := beginTagSystemCodesTx(t)
	upSQL := readTagSystemCodesSQL(t, tagSystemCodesUpFile)
	downSQL := readTagSystemCodesSQL(t, tagSystemCodesDownFile)

	// Step 1: Roll back 000441 inside this rolled-back TX to simulate pre-000441 DB state.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("initial down migration failed: %v", err)
	}

	userID := insertTagSystemCodesUserTx(t, ctx, tx, "tscup_")
	untouchedUserID := insertTagSystemCodesUserTx(t, ctx, tx, "tscok_")
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS context: %v", err)
	}

	insertPreTag := func(uid, name, category string, isSystem, isAuto bool) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
			VALUES ($1, $2, '#6366F1', '#FFFFFF', $3, $4, $5)
			RETURNING id
		`, uid, name, category, isSystem, isAuto).Scan(&id); err != nil {
			t.Fatalf("insert pre-000441 tag %q: %v", name, err)
		}
		return id
	}

	kaelteID := insertPreTag(userID, "Kälte", "system", true, false)
	indoorID := insertPreTag(userID, "Indoor", "system", true, false)
	commuteID := insertPreTag(userID, "Pendeln", "system", true, false)
	virtualID := insertPreTag(userID, "virtuell", "system", true, false)
	ebikeID := insertPreTag(userID, "E-Bike", "system", true, false)
	regenID := insertPreTag(userID, "Regen", "weather", true, false)
	wettkampfWinnerID := insertPreTag(userID, "Wettkampf", "custom", false, false)
	wettkampfLowerID := insertPreTag(userID, "wettkampf", "custom", false, false)
	wettkampfUpperID := insertPreTag(userID, "WETTKAMPF", "custom", false, false)
	alpenID := insertPreTag(userID, "Alpen", "custom", false, false)
	intervallID := insertPreTag(userID, "Intervalltraining", "custom", false, true)
	emomTagID := insertPreTag(userID, "EMOM", "custom", false, false)

	// Activities:
	// - actID: virtual with exclude_from_heatmap=false + stale heatmap_lines/points/terra cache,
	//   AMRAP + EMOM in tags[] (EMOM has a user removal record so backfill must respect it),
	//   Intervalltraining assigned_by='auto', and lowercase 'wettkampf' variant.
	// - actBothRaceID: has BOTH 'Wettkampf' and 'wettkampf' to verify dedup consolidation.
	// - actUpperRaceID: has 'WETTKAMPF' (rewritten onto winner before retiring losing row).
	// - actRemovedRaceID: has NO race tag, only a historical removal of 'wettkampf' with a specific removed_at timestamp.
	// - actUntouchedID: non-virtual activity of another user whose heatmap/terra cache must remain intact.
	actID := uuid.NewString()
	actBothRaceID := uuid.NewString()
	actUpperRaceID := uuid.NewString()
	actRemovedRaceID := uuid.NewString()
	actUntouchedID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, is_virtual, exclude_from_heatmap, started_at)
		VALUES
			($1, $6, 'virtual-orphan', 'running', ARRAY['AMRAP','EMOM','Alpen','wettkampf']::text[], true, false, NOW()),
			($2, $6, 'both-races', 'running', ARRAY['Wettkampf','wettkampf']::text[], false, false, NOW()),
			($3, $6, 'upper-race', 'running', ARRAY['WETTKAMPF']::text[], false, false, NOW()),
			($4, $6, 'removed-race', 'running', ARRAY[]::text[], false, false, NOW()),
			($5, $7, 'outdoor-ok', 'running', ARRAY[]::text[], false, false, NOW())
	`, actID, actBothRaceID, actUpperRaceID, actRemovedRaceID, actUntouchedID, userID, untouchedUserID); err != nil {
		t.Fatalf("insert activities: %v", err)
	}

	preservedRemovedAt := time.Date(2024, 5, 1, 12, 34, 56, 0, time.UTC)

	// Junctions & removal history for consolidation + provenance tests.
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'auto') ON CONFLICT DO NOTHING`, []any{actID, intervallID}},
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual') ON CONFLICT DO NOTHING`, []any{actID, wettkampfLowerID}},
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual') ON CONFLICT DO NOTHING`, []any{actBothRaceID, wettkampfWinnerID}},
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual') ON CONFLICT DO NOTHING`, []any{actBothRaceID, wettkampfLowerID}},
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual') ON CONFLICT DO NOTHING`, []any{actUpperRaceID, wettkampfUpperID}},
		{`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, []any{actID, emomTagID}},
		{`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, []any{actUpperRaceID, wettkampfLowerID}},
		{`INSERT INTO activity_tag_removals (activity_id, tag_id, removed_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, []any{actRemovedRaceID, wettkampfLowerID, preservedRemovedAt}},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed junction/removal %q: %v", stmt.sql, err)
		}
	}

	// Seed a planned_route linked to the losing lowercase race variant.
	routeID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO planned_routes (id, user_id, name, sport_type, geometry, waypoints, segments)
		VALUES ($1, $2, 'Race Route', 'running', ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), '[]'::jsonb, '[]'::jsonb)
	`, routeID, userID); err != nil {
		t.Fatalf("insert planned_route: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO route_tags (route_id, tag_id) VALUES ($1, $2)`, routeID, wettkampfLowerID); err != nil {
		t.Fatalf("insert route_tags: %v", err)
	}

	// Seed stale heatmap_lines, heatmap_points, and terra_incognita_cache for virtual actID
	// and non-virtual actUntouchedID.
	if _, err := tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
		VALUES
			($1, $2, 'running', ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), ST_Transform(ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), 3857), CURRENT_DATE),
			($3, $4, 'running', ST_GeomFromText('LINESTRING(11 51, 11.01 51.01)', 4326), ST_Transform(ST_GeomFromText('LINESTRING(11 51, 11.01 51.01)', 4326), 3857), CURRENT_DATE)
	`, userID, actID, untouchedUserID, actUntouchedID); err != nil {
		t.Fatalf("insert heatmap_lines: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, activity_date, geom)
		VALUES
			($1, $2, 'running', CURRENT_DATE, ST_GeomFromText('POINT(10 50)', 4326)),
			($3, $4, 'running', CURRENT_DATE, ST_GeomFromText('POINT(11 51)', 4326))
	`, userID, actID, untouchedUserID, actUntouchedID); err != nil {
		t.Fatalf("insert heatmap_points: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO terra_incognita_cache (user_id, radius_m, rings, area_km2, heatmap_count)
		VALUES
			($1::text, 100, ARRAY['{}'], 1.5, 1),
			($2::text, 100, ARRAY['{}'], 2.5, 1)
	`, userID, untouchedUserID); err != nil {
		t.Fatalf("insert terra_incognita_cache: %v", err)
	}

	// Automation rules:
	// 1. frost system rule pointing to renamed Kälte tag
	// 2. indoor_sync active system rule (tests has_automation for *_sync)
	// 3. user rule with has_tag='Alpen' (must STAY name-based in 000441; UUID conversion is PR 5),
	//    branch with set_commute=true + remove_tag(wettkampfWinnerID)
	// 4. rule referencing wettkampfUpperID in add_tag (so empty shell is not deleted out from under rule)
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'Frost', true, 'frost', true, -98, '[]'::jsonb, 'and', $3::jsonb, 'on_import')
	`, uuid.NewString(), userID, `[{"action":"add_tag","params":{"tag_id":"`+kaelteID+`"}}]`); err != nil {
		t.Fatalf("insert frost rule: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'Indoor', true, 'indoor_sync', true, -100, '[]'::jsonb, 'and', '[]'::jsonb, 'on_import')
	`, uuid.NewString(), userID); err != nil {
		t.Fatalf("insert indoor_sync rule: %v", err)
	}

	userRuleID := uuid.NewString()
	branchesJSON := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_tag","op":"eq","value":"Alpen"}]}],"actions":[{"action":"set_commute","params":{"commute":true}},{"action":"remove_tag","params":{"tag_id":"` + wettkampfWinnerID + `"}}]}]`
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, condition_groups, actions, branches, trigger_event)
		VALUES ($1, $2, 'Tag Match Rule', false, true, 10,
			'[{"field":"has_tag","op":"eq","value":"Alpen"}]'::jsonb,
			'and',
			'[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":"DeletedMissingTag"}]}]'::jsonb,
			'[]'::jsonb,
			$3::jsonb,
			'on_enrichment_complete')
	`, userRuleID, userID, branchesJSON); err != nil {
		t.Fatalf("insert user rule: %v", err)
	}
	// 4. active rule referencing losing race variants across actions, branches, conditions, and condition_groups
	//    (both UUID and exact variant names) — must be rewritten to winner before losing rows are retired.
	upperRuleID := uuid.NewString()
	upperBranchesJSON := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_tag","op":"eq","value":"wettkampf"},{"field":"tags","op":"contains","value":"WETTKAMPF"}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + wettkampfUpperID + `"}}]}]`
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, condition_groups, actions, branches, trigger_event)
		VALUES ($1, $2, 'Upper Race Ref Rule', false, true, 20,
			$3::jsonb,
			'and',
			$4::jsonb,
			$5::jsonb,
			$6::jsonb,
			'on_enrichment_complete')
	`, upperRuleID, userID,
		`[{"field":"has_tag","op":"eq","value":"WETTKAMPF"}]`,
		`[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":"`+wettkampfLowerID+`"}]}]`,
		`[{"action":"add_tag","params":{"tag_id":"`+wettkampfUpperID+`"}}]`,
		upperBranchesJSON,
	); err != nil {
		t.Fatalf("insert upper race ref rule: %v", err)
	}

	// Clear app.current_user_id before running upSQL to verify the migration's own per-user FORCE RLS loop.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS context: %v", err)
	}

	// Step 2: Run 000441 upSQL.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("000441 up migration failed: %v", err)
	}

	// Verify Stage A + Stage B system_code backfill.
	checkSystemCode := func(tagID, wantCode string, wantSystem bool) {
		t.Helper()
		var gotCode *string
		var gotSystem bool
		if err := tx.QueryRow(ctx, `SELECT system_code, is_system FROM tags WHERE id = $1`, tagID).Scan(&gotCode, &gotSystem); err != nil {
			t.Fatalf("query tag %s: %v", tagID, err)
		}
		if gotSystem != wantSystem {
			t.Fatalf("tag %s is_system=%v, want %v", tagID, gotSystem, wantSystem)
		}
		gotStr := ""
		if gotCode != nil {
			gotStr = *gotCode
		}
		if gotStr != wantCode {
			t.Fatalf("tag %s system_code=%q, want %q", tagID, gotStr, wantCode)
		}
	}
	checkSystemCode(kaelteID, "frost", true)
	checkSystemCode(indoorID, "is_indoor", true)
	checkSystemCode(commuteID, "is_commute", true)
	checkSystemCode(virtualID, "is_virtual", true)
	checkSystemCode(ebikeID, "is_electric", true)
	checkSystemCode(regenID, "weather_rain", true)
	checkSystemCode(wettkampfWinnerID, "race", true)
	checkSystemCode(alpenID, "", false)

	// Verify multi-case race consolidation:
	// - All 3 race activities now link to wettkampfWinnerID (activity_count = 3).
	// - Both losing duplicate race variants ('wettkampf' and 'WETTKAMPF') are retired after rewriting rules.
	// - activities.tags deduplicates 'Wettkampf' without leaving lowercase/uppercase variants.
	// - route_tags moved to wettkampfWinnerID.
	// - activity_tag_removals from loser is NOT copied onto actUpperRaceID (already assigned winner),
	//   while actRemovedRaceID preserves its original removed_at timestamp on the winner.
	// - Race analytics filter (system_code='race') discovers all 3 consolidated race activities.
	var winnerCount int
	if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, wettkampfWinnerID).Scan(&winnerCount); err != nil {
		t.Fatalf("winner count: %v", err)
	}
	if winnerCount != 3 {
		t.Fatalf("promoted race winner activity_count = %d, want 3", winnerCount)
	}
	var lowerExists, upperExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tags WHERE id = $1)`, wettkampfLowerID).Scan(&lowerExists); err != nil {
		t.Fatalf("check lower shell: %v", err)
	}
	if lowerExists {
		t.Fatalf("duplicate race variant 'wettkampf' should have been retired")
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tags WHERE id = $1)`, wettkampfUpperID).Scan(&upperExists); err != nil {
		t.Fatalf("check upper shell: %v", err)
	}
	if upperExists {
		t.Fatalf("duplicate race variant 'WETTKAMPF' should have been retired after rewriting automation_rules")
	}
	for _, aid := range []string{actID, actBothRaceID, actUpperRaceID} {
		var tagsArr []string
		if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, aid).Scan(&tagsArr); err != nil {
			t.Fatalf("select tags for %s: %v", aid, err)
		}
		wCount := 0
		for _, tg := range tagsArr {
			if tg == "Wettkampf" {
				wCount++
			}
			if tg == "wettkampf" || tg == "WETTKAMPF" {
				t.Fatalf("activity %s still contains losing race variant %q in %v", aid, tg, tagsArr)
			}
		}
		if wCount != 1 {
			t.Fatalf("activity %s expected exactly 1 'Wettkampf' entry, got %v", aid, tagsArr)
		}
	}
	var raceAnalyticsCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activities a
		WHERE a.user_id = $1
		  AND a.id IN (
		      SELECT at_r.activity_id FROM activity_tags at_r
		      JOIN tags t_r ON at_r.tag_id = t_r.id
		      WHERE t_r.system_code = 'race' AND t_r.user_id = a.user_id AND t_r.is_system = true
		  )
	`, userID).Scan(&raceAnalyticsCount); err != nil {
		t.Fatalf("race analytics query: %v", err)
	}
	if raceAnalyticsCount != 3 {
		t.Fatalf("race analytics (is_race=true) count = %d, want 3", raceAnalyticsCount)
	}
	var routeHasWinner bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM route_tags WHERE route_id = $1 AND tag_id = $2)`, routeID, wettkampfWinnerID).Scan(&routeHasWinner); err != nil {
		t.Fatalf("check route_tags: %v", err)
	}
	if !routeHasWinner {
		t.Fatalf("planned_route tag link was not consolidated onto race winner")
	}
	var contradictoryRemoval bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`, actUpperRaceID, wettkampfWinnerID).Scan(&contradictoryRemoval); err != nil {
		t.Fatalf("check contradictory removal: %v", err)
	}
	if contradictoryRemoval {
		t.Fatalf("consolidation created contradictory activity_tag_removals row for an activity already assigned the winner")
	}
	var migratedRemovedAt time.Time
	if err := tx.QueryRow(ctx, `SELECT removed_at FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`, actRemovedRaceID, wettkampfWinnerID).Scan(&migratedRemovedAt); err != nil {
		t.Fatalf("query migrated removal timestamp: %v", err)
	}
	if !migratedRemovedAt.UTC().Equal(preservedRemovedAt) {
		t.Fatalf("migrated activity_tag_removals.removed_at = %v, want preserved %v", migratedRemovedAt.UTC(), preservedRemovedAt)
	}

	// Verify automation rule referencing losing race variants was rewritten across all JSONB columns.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS context for rule check: %v", err)
	}
	var rwConds, rwGroups, rwActions, rwBranches string
	readRaceRule := func(q pgx.Tx) {
		t.Helper()
		if err := q.QueryRow(ctx, `
			SELECT conditions::text, condition_groups::text, actions::text, branches::text
			FROM automation_rules WHERE id = $1
		`, upperRuleID).Scan(&rwConds, &rwGroups, &rwActions, &rwBranches); err != nil {
			t.Fatalf("query rewritten race rule: %v", err)
		}
	}
	readRaceRule(tx)
	for label, body := range map[string]string{
		"conditions":       rwConds,
		"condition_groups": rwGroups,
		"actions":          rwActions,
		"branches":         rwBranches,
	} {
		if strings.Contains(body, wettkampfUpperID) || strings.Contains(body, wettkampfLowerID) || strings.Contains(body, `"WETTKAMPF"`) || strings.Contains(body, `"wettkampf"`) {
			t.Fatalf("rewritten race rule %s still references losing identity: %s", label, body)
		}
	}
	if !strings.Contains(rwConds, `"Wettkampf"`) || !strings.Contains(rwGroups, wettkampfWinnerID) || !strings.Contains(rwActions, wettkampfWinnerID) || !strings.Contains(rwBranches, wettkampfWinnerID) || !strings.Contains(rwBranches, `"Wettkampf"`) {
		t.Fatalf("rewritten race rule missing winner identity: conds=%s groups=%s actions=%s branches=%s", rwConds, rwGroups, rwActions, rwBranches)
	}

	// Run the current evaluator on the actual UUID upgrade, then return to
	// the intermediate schema for the remaining consolidation checks.
	upgrade, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upgrade.Exec(ctx, readRuleTagConditionsUUIDSQL(t, ruleTagConditionsUUIDUpFile)); err != nil {
		t.Fatalf("upgrade consolidated race conditions: %v", err)
	}
	readRaceRule(upgrade)
	var tagIDs []string
	if err := upgrade.QueryRow(ctx, `
		SELECT array_agg(tag_id::text) FROM activity_tags WHERE activity_id = $1
	`, actUpperRaceID).Scan(&tagIDs); err != nil {
		t.Fatal(err)
	}
	if err := upgrade.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rewrittenRule := model.AutomationRule{
		ID:              upperRuleID,
		UserID:          userID,
		Name:            "Upper Race Ref Rule",
		IsActive:        true,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(rwConds),
		ConditionGroups: json.RawMessage(rwGroups),
		Actions:         json.RawMessage(rwActions),
		Branches:        json.RawMessage(rwBranches),
	}
	decision := rules.Decide(rewrittenRule, map[string]any{
		"tag_ids": tagIDs,
	}, true)
	if decision.Status != "matched" {
		t.Fatalf("rewritten race rule Decide status = %q (reason=%q), want matched", decision.Status, decision.Reason)
	}
	changes := rules.Apply(decision.Actions)
	if len(changes) != 1 || changes[0].Field != "add_tag" || changes[0].Value != wettkampfWinnerID {
		t.Fatalf("rewritten race rule changes = %+v, want add_tag(%s)", changes, wettkampfWinnerID)
	}
	postRuleActID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
		VALUES ($1, $2, 'post-consolidation-race', 'running', ARRAY['Wettkampf']::text[], NOW())
	`, postRuleActID, userID); err != nil {
		t.Fatalf("insert post-rule activity: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'rule')
	`, postRuleActID, changes[0].Value); err != nil {
		t.Fatalf("apply rewritten rule add_tag: %v", err)
	}
	var postRuleRaceMatch bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activities a
			WHERE a.id = $1 AND a.user_id = $2
			  AND a.id IN (
				  SELECT at_r.activity_id FROM activity_tags at_r
				  JOIN tags t_r ON at_r.tag_id = t_r.id
				  WHERE t_r.system_code = 'race' AND t_r.user_id = a.user_id AND t_r.is_system = true
			  )
		)
	`, postRuleActID, userID).Scan(&postRuleRaceMatch); err != nil {
		t.Fatalf("post-rule race analytics check: %v", err)
	}
	if !postRuleRaceMatch {
		t.Fatalf("activity tagged by rewritten rule did not match is_race=true analytics")
	}

	// Verify AMRAP materialized with automated 'enrichment' provenance; EMOM skipped because removal recorded.
	var amrapCount int
	var amrapAssignedBy string
	if err := tx.QueryRow(ctx, `
		SELECT t.activity_count, atg.assigned_by
		FROM tags t
		JOIN activity_tags atg ON atg.tag_id = t.id
		WHERE t.user_id = $1 AND t.name = 'AMRAP' AND atg.activity_id = $2
	`, userID, actID).Scan(&amrapCount, &amrapAssignedBy); err != nil {
		t.Fatalf("expected materialized AMRAP tag & junction: %v", err)
	}
	if amrapCount != 1 || amrapAssignedBy != "enrichment" {
		t.Fatalf("AMRAP count=%d assigned_by=%q, want 1/'enrichment'", amrapCount, amrapAssignedBy)
	}
	var emomLinked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`, actID, emomTagID).Scan(&emomLinked); err != nil {
		t.Fatalf("check EMOM link: %v", err)
	}
	if emomLinked {
		t.Fatalf("EMOM should not have been re-linked when activity_tag_removals record exists")
	}

	// Verify Intervalltraining normalization.
	var ivIsAuto bool
	var ivAssignedBy string
	if err := tx.QueryRow(ctx, `SELECT is_auto FROM tags WHERE id = $1`, intervallID).Scan(&ivIsAuto); err != nil {
		t.Fatalf("query Intervalltraining: %v", err)
	}
	if ivIsAuto {
		t.Fatalf("Intervalltraining is_auto = true, want false")
	}
	if err := tx.QueryRow(ctx, `SELECT assigned_by FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, actID, intervallID).Scan(&ivAssignedBy); err != nil {
		t.Fatalf("query Intervalltraining junction: %v", err)
	}
	if ivAssignedBy != "rule" {
		t.Fatalf("Intervalltraining assigned_by = %q, want 'rule'", ivAssignedBy)
	}

	// Verify is_virtual => exclude_from_heatmap backfill + heatmap/terra cache purge.
	var exclHeatmap bool
	if err := tx.QueryRow(ctx, `SELECT exclude_from_heatmap FROM activities WHERE id = $1`, actID).Scan(&exclHeatmap); err != nil {
		t.Fatalf("query exclude_from_heatmap: %v", err)
	}
	if !exclHeatmap {
		t.Fatalf("is_virtual=true activity exclude_from_heatmap = false, want true")
	}
	var staleLines, stalePoints, staleTerra int
	if err := tx.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1),
			(SELECT COUNT(*) FROM heatmap_points WHERE activity_id = $1),
			(SELECT COUNT(*) FROM terra_incognita_cache WHERE user_id = $2::text)
	`, actID, userID).Scan(&staleLines, &stalePoints, &staleTerra); err != nil {
		t.Fatalf("query stale heatmap/terra counts: %v", err)
	}
	if staleLines != 0 || stalePoints != 0 || staleTerra != 0 {
		t.Fatalf("stale virtual caches not purged: lines=%d points=%d terra=%d, want 0/0/0", staleLines, stalePoints, staleTerra)
	}
	var keptLines, keptPoints, keptTerra int
	if err := tx.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1),
			(SELECT COUNT(*) FROM heatmap_points WHERE activity_id = $1),
			(SELECT COUNT(*) FROM terra_incognita_cache WHERE user_id = $2::text)
	`, actUntouchedID, untouchedUserID).Scan(&keptLines, &keptPoints, &keptTerra); err != nil {
		t.Fatalf("query untouched heatmap/terra counts: %v", err)
	}
	if keptLines != 1 || keptPoints != 1 || keptTerra != 1 {
		t.Fatalf("unaffected user heatmap/terra caches were modified: lines=%d points=%d terra=%d, want 1/1/1", keptLines, keptPoints, keptTerra)
	}

	// Verify CHECK constraint rejects is_system IS NULL and is_system = false with non-null system_code.
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"null_is_system", `INSERT INTO tags (user_id, name, color, text_color, category, is_system, system_code) VALUES ($1, 'NullSys', '#000000', '#FFFFFF', 'custom', NULL, 'test_null_sys')`},
		{"false_is_system", `INSERT INTO tags (user_id, name, color, text_color, category, is_system, system_code) VALUES ($1, 'FalseSys', '#000000', '#FFFFFF', 'custom', false, 'test_false_sys')`},
	} {
		if _, err := tx.Exec(ctx, `SAVEPOINT sp_chk_`+tc.name); err != nil {
			t.Fatalf("savepoint %s: %v", tc.name, err)
		}
		_, err := tx.Exec(ctx, tc.sql, userID)
		if err == nil {
			t.Fatalf("CHECK constraint failed to reject %s", tc.name)
		}
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_chk_`+tc.name); err != nil {
			t.Fatalf("rollback savepoint %s: %v", tc.name, err)
		}
	}

	// Verify has_tag / tags rule conditions were NOT rewritten in 000441 (moved to PR 5).
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS context: %v", err)
	}
	var condsRaw, branchesRaw []byte
	if err := tx.QueryRow(ctx, `SELECT conditions, branches FROM automation_rules WHERE id = $1`, userRuleID).Scan(&condsRaw, &branchesRaw); err != nil {
		t.Fatalf("query user rule: %v", err)
	}
	if !strings.Contains(string(condsRaw), `"Alpen"`) || !strings.Contains(string(branchesRaw), `"Alpen"`) {
		t.Fatalf("000441 must not rewrite has_tag/tags conditions; got conds=%s branches=%s", string(condsRaw), string(branchesRaw))
	}

	// Verify has_automation recomputation (wettkampfWinnerID now has active rewritten rule).
	checkHasAuto := func(tagID string, want bool) {
		t.Helper()
		var got bool
		if err := tx.QueryRow(ctx, `SELECT has_automation FROM tags WHERE id = $1`, tagID).Scan(&got); err != nil {
			t.Fatalf("query has_automation %s: %v", tagID, err)
		}
		if got != want {
			t.Fatalf("tag %s has_automation = %v, want %v", tagID, got, want)
		}
	}
	checkHasAuto(kaelteID, true)
	checkHasAuto(indoorID, true)
	checkHasAuto(commuteID, true)
	checkHasAuto(wettkampfWinnerID, true)
	checkHasAuto(alpenID, false)
}

func TestMigration_TagSystemCodes_RaceWinnerPrefersExactNameOverDisambiguated(t *testing.T) {
	ctx, tx := beginTagSystemCodesTx(t)
	upSQL := readTagSystemCodesSQL(t, tagSystemCodesUpFile)
	downSQL := readTagSystemCodesSQL(t, tagSystemCodesDownFile)

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("initial down migration failed: %v", err)
	}
	userID := insertTagSystemCodesUserTx(t, ctx, tx, "tscwin_")

	// Seed an older disambiguated 'Wettkampf (System)' tag alongside exact 'Wettkampf'.
	var disambigID, exactID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, created_at)
		VALUES ($1, 'Wettkampf (System)', '#DC2626', '#FFFFFF', 'system', true, false, NOW() - INTERVAL '2 days')
		RETURNING id
	`, userID).Scan(&disambigID); err != nil {
		t.Fatalf("insert disambiguated race tag: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, created_at)
		VALUES ($1, 'Wettkampf', '#DC2626', '#FFFFFF', 'custom', false, false, NOW() - INTERVAL '1 day')
		RETURNING id
	`, userID).Scan(&exactID); err != nil {
		t.Fatalf("insert exact Wettkampf tag: %v", err)
	}

	activityID, ruleID := uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tags (user_id, name, category, is_system)
		VALUES ($1, 'Wettkampf (race)', 'custom', false)
	`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
		VALUES ($1, $2, 'Race', 'running', ARRAY['Wettkampf (System)'], NOW())
	`, activityID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')
	`, activityID, disambigID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'Race rule', false, true, 1,
		        '[{"field":"has_tag","op":"eq","value":"Wettkampf (System)"}]', 'and', $3::jsonb, 'on_enrichment_complete')
	`, ruleID, userID, `[{"action":"add_tag","params":{"tag_id":"`+disambigID+`"}}]`); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("000441 up migration failed: %v", err)
	}

	var consolidated, retired, customIntact bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM tags t
			JOIN activity_tags atg ON atg.tag_id = t.id
			JOIN activities a ON a.id = atg.activity_id
			WHERE t.id = $1 AND t.system_code = 'race' AND t.activity_count = 1
			  AND a.id = $2 AND a.tags = ARRAY['Wettkampf'] AND atg.assigned_by = 'manual'
		), NOT EXISTS (SELECT 1 FROM tags WHERE id = $3),
		EXISTS (SELECT 1 FROM tags WHERE user_id = $4 AND name = 'Wettkampf (race)' AND NOT is_system AND system_code IS NULL)
	`, exactID, activityID, disambigID, userID).Scan(&consolidated, &retired, &customIntact); err != nil {
		t.Fatal(err)
	}
	if !consolidated || !retired || !customIntact {
		t.Fatalf("race tag consolidated=%v, old system tag retired=%v, unrelated custom tag intact=%v", consolidated, retired, customIntact)
	}
	var condition, action string
	if err := tx.QueryRow(ctx, `
		SELECT conditions #>> '{0,value}', actions #>> '{0,params,tag_id}'
		FROM automation_rules WHERE id = $1
	`, ruleID).Scan(&condition, &action); err != nil {
		t.Fatal(err)
	}
	if condition != "Wettkampf" || action != exactID {
		t.Fatalf("race rule still points to a different tag: condition=%q, action=%q", condition, action)
	}
}

func TestMigration_TagSystemCodes_NoBypassRLSUpDownUp(t *testing.T) {
	ctx, tx := beginTagSystemCodesTx(t)
	upSQL := readTagSystemCodesSQL(t, tagSystemCodesUpFile)
	downSQL := readTagSystemCodesSQL(t, tagSystemCodesDownFile)

	// Start at schema 440 (pre-000441) with untouched legacy fixtures before switching
	// to the restricted NOSUPERUSER NOBYPASSRLS role.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("rewind to schema 440 failed: %v", err)
	}

	userID := insertTagSystemCodesUserTx(t, ctx, tx, "tscrls_")
	// Seed user with elevated system_artifacts_version to verify DOWN resets it.
	if _, err := tx.Exec(ctx, `UPDATE users SET system_artifacts_version = 2 WHERE id = $1`, userID); err != nil {
		t.Fatalf("set system_artifacts_version: %v", err)
	}

	// Seed legacy schema-440 custom tags occupying default names + pre-existing
	// disambiguated system tags + multi-case race variants + automation rule
	// referencing a deleted tag UUID and a losing race variant.
	var customPendelnID, customRegenID, customLiftID, customBergID string
	for _, tc := range []struct {
		name string
		dest *string
	}{
		{"Pendeln", &customPendelnID},
		{"Regen", &customRegenID},
		{"Lift", &customLiftID},
		{"Berg", &customBergID},
	} {
		if err := tx.QueryRow(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
			VALUES ($1, $2, '#112233', '#FFFFFF', 'custom', false, false)
			RETURNING id
		`, userID, tc.name).Scan(tc.dest); err != nil {
			t.Fatalf("insert custom %s: %v", tc.name, err)
		}
	}

	var sysPendelnID, sysRegenID, sysLiftID, sysRaceID, loserRaceID string
	for _, tc := range []struct {
		name     string
		category string
		isSystem bool
		dest     *string
	}{
		{"Pendeln (System)", "system", true, &sysPendelnID},
		{"Regen (weather_rain)", "weather", true, &sysRegenID},
		{"Lift (lift-1)", "system", true, &sysLiftID},
		{"Wettkampf (System)", "system", true, &sysRaceID},
		{"wettkampf", "custom", false, &loserRaceID},
	} {
		if err := tx.QueryRow(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
			VALUES ($1, $2, '#EF4444', '#FFFFFF', $3, $4, false)
			RETURNING id
		`, userID, tc.name, tc.category, tc.isSystem).Scan(tc.dest); err != nil {
			t.Fatalf("insert legacy tag %s: %v", tc.name, err)
		}
	}

	raceActID := uuid.NewString()
	removedRaceActID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
		VALUES
			($1, $3, 'rls-race', 'running', ARRAY['wettkampf']::text[], NOW()),
			($2, $3, 'rls-removed-race', 'running', ARRAY[]::text[], NOW())
	`, raceActID, removedRaceActID, userID); err != nil {
		t.Fatalf("insert race activities: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		VALUES ($1, $2, 'manual')
	`, raceActID, loserRaceID); err != nil {
		t.Fatalf("link lowercase race tag: %v", err)
	}
	legacyRemovedAt := time.Date(2024, 3, 15, 8, 20, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tag_removals (activity_id, tag_id, removed_at)
		VALUES ($1, $2, $3)
	`, removedRaceActID, loserRaceID, legacyRemovedAt); err != nil {
		t.Fatalf("insert legacy removal: %v", err)
	}

	// Automation rules under FORCE RLS:
	// 1. rule with a deleted tag UUID + active add_tag for Berg
	// 2. rule referencing losing race variant by UUID and exact name
	deletedUUID := strings.ToLower(uuid.NewString())
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS: %v", err)
	}
	ruleID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'RLS Rule', false, true, 10, $3::jsonb, 'and', $4::jsonb, 'on_enrichment_complete')
	`, ruleID, userID,
		`[{"field":"has_tag","op":"eq","value":"`+deletedUUID+`"}]`,
		`[{"action":"add_tag","params":{"tag_id":"`+strings.ToLower(customBergID)+`"}},{"action":"remove_tag","params":{"tag_id":"`+deletedUUID+`"}}]`,
	); err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	raceRuleID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'RLS Race Rule', false, true, 15, $3::jsonb, 'and', $4::jsonb, 'on_enrichment_complete')
	`, raceRuleID, userID,
		`[{"field":"has_tag","op":"eq","value":"wettkampf"}]`,
		`[{"action":"add_tag","params":{"tag_id":"`+loserRaceID+`"}}]`,
	); err != nil {
		t.Fatalf("insert race rule: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS: %v", err)
	}

	// Create a NOSUPERUSER NOBYPASSRLS role owning all relevant tables and schema-440 functions
	// inside this rolled-back TX so DDL runs while FORCE RLS on automation_rules is strictly enforced.
	roleName := "tsc_nobypass_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := tx.Exec(ctx, `CREATE ROLE `+roleName+` NOLOGIN NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatalf("create role: %v", err)
	}
	for _, stmt := range []string{
		`GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO ` + roleName,
		`GRANT ALL ON SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL TABLES IN SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO ` + roleName,
		`ALTER TABLE users OWNER TO ` + roleName,
		`ALTER TABLE tags OWNER TO ` + roleName,
		`ALTER TABLE activities OWNER TO ` + roleName,
		`ALTER TABLE activity_tags OWNER TO ` + roleName,
		`ALTER TABLE activity_tag_removals OWNER TO ` + roleName,
		`ALTER TABLE route_tags OWNER TO ` + roleName,
		`ALTER TABLE tag_zones OWNER TO ` + roleName,
		`ALTER TABLE heatmap_lines OWNER TO ` + roleName,
		`ALTER TABLE heatmap_points OWNER TO ` + roleName,
		`ALTER TABLE terra_incognita_cache OWNER TO ` + roleName,
		`ALTER TABLE automation_rules OWNER TO ` + roleName,
		`ALTER FUNCTION trg_update_tag_activity_count() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_system_flags_and_tags() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_system_flags_and_tags_insert_junction() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_virtual_tag() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_virtual_tag_insert() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_virtual_tag_insert_junction() OWNER TO ` + roleName,
		`ALTER FUNCTION prevent_virtual_tag_removal() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_system_modifier_tags_on_junction_delete() OWNER TO ` + roleName,
		`ALTER FUNCTION sync_system_tag_rename_into_activities_tags() OWNER TO ` + roleName,
		`ALTER FUNCTION skadia_resync_system_modifier_tags(UUID[]) OWNER TO ` + roleName,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant/owner %q: %v", stmt, err)
		}
	}

	if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+roleName); err != nil {
		t.Fatalf("set local role: %v", err)
	}

	assertUpState := func(phase string) {
		t.Helper()
		for _, tc := range []struct {
			id         string
			wantCode   string
			wantSystem bool
		}{
			{sysPendelnID, "is_commute", true},
			{sysRegenID, "weather_rain", true},
			{sysLiftID, "lift", true},
			{sysRaceID, "race", true},
			{customPendelnID, "", false},
			{customRegenID, "", false},
			{customLiftID, "", false},
		} {
			var gotCode *string
			var gotSys bool
			if err := tx.QueryRow(ctx, `SELECT system_code, is_system FROM tags WHERE id = $1`, tc.id).Scan(&gotCode, &gotSys); err != nil {
				t.Fatalf("%s: read tag %s: %v", phase, tc.id, err)
			}
			gotStr := ""
			if gotCode != nil {
				gotStr = *gotCode
			}
			if gotStr != tc.wantCode || gotSys != tc.wantSystem {
				t.Fatalf("%s: tag %s: system_code=%q is_system=%v, want %q/%v", phase, tc.id, gotStr, gotSys, tc.wantCode, tc.wantSystem)
			}
		}

		var raceWinnerLinked, loserStillExists bool
		if err := tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
				EXISTS (SELECT 1 FROM tags WHERE id = $3)
		`, raceActID, sysRaceID, loserRaceID).Scan(&raceWinnerLinked, &loserStillExists); err != nil {
			t.Fatalf("%s: verify race consolidation under NOBYPASSRLS: %v", phase, err)
		}
		if !raceWinnerLinked || loserStillExists {
			t.Fatalf("%s: race consolidation under NOBYPASSRLS failed: linked=%v loserExists=%v", phase, raceWinnerLinked, loserStillExists)
		}

		var gotRemovedAt time.Time
		if err := tx.QueryRow(ctx, `SELECT removed_at FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`, removedRaceActID, sysRaceID).Scan(&gotRemovedAt); err != nil {
			t.Fatalf("%s: query preserved removal timestamp: %v", phase, err)
		}
		if !gotRemovedAt.UTC().Equal(legacyRemovedAt) {
			t.Fatalf("%s: preserved removal timestamp = %v, want %v", phase, gotRemovedAt.UTC(), legacyRemovedAt)
		}

		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			t.Fatalf("%s: set RLS: %v", phase, err)
		}
		var condsAfter, raceRuleConds, raceRuleActions string
		if err := tx.QueryRow(ctx, `SELECT conditions::text FROM automation_rules WHERE id = $1`, ruleID).Scan(&condsAfter); err != nil {
			t.Fatalf("%s: read rule: %v", phase, err)
		}
		if !strings.Contains(condsAfter, deletedUUID) {
			t.Fatalf("%s: deleted tag UUID lost: %s", phase, condsAfter)
		}
		if err := tx.QueryRow(ctx, `SELECT conditions::text, actions::text FROM automation_rules WHERE id = $1`, raceRuleID).Scan(&raceRuleConds, &raceRuleActions); err != nil {
			t.Fatalf("%s: read race rule: %v", phase, err)
		}
		if !strings.Contains(raceRuleConds, `"Wettkampf (System)"`) || !strings.Contains(raceRuleActions, sysRaceID) {
			t.Fatalf("%s: race rule not rewritten to winner: conds=%s actions=%s", phase, raceRuleConds, raceRuleActions)
		}
		var bergHasAuto, raceHasAuto bool
		if err := tx.QueryRow(ctx, `SELECT has_automation FROM tags WHERE id = $1`, customBergID).Scan(&bergHasAuto); err != nil {
			t.Fatalf("%s: read berg has_automation: %v", phase, err)
		}
		if err := tx.QueryRow(ctx, `SELECT has_automation FROM tags WHERE id = $1`, sysRaceID).Scan(&raceHasAuto); err != nil {
			t.Fatalf("%s: read race has_automation: %v", phase, err)
		}
		if !bergHasAuto || !raceHasAuto {
			t.Fatalf("%s: expected has_automation=true on Berg (%v) and race winner (%v)", phase, bergHasAuto, raceHasAuto)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
			t.Fatalf("%s: clear RLS: %v", phase, err)
		}
	}

	// Step 1: Initial Up(441) from untouched legacy schema-440 fixtures under NOBYPASSRLS.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("initial upSQL under NOBYPASSRLS failed: %v", err)
	}
	assertUpState("initial Up(441)")

	// Step 2: Down(440) under NOBYPASSRLS and verify intermediate rollback state.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("downSQL under NOBYPASSRLS failed: %v", err)
	}

	var hasCol, hasIdx, hasHelper, hasUnifiedAfter, hasLegacyVirtual bool
	if err := tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='tags' AND column_name='system_code'),
			EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname='public' AND indexname='idx_tags_user_system_code'),
			EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND p.proname='skadia_ensure_system_tag'),
			EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='public.activities'::regclass AND tgname='trg_sync_system_modifier_junctions'),
			EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='public.activities'::regclass AND tgname='trg_sync_virtual_tag')
	`).Scan(&hasCol, &hasIdx, &hasHelper, &hasUnifiedAfter, &hasLegacyVirtual); err != nil {
		t.Fatalf("inspect intermediate rollback state: %v", err)
	}
	if hasCol || hasIdx || hasHelper || hasUnifiedAfter || !hasLegacyVirtual {
		t.Fatalf("intermediate rollback state invalid: col=%v idx=%v helper=%v unifiedAfter=%v legacyVirtual=%v",
			hasCol, hasIdx, hasHelper, hasUnifiedAfter, hasLegacyVirtual)
	}

	var versionAfterDown int
	if err := tx.QueryRow(ctx, `SELECT system_artifacts_version FROM users WHERE id = $1`, userID).Scan(&versionAfterDown); err != nil {
		t.Fatalf("read system_artifacts_version after down: %v", err)
	}
	if versionAfterDown != 0 {
		t.Fatalf("system_artifacts_version after down = %d, want 0 so sweep re-runs", versionAfterDown)
	}

	// Verify deleted tag UUID in automation_rules survived DOWN untouched.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS after down: %v", err)
	}
	var condsAfterDown, actionsAfterDown string
	if err := tx.QueryRow(ctx, `SELECT conditions::text, actions::text FROM automation_rules WHERE id = $1`, ruleID).Scan(&condsAfterDown, &actionsAfterDown); err != nil {
		t.Fatalf("read rule after down: %v", err)
	}
	if !strings.Contains(condsAfterDown, deletedUUID) || !strings.Contains(actionsAfterDown, deletedUUID) {
		t.Fatalf("deleted tag UUID lost during down: conds=%s actions=%s", condsAfterDown, actionsAfterDown)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS before re-up: %v", err)
	}

	// Step 3: Re-Up(441) under NOBYPASSRLS.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-upSQL under NOBYPASSRLS failed: %v", err)
	}
	assertUpState("re-Up(441)")

	var versionAfterReUp int
	if err := tx.QueryRow(ctx, `SELECT system_artifacts_version FROM users WHERE id = $1`, userID).Scan(&versionAfterReUp); err != nil {
		t.Fatalf("read system_artifacts_version after re-up: %v", err)
	}
	if versionAfterReUp != 0 {
		t.Fatalf("system_artifacts_version after re-up = %d, want 0", versionAfterReUp)
	}
}

func TestMigration_TagSystemCodes_UnifiedModifierTriggersAndVirtualToggle(t *testing.T) {
	ctx, tx := beginTagSystemCodesTx(t)
	userID := insertTagSystemCodesUserTx(t, ctx, tx, "tsctrig_")

	tagIDs := map[string]string{}
	for _, spec := range []struct{ code, name string }{
		{"is_indoor", "Indoor"},
		{"is_commute", "Pendeln"},
		{"is_virtual", "virtuell"},
		{"is_electric", "E-Bike"},
	} {
		var id string
		if err := tx.QueryRow(ctx, `
			SELECT skadia_ensure_system_tag($1, $2, $3, '#6366F1', '#FFFFFF', 'system', '')
		`, userID, spec.code, spec.name).Scan(&id); err != nil {
			t.Fatalf("ensure system tag %s: %v", spec.code, err)
		}
		tagIDs[spec.code] = id
	}

	// Anti-hijacking check: pre-existing custom tag named "Lift" must NOT be hijacked.
	var customLiftID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'Lift', '#111111', '#FFFFFF', 'custom', false, false)
		RETURNING id
	`, userID).Scan(&customLiftID); err != nil {
		t.Fatalf("insert custom Lift tag: %v", err)
	}
	var sysLiftID string
	if err := tx.QueryRow(ctx, `
		SELECT skadia_ensure_system_tag($1, 'lift', 'Lift', '#6366F1', '#FFFFFF', 'system', '')
	`, userID).Scan(&sysLiftID); err != nil {
		t.Fatalf("ensure lift system tag: %v", err)
	}
	if sysLiftID == customLiftID {
		t.Fatalf("skadia_ensure_system_tag hijacked custom Lift tag")
	}

	actID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, is_virtual, exclude_from_heatmap, started_at)
		VALUES ($1, $2, 'virtual toggle', 'cycling', ARRAY[]::text[], false, false, NOW())
	`, actID, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	// 1. Flag toggle: is_virtual false -> true -> false MUST succeed and enforce exclude_from_heatmap=true.
	if _, err := tx.Exec(ctx, `UPDATE activities SET is_virtual = true, exclude_from_heatmap = false WHERE id = $1`, actID); err != nil {
		t.Fatalf("set is_virtual=true: %v", err)
	}
	var excl bool
	var tagsArr []string
	if err := tx.QueryRow(ctx, `SELECT exclude_from_heatmap, tags FROM activities WHERE id = $1`, actID).Scan(&excl, &tagsArr); err != nil {
		t.Fatalf("select after is_virtual=true: %v", err)
	}
	if !excl || !slices.Contains(tagsArr, "virtuell") {
		t.Fatalf("after is_virtual=true: excl=%v tags=%v, want excl=true and virtuell", excl, tagsArr)
	}
	var vCount int
	if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, tagIDs["is_virtual"]).Scan(&vCount); err != nil {
		t.Fatalf("virtual count: %v", err)
	}
	if vCount != 1 {
		t.Fatalf("virtual activity_count = %d, want 1", vCount)
	}

	// Direct DELETE from activity_tags while is_virtual=true MUST fail with an English diagnostic.
	if _, err := tx.Exec(ctx, `SAVEPOINT sp_del_virt`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, delErr := tx.Exec(ctx, `DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, actID, tagIDs["is_virtual"])
	if delErr == nil {
		t.Fatalf("expected direct DELETE of virtual junction while is_virtual=true to fail")
	}
	if !strings.Contains(delErr.Error(), "virtual system tag cannot be removed from virtual activities") {
		t.Fatalf("expected English virtual tag removal diagnostic, got: %v", delErr)
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_del_virt`); err != nil {
		t.Fatalf("rollback savepoint: %v", err)
	}

	// Toggle is_virtual true -> false without tripping prevent_virtual_tag_removal.
	if _, err := tx.Exec(ctx, `UPDATE activities SET is_virtual = false WHERE id = $1`, actID); err != nil {
		t.Fatalf("set is_virtual=false failed: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, actID).Scan(&tagsArr); err != nil {
		t.Fatalf("select tags: %v", err)
	}
	if slices.Contains(tagsArr, "virtuell") {
		t.Fatalf("expected virtuell removed from tags[], got %v", tagsArr)
	}
	if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, tagIDs["is_virtual"]).Scan(&vCount); err != nil {
		t.Fatalf("virtual count after false: %v", err)
	}
	if vCount != 0 {
		t.Fatalf("virtual activity_count = %d, want 0", vCount)
	}

	// 2. Direction A (UPDATE activities SET tags = ...) for ALL 4 modifiers.
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		SET tags = ARRAY['Indoor','Pendeln','virtuell','E-Bike']::text[]
		WHERE id = $1
	`, actID); err != nil {
		t.Fatalf("direction A add all 4: %v", err)
	}
	var isIn, isCom, isVirt, isElec bool
	if err := tx.QueryRow(ctx, `
		SELECT is_indoor, is_commute, is_virtual, is_electric, exclude_from_heatmap
		FROM activities WHERE id = $1
	`, actID).Scan(&isIn, &isCom, &isVirt, &isElec, &excl); err != nil {
		t.Fatalf("select flags after dir A add: %v", err)
	}
	if !isIn || !isCom || !isVirt || !isElec || !excl {
		t.Fatalf("after dir A add: indoor=%v commute=%v virtual=%v electric=%v excl=%v", isIn, isCom, isVirt, isElec, excl)
	}
	for code, tid := range tagIDs {
		var linkCnt, tagCnt int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, actID, tid).Scan(&linkCnt); err != nil {
			t.Fatalf("count junction %s: %v", code, err)
		}
		if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, tid).Scan(&tagCnt); err != nil {
			t.Fatalf("count tag %s: %v", code, err)
		}
		if linkCnt != 1 || tagCnt != 1 {
			t.Fatalf("modifier %s after dir A add: linkCnt=%d tagCnt=%d, want 1/1", code, linkCnt, tagCnt)
		}
	}

	// Direction A removal of all 4 (including virtuell).
	if _, err := tx.Exec(ctx, `UPDATE activities SET tags = ARRAY[]::text[] WHERE id = $1`, actID); err != nil {
		t.Fatalf("direction A remove all 4: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT is_indoor, is_commute, is_virtual, is_electric
		FROM activities WHERE id = $1
	`, actID).Scan(&isIn, &isCom, &isVirt, &isElec); err != nil {
		t.Fatalf("select flags after dir A remove: %v", err)
	}
	if isIn || isCom || isVirt || isElec {
		t.Fatalf("after dir A remove: indoor=%v commute=%v virtual=%v electric=%v, want all false", isIn, isCom, isVirt, isElec)
	}
	for code, tid := range tagIDs {
		var linkCnt, tagCnt int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, actID, tid).Scan(&linkCnt); err != nil {
			t.Fatalf("count junction %s: %v", code, err)
		}
		if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, tid).Scan(&tagCnt); err != nil {
			t.Fatalf("count tag %s: %v", code, err)
		}
		if linkCnt != 0 || tagCnt != 0 {
			t.Fatalf("modifier %s after dir A remove: linkCnt=%d tagCnt=%d, want 0/0", code, linkCnt, tagCnt)
		}
	}

	// 3. Duplicate-safe custom tag rename propagation.
	var customID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'OldName', '#AABBCC', '#FFFFFF', 'custom', false, false)
		RETURNING id
	`, userID).Scan(&customID); err != nil {
		t.Fatalf("insert custom tag: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET tags = ARRAY['OldName','NewName']::text[] WHERE id = $1`, actID); err != nil {
		t.Fatalf("seed tags with pre-existing NewName: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE tags SET name = 'NewName' WHERE id = $1`, customID); err != nil {
		t.Fatalf("rename custom tag: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, actID).Scan(&tagsArr); err != nil {
		t.Fatalf("select tags after rename: %v", err)
	}
	if len(tagsArr) != 1 || tagsArr[0] != "NewName" {
		t.Fatalf("duplicate-safe rename expected [NewName], got %v", tagsArr)
	}
}

// TestMigration_TagSystemCodes_ConcurrentModifierWritesNoDeadlock verifies:
//  1. Unrelated activity updates acquire ZERO locks on modifier system tags.
//  2. Concurrent multi-statement modifier updates across distinct activities of the
//     same user never deadlock (no FOR SHARE -> FOR UPDATE upgrade).
//  3. Direct modifier deletes fail with a retryable error if a writer holds the
//     parent or a different modifier tag, then converge on retry.
func TestMigration_TagSystemCodes_ConcurrentModifierWritesNoDeadlock(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	userID := uuid.NewString()
	short := userID[:8]
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "tscconc_"+short, "tscconc_"+short+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	tagIDs := map[string]string{}
	for _, spec := range []struct{ code, name string }{
		{"is_indoor", "Indoor"},
		{"is_commute", "Pendeln"},
		{"is_virtual", "virtuell"},
		{"is_electric", "E-Bike"},
	} {
		var id string
		if err := pool.QueryRow(ctx, `
			SELECT skadia_ensure_system_tag($1, $2, $3, '#6366F1', '#FFFFFF', 'system', '')
		`, userID, spec.code, spec.name).Scan(&id); err != nil {
			t.Fatalf("ensure system tag %s: %v", spec.code, err)
		}
		tagIDs[spec.code] = id
	}

	act1, act2, act3 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, is_indoor, is_electric, started_at)
		VALUES
			($1, $4, 'act1', 'cycling', ARRAY[]::text[], false, false, NOW()),
			($2, $4, 'act2', 'cycling', ARRAY[]::text[], false, false, NOW()),
			($3, $4, 'act3', 'cycling', ARRAY[]::text[], false, false, NOW())
	`, act1, act2, act3, userID); err != nil {
		t.Fatalf("insert activities: %v", err)
	}

	// 1. Hold FOR UPDATE on all 4 modifier tags in txHold, then run an unrelated
	//    UPDATE on act3 with a tight lock_timeout. Because BEFORE/AFTER triggers
	//    do not lock modifier tags on unrelated updates, this must succeed immediately.
	txHold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txHold: %v", err)
	}
	if _, err := txHold.Exec(ctx, `
		SELECT 1 FROM tags
		WHERE user_id = $1 AND system_code IN ('is_indoor','is_commute','is_virtual','is_electric')
		ORDER BY id FOR UPDATE
	`, userID); err != nil {
		_ = txHold.Rollback(ctx)
		t.Fatalf("lock modifier tags in txHold: %v", err)
	}
	txUnrelated, err := pool.Begin(ctx)
	if err != nil {
		_ = txHold.Rollback(ctx)
		t.Fatalf("begin txUnrelated: %v", err)
	}
	if _, err := txUnrelated.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
		_ = txUnrelated.Rollback(ctx)
		_ = txHold.Rollback(ctx)
		t.Fatalf("set lock_timeout: %v", err)
	}
	if _, err := txUnrelated.Exec(ctx, `UPDATE activities SET title = 'unrelated-update' WHERE id = $1`, act3); err != nil {
		_ = txUnrelated.Rollback(ctx)
		_ = txHold.Rollback(ctx)
		t.Fatalf("unrelated activity update blocked on modifier tag locks: %v", err)
	}
	if err := txUnrelated.Commit(ctx); err != nil {
		_ = txHold.Rollback(ctx)
		t.Fatalf("commit txUnrelated: %v", err)
	}
	_ = txHold.Rollback(ctx)

	// A direct DELETE starts with a junction row lock. Exercise both conflicts
	// deterministically, including the case where the count trigger would have
	// locked the higher UUID before the modifier trigger requested the lower one.
	if _, err := pool.Exec(ctx, `UPDATE activities SET is_indoor = true, is_electric = true WHERE id = $1`, act3); err != nil {
		t.Fatal(err)
	}
	low, high := tagIDs["is_indoor"], tagIDs["is_electric"]
	if low > high {
		low, high = high, low
	}
	const directDelete = `DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`
	for _, conflict := range []struct{ name, lock, id string }{
		{"parent", `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, act3},
		{"other modifier", `SELECT 1 FROM tags WHERE id = $1 FOR NO KEY UPDATE`, low},
	} {
		t.Run(conflict.name, func(t *testing.T) {
			writer, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(ctx)
			var locked int
			if err := writer.QueryRow(ctx, conflict.lock, conflict.id).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			deleter, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer deleter.Rollback(ctx)
			if _, err := deleter.Exec(ctx, `SET LOCAL statement_timeout = '2s'`); err != nil {
				t.Fatal(err)
			}
			_, err = deleter.Exec(ctx, directDelete, act3, high)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "40001" {
				t.Fatalf("direct delete under %s lock: got %v, want serialization failure", conflict.name, err)
			}
		})
	}
	if ct, err := pool.Exec(ctx, directDelete, act3, high); err != nil || ct.RowsAffected() != 1 {
		t.Fatalf("retry direct delete: rows=%d, err=%v", ct.RowsAffected(), err)
	}
	var consistent bool
	if err := pool.QueryRow(ctx, `
		SELECT a.tags = ARRAY[t.name] AND a.is_indoor = (t.system_code = 'is_indoor')
		   AND a.is_electric = (t.system_code = 'is_electric')
		FROM activities a JOIN activity_tags atg ON atg.activity_id = a.id JOIN tags t ON t.id = atg.tag_id
		WHERE a.id = $1 AND t.id = $2
	`, act3, low).Scan(&consistent); err != nil || !consistent {
		t.Fatalf("inconsistent flags or tag names after retry: consistent=%v, err=%v", consistent, err)
	}

	// 2. Concurrent multi-statement modifier updates across distinct activities +
	//    concurrent resync + concurrent tag rename.
	const iterations = 25
	for i := range iterations {
		start := make(chan struct{})
		errc := make(chan error, 4)
		var wg sync.WaitGroup

		// Worker 1: flip is_indoor then is_electric on act1.
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `UPDATE activities SET is_indoor = NOT COALESCE(is_indoor, false) WHERE id = $1`, act1); err != nil {
				errc <- err
				return
			}
			if _, err := tx.Exec(ctx, `UPDATE activities SET is_electric = NOT COALESCE(is_electric, false) WHERE id = $1`, act1); err != nil {
				errc <- err
				return
			}
			errc <- tx.Commit(ctx)
		})

		// Worker 2: flip is_electric then is_indoor on act2.
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `UPDATE activities SET is_electric = NOT COALESCE(is_electric, false) WHERE id = $1`, act2); err != nil {
				errc <- err
				return
			}
			if _, err := tx.Exec(ctx, `UPDATE activities SET is_indoor = NOT COALESCE(is_indoor, false) WHERE id = $1`, act2); err != nil {
				errc <- err
				return
			}
			errc <- tx.Commit(ctx)
		})

		// Worker 3: resync on both act1 & act2.
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SELECT * FROM skadia_resync_system_modifier_tags($1::uuid[])`, []string{act2, act1}); err != nil {
				errc <- err
				return
			}
			errc <- tx.Commit(ctx)
		})

		// Worker 4: rename Indoor tag back and forth (BEFORE UPDATE OF name locks activities before tags).
		newName := "Indoor"
		if i%2 == 0 {
			newName = "Hallensport"
		}
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `UPDATE tags SET name = $1 WHERE id = $2`, newName, tagIDs["is_indoor"]); err != nil {
				errc <- err
				return
			}
			errc <- tx.Commit(ctx)
		})

		close(start)
		wg.Wait()
		close(errc)
		for err := range errc {
			if err != nil {
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
					t.Fatalf("iteration %d concurrent modifier/resync/rename failed: %v (detail=%s where=%s)", i, err, pgErr.Detail, pgErr.Where)
				}
				t.Fatalf("iteration %d concurrent modifier/resync/rename failed (deadlock or error): %v", i, err)
			}
		}
	}

	// Verify final activity_count matches actual activity_tags count for every modifier tag.
	for code, tid := range tagIDs {
		var stored, actual int
		if err := pool.QueryRow(ctx, `
			SELECT t.activity_count, (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = t.id)
			FROM tags t WHERE t.id = $1
		`, tid).Scan(&stored, &actual); err != nil {
			t.Fatalf("verify count %s: %v", code, err)
		}
		if stored != actual {
			t.Fatalf("modifier %s count drift after concurrent writes: stored=%d actual=%d", code, stored, actual)
		}
	}
}

// TestMigration_TagSystemCodes_ConcurrentActivityCountAccuracy verifies that
// concurrent INSERT, DELETE, and UPDATE OF tag_id (reassignment) on ordinary
// custom tags maintain exact activity_count with zero snapshot-race drift and
// zero deadlocks.
func TestMigration_TagSystemCodes_ConcurrentActivityCountAccuracy(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	userID := uuid.NewString()
	short := userID[:8]
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "tsccnt_"+short, "tsccnt_"+short+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	var tagA, tagB string
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'CustomCountA', '#112233', '#FFFFFF', 'custom', false, false)
		RETURNING id
	`, userID).Scan(&tagA); err != nil {
		t.Fatalf("insert tagA: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'CustomCountB', '#445566', '#FFFFFF', 'custom', false, false)
		RETURNING id
	`, userID).Scan(&tagB); err != nil {
		t.Fatalf("insert tagB: %v", err)
	}

	const nActivities = 16
	actIDs := make([]string, nActivities)
	for i := range nActivities {
		actIDs[i] = uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
			VALUES ($1, $2, 'cnt-act', 'running', ARRAY[]::text[], NOW())
		`, actIDs[i], userID); err != nil {
			t.Fatalf("insert activity %d: %v", i, err)
		}
	}

	assertExactCounts := func(phase string, wantA, wantB int) {
		t.Helper()
		for _, tc := range []struct {
			name, id string
			want     int
		}{
			{"tagA", tagA, wantA},
			{"tagB", tagB, wantB},
		} {
			var stored, actual int
			if err := pool.QueryRow(ctx, `
				SELECT t.activity_count, (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = t.id)
				FROM tags t WHERE t.id = $1
			`, tc.id).Scan(&stored, &actual); err != nil {
				t.Fatalf("%s query %s: %v", phase, tc.name, err)
			}
			if stored != tc.want || actual != tc.want {
				t.Fatalf("%s %s count mismatch: stored=%d actual=%d want=%d", phase, tc.name, stored, actual, tc.want)
			}
		}
	}

	// Phase 1: Concurrent INSERTs onto tagA (first half) and tagB (second half).
	start := make(chan struct{})
	errc := make(chan error, nActivities)
	var wg sync.WaitGroup
	for i := range nActivities {
		actID := actIDs[i]
		targetTag := tagA
		if i >= nActivities/2 {
			targetTag = tagB
		}
		wg.Go(func() {
			<-start
			_, err := pool.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, actID, targetTag)
			errc <- err
		})
	}
	close(start)
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatalf("concurrent insert failed: %v", err)
		}
	}
	assertExactCounts("after concurrent INSERT", nActivities/2, nActivities/2)

	// Phase 2: Concurrent opposing UPDATE OF tag_id reassignments (tagA -> tagB and tagB -> tagA).
	start = make(chan struct{})
	errc = make(chan error, nActivities)
	for i := range nActivities {
		actID := actIDs[i]
		fromTag, toTag := tagA, tagB
		if i >= nActivities/2 {
			fromTag, toTag = tagB, tagA
		}
		wg.Go(func() {
			<-start
			_, err := pool.Exec(ctx, `UPDATE activity_tags SET tag_id = $1 WHERE activity_id = $2 AND tag_id = $3`, toTag, actID, fromTag)
			errc <- err
		})
	}
	close(start)
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatalf("concurrent reassignment failed: %v", err)
		}
	}
	assertExactCounts("after concurrent UPDATE OF tag_id", nActivities/2, nActivities/2)

	// Phase 3: Concurrent DELETEs of half of each tag's links.
	start = make(chan struct{})
	errc = make(chan error, nActivities/2)
	for i := range nActivities {
		if i%2 != 0 {
			continue
		}
		actID := actIDs[i]
		wg.Go(func() {
			<-start
			_, err := pool.Exec(ctx, `DELETE FROM activity_tags WHERE activity_id = $1`, actID)
			errc <- err
		})
	}
	close(start)
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatalf("concurrent delete failed: %v", err)
		}
	}
	assertExactCounts("after concurrent DELETE", nActivities/4, nActivities/4)
}
