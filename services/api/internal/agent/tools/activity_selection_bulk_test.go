package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const bulkTag, bulkGear, bulkRecompute = "bulk_tag_activities", "batch_set_activity_gear", "start_recompute_activities"

// selectionProcesses are two API processes whose user has a tag and a gear for
// changes to many recordings.
type selectionProcesses struct {
	*boundProcesses
	t         *testing.T
	tag, gear string
}

func newSelectionProcesses(t *testing.T) *selectionProcesses {
	t.Helper()
	p := newBoundProcesses(t)
	RegisterActivityTools(p.a.Registry)
	for _, tool := range []*Tool{BatchSetActivityGearTool(), StartRecomputeActivitiesTool()} {
		if _, ok := p.a.Registry.Get(tool.Name); !ok {
			p.a.Registry.Register(tool)
		}
	}
	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.accounts.InstallReadonly(cfg); err != nil {
		t.Fatal(err)
	}
	reader, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	p.a.Deps.Readonly, p.b.Deps.Readonly = reader, reader
	f := &selectionProcesses{boundProcesses: p, t: t, tag: insertActivityToolTag(t, p.setup, p.user, "Sample")}
	f.gear = gearToolFixture{pool: p.setup, userID: p.user}.insertGear(t, "Bike", "bike", "bike", false)
	f.allowWrites(bulkTag, bulkGear, bulkRecompute)
	return f
}

func (f *selectionProcesses) allowWrites(tools ...string) {
	f.t.Helper()
	access := database.AgentAccess{ReadScopes: []string{"activities", "gear"}, WriteEnabled: true, AllowedWriteTools: tools}
	if err := (&database.DB{Pool: f.setup}).SaveAssistantAccess(f.t.Context(), f.user, access); err != nil {
		f.t.Fatal(err)
	}
}

// many inserts n recordings, one minute apart, newest first.
func (f *selectionProcesses) many(n int) (ids []string) {
	f.t.Helper()
	rows, err := f.setup.Query(f.t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,distance_m)
		SELECT $1,'cycling',now()-i*interval '1 minute',10000 FROM generate_series(1,$2) i RETURNING id::text`, f.user, n)
	if err != nil {
		f.t.Fatal(err)
	}
	var id string
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			f.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	if n >= 1000 {
		// Without current statistics the planner still expects an empty table.
		f.exec(f.t, `ANALYZE activities`)
	}
	return ids
}

func (f *selectionProcesses) change(id, tool, args string) agent.ToolRuntimeRequest {
	return agent.ToolRuntimeRequest{UserID: f.user, SessionID: f.session, ToolCallID: id, ToolName: tool, Args: json.RawMessage(args)}
}

// saved runs a change that the user confirms.
func (f *selectionProcesses) saved(call agent.ToolRuntimeRequest) agent.ToolRuntimeResult {
	f.t.Helper()
	event, _, done := f.runCall(f.t, f.t.Context(), call)
	f.confirm(f.t, call.ToolCallID, event)
	got := <-done
	if got.Outcome != agent.OutcomeSucceeded {
		f.t.Fatalf("%s: %+v", call.ToolName, got)
	}
	return got
}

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
			preview, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: f.deps.Readonly, today: selectionToday}, f.userID, json.RawMessage(tc.sel))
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

func TestSelectionPreviewRefusesInvalidInput(t *testing.T) {
	f := newActivityFixture(t)
	own := insertActivityToolActivity(t, f.pool, f.userID, "Run")
	foreign := insertActivityToolActivity(t, f.pool, f.insertUser(t), "Private")
	many := idList(slices.Repeat([]string{own}, maxBulkTagActivityIDs+1)...)
	for _, tc := range []struct{ args, want string }{
		{`{"activity_ids":[]}`, "activity_ids"},
		{`{"activity_ids":["` + own + `","rejected"]}`, "activity_ids"},
		{`{"activity_ids":["` + own + `",""]}`, "activity_ids"},
		{`{"activity_ids":["` + strings.ReplaceAll(own, "-", "") + `"]}`, "activity_ids"},
		{`{"activity_ids":["{` + own + `}"]}`, "activity_ids"},
		{`{"activity_ids":["urn:uuid:` + own + `"]}`, "activity_ids"},
		{`{"activity_ids":` + many + `}`, "activity_ids"},
		{`{"activity_ids":["` + own + `","` + uuid.NewString() + `"]}`, "unknown or unavailable"},
		// Missing and foreign recordings read the same, and come first.
		{`{"activity_ids":["` + own + `","` + foreign + `"],"sport_type":"swimming"}`, "unknown or unavailable"},
		{`{"activity_ids":["` + own + `"],"sport_type":"swimming"}`, "excluded by the selection filters"},
		{`{"country_codes":[]}`, "country_codes"},
		{`{"country_codes":["DE","rejected","FR"]}`, "country_codes"},
		{`{"country_codes":["DE"," F"]}`, "country_codes"},
		{`{"country_codes":["DE","ÄÖ"]}`, "country_codes"},
		{`{"country_codes":"DE"}`, "country_codes"},
		{`{"days":0}`, "days"},
		{`{"days":1.5}`, "days"},
		{`{"days":null}`, "days"},
		{`{"days":1e30}`, "days"},
		{`{"date_from":null}`, "date_from"},
		{`{"date_from":"0000-01-01"}`, "date_from"},
		{`{"date_from":"2026-02-30"}`, "date_from"},
		{`{"date_from":"2026-02-02","date_to":"2026-02-01"}`, "date_to"},
		{`{"min_distance_km":-1}`, "min_distance_km"},
		{`{"min_distance_km":2,"max_distance_km":1}`, "min_distance_km"},
		{`{"max_distance_km":1e306}`, "max_distance_km"},
		{`{"min_distance_km":1e999999}`, "min_distance_km"},
		{`{"sample_size":0}`, "sample_size"},
		{`{"sample_size":51}`, "sample_size"},
		{`{"sub_type":"  "}`, "sub_type"},
		{`{"gear_id":"rejected"}`, "gear_id"},
		{`{"sport_query":"rejected"}`, "sport_query"},
		{`{"rejected":true}`, "unknown field"},
		{`{"country_codes":["DE"],"consent":true}`, "unknown field"},
	} {
		_, err := runSelectionPreview(t, f.deps, f.userID, uuid.NewString(), tc.args)
		inputErr, ok := errors.AsType[agent.ToolInputError](err)
		if short := tc.args[:min(len(tc.args), 90)]; !ok || !strings.Contains(inputErr.Error(), tc.want) || strings.Contains(inputErr.Error(), "rejected") {
			t.Errorf("%s: %v, want an input error about %s", short, err, tc.want)
		}
	}
}

func TestSelectionPreviewCriteria(t *testing.T) {
	f := newActivityFixture(t)
	recent := insertActivityToolActivity(t, f.pool, f.userID, "Recent")
	old := insertActivityToolActivity(t, f.pool, f.userID, "Old")
	f.exec(t, `UPDATE activities SET started_at=now()-interval '90 days', sport_type='cycling', sub_type='', visited_country_codes='{DE,FR}' WHERE id=$1`, old)
	f.exec(t, `UPDATE activities SET sub_type='trail', visited_country_codes='{DE}', is_indoor=true WHERE id=$1`, recent)
	day := func(back int) string { return calendar.Day(time.Now()).AddDate(0, 0, -back).Format(time.DateOnly) }
	for _, tc := range []struct {
		args     string
		ids      []string
		ref      bool
		criteria map[string]any
	}{
		// Nothing was selected: the recent recordings only help to find a criterion.
		{`{}`, []string{recent}, false, map[string]any{"days": 30.0, "default_days_applied": true}},
		{`{"all_history":false,"title_search":"  ","date_to":" "}`, []string{recent}, false, map[string]any{"days": 30.0, "default_days_applied": true}},
		{`{"all_history":true}`, []string{recent, old}, true, map[string]any{"all_history": true}},
		{`{"country_codes":["fr","DE","De"]}`, []string{recent}, true, map[string]any{"country_codes": []any{"DE", "FR"}, "days": 30.0, "default_days_applied": true}},
		{`{"country_codes":["fr"]}`, nil, false, map[string]any{"country_codes": []any{"FR"}, "days": 30.0, "default_days_applied": true}},
		{`{"country_codes":["fr"],"all_history":true}`, []string{old}, true, map[string]any{"country_codes": []any{"FR"}, "all_history": true}},
		{`{"sub_type":"","all_history":true}`, []string{old}, true, map[string]any{"sub_type": "", "all_history": true}},
		{`{"is_indoor":false,"all_history":true}`, []string{old}, true, map[string]any{"is_indoor": false, "all_history": true}},
		{`{"activity_ids":[" ` + strings.ToUpper(old) + ` ","` + old + `"]}`, []string{old}, true, map[string]any{"activity_ids": []any{old}}},
		// Time bounds count for named recordings as well and replace the history.
		{`{"activity_ids":["` + recent + `"],"all_history":true,"days":7}`, []string{recent}, true, map[string]any{"activity_ids": []any{recent}, "days": 7.0}},
		{`{"date_to":"` + day(30) + `"}`, []string{old}, true, map[string]any{"date_to": day(30)}},
		{`{"date_from":"0001-01-01","date_to":"9999-12-31"}`, []string{recent, old}, true, map[string]any{"date_from": "0001-01-01", "date_to": "9999-12-31"}},
		// The last days and the bounds have no day in common.
		{`{"days":7,"date_to":"` + day(30) + `"}`, nil, false, map[string]any{"days": 7.0, "date_to": day(30)}},
	} {
		got := previewSelection(t, f.deps, f.userID, uuid.NewString(), tc.args)
		samples, _ := got["sample_activities"].([]any)
		var ids []string
		for _, s := range samples {
			ids = append(ids, s.(map[string]any)["id"].(string))
		}
		criteria, _ := got["criteria"].(map[string]any)
		if span, given := got["effective_range"]; given != (criteria["days"] != nil) || given && (span == nil) != strings.Contains(tc.args, `"days":7,"date_to"`) {
			t.Errorf("%s: effective range %v", tc.args, span)
		}
		if got["count"] != float64(len(tc.ids)) || !slices.Equal(ids, tc.ids) || !reflect.DeepEqual(criteria, tc.criteria) {
			t.Errorf("%s: %v", tc.args, got)
		}
		if _, ref := got["selection_ref"]; ref != tc.ref || got["executable"] != tc.ref || (got["note"] == noteNoCriteria) != (!tc.ref && got["count"] != 0.0) || got["selection"] != nil {
			t.Errorf("%s: reference %v, executable %v, internal part %v", tc.args, got["selection_ref"], got["executable"], got["selection"])
		}
	}
}

func TestLongIDListsStayInside(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	ids := make([]string, maxReplayedActivityIDs+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	everything := agent.DefaultAccessSettings()
	everything.WriteEnabled, everything.AllowedWriteTools = true, writeToolNames(reg)
	rights := agent.NewAccessRights(everything)
	for tool, format := range map[string]string{
		previewSelectionTool: `{"activity_ids":%s}`,
		bulkTag:              `{"tag_name":"Sample","mode":"add","selection":{"activity_ids":%s}}`,
		bulkGear:             `{"gear_id":"` + ids[0] + `","role_key":"primary","activity_ids":%s}`,
		bulkRecompute:        `{"activity_ids":%s}`,
	} {
		registered, _ := reg.Get(tool)
		for n, want := range map[int]bool{maxReplayedActivityIDs: true, maxReplayedActivityIDs + 1: false} {
			if got := reg.mayReplay(registered, fmt.Appendf(nil, format, idList(ids[:n]...)), rights, nil); got != want {
				t.Errorf("%s with %d IDs: replay %v", tool, n, got)
			}
		}
	}
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess()}))
	for n, want := range map[int]string{5: `{"activity_ids":` + idList(ids[:5]...) + `}`, 6: `{"activity_id_count":6,"activity_id_examples":` + idList(ids[:5]...) + `}`} {
		if got, ok := runtime.PublicToolCallArgs(previewSelectionTool, json.RawMessage(`{"activity_ids":`+idList(ids[:n]...)+`}`)); !ok || !jsonEqualRaw(got, json.RawMessage(want)) {
			t.Errorf("shown arguments for %d IDs: %s", n, got)
		}
	}
}

// All recordings of an accepted recompute stay until the acceptance is saved.
func TestRecomputeHoldsItsRecordings(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(3)
	tool, _ := f.a.Registry.Get(bulkRecompute)
	execute := tool.ExecuteWrite
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		result, err := execute(ctx, d, user, args)
		for _, id := range ids {
			tx, beginErr := f.setup.Begin(ctx)
			if beginErr != nil {
				return nil, beginErr
			}
			_, _ = tx.Exec(ctx, `SET LOCAL lock_timeout='50ms'`)
			if _, held := tx.Exec(ctx, `DELETE FROM activities WHERE id=$1`, id); held == nil || !strings.Contains(held.Error(), "55P03") {
				t.Errorf("could delete a recording: %v", held)
			}
			_ = tx.Rollback(ctx)
		}
		*d.AfterCommit = nil // The process stops after the commit.
		return result, err
	}
	call := f.change("call", bulkRecompute, `{"activity_ids":`+idList(ids...)+`,"scope":["lift_stats"]}`)
	got := f.saved(call)
	repeat, err := f.b.Execute(t.Context(), call, &toolsCaptureSink{})
	for _, summary := range []string{got.Summary, repeat.Summary} {
		if err != nil || !strings.Contains(summary, `"status":"accepted"`) || !strings.Contains(summary, "does not prove") || strings.Contains(summary, `"started"`) {
			t.Errorf("claims a start: %s %v", summary, err)
		}
	}
}
