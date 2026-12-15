package automation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestApplyRulesToActivityReturnsMutatedOnPartialActionFailure(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	actID := uuid.NewString()
	ruleID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "part_"+userID[:8], "part_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, is_virtual, exclude_from_heatmap, started_at)
		VALUES ($1, $2, 'Partial Rule Run', 'running', false, false, $3)
	`, actID, userID, time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	// Install a test-scoped trigger that fails only on the second action
	// (setting visibility='public' on this activity) after action 1 commits.
	trigFn := "test_fail_second_action_" + actID[:8]
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION `+trigFn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id = '`+actID+`'::uuid AND NEW.visibility = 'public' THEN
				RAISE EXCEPTION 'simulated second action failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER `+trigFn+` BEFORE UPDATE ON activities
		FOR EACH ROW EXECUTE FUNCTION `+trigFn+`();
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+trigFn+` ON activities; DROP FUNCTION IF EXISTS `+trigFn+`();`)
	}()

	// Action 1 commits is_virtual=true (and exclude_from_heatmap=true);
	// Action 2 fails when setting visibility='public'.
	rule := model.AutomationRule{
		ID:               ruleID,
		UserID:           userID,
		Name:             "Partial failure rule",
		IsActive:         true,
		TriggerEvent:     "on_manual_apply",
		ApplyRetroactive: true,
		ConditionsLogic:  "and",
		Conditions:       json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions: json.RawMessage(`[
			{"action":"set_virtual","params":{"virtual":true}},
			{"action":"set_visibility","params":{"visibility":"public"}}
		]`),
	}

	changed, err := ApplyRulesToActivity(ctx, db, actID, userID, []model.AutomationRule{rule}, Manual)
	if err == nil {
		t.Fatalf("expected error from invalid second action, got nil")
	}
	if !changed {
		t.Fatalf("ApplyRulesToActivity changed = false on partial failure after committed action, want true")
	}

	var isVirtual, excludeHeatmap bool
	if err := pool.QueryRow(ctx, `SELECT is_virtual, exclude_from_heatmap FROM activities WHERE id = $1`, actID).Scan(&isVirtual, &excludeHeatmap); err != nil {
		t.Fatalf("query activity: %v", err)
	}
	if !isVirtual || !excludeHeatmap {
		t.Fatalf("expected first action committed: is_virtual=%v exclude_from_heatmap=%v", isVirtual, excludeHeatmap)
	}
}
