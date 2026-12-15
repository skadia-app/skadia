package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestAgentMergeTagsReconcilesMoreThanFiftyActivitiesIncludingArrayOnly verifies
// that merging a custom tag with 55 activities (including array-only legacy
// associations) into the is_virtual system modifier tag via the merge_tags
// write tool reconciles every affected activity after commit.
func TestAgentMergeTagsReconcilesMoreThanFiftyActivitiesIncludingArrayOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	virtualID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_virtual", "virtuell", "#8B5CF6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_virtual: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "AgentVirtualSrc", "#7C3AED", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}

	const totalActivities = 55
	const arrayOnlyCount = 5
	actIDs := make([]string, totalActivities)
	for i := range totalActivities {
		actID := insertActivityToolActivity(t, pool, userID, fmt.Sprintf("Ride %d", i))
		actIDs[i] = actID
		if _, err := pool.Exec(ctx, `
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			VALUES ($1, $2, 'running',
			        ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326),
			        ST_Transform(ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), 3857),
			        CURRENT_DATE)`,
			userID, actID,
		); err != nil {
			t.Fatalf("insert heatmap_lines %d: %v", i, err)
		}
		if i < arrayOnlyCount {
			if _, err := pool.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, actID, srcTag.Name); err != nil {
				t.Fatalf("seed array-only %d: %v", i, err)
			}
		} else {
			if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{actID}); err != nil {
				t.Fatalf("assign src %d: %v", i, err)
			}
		}
	}

	if _, err := db.UpsertChatPrefs(ctx, userID, database.ChatUserPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"merge_tags"},
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	reg := NewRegistry()
	RegisterMiscWriteTools(reg)
	deps := &Deps{
		DB:           db,
		Readonly:     pool,
		ActivitySync: &activitysync.Reconciler{DB: db},
		Audit:        agent.NewAuditWriter(db),
		Confirm:      agent.NewConfirmationManager(5 * time.Minute),
		Preferences: &agent.PreferenceLoader{LoadFunc: func(ctx context.Context, uid string) (*agent.ChatPreferences, error) {
			prefs, err := db.GetChatPrefs(ctx, uid)
			if err != nil {
				return nil, err
			}
			return &agent.ChatPreferences{
				ChatWriteToolsEnabled: prefs.ChatWriteToolsEnabled,
				ChatAllowedWriteTools: prefs.ChatAllowedWriteTools,
			}, nil
		}},
	}
	envelope := NewExecutionEnvelope(reg, deps)
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTag.ID, virtualID))

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-55", ToolName: "merge_tags", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-merge-55")

	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-55", ToolName: "merge_tags", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}

	var virtualCount, remainingHeatmap int
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FILTER (WHERE is_virtual = true AND exclude_from_heatmap = true),
			       (SELECT COUNT(*) FROM heatmap_lines WHERE user_id = $1 AND activity_id = ANY($2::uuid[]))
			FROM activities
			WHERE id = ANY($2::uuid[])`,
			userID, actIDs,
		).Scan(&virtualCount, &remainingHeatmap); err != nil {
			t.Fatalf("verify 55 agent-merged activities: %v", err)
		}
		if virtualCount == totalActivities && remainingHeatmap == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for agent merge reconciliation: virtualCount=%d/%d remainingHeatmap=%d",
				virtualCount, totalActivities, remainingHeatmap)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestAgentMergeTagsConfirmationIncludesRuleAndDiscardedImpactParams(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	ebikeID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "MergeImpactSrc", "#7C3AED", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}
	runID := insertActivityToolActivity(t, pool, userID, "Ineligible Run")
	if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{runID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Merge Impact Rule",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + srcTag.ID + `"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	if _, err := db.UpsertChatPrefs(ctx, userID, database.ChatUserPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"merge_tags"},
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	reg := NewRegistry()
	RegisterMiscWriteTools(reg)
	envelope := NewExecutionEnvelope(reg, &Deps{
		DB:           db,
		Readonly:     pool,
		ActivitySync: &activitysync.Reconciler{DB: db},
		Audit:        agent.NewAuditWriter(db),
		Confirm:      agent.NewConfirmationManager(5 * time.Minute),
		Preferences: &agent.PreferenceLoader{LoadFunc: func(ctx context.Context, uid string) (*agent.ChatPreferences, error) {
			prefs, err := db.GetChatPrefs(ctx, uid)
			if err != nil {
				return nil, err
			}
			return &agent.ChatPreferences{
				ChatWriteToolsEnabled: prefs.ChatWriteToolsEnabled,
				ChatAllowedWriteTools: prefs.ChatAllowedWriteTools,
			}, nil
		}},
	})
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTag.ID, ebikeID))

	prepared, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-impact", ToolName: "merge_tags", Args: args,
	})
	if err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	if prepared.SummaryParams["rules"] != 1 || prepared.SummaryParams["discarded_assignments"] != 1 {
		t.Fatalf("SummaryParams = %#v, want rules=1 discarded_assignments=1", prepared.SummaryParams)
	}
	if !strings.Contains(prepared.Summary, "updates 1 automation rules") || !strings.Contains(prepared.Summary, "discards 1 ineligible activity assignments") {
		t.Fatalf("Summary = %q, want rule and discarded counts", prepared.Summary)
	}
}

func TestAgentMergeTagsSurfacesPostCommitReconcileError(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	virtualID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_virtual", "virtuell", "#8B5CF6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_virtual: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "ReconcileErrSrc", "#7C3AED", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}
	actID := insertActivityToolActivity(t, pool, userID, "Reconcile Failure Ride")
	if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{actID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}

	if _, err := db.UpsertChatPrefs(ctx, userID, database.ChatUserPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"merge_tags"},
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	reg := NewRegistry()
	RegisterMiscWriteTools(reg)
	envelope := NewExecutionEnvelope(reg, &Deps{
		DB:       db,
		Readonly: pool,
		ActivitySync: &activitysync.Reconciler{
			DB: db,
			RefreshFilePath: func(context.Context, string, string) error {
				return errors.New("simulated file path failure")
			},
		},
		Audit:   agent.NewAuditWriter(db),
		Confirm: agent.NewConfirmationManager(5 * time.Minute),
		Preferences: &agent.PreferenceLoader{LoadFunc: func(ctx context.Context, uid string) (*agent.ChatPreferences, error) {
			prefs, err := db.GetChatPrefs(ctx, uid)
			if err != nil {
				return nil, err
			}
			return &agent.ChatPreferences{
				ChatWriteToolsEnabled: prefs.ChatWriteToolsEnabled,
				ChatAllowedWriteTools: prefs.ChatAllowedWriteTools,
			}, nil
		}},
	})
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTag.ID, virtualID))

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-rec-err", ToolName: "merge_tags", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-merge-rec-err")

	_, err = envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-rec-err", ToolName: "merge_tags", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "side-effect reconciliation failed") {
		t.Fatalf("ExecuteConfirmed err = %v, want side-effect reconciliation error", err)
	}

	// Primary tag merge remains committed even though post-commit reconciliation failed.
	var isVirtual bool
	if err := pool.QueryRow(ctx, `SELECT is_virtual FROM activities WHERE id = $1`, actID).Scan(&isVirtual); err != nil {
		t.Fatalf("query is_virtual: %v", err)
	}
	if !isVirtual {
		t.Fatal("primary tag merge was not preserved: is_virtual = false, want true")
	}
}
