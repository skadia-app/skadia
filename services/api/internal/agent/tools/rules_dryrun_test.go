package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestDryRunRuleToolPreviewsExistingRuleAndAudits(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Regelrunde")
	tagID := insertActivityToolTag(t, pool, userID, "Preview")
	db := &database.DB{Pool: pool}
	rule, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:         "Preview Rule",
		Conditions:   json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions:      json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`),
		TriggerEvent: "on_import",
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	gateway := dryRunRuleGateway(pool)
	args := json.RawMessage(`{"rule_id":"` + rule.ID + `","sample_size":10}`)
	result, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run", ToolName: "dry_run_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecutePreview: %v", err)
	}
	out := result.(map[string]any)
	if int(out["total_matched"].(float64)) != 1 {
		t.Fatalf("total_matched = %#v, want 1 in %#v", out["total_matched"], out)
	}
	matchedIDs := out["matched_activity_ids"].([]any)
	if len(matchedIDs) != 1 || matchedIDs[0] != activityID {
		t.Fatalf("matched_activity_ids = %#v, want %s", matchedIDs, activityID)
	}
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND tool_call_id = 'call-dry-run'`, userID).Scan(&status); err != nil {
		t.Fatalf("select audit: %v", err)
	}
	if status != "executed" {
		t.Fatalf("audit status = %q, want executed", status)
	}
}

func TestDryRunRuleToolReturnsFirstMatchedBranchActions(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Branchrunde")
	gateway := dryRunRuleGateway(pool)
	args := json.RawMessage(`{
		"rule_body": {
			"name": "Branch Preview",
			"trigger_event": "on_import",
			"branches": [
				{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"cycling"}]}],"actions":[{"action":"set_name","params":{"template":"cycling"}}]},
				{"type":"else","actions":[{"action":"set_name","params":{"template":"fallback"}}]}
			]
		},
		"sample_size": 10
	}`)
	result, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run-branch", ToolName: "dry_run_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecutePreview: %v", err)
	}
	out := result.(map[string]any)
	rows := out["matched_actions_by_activity"].([]any)
	if len(rows) != 1 {
		t.Fatalf("matched_actions_by_activity len = %d, want 1: %#v", len(rows), rows)
	}
	row := rows[0].(map[string]any)
	if row["activity_id"] != activityID || int(row["branch_index"].(float64)) != 1 {
		t.Fatalf("branch row = %#v, want activity %s branch 1", row, activityID)
	}
	encoded, _ := json.Marshal(row["actions"])
	if !strings.Contains(string(encoded), "set_name") || strings.Contains(string(encoded), "params") || strings.Contains(string(encoded), "fallback") {
		t.Fatalf("actions = %s, want only the chosen action name without parameters", encoded)
	}
}

func TestDryRunRuleToolRequiresExactlyOneRuleSource(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	gateway := dryRunRuleGateway(pool)
	_, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run-invalid", ToolName: "dry_run_rule", Args: json.RawMessage(`{}`),
	})
	if err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("ExecutePreview err = %v, want exactly one rule source", err)
	}
}

// readPreview runs a preview tool through the gateway and returns its value.
func readPreview(ctx context.Context, gateway *Gateway, req ToolExecutionRequest) (any, error) {
	outcome, err := gateway.Read(ctx, ReadRequest{ToolExecutionRequest: req})
	return outcome.Result.Result, err
}

func dryRunRuleGateway(pool *pgxpool.Pool) *Gateway {
	db := &database.DB{Pool: pool}
	reg := NewRegistry()
	reg.Register(DryRunRuleTool())
	return NewGateway(reg, &Deps{
		Access:   grantedAccess(),
		DB:       db,
		Readonly: pool,
		Audit:    agent.NewAuditWriter(db),
	})
}

// The preview reads with the restricted role. It still finds out whether the
// rule may name a segment of somebody else.
func TestDryRunRuleToolOnSegment(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID, ownerID := insertActivityToolUser(t, pool), insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Test ride")
	tagID := insertActivityToolTag(t, pool, userID, "Preview")
	segmentID := uuid.NewString()
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE segment_id = $1`, `DELETE FROM segments WHERE id = $1`} {
			if _, err := pool.Exec(context.Background(), sql, segmentID); err != nil {
				t.Error(err)
			}
		}
	})
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test climb', 'bike', 'standard', 'public')`, []any{segmentID, ownerID}},
		{`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, $1, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $2)`, []any{segmentID, ownerID}},
		{`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s) VALUES ($1, $1, $2, $3, now(), 100)`, []any{segmentID, activityID, userID}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%s: %v", stmt.sql, err)
		}
	}
	// The tool holds one connection for its audit entry and needs no other.
	config := pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(single.Close)
	db := &database.DB{Pool: single}
	create := model.AutomationRuleCreate{
		Name: "Segment rule", TriggerEvent: "on_enrichment_complete",
		Conditions: json.RawMessage(`[{"field":"has_segment_effort","op":"eq","value":"` + segmentID + `"}]`),
		Actions:    json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`),
	}
	rule, err := db.CreateRule(ctx, userID, &create)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	RegisterRulePreviewTools(reg)
	gateway := NewGateway(reg, &Deps{Access: grantedAccess(), DB: db, Readonly: testdb.OpenReadonly(t), Audit: agent.NewAuditWriter(db)})
	preview := func(name, args string) (int, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		result, err := readPreview(ctx, gateway, ToolExecutionRequest{
			UserID: userID, SessionID: uuid.NewString(), ToolCallID: name, ToolName: "dry_run_rule", Args: json.RawMessage(args),
		})
		if err != nil {
			return 0, err
		}
		return int(result.(map[string]any)["total_matched"].(float64)), nil
	}
	saved := `{"rule_id":"` + rule.ID + `"}`
	draft := `{"rule_body":{"name":"Draft","trigger_event":"on_enrichment_complete","conditions":` + string(create.Conditions) + `,"actions":` + string(create.Actions) + `}}`
	for name, args := range map[string]string{"saved": saved, "draft": draft} {
		if matched, err := preview(name, args); err != nil || matched != 1 {
			t.Errorf("%s rule: %d matches, error %v; want 1", name, matched, err)
		}
	}
	refused := func(name, args string) {
		t.Helper()
		if _, err := preview(name, args); err == nil || !strings.Contains(err.Error(), "invalid_reference") {
			t.Errorf("%s: error %v, want an invalid reference", name, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = now() WHERE id = $1`, ownerID); err != nil {
		t.Fatal(err)
	}
	if matched, err := preview("saved-deleted", saved); err != nil || matched != 1 {
		t.Errorf("saved rule on a segment of a deleted account: %d matches, error %v; want 1", matched, err)
	}
	refused("draft-deleted", draft)
	if _, err := pool.Exec(ctx, `UPDATE segments SET visibility = 'private' WHERE id = $1`, segmentID); err != nil {
		t.Fatal(err)
	}
	refused("saved-private", saved)
}

// A check that fails in the database does not cost the audit entry.
func TestSegmentCheckFailureKeepsAudit(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	failed := errors.New("check failed")
	_, _, err := agent.NewAuditWriter(db).WithAuditSlot(ctx, database.AgentAuditRow{
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "failing-check", ToolName: "dry_run_rule", Args: json.RawMessage(`{}`),
	}, func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) {
		// Not a UUID, which the database refuses.
		if _, err := inSavepoint(tx, database.NewRuleSegment)(ctx, userID, "no-uuid"); err == nil {
			t.Error("the check did not fail")
		}
		return nil, failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("error %v, want that of the tool", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND tool_call_id = 'failing-check'`, userID).Scan(&status); err != nil || status != "error" {
		t.Errorf("audit status %q, error %v; want an error entry", status, err)
	}
}
