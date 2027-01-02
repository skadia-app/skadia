package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func confirmedGearWrite(t *testing.T, fx gearToolFixture, tool, callID, args string) (*ExecutionEnvelope, ToolExecutionRequest) {
	t.Helper()
	envelope := gearWriteEnvelope(t, fx, tool)
	req := ToolExecutionRequest{Access: agent.Assistant(), UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: callID, ToolName: tool, Args: json.RawMessage(args)}
	if _, err := envelope.PrepareConfirmation(dbaccount.As(t.Context(), fx.userID), req); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, envelope, req.SessionID, req.ToolCallID)
	return envelope, req
}

// A confirmation from before the switch keeps its meaning afterwards: the
// part is added through the workshop journal.
func TestWorkshopAssistantWriteAfterTakeover(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	envelope, req := confirmedGearWrite(t, fx, "add_gear_component", "late-add", `{"gear_id":"`+fx.gearID+`","name":"Chain","type":"chain"}`)
	if res, err := fx.db.RunWorkshopTakeover(ctx, fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	if _, err := envelope.ExecuteConfirmed(ctx, req); err != nil {
		t.Fatalf("add part after takeover: %v", err)
	}
	var mounted, entries int
	if err := fx.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gear_components WHERE user_id=$1 AND gear_id=$2),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND source='assistant')`, fx.userID, fx.gearID).Scan(&mounted, &entries); err != nil || mounted != 1 || entries != 2 {
		t.Fatalf("mounted=%d assistant entries=%d %v", mounted, entries, err)
	}

	// The bike has one place for a rotation. A second group needs a choice
	// only the workshop offers.
	part := ""
	if err := fx.pool.QueryRow(ctx, `SELECT id FROM gear_components WHERE user_id=$1`, fx.userID).Scan(&part); err != nil {
		t.Fatal(err)
	}
	spare, err := fx.db.CreateComponent(ctx, fx.gearID, &model.GearComponentCreate{Name: "Spare", Type: "chain"})
	if err != nil {
		t.Fatal(err)
	}
	rotation := `{"gear_id":"` + fx.gearID + `","name":"Rotation","component_ids":["` + part + `","` + spare.ID + `"]}`
	envelope, req = confirmedGearWrite(t, fx, "create_chain_rotation", "rotation", rotation)
	if _, err := envelope.ExecuteConfirmed(ctx, req); err != nil {
		t.Fatalf("create the rotation after takeover: %v", err)
	}
	if n := fx.journal(t, "rotation"); n != 1 {
		t.Fatalf("journal has %d rotations, want 1", n)
	}
	envelope, req = confirmedGearWrite(t, fx, "create_chain_rotation", "rotation-again", rotation)
	if _, err := envelope.ExecuteConfirmed(ctx, req); err == nil || !strings.HasPrefix(err.Error(), "WORKSHOP_REVIEW_REQUIRED: ") {
		t.Fatalf("expected an explained workshop conflict, got %v", err)
	}
}

func switchedGearToolFixture(t *testing.T) gearToolFixture {
	t.Helper()
	fx := newGearToolFixture(t)
	if res, err := fx.db.RunWorkshopTakeover(t.Context(), fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	return fx
}

func (fx gearToolFixture) journal(t *testing.T, kind string) (n int) {
	t.Helper()
	if err := fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND kind=$2 AND source='assistant'`, fx.userID, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWorkshopAssistantEditsDetails(t *testing.T) {
	fx := switchedGearToolFixture(t)
	for tool, args := range map[string]string{
		"update_gear_metadata":           `{"gear_id":"` + fx.gearID + `","fields":{"name":"Gravel","brand":"Acme"}}`,
		"update_gear_default_predicates": `{"gear_id":"` + fx.gearID + `","predicates":[{"sport_type":"running"}]}`,
	} {
		envelope, req := confirmedGearWrite(t, fx, tool, tool, args)
		if _, err := envelope.ExecuteConfirmed(t.Context(), req); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	if n := fx.journal(t, "edit"); n != 2 {
		t.Fatalf("journal has %d edits, want 2", n)
	}
	g, err := fx.db.GetGear(t.Context(), fx.gearID)
	if err != nil || g.Name != "Gravel" || g.Brand == nil || *g.Brand != "Acme" || len(g.ApplicableSportPredicates) != 1 {
		t.Fatalf("gear: %+v %v", g, err)
	}
}

func TestWorkshopAssistantReadsServiceHistory(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	part, err := fx.db.CreateComponent(ctx, fx.gearID, &model.GearComponentCreate{Name: "Chain", Type: "bike.chain"})
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2024-01-02", "2024-03-04"} {
		if _, err := fx.db.CreateServiceEvent(ctx, part.ID, &database.ServiceEventCreate{PerformedAt: day, Description: &day}); err != nil {
			t.Fatal(err)
		}
	}
	// The owner pool stands in for the reader in the checks of the content.
	deps := &Deps{DB: fx.db, Readonly: fx.pool}
	// Under the read-only role itself the account gets its own entries.
	underReader, err := executeGearServiceEvents(ctx, readerDeps(t, fx.db), fx.userID, json.RawMessage(`{"component_id":"`+part.ID+`"}`))
	if err != nil || underReader.(map[string]any)["count"] != 2 {
		t.Fatalf("under the read-only role: %+v, %v", underReader, err)
	}
	for _, args := range []string{`{"component_id":"` + part.ID + `"}`, `{"gear_id":"` + fx.gearID + `","order":"asc","limit":1}`} {
		got, err := executeGearServiceEvents(ctx, deps, fx.userID, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		events := got.(map[string]any)["events"].([]map[string]any)
		want, first := 2, "2024-03-04"
		if strings.Contains(args, "asc") {
			want, first = 1, "2024-01-02"
		}
		if len(events) != want || events[0]["description"] != first || events[0]["component_name"] != "Chain" {
			t.Fatalf("%s: %+v", args, events)
		}
	}
	got, err := executeGearServiceEvents(ctx, deps, fx.insertUser(t), json.RawMessage(`{"component_id":"`+part.ID+`"}`))
	if err != nil || got.(map[string]any)["count"] != 0 {
		t.Fatalf("another account sees the part's work: %+v %v", got, err)
	}
}

// A failed completion rolls back the journal and its callbacks. Only the
// successful attempt may leave a change or run follow-up work.
func TestWorkshopAssistantCompletesActionOnce(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	exec := func(sql string) {
		t.Helper()
		if _, err := fx.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Fails the first attempt of this user to record an executed action.
	exec(`CREATE SEQUENCE test_action_attempts`)
	exec(`CREATE FUNCTION test_action_fails() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.user_id='` + fx.userID + `' AND NEW.result_status='executed' AND nextval('test_action_attempts')=1 THEN RAISE EXCEPTION 'connection lost'; END IF;
 RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_action_fails BEFORE UPDATE ON agent_audit_log FOR EACH ROW EXECUTE FUNCTION test_action_fails()`)
	defer func() {
		exec(`DROP TRIGGER test_action_fails ON agent_audit_log`)
		exec(`DROP FUNCTION test_action_fails`)
		exec(`DROP SEQUENCE test_action_attempts`)
	}()
	for _, call := range []string{"first", "second"} {
		envelope, req := confirmedGearWrite(t, fx, "add_gear_component", call, `{"gear_id":"`+fx.gearID+`","name":"`+call+`","type":"chain"}`)
		tool, _ := envelope.Registry.Get(req.ToolName)
		write := tool.ExecuteWrite
		attempts := 0
		finished := make(chan int, 3)
		tool.ExecuteWrite = func(c context.Context, d *WriteExecutionDeps, id string, args json.RawMessage) (any, error) {
			attempts++
			n := attempts
			if err := appendAfterCommit(d, func(context.Context) { finished <- n }); err != nil {
				return nil, err
			}
			return write(c, d, id, args)
		}
		if _, err := envelope.ExecuteConfirmed(ctx, req); err != nil {
			t.Fatalf("%s action: %v", call, err)
		}
		select {
		case n := <-finished:
			if n != attempts {
				t.Fatalf("started callbacks of rolled back attempt %d", n)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing callback")
		}
	}
	var attempts int
	if err := fx.pool.QueryRow(ctx, `SELECT last_value FROM test_action_attempts`).Scan(&attempts); err != nil || attempts != 3 {
		t.Fatalf("recorded in %d attempts, %v", attempts, err)
	}
	if n := fx.journal(t, "create"); n != 2 {
		t.Fatalf("two actions recorded %d parts", n)
	}
}

// Simultaneous actions must make progress with a bounded pool.
func TestWorkshopAssistantActionsShareThePool(t *testing.T) {
	fx := switchedGearToolFixture(t)
	cfg := fx.pool.Config()
	cfg.MaxConns = maxConcurrentActions + 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	small := fx
	small.pool, small.db = pool, &database.DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const actions = 2 * maxConcurrentActions
	var run []func() error
	for i := range actions {
		envelope, req := confirmedGearWrite(t, small, "add_gear_component", fmt.Sprintf("add-%d", i),
			fmt.Sprintf(`{"gear_id":"%s","name":"Part %d","type":"chain"}`, fx.gearID, i))
		run = append(run, func() error {
			_, err := envelope.ExecuteConfirmed(ctx, req)
			return err
		})
	}
	errs := make([]error, actions)
	var wg sync.WaitGroup
	for i, execute := range run {
		wg.Go(func() { errs[i] = execute() })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("actions at once: %v", err)
	}
	if n := fx.journal(t, "create"); n != actions {
		t.Fatalf("journal has %d parts, want %d", n, actions)
	}
}

// Gear added without sports gets none, as the confirmation assumes. The type
// must not make it the default for future activities.
func TestAssistantGearWithoutSportsHasNone(t *testing.T) {
	for name, fixture := range map[string]func(*testing.T) gearToolFixture{"workshop": switchedGearToolFixture, "without workshop": newGearToolFixture} {
		t.Run(name, func(t *testing.T) {
			fx := fixture(t)
			for item, sports := range map[string]string{"None": "", "Empty": `,"applicable_sport_predicates":[]`, "Stated": `,"applicable_sport_predicates":[{"sport_type":"cycling"}]`} {
				envelope, req := confirmedGearWrite(t, fx, "create_gear", "create-"+item, `{"name":"`+item+`","gear_type":"bike"`+sports+`}`)
				if _, err := envelope.ExecuteConfirmed(t.Context(), req); err != nil {
					t.Fatalf("%s: %v", item, err)
				}
			}
			var got string
			if err := fx.pool.QueryRow(t.Context(), `SELECT string_agg(name || ' ' || jsonb_path_query_array(applicable_sport_predicates, '$[*].sport_type'), ', ' ORDER BY name)
 FROM gear WHERE user_id=$1 AND name IN ('None','Empty','Stated')`, fx.userID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := `Empty [], None [], Stated ["cycling"]`; got != want {
				t.Fatalf("sports: %s, want %s", got, want)
			}
		})
	}
}

func TestWorkshopAssistantDefaultsOnProposal(t *testing.T) {
	db, owner := strictEnvelopeDB(t)
	ctx := dbaccount.As(t.Context(), owner)
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("activate: %+v %v", res, err)
	}
	fx := gearToolFixture{db: db, userID: owner, pool: testdb.Open(t)}
	proposal := insertGearWithAttrsAndReview(t, fx, "Proposed bike", "bike", "bike", "pending_review", map[string]any{})
	envelope, req := confirmedGearWrite(t, fx, "update_gear_default_predicates", "proposal-defaults", `{"gear_id":"`+proposal+`","predicates":[{"sport_type":"cycling"}]}`)
	if _, err := envelope.ExecuteConfirmed(ctx, req); err != nil {
		t.Fatal(err)
	}
	var applied bool
	if err := fx.pool.QueryRow(t.Context(), `SELECT review_status='pending_review' AND applicable_sport_predicates->0->>'sport_type'='cycling'
 FROM gear WHERE id=$1 AND user_id=$2`, proposal, fx.userID).Scan(&applied); err != nil || !applied {
		t.Fatalf("proposal defaults: %v %v", applied, err)
	}
}
