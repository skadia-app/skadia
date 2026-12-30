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
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestBulkSelectionRequiresExplicitEffectiveCriteria(t *testing.T) {
	f := newActivityFixture(t)
	ctx := t.Context()
	insertActivityToolTag(t, f.pool, f.userID, "BatchTag")
	ownID := insertActivityToolActivity(t, f.pool, f.userID, "Recent Run")
	oldID := insertActivityToolActivity(t, f.pool, f.userID, "Old Ride")
	f.exec(t, `UPDATE activities SET started_at = now() - interval '90 days', sport_type = 'cycling', sub_type = NULL, is_indoor = false WHERE id = $1`, oldID)
	f.exec(t, `UPDATE activities SET started_at = now() - interval '2 days', sport_type = 'running', sub_type = 'trail', is_indoor = true WHERE id = $1`, ownID)

	deps := &Deps{
		DB:       f.db,
		Readonly: f.deps.Readonly,
		Audit:    agent.NewAuditWriter(f.db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess("bulk_tag_activities", "batch_set_activity_gear"),
	}
	t.Cleanup(deps.Confirm.Close)
	envelope := NewExecutionEnvelope(f.reg, deps)

	expectInputError := func(t *testing.T, tool, args, wantSubstr string) {
		t.Helper()
		_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID:     f.userID,
			SessionID:  uuid.NewString(),
			ToolCallID: "call-" + uuid.NewString(),
			ToolName:   tool,
			Args:       json.RawMessage(args),
		})
		if err == nil {
			t.Fatalf("%s(%s): expected ToolInputError, got nil", tool, args)
		}
		inputErr, ok := errors.AsType[agent.ToolInputError](err)
		if !ok {
			t.Fatalf("%s(%s): err = %T (%v), want agent.ToolInputError", tool, args, err, err)
		}
		if wantSubstr != "" && !strings.Contains(inputErr.Error(), wantSubstr) {
			t.Fatalf("%s(%s): error = %q, want substring %q", tool, args, inputErr.Error(), wantSubstr)
		}
	}

	t.Run("missing selection", func(t *testing.T) {
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add"}`, "selection requires")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary"}`, "selection or activity_ids is required")
	})

	t.Run("empty selection object", func(t *testing.T) {
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":{}}`, "selection requires")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","selection":{}}`, "selection requires")
	})

	t.Run("whitespace or false all_history is not a filter", func(t *testing.T) {
		for _, sel := range []string{`{"title_search":"   "}`, `{"all_history":false}`, `{"title_search":"  ","all_history":false}`} {
			expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":`+sel+`}`, "selection requires")
			expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","selection":`+sel+`}`, "selection requires")
		}
	})

	t.Run("direct activity_ids and selection together are rejected", func(t *testing.T) {
		for _, sel := range []string{`{"days":30}`, `{}`} {
			args := fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s"],"selection":%s}`, f.gearID, ownID, sel)
			expectInputError(t, "batch_set_activity_gear", args, "not both")
		}
	})

	t.Run("empty list, empty entry, invalid entry, and >5000 inputs before dedup fail", func(t *testing.T) {
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","activity_ids":[]}`, "must not be empty")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","selection":{"activity_ids":[],"days":30}}`, "must not be empty")
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":{"activity_ids":[],"days":30}}`, "must not be empty")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","activity_ids":["`+ownID+`",""]}`, "UUID")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","selection":{"activity_ids":["`+ownID+`","not-a-uuid"]}}`, "UUID")
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":{"activity_ids":["`+ownID+`","   "]}}`, "UUID")

		tooMany := make([]string, maxBulkTagActivityIDs+1)
		for i := range tooMany {
			tooMany[i] = ownID
		}
		tooManyJSON, err := json.Marshal(tooMany)
		if err != nil {
			t.Fatal(err)
		}
		expectInputError(t, "batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":%s}`, f.gearID, tooManyJSON), "at most 5000")
		expectInputError(t, "bulk_tag_activities", fmt.Sprintf(`{"tag_name":"BatchTag","mode":"add","selection":{"activity_ids":%s}}`, tooManyJSON), "at most 5000")
	})

	t.Run("is_indoor false, empty sub_type, and explicit all_history are effective filters", func(t *testing.T) {
		recentOutdoorID := insertActivityToolActivity(t, f.pool, f.userID, "Recent Outdoor")
		recentEmptySubID := insertActivityToolActivity(t, f.pool, f.userID, "Recent Empty SubType")
		f.exec(t, `UPDATE activities SET started_at = now() - interval '3 days', sport_type = 'cycling', sub_type = NULL, is_indoor = false WHERE id = $1`, recentOutdoorID)
		f.exec(t, `UPDATE activities SET started_at = now() - interval '4 days', sport_type = 'cycling', sub_type = '', is_indoor = true WHERE id = $1`, recentEmptySubID)

		cases := []struct {
			name      string
			sel       string
			wantCount int
		}{
			{"is_indoor false alone without all_history", `{"is_indoor":false}`, 1},
			{"empty sub_type alone without all_history matches NULL and empty string", `{"sub_type":""}`, 2},
			{"empty sub_type with all_history matches NULL and empty string excluding trail", `{"sub_type":"","all_history":true}`, 3},
			{"is_indoor false with all_history", `{"is_indoor":false,"all_history":true}`, 2},
			{"all_history alone", `{"all_history":true}`, 4},
		}
		for _, tc := range cases {
			preview, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: f.deps.Readonly}, f.userID, json.RawMessage(tc.sel))
			if err != nil {
				t.Fatalf("preview (%s): %v", tc.name, err)
			}
			if got := preview.(map[string]any)["count"]; got != tc.wantCount {
				t.Fatalf("preview (%s) = %v, want %d", tc.name, got, tc.wantCount)
			}
			for _, tool := range []struct{ name, args string }{
				{"bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":` + tc.sel + `}`},
				{"batch_set_activity_gear", `{"gear_id":"` + f.gearID + `","role_key":"primary","selection":` + tc.sel + `}`},
			} {
				prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
					UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "ok-" + uuid.NewString(),
					ToolName: tool.name, Args: json.RawMessage(tool.args),
				})
				if err != nil {
					t.Fatalf("%s (%s): %v", tool.name, tc.name, err)
				}
				if prepared.Impact.Objects != tc.wantCount {
					t.Fatalf("%s (%s): impact objects = %d, want %d", tool.name, tc.name, prepared.Impact.Objects, tc.wantCount)
				}
			}
		}
	})

	t.Run("blank sub_type is not a filter", func(t *testing.T) {
		expectInputError(t, "batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"sub_type":"  "}}`, f.gearID), "sub_type")
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":{"sub_type":"  "}}`, "sub_type")
	})

	t.Run("strict UUID validation rejects wrapped, urn, and unhyphenated IDs and normalizes uppercase gear_id", func(t *testing.T) {
		noHyphens := strings.ReplaceAll(ownID, "-", "")
		badIDs := []string{
			"{" + ownID + "}",
			"x" + ownID + "y",
			"urn:uuid:" + ownID,
			noHyphens,
		}
		for _, bad := range badIDs {
			expectInputError(t, "batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s","%s"]}`, f.gearID, ownID, bad), "UUID")
			expectInputError(t, "bulk_tag_activities", fmt.Sprintf(`{"tag_name":"BatchTag","mode":"add","selection":{"activity_ids":["%s","%s"]}}`, ownID, bad), "UUID")
			expectInputError(t, "batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s"]}`, bad, ownID), "UUID")
			expectInputError(t, "bulk_tag_activities", fmt.Sprintf(`{"tag_name":"BatchTag","mode":"add","selection":{"gear_id":"%s"}}`, bad), "UUID")
		}

		prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "upper-gear-" + uuid.NewString(),
			ToolName: "batch_set_activity_gear",
			Args:     json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s"]}`, strings.ToUpper(f.gearID), strings.ToUpper(ownID))),
		})
		if err != nil {
			t.Fatalf("uppercase gear_id PrepareAction: %v", err)
		}
		pending, lookupErr := envelope.Deps.Confirm.PendingAction(t.Context(), prepared.ActionID)
		if lookupErr != nil {
			t.Fatal(lookupErr)
		}
		if pending == nil {
			t.Fatal("missing pending confirmation for uppercase gear_id")
		}
		var bound batchSetActivityGearArgs
		if err := json.Unmarshal(pending.Args, &bound); err != nil {
			t.Fatalf("unmarshal bound args: %v", err)
		}
		if bound.GearID != f.gearID {
			t.Fatalf("bound gear_id = %q, want canonical %q", bound.GearID, f.gearID)
		}
	})

	t.Run("gateway preview with one connection per pool", func(t *testing.T) {
		db := singleToolDB(t)
		reg := NewRegistry()
		reg.Register(PreviewActivitySelectionTool())
		g := NewGateway(reg, &Deps{Access: grantedAccess(), DB: db, Readonly: db.ReadonlyPool, Audit: agent.NewAuditWriter(db)})
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := g.Read(call, ReadRequest{
			UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "selection",
			ToolName: "preview_activity_selection", Args: json.RawMessage(`{"activity_ids":["` + ownID + `"]}`),
		})
		if err != nil || out.Result.Outcome != agent.OutcomeSucceeded {
			t.Fatalf("preview: %+v, %v", out.Result, err)
		}
		value := out.Result.Result.(map[string]any)
		sample := value["sample_activities"].([]any)
		if value["count"] != float64(1) || len(sample) != 1 || sample[0].(map[string]any)["id"] != ownID {
			t.Fatalf("selection: %#v", value)
		}
	})

	t.Run("preview_activity_selection keeps read-path behavior for empty and blank activity_ids", func(t *testing.T) {
		for _, raw := range []string{`{"activity_ids":[]}`, fmt.Sprintf(`{"activity_ids":["","%s"]}`, ownID)} {
			if _, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: f.deps.Readonly}, f.userID, json.RawMessage(raw)); err != nil {
				t.Fatalf("executePreviewActivitySelection(%s): %v", raw, err)
			}
		}
	})

	t.Run("zero matches and over-cap matches are rejected", func(t *testing.T) {
		expectInputError(t, "bulk_tag_activities", `{"tag_name":"BatchTag","mode":"add","selection":{"sport_type":"swimming","all_history":true}}`, "matched no activities")
		expectInputError(t, "batch_set_activity_gear", `{"gear_id":"`+f.gearID+`","role_key":"primary","selection":{"sport_type":"swimming","all_history":true}}`, "matched no activities")
		if _, err := resolveActivitySelectionIDs(ctx, f.deps.Readonly, f.userID, activitySelectionCriteria{AllHistory: true}, time.Now().UTC(), 1); err == nil {
			t.Fatal("expected over-cap error for cap=1 with 2 activities")
		} else if inputErr, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(inputErr.Error(), "more than 1") {
			t.Fatalf("over-cap err = %T (%v), want ToolInputError", err, err)
		}
	})
}

func TestBulkSelectionDuplicatesAvailabilityAndFilterExclusion(t *testing.T) {
	f := newActivityFixture(t)
	ctx := t.Context()
	tagID := insertActivityToolTag(t, f.pool, f.userID, "FilterTag")
	recentID := insertActivityToolActivity(t, f.pool, f.userID, "Recent Run")
	oldID := insertActivityToolActivity(t, f.pool, f.userID, "Old Run")
	f.exec(t, `UPDATE activities SET started_at = now() - interval '2 days' WHERE id = $1`, recentID)
	f.exec(t, `UPDATE activities SET started_at = now() - interval '90 days' WHERE id = $1`, oldID)

	otherUser := f.insertUser(t)
	foreignID := insertActivityToolActivity(t, f.pool, otherUser, "Foreign Run")
	unknownID := uuid.NewString()

	deps := &Deps{
		DB:       f.db,
		Readonly: f.deps.Readonly,
		Audit:    agent.NewAuditWriter(f.db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess("bulk_tag_activities", "batch_set_activity_gear"),
	}
	t.Cleanup(deps.Confirm.Close)
	envelope := NewExecutionEnvelope(f.reg, deps)

	t.Run("duplicate IDs direct and nested are normalized and counted once", func(t *testing.T) {
		upper := strings.ToUpper(recentID)
		for name, args := range map[string]string{
			"direct": fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s","%s"]}`, f.gearID, recentID, upper),
			"nested": fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"activity_ids":["%s","%s"]}}`, f.gearID, recentID, upper),
		} {
			t.Run(name, func(t *testing.T) {
				sess, call := uuid.NewString(), "dup-"+name
				prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
					UserID: f.userID, SessionID: sess, ToolCallID: call, ToolName: "batch_set_activity_gear", Args: json.RawMessage(args),
				})
				if err != nil {
					t.Fatalf("PrepareAction: %v", err)
				}
				if prepared.Impact.Objects != 1 {
					t.Fatalf("impact objects = %d, want 1", prepared.Impact.Objects)
				}
				confirmEnvelopeTool(t, envelope, sess, call)
				res, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, f.userID)
				if err != nil {
					t.Fatalf("ExecuteConfirmedAction: %v", err)
				}
				if res.(map[string]any)["affected_count"] != 1 {
					t.Fatalf("result = %#v, want affected_count=1", res)
				}
			})
		}

		prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "dup-tag",
			ToolName: "bulk_tag_activities",
			Args:     json.RawMessage(fmt.Sprintf(`{"tag_name":"FilterTag","mode":"add","selection":{"activity_ids":["%s","%s"]}}`, recentID, strings.ToUpper(recentID))),
		})
		if err != nil {
			t.Fatalf("bulk_tag_activities duplicate: %v", err)
		}
		if prepared.Impact.Objects != 1 {
			t.Fatalf("bulk_tag_activities impact objects = %d, want 1", prepared.Impact.Objects)
		}
	})

	t.Run("own ID outside time window reports filter reason", func(t *testing.T) {
		for _, tc := range []struct{ tool, args string }{
			{"batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"activity_ids":["%s"],"days":7}}`, f.gearID, oldID)},
			{"bulk_tag_activities", fmt.Sprintf(`{"tag_name":"FilterTag","mode":"add","selection":{"activity_ids":["%s"],"days":7}}`, oldID)},
		} {
			_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
				UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "filter-" + uuid.NewString(),
				ToolName: tc.tool, Args: json.RawMessage(tc.args),
			})
			inputErr, ok := errors.AsType[agent.ToolInputError](err)
			if !ok || !strings.Contains(inputErr.Error(), "excluded by the selection filters") {
				t.Fatalf("%s: err = %T (%v), want filter exclusion ToolInputError", tc.tool, err, err)
			}
		}
	})

	t.Run("unavailable ID takes precedence over filter exclusion", func(t *testing.T) {
		for _, badID := range []string{unknownID, foreignID} {
			for _, tc := range []struct{ tool, args string }{
				{"batch_set_activity_gear", fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","selection":{"activity_ids":["%s","%s"],"days":7}}`, f.gearID, oldID, badID)},
				{"bulk_tag_activities", fmt.Sprintf(`{"tag_name":"FilterTag","mode":"add","selection":{"activity_ids":["%s","%s"],"days":7}}`, oldID, badID)},
			} {
				_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
					UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "avail-" + uuid.NewString(),
					ToolName: tc.tool, Args: json.RawMessage(tc.args),
				})
				inputErr, ok := errors.AsType[agent.ToolInputError](err)
				if !ok || !strings.Contains(inputErr.Error(), "unknown or unavailable") {
					t.Fatalf("%s: err = %T (%v), want unknown or unavailable ToolInputError", tc.tool, err, err)
				}
			}
		}
	})

	t.Run("bulk_tag_activities rejects whole selection when one of two IDs fails filter", func(t *testing.T) {
		_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "tag-partial",
			ToolName: "bulk_tag_activities",
			Args:     json.RawMessage(fmt.Sprintf(`{"tag_name":"FilterTag","mode":"add","selection":{"activity_ids":["%s","%s"],"days":7}}`, recentID, oldID)),
		})
		if inputErr, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(inputErr.Error(), "excluded by the selection filters") {
			t.Fatalf("err = %T (%v), want filter exclusion ToolInputError", err, err)
		}
		assertActivityTagLinked(t, f.pool, recentID, tagID, false)
		assertActivityTagLinked(t, f.pool, oldID, tagID, false)
	})

	t.Run("disappearing activity before execute aborts without partial changes", func(t *testing.T) {
		keepTag := insertActivityToolActivity(t, f.pool, f.userID, "Keep Tag")
		dropTag := insertActivityToolActivity(t, f.pool, f.userID, "Drop Tag")
		sess, call := uuid.NewString(), "tag-vanish"
		prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: sess, ToolCallID: call,
			ToolName: "bulk_tag_activities",
			Args:     json.RawMessage(fmt.Sprintf(`{"tag_name":"FilterTag","mode":"add","selection":{"activity_ids":["%s","%s"]}}`, keepTag, dropTag)),
		})
		if err != nil {
			t.Fatalf("PrepareAction bulk_tag: %v", err)
		}
		f.exec(t, `DELETE FROM activities WHERE id = $1`, dropTag)
		confirmEnvelopeTool(t, envelope, sess, call)
		if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, f.userID); !errors.Is(err, database.ErrActivityNotFound) {
			t.Fatalf("ExecuteConfirmedAction bulk_tag err = %v, want ErrActivityNotFound", err)
		}
		assertActivityTagLinked(t, f.pool, keepTag, tagID, false)

		keepGear := insertActivityToolActivity(t, f.pool, f.userID, "Keep Gear")
		dropGear := insertActivityToolActivity(t, f.pool, f.userID, "Drop Gear")
		sessG, callG := uuid.NewString(), "gear-vanish"
		preparedG, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: sessG, ToolCallID: callG,
			ToolName: "batch_set_activity_gear",
			Args:     json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s","%s"]}`, f.gearID, keepGear, dropGear)),
		})
		if err != nil {
			t.Fatalf("PrepareAction batch_gear: %v", err)
		}
		f.exec(t, `DELETE FROM activities WHERE id = $1`, dropGear)
		confirmEnvelopeTool(t, envelope, sessG, callG)
		if _, err := envelope.ExecuteConfirmedAction(ctx, preparedG.ActionID, f.userID); err == nil {
			t.Fatal("ExecuteConfirmedAction batch_gear succeeded after activity disappeared")
		}
		var assigned bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activity_gear_assignments WHERE activity_id = $1)`, keepGear).Scan(&assigned); err != nil {
			t.Fatal(err)
		}
		if assigned {
			t.Fatal("batch_set_activity_gear assigned remaining activity after another disappeared")
		}
	})

	t.Run("same gear can still receive manual assignment", func(t *testing.T) {
		act := insertActivityToolActivity(t, f.pool, f.userID, "Auto Assigned")
		if _, err := database.SetPrimaryGearForActivityTx(ctx, f.pool, act, f.gearID, "auto"); err != nil {
			t.Fatal(err)
		}
		sess, call := uuid.NewString(), "same-gear"
		prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: f.userID, SessionID: sess, ToolCallID: call,
			ToolName: "batch_set_activity_gear",
			Args:     json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s"]}`, f.gearID, act)),
		})
		if err != nil {
			t.Fatalf("PrepareAction: %v", err)
		}
		confirmEnvelopeTool(t, envelope, sess, call)
		if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, f.userID); err != nil {
			t.Fatalf("ExecuteConfirmedAction: %v", err)
		}
		var source string
		if err := f.pool.QueryRow(ctx, `SELECT source FROM activity_gear_assignments WHERE activity_id = $1 AND gear_id = $2 AND role_key = 'primary'`, act, f.gearID).Scan(&source); err != nil {
			t.Fatal(err)
		}
		if source != "user" {
			t.Fatalf("source = %q, want user", source)
		}
	})
}

func TestActivitySelectionReadsOneSnapshotInRepeatableReadTx(t *testing.T) {
	pool := testdb.Open(t)
	readonly := testdb.OpenReadonly(t)
	ctx := t.Context()
	user := insertActivityToolUser(t, pool)
	now := time.Now().UTC()

	t.Run("repeatable read hides concurrent update between queries while read committed sees it", func(t *testing.T) {
		actRR := insertActivityToolActivity(t, pool, user, "Snapshot RR")
		if _, err := pool.Exec(ctx, `UPDATE activities SET started_at = now() - interval '1 day', sport_type = 'running' WHERE id = $1`, actRR); err != nil {
			t.Fatal(err)
		}
		normalizedRR, err := normalizeExplicitActivitySelection(activitySelectionCriteria{
			ActivityIDs: []string{actRR},
			SportType:   "running",
		}, 10)
		if err != nil {
			t.Fatalf("normalize: %v", err)
		}
		if err := withReadonlyPoolUserRepeatableReadTx(ctx, readonly, user, func(tx pgx.Tx) error {
			first, err := resolveActivitySelectionIDsTx(ctx, tx, user, normalizedRR, now, 10)
			if err != nil {
				return fmt.Errorf("first resolve: %w", err)
			}
			if first.Count != 1 || len(first.IDs) != 1 || first.IDs[0] != actRR {
				return fmt.Errorf("first selection = %+v", first)
			}
			// Concurrent writer commits a conflicting update on a separate connection.
			if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling' WHERE id = $1`, actRR); err != nil {
				return fmt.Errorf("concurrent update: %w", err)
			}
			second, err := resolveActivitySelectionIDsTx(ctx, tx, user, normalizedRR, now, 10)
			if err != nil {
				return fmt.Errorf("second resolve in repeatable read failed: %w", err)
			}
			if second.Count != 1 || len(second.IDs) != 1 || second.IDs[0] != actRR {
				return fmt.Errorf("second selection = %+v, want unchanged snapshot", second)
			}
			return nil
		}); err != nil {
			t.Fatalf("repeatable read snapshot test failed: %v", err)
		}

		// Control: under READ COMMITTED the exact same concurrent update breaks the second query.
		actRC := insertActivityToolActivity(t, pool, user, "Snapshot RC")
		if _, err := pool.Exec(ctx, `UPDATE activities SET started_at = now() - interval '1 day', sport_type = 'running' WHERE id = $1`, actRC); err != nil {
			t.Fatal(err)
		}
		normalizedRC, err := normalizeExplicitActivitySelection(activitySelectionCriteria{
			ActivityIDs: []string{actRC},
			SportType:   "running",
		}, 10)
		if err != nil {
			t.Fatalf("normalize RC: %v", err)
		}
		err = withReadonlyPoolUserTx(ctx, readonly, user, func(tx pgx.Tx) error {
			if _, err := resolveActivitySelectionIDsTx(ctx, tx, user, normalizedRC, now, 10); err != nil {
				return err
			}
			if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling' WHERE id = $1`, actRC); err != nil {
				return err
			}
			_, err := resolveActivitySelectionIDsTx(ctx, tx, user, normalizedRC, now, 10)
			return err
		})
		if inputErr, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(inputErr.Error(), "excluded by the selection filters") {
			t.Fatalf("READ COMMITTED control err = %T (%v), want filter exclusion error", err, err)
		}
	})
}
