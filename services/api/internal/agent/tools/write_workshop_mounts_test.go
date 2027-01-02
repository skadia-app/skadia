package tools

import (
	"bytes"
	"encoding/json"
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

// mountOperations is an account with a bike and two chains in storage. What
// the user does in the workshop goes through owner.
type mountOperations struct {
	*operationFixture
	owner *workshopReads
}

func registerMountTools(g *Gateway) {
	for _, tool := range append(workshopTools(), MountWorkshopPartsTool()) {
		g.Registry.Register(tool)
	}
}

func newMountOperations(t *testing.T, tracers ...pgx.QueryTracer) mountOperations {
	t.Helper()
	f := newWorkshopOperations(t, true, tracers...)
	for _, g := range []*Gateway{f.a, f.b} {
		registerMountTools(g)
	}
	x := mountOperations{f, &workshopReads{db: f.b.Deps.DB, pool: f.db, userID: f.req.UserID, ctx: f.ctx,
		at: time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -40), ids: map[string]string{}}}
	x.owner.record(t,
		x.owner.change("create", "gear", "bike", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Private bike"}}`),
		x.owner.change("status", "gear", "bike", `{"state":"active"}`),
		x.owner.change("create", "part", "old", `{"identity":{"typeKey":"bike.chain","name":"Private old chain"}}`),
		x.owner.change("create", "part", "next", `{"identity":{"typeKey":"bike.chain","name":"Private next chain"}}`))
	return x
}

func (x mountOperations) day(n int) string {
	return time.Now().UTC().AddDate(0, 0, -n).Format(time.DateOnly)
}

// mount is the input for one chain on the bike.
func (x mountOperations) mount(part string, daysAgo int, more string) string {
	return fmt.Sprintf(`{"mounts":[{"part_id":%q,"holder_id":%q,"holder_kind":"gear","day":%q%s}]}`, x.owner.ids[part], x.owner.ids["bike"], x.day(daysAgo), more)
}

func (x mountOperations) refuse(t *testing.T, args, want string) {
	t.Helper()
	x.req.ToolName, x.req.RequestID, x.req.Args = "mount_workshop_parts", uuid.NewString(), json.RawMessage(args)
	got, err := x.a.SubmitOperation(x.ctx, x.req)
	if err == nil {
		t.Fatalf("%s: %s", args, got.State)
	}
	if text := failedChange(x.req, err).Summary; !strings.Contains(text, want) || strings.Contains(text, "Private") {
		t.Fatalf("want %q, got %q (%v)", want, text, err)
	}
	x.assert(t, "SELECT NOT EXISTS(SELECT FROM agent_operations WHERE user_id=$1 AND request_id=$2)", x.req.UserID, x.req.RequestID)
}

func (x mountOperations) moves(t *testing.T, want int) {
	t.Helper()
	x.assert(t, "SELECT count(*)=$2 FROM workshop_operations WHERE user_id=$1 AND kind='move'", x.req.UserID, want)
}

func TestMountOperationSwapsAfterApproval(t *testing.T) {
	x := newMountOperations(t)
	first := x.mount("old", 30, "")
	x.workshopCall(t, "mount_workshop_parts", first, OperationExecuted)
	x.moves(t, 1)

	x.refuse(t, x.mount("next", 10, ""), "Entry 1 of mounts: Another part has the place")
	swap := x.mount("next", 10, fmt.Sprintf(`,"replaces":[{"part_id":%q,"then":"retired"}]`, x.owner.ids["old"]))
	x.workshopCall(t, "mount_workshop_parts", swap, OperationPending)
	o := x.latest(t)
	if !bytes.Contains(o.Preview, []byte("Private old chain")) || !bytes.Contains(o.Preview, []byte("Private next chain")) || o.Summary != "Install 1 workshop part" {
		t.Fatalf("%s: %s", o.Summary, o.Preview)
	}
	x.moves(t, 1)

	// An interval the user adds meanwhile would continue on the new chain.
	x.owner.at = x.owner.at.AddDate(0, 0, 15)
	x.owner.record(t, x.owner.task("part", "old", "UTC", `"name":"Private wax","conditions":[{"metric":"distance_m","limit":300000}]`))
	next, err := x.b.ApproveOperation(x.ctx, x.req.UserID, o.ID, o.PreviewHash)
	if err != nil || next.State != OperationPending || next.PreviewHash == o.PreviewHash || !bytes.Contains(next.Preview, []byte("Private wax")) {
		t.Fatalf("expected a new preview: %s %s %v", next.State, next.Preview, err)
	}
	x.moves(t, 1)
	done, err := x.a.ApproveOperation(x.ctx, x.req.UserID, o.ID, next.PreviewHash)
	if err != nil || done.State != OperationExecuted {
		t.Fatalf("approval: %s %v", done.State, err)
	}

	// The same installation under a new request changes nothing, also with
	// the old chain long retired.
	x.assert(t, "SELECT status='retired' FROM gear_components WHERE id=$1", x.owner.ids["old"])
	var before, after int
	count := func(n *int) {
		if err := x.db.QueryRow(x.ctx, "SELECT count(*) FROM workshop_operations WHERE user_id=$1", x.req.UserID).Scan(n); err != nil {
			t.Fatal(err)
		}
	}
	count(&before)
	x.req.RequestID = uuid.NewString()
	again, err := x.a.SubmitOperation(x.ctx, x.req)
	if count(&after); err != nil || again.State != OperationExecuted || before != after || !bytes.Contains(again.Result, []byte(`"changed": false`)) {
		t.Fatalf("%d entries became %d: %s %s %v", before, after, again.State, again.Result, err)
	}
}

// The place is free when the change is judged and taken when it is saved.
func TestMountOperationLosesItsPlace(t *testing.T) {
	trace := &beforeWorkshopLock{}
	x := newMountOperations(t, trace)
	trace.edit = func() {
		x.owner.record(t, x.owner.change("move", "part", "old", fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"chain"}]}`, x.owner.ids["old"], x.owner.ids["bike"])))
	}
	x.refuse(t, x.mount("next", 10, ""), "Another part has the place")
	if trace.edit != nil {
		t.Fatal("the place was not taken in between")
	}
	x.moves(t, 1)
}

func TestMountOperationRefuses(t *testing.T) {
	x := newMountOperations(t)
	const missing = "identifier is unknown or unavailable"
	other := newMountOperations(t)
	replaces := func(id string) string { return fmt.Sprintf(`,"replaces":[{"part_id":%q,"then":"stored"}]`, id) }
	for _, id := range []string{uuid.NewString(), other.owner.ids["next"]} {
		x.refuse(t, strings.Replace(x.mount("next", 10, ""), x.owner.ids["next"], id, 1), missing)
		x.refuse(t, x.mount("next", 10, replaces(id)), missing)
	}
	for _, id := range []string{uuid.NewString(), other.owner.ids["bike"]} {
		x.refuse(t, strings.Replace(x.mount("next", 10, ""), x.owner.ids["bike"], id, 1), missing)
	}
	// One entry that cannot be made refuses the others as well.
	both := strings.Replace(x.mount("old", 10, ""), "]}", ","+strings.TrimPrefix(x.mount("next", 10, `,"slot":"saddle"`), `{"mounts":[`), 1)
	x.refuse(t, both, "Entry 2 of mounts: The part does not fit there")
	x.refuse(t, x.mount("next", -2, ""), "must not be in the future")
	x.moves(t, 0)

	bad := x.req
	bad.ToolName, bad.RequestID, bad.Args = "mount_workshop_parts", uuid.NewString(), json.RawMessage(x.mount("next", 10, replaces("x' OR true")))
	if _, err := x.a.SubmitOperation(x.ctx, bad); err == nil || strings.Contains(failedChange(bad, err).Summary, "OR true") {
		t.Fatalf("identifier: %v", err)
	}
	x.exec(t, `UPDATE agent_accesses SET write_scopes='[]' WHERE id=$1`, x.req.Access.ExternalID())
	bad.RequestID, bad.Args = uuid.NewString(), json.RawMessage(x.mount("next", 10, ""))
	if got, err := x.a.SubmitOperation(x.ctx, bad); err == nil {
		t.Fatalf("without the right: %s", got.State)
	}
	x.moves(t, 0)

	inactive := newWorkshopOperations(t, false)
	registerMountTools(inactive.a)
	inactive.req.ToolName, inactive.req.Args = "mount_workshop_parts", json.RawMessage(x.mount("next", 10, ""))
	if got, err := inactive.a.SubmitOperation(inactive.ctx, inactive.req); err == nil {
		t.Fatalf("without a workshop: %s", got.State)
	} else if text := failedChange(inactive.req, err).Summary; !strings.Contains(text, "active workshop") {
		t.Fatal(text)
	}
}

// The places a program reads are the input of the installation.
func TestWorkshopPlacesLeadToMounts(t *testing.T) {
	x := newMountOperations(t)
	if err := x.owner.db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.owner.db.ReadonlyPool.Close)
	reg := NewRegistry()
	RegisterAll(reg)
	x.owner.gateway = NewGateway(reg, &Deps{DB: x.owner.db, Access: accessWith(agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeGear}})})
	read := func(more string) map[string]any {
		t.Helper()
		page := x.owner.read(t, "workshop_places", fmt.Sprintf(`{"gear_id":%q,"day":%q%s}`, x.owner.ids["bike"], x.day(10), more))
		if page["day"] != x.day(10) || page["total"] != 1.0 {
			t.Fatal(page)
		}
		row := firstWorkshopEntry(t, page)
		if row["holder_id"] != x.owner.ids["bike"] || row["holder_kind"] != "gear" || row["holder_name"] != "Private bike" {
			t.Fatal(row)
		}
		row["part_mountable"] = page["part_mountable"]
		return row
	}
	next := fmt.Sprintf(`,"part_id":%q`, x.owner.ids["next"])
	if row := read(next); row["state"] != string(database.WorkshopPlaceFree) || row["part_mountable"] != true {
		t.Fatal(row)
	}
	slot := read(`,"type_key":"bike.chain"`)["slot"].(string)
	x.workshopCall(t, "mount_workshop_parts", x.mount("old", 20, fmt.Sprintf(`,"slot":%q`, slot)), OperationExecuted)

	row := read(next)
	occupants := row["occupants"].([]any)
	if row["state"] != string(database.WorkshopPlaceOccupied) || len(occupants) != 1 || occupants[0].(map[string]any)["part_id"] != x.owner.ids["old"] || occupants[0].(map[string]any)["since"] == nil {
		t.Fatal(row)
	}
	if row := read(fmt.Sprintf(`,"part_id":%q`, x.owner.ids["old"])); row["part_mountable"] != false {
		t.Fatal(row)
	}
	for _, args := range []string{`{"gear_id":%q}`, `{"gear_id":%q,"type_key":"bike.nothing"}`, `{"gear_id":%q,"type_key":"bike.chain","day":"2999-01-01"}`} {
		if _, _, err := x.owner.call(t, "workshop_places", fmt.Sprintf(args, x.owner.ids["bike"])); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
}

func TestMountOperationGainsItsPlace(t *testing.T) {
	trace := &beforeWorkshopLock{}
	x := newMountOperations(t, trace)
	x.workshopCall(t, "mount_workshop_parts", x.mount("old", 30, ""), OperationExecuted)
	request := x.mount("next", 10, "")
	x.refuse(t, request, "Another part has the place")
	// A removal entered before the requested day makes the new installation
	// valid between the two passes, but the first pass had no matching plan.
	trace.edit = func() {
		x.owner.at = x.owner.at.AddDate(0, 0, 20)
		x.owner.record(t, x.owner.change("move", "part", "old", fmt.Sprintf(`{"moves":[{"partId":%q}]}`, x.owner.ids["old"])))
	}
	x.workshopCall(t, "mount_workshop_parts", request, OperationPending)
	o := x.latest(t)
	if trace.edit != nil || o.PreviewHash == "" || !bytes.Contains(o.Preview, []byte("Private next chain")) {
		t.Fatalf("missing new preview: %s", o.Preview)
	}
	x.moves(t, 2)
	if got, err := x.b.ApproveOperation(x.ctx, x.req.UserID, o.ID, o.PreviewHash); err != nil || got.State != OperationExecuted {
		t.Fatalf("approval: %s %v", got.State, err)
	}
	x.moves(t, 3)
}
