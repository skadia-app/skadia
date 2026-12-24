package automation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A rule that names a segment of somebody else keeps running and can be saved
// again while that account is marked as deleted, because the efforts there are
// still stored. A new reference to the segment is refused like one to a
// segment that does not exist.
func TestRuleOnSegmentOfDeletedAccount(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner, rider := insertAutomationTestUser(t, db, ctx), insertAutomationTestUser(t, db, ctx)
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE user_id = ANY($1)`, `DELETE FROM segments WHERE created_by = ANY($1)`, `DELETE FROM users WHERE id = ANY($1)`} {
			if _, err := db.Pool.Exec(context.Background(), sql, []string{owner, rider}); err != nil {
				t.Error(err)
			}
		}
	})
	segment := func(visibility string) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test climb', 'bike', 'standard', $3)`, id, owner, visibility)
		exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, $1, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $2)`, id, owner)
		return id
	}
	used, other := segment("public"), segment("public")
	tag := uuid.NewString()
	exec(`INSERT INTO tags (id, user_id, name) VALUES ($1, $2, 'Test tag')`, tag, rider)
	conditions := func(segmentID string) json.RawMessage {
		return json.RawMessage(`[{"field":"has_segment_effort","op":"eq","value":"` + segmentID + `"}]`)
	}
	create := func(segmentID string) (*model.AutomationRule, error) {
		return db.CreateRule(ctx, rider, &model.AutomationRuleCreate{Name: "Test rule", TriggerEvent: "on_enrichment_complete", Conditions: conditions(segmentID),
			Actions: json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]`)})
	}
	rule, err := create(used)
	if err != nil {
		t.Fatal(err)
	}
	tagged := func() bool {
		t.Helper()
		activity := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, started_at, file_hash, visibility, enrichment_status)
			VALUES ($1::uuid, $2, 'cycling', now(), $1::text, 'private', 'complete')`, activity, rider)
		exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s) VALUES ($1, $1, $2, $3, now(), 100)`, used, activity, rider)
		if _, err := ApplyRulesToActivity(ctx, db, activity, rider, []model.AutomationRule{*rule}, Enriched); err != nil {
			t.Fatal(err)
		}
		var tags []string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(array_agg(tag_id::text), '{}') FROM activity_tags WHERE activity_id = $1`, activity).Scan(&tags); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(tags, tag)
	}
	save := func(segmentID string) error {
		value := conditions(segmentID)
		saved, err := db.UpdateRule(ctx, rule.ID, rider, &model.AutomationRuleUpdate{Conditions: &value})
		if err == nil && strings.Contains(string(saved.Conditions), "Test climb") {
			t.Error("the saved rule names the segment")
		}
		return err
	}

	if !tagged() {
		t.Fatal("the rule does not run while the account is active")
	}
	exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, owner)
	if !tagged() {
		t.Error("the rule does not run while the account is deleted")
	}
	if err := save(used); err != nil {
		t.Errorf("the unchanged rule cannot be saved: %v", err)
	}
	_, created := create(used)
	for what, err := range map[string]error{"changed to another segment": save(other), "new": created} {
		if !errors.Is(err, database.ErrRuleReference) || strings.Contains(err.Error(), "Test climb") {
			t.Errorf("rule %s: error %v, want an invalid reference without a name", what, err)
		}
	}
	exec(`UPDATE segments SET visibility = 'private' WHERE id = $1`, used)
	if tagged() {
		t.Error("the rule runs on a segment that is private")
	}
	if err := save(used); !errors.Is(err, database.ErrRuleReference) {
		t.Errorf("rule on a private segment saved, error %v", err)
	}
}
