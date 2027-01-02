package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// workshopReads writes as the application and reads through the gateway, like
// a turn.
type workshopReads struct {
	gearToolFixture
	ctx     context.Context
	gateway *Gateway
	at      time.Time
	ids     map[string]string
}

// newGearReads is an account with one bike that has not taken over its
// workshop.
func newGearReads(t *testing.T) *workshopReads {
	t.Helper()
	fx := newGearToolFixture(t)
	pool, accounts := strict.Open(t)
	fx.db = &database.DB{Pool: pool, Accounts: accounts}
	if err := fx.db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fx.db.ReadonlyPool.Close)
	reg := NewRegistry()
	RegisterAll(reg)
	deps := &Deps{DB: fx.db, Access: accessWith(agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeGear, agent.ScopeActivities, agent.ScopeTags, agent.ScopeRoutes}})}
	return &workshopReads{gearToolFixture: fx, ctx: dbaccount.Authenticated(t.Context(), fx.userID, true, true),
		gateway: NewGateway(reg, deps), at: time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -60), ids: map[string]string{}}
}

// newWorkshopReads is an account that took over an empty workshop sixty days
// ago and then entered a bike with a chain.
func newWorkshopReads(t *testing.T, zone string) *workshopReads {
	t.Helper()
	w := newGearReads(t)
	w.maintenanceExec(t, `DELETE FROM gear WHERE id=$1`, w.gearID)
	w.record(t, w.change("takeover", "account", "", fmt.Sprintf(`{"zone":%q}`, zone)),
		w.change("create", "gear", "bike", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road","attributes":{"bike.drivetrain_type":"chain_derailleur","bike.speeds":12}}}`),
		w.change("create", "part", "chain", `{"identity":{"typeKey":"bike.chain","name":"Chain","attributes":{"bike.speeds":12}}}`),
		w.change("move", "part", "chain", `{"moves":[{"partId":"chain","gearId":"bike","slot":"chain"}]}`))
	return w
}

func (w *workshopReads) change(kind, target, ref, data string) database.WorkshopChange {
	c := database.WorkshopChange{Kind: kind, At: w.at, Target: database.WorkshopRef{Kind: target}, Data: json.RawMessage(data)}
	if id := w.ids[ref]; id != "" {
		c.Target.ID = id
	} else {
		c.Target.LocalRef = ref
	}
	return c
}

func (w *workshopReads) record(t *testing.T, changes ...database.WorkshopChange) []string {
	t.Helper()
	for i := range changes {
		changes[i].Order = int64(i)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Changes: changes}
	// New rides raise the revision as well.
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce((SELECT revision::text FROM workshop_accounts WHERE user_id=$1),'0')`, w.userID).Scan(&r.Revision); err != nil {
		t.Fatal(err)
	}
	preview, err := w.db.PreviewWorkshop(w.ctx, w.userID, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := w.db.CommitWorkshop(w.ctx, w.userID, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	for ref, target := range result.References {
		w.ids[ref] = target.ID
	}
	return result.OperationIDs
}

func (w *workshopReads) task(target, ref, zone, rest string) database.WorkshopChange {
	return w.change("service", target, ref, fmt.Sprintf(`{"service":{"task":{"zone":%q,"start":%q,%s}}}`, zone, w.at.Format(time.RFC3339), rest))
}

// ride records a ride of twenty kilometres with the bike.
func (w *workshopReads) ride(t *testing.T, daysAgo int) {
	t.Helper()
	id, at := uuid.NewString(), time.Now().UTC().AddDate(0, 0, -daysAgo)
	w.maintenanceExec(t, `INSERT INTO activities (id,user_id,sport_type,started_at,ended_at,file_hash,distance_m,moving_time_s,elapsed_time_s,is_group_secondary)
 VALUES ($1,$2,'cycling',$3,$4,$5,20000,3600,3600,false)`, id, w.userID, at, at.Add(time.Hour), "workshop-read-"+id)
	w.maintenanceExec(t, `INSERT INTO activity_gear_assignments (user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','user')`, w.userID, id, w.ids["bike"])
}

// call returns the finished result of the core and its content as JSON.
func (w *workshopReads) call(t *testing.T, tool, args string) (agent.ToolRuntimeResult, map[string]any, error) {
	t.Helper()
	out, err := w.gateway.Read(w.ctx, ReadRequest{
		Access: agent.Assistant(), UserID: w.userID, ToolName: tool, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), Args: json.RawMessage(args)})
	if err != nil {
		return out.Result, nil, err
	}
	raw, err := json.Marshal(out.Result.Result)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	return out.Result, data, nil
}

func (w *workshopReads) read(t *testing.T, tool, args string) map[string]any {
	t.Helper()
	_, data, err := w.call(t, tool, args)
	if err != nil {
		t.Fatalf("%s(%s): %v", tool, args, err)
	}
	return data
}

// intervals returns the intervals of the only component of an answer by name.
func (w *workshopReads) intervals(t *testing.T, args string) (component map[string]any, byName map[string]map[string]any) {
	t.Helper()
	data := w.read(t, "query_gear_maintenance", args)
	components := data["components"].([]any)
	if len(components) != 1 {
		t.Fatalf("%s: %d components: %v", args, len(components), data)
	}
	component, byName = components[0].(map[string]any), map[string]map[string]any{}
	for _, item := range component["intervals"].([]any) {
		interval := item.(map[string]any)
		byName[interval["interval_name"].(string)] = interval
	}
	return component, byName
}

func TestMaintenanceNamesEstimates(t *testing.T) {
	const zone = "Europe/Berlin"
	w := newWorkshopReads(t, zone)
	date := func(days int) string { return time.Now().AddDate(0, 0, days).Format(time.DateOnly) }
	chain := `{"component_id":"` + w.ids["chain"] + `"}`
	w.record(t,
		w.task("part", "chain", zone, `"name":"Replace","conditions":[{"metric":"distance_m","limit":1000000}]`),
		w.task("part", "chain", zone, `"name":"Both","conditions":[{"metric":"distance_m","limit":1000000},{"metric":"elapsed_days","limit":2000}]`),
		w.task("part", "chain", zone, `"name":"Fixed","oneOff":true,"date":"`+date(30)+`"`),
		w.change("rotation", "gear", "bike", `{"rotation":{"kind":"create","group":{"name":"Chains","position":"chain","memberIds":["`+w.ids["chain"]+`"],"interval":{"metric":"distance_m","limit":1000000}}}}`),
	)
	w.ride(t, 50)

	_, got := w.intervals(t, chain)
	for _, name := range []string{"Replace", "Both", "Chains"} {
		i := got[name]
		if i == nil || i["estimate_missing_uses"] != 4.0 || i["next_due_estimated"] == true || i["next_due_window"] != nil {
			t.Errorf("%s with one ride: %v", name, i)
		}
	}
	if i := got["Both"]; i["next_due_at"] == nil || i["next_due_estimated"] != false || i["fixed_due_at"] != nil {
		t.Errorf("fixed date without an estimate: %v", i)
	}

	for day := 48; day > 10; day -= 4 {
		w.ride(t, day)
	}
	_, got = w.intervals(t, chain)
	for _, name := range []string{"Replace", "Both", "Chains"} {
		i := got[name]
		window, _ := i["next_due_window"].(map[string]any)
		if i["next_due_estimated"] != true || window == nil || window["from"] != i["next_due_at"] || window["through"].(string) < window["from"].(string) || i["estimate_missing_uses"] != nil {
			t.Errorf("%s with regular rides: %v", name, i)
		}
	}
	both := got["Both"]
	if fixed, _ := both["fixed_due_at"].(string); fixed <= both["next_due_at"].(string) || got["Replace"]["fixed_due_at"] != nil {
		t.Errorf("fixed date beside the estimate: %v %v", both, got["Replace"])
	}
	for _, item := range both["conditions"].([]any) {
		if c := item.(map[string]any); (c["dueAt"] != nil) != (c["dueEstimated"] == false) || c["metric"] == nil {
			t.Errorf("condition: %v", c)
		}
	}
	if i := got["Fixed"]; i["next_due_at"] != date(30) || i["next_due_estimated"] != false {
		t.Errorf("fixed date: %v", i)
	}

	// The second copy on a part with one interval keeps the date together.
	w.record(t, w.change("create", "part", "spare", `{"identity":{"typeKey":"bike.chain","name":"Spare"}}`),
		w.task("part", "spare", zone, `"name":"Check","oneOff":true,"date":"`+date(20)+`"`))
	part, _ := w.intervals(t, `{"component_id":"`+w.ids["spare"]+`"}`)
	if part["next_due_at"] != date(20) || part["next_due_estimated"] != false {
		t.Errorf("copy on the part: %v", part)
	}
}

// A part with one interval repeats its estimate whole, and a part that was
// hardly in use says how many days and uses an estimate still lacks.
func TestMaintenanceRepeatsEstimatesOnThePart(t *testing.T) {
	const zone = "Europe/Berlin"
	w := newWorkshopReads(t, zone)
	usage := `"name":"Replace","conditions":[{"metric":"distance_m","limit":1000000}]`
	w.record(t, w.task("part", "chain", zone, usage),
		w.change("create", "part", "spare", `{"identity":{"typeKey":"bike.chain","name":"Spare"}}`), w.task("part", "spare", zone, usage))
	for day := 50; day > 10; day -= 4 {
		w.ride(t, day)
	}
	part, got := w.intervals(t, `{"component_id":"`+w.ids["chain"]+`"}`)
	window, _ := part["next_due_window"].(map[string]any)
	if part["next_due_estimated"] != true || window == nil {
		t.Fatalf("part without its estimate: %v", part)
	}
	for _, field := range []string{"next_due_at", "next_due_window"} {
		if !reflect.DeepEqual(part[field], got["Replace"][field]) {
			t.Errorf("%s: %v on the part, %v on the interval", field, part[field], got["Replace"][field])
		}
	}
	from, err := time.Parse(time.DateOnly, window["from"].(string))
	through, err2 := time.Parse(time.DateOnly, window["through"].(string))
	if err != nil || err2 != nil || !from.After(time.Now()) || through.Sub(from) < 6*24*time.Hour {
		t.Errorf("window: %v", window)
	}
	part, got = w.intervals(t, `{"component_id":"`+w.ids["spare"]+`"}`)
	for _, row := range []map[string]any{part, got["Replace"]} {
		if row["estimate_missing_days"] != 28.0 || row["estimate_missing_uses"] != 5.0 || row["next_due_at"] != nil {
			t.Errorf("unused part: %v", row)
		}
	}
}

// Work recorded with a date only keeps its day in every zone, whatever zone
// its task has. A fixed date belongs to the zone of its task.
func TestMaintenanceDaysFollowTheWorkshop(t *testing.T) {
	for _, tc := range []struct{ workshop, task string }{
		{"Europe/Berlin", "America/Los_Angeles"}, {"America/Los_Angeles", "Europe/Berlin"}, {"Pacific/Auckland", "UTC"},
	} {
		w := newWorkshopReads(t, tc.workshop)
		zone, err := time.LoadLocation(tc.workshop)
		if err != nil {
			t.Fatal(err)
		}
		tasks := w.record(t, w.task("part", "chain", tc.task, `"name":"Wax","conditions":[{"metric":"elapsed_days","limit":400}]`),
			w.task("part", "chain", tc.task, `"name":"Replace","oneOff":true,"date":"2035-05-06"`))
		year, month, day := time.Now().In(zone).AddDate(0, 0, -10).Date()
		worked := time.Date(year, month, day, 0, 0, 0, 0, zone)
		service := w.change("service", "part", "chain", `{"service":{"event":{"taskIds":["`+tasks[0]+`"],"description":"Waxed"}}}`)
		service.At = worked
		w.record(t, service)

		want := worked.Format(time.DateOnly)
		component, intervals := w.intervals(t, `{"component_id":"`+w.ids["chain"]+`"}`)
		if at := component["last_service_event_at"].(string); at[:len(want)] != want {
			t.Errorf("%s: last work on the part: %s, want %s", tc.workshop, at, want)
		}
		if got := intervals["Wax"]["last_service_at"]; got != want {
			t.Errorf("%s: last work on the task: %v, want %s", tc.workshop, got, want)
		}
		if since := intervals["Wax"]["conditions"].([]any)[0].(map[string]any)["since"].(string); since[:len(want)] != want {
			t.Errorf("%s: start of the condition: %s, want %s", tc.workshop, since, want)
		}
		if got := intervals["Replace"]["next_due_at"]; got != "2035-05-06" {
			t.Errorf("%s: fixed date: %v", tc.workshop, got)
		}
		event := w.read(t, "gear_service_events", `{"component_id":"`+w.ids["chain"]+`"}`)["events"].([]any)[0].(map[string]any)
		at, err := time.Parse(time.RFC3339Nano, event["performed_at"].(string))
		if err != nil || !at.Equal(worked) || at.Format(time.DateOnly) != want {
			t.Errorf("%s: work: %v, want %s", tc.workshop, event, want)
		}
	}
}

// Tasks of the gear itself have no component. The offset an answer names for
// them leads to the next ones, each exactly once.
func TestMaintenancePagesTasksOfTheGear(t *testing.T) {
	w := newWorkshopReads(t, "Europe/Berlin")
	bike := `{"gear_id":"` + w.ids["bike"] + `","interval_offset":%d%s}`
	if _, _, err := w.call(t, "query_gear_maintenance", fmt.Sprintf(bike, 0, "")); err == nil {
		t.Error("gear without own tasks was paged")
	}
	var tasks []database.WorkshopChange
	for i := range 23 {
		tasks = append(tasks, w.task("gear", "bike", "Europe/Berlin", fmt.Sprintf(`"name":"Check %02d","conditions":[{"metric":"distance_m","limit":%d}]`, i, (i+1)*100000)))
	}
	tasks = append(tasks, w.task("part", "chain", "Europe/Berlin", `"name":"Wax","conditions":[{"metric":"distance_m","limit":300000}]`))
	w.record(t, tasks...)

	rows := func(args string) []any {
		data := w.read(t, "query_gear_maintenance", args)
		if own := data["filters"].(map[string]any)[agent.OwnTasksFilter]; (own == true) != strings.Contains(args, "interval_offset") {
			t.Errorf("%s: own tasks only: %v", args, own)
		}
		return data["components"].([]any)
	}
	seen, next := map[string]int{}, 0.0
	for _, item := range rows(`{"gear_id":"` + w.ids["bike"] + `"}`) {
		row := item.(map[string]any)
		if row["component_id"] != nil {
			continue
		}
		for _, interval := range row["intervals"].([]any) {
			seen[interval.(map[string]any)["interval_name"].(string)]++
		}
		next, _ = row["next_interval_offset"].(float64)
	}
	if next != 2 {
		t.Fatalf("the gear names offset %v", next)
	}
	// Offset 0 leaves out the parts as well, and the answer says so.
	if page := rows(fmt.Sprintf(bike, 0, "")); len(page) != 1 || page[0].(map[string]any)["component_id"] != nil {
		t.Errorf("first page of the gear: %v", page)
	}
	for next > 0 {
		page := rows(fmt.Sprintf(bike, int(next), ""))
		row := page[0].(map[string]any)
		if len(page) != 1 || row["component_id"] != nil || row["interval_count"] != 23.0 {
			t.Fatalf("not only the tasks of the gear: %v", page)
		}
		for _, interval := range row["intervals"].([]any) {
			seen[interval.(map[string]any)["interval_name"].(string)]++
		}
		next, _ = row["next_interval_offset"].(float64)
	}
	if len(seen) != 23 || seen["Wax"] != 0 {
		t.Errorf("tasks: %v", seen)
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s appears %d times", name, n)
		}
	}
	for _, rest := range []string{`,"offset":1`, `,"component_type":"bike.chain"`, `,"status":"stored"`, `,"gear_query":"Other"`} {
		if _, got, err := w.call(t, "query_gear_maintenance", fmt.Sprintf(bike, 0, rest)); err == nil {
			t.Errorf("%s: %v", rest, got)
		}
	}
}

// Each work names the part it was done on, or the gear for work on the gear
// itself, in an ID that the other gear tools accept.
func TestServiceEventsNameTheirItem(t *testing.T) {
	w := newWorkshopReads(t, "Europe/Berlin")
	w.at = w.at.Add(time.Hour)
	w.record(t, w.change("service", "part", "chain", `{"service":{"event":{"description":"Waxed"}}}`),
		w.change("service", "gear", "bike", `{"service":{"event":{"description":"Washed"}}}`))
	want := map[string][2]any{"Waxed": {w.ids["chain"], nil}, "Washed": {nil, w.ids["bike"]}}
	events := w.read(t, "gear_service_events", `{"gear_id":"`+w.ids["bike"]+`"}`)["events"].([]any)
	for _, item := range events {
		event := item.(map[string]any)
		if got := [2]any{event["component_id"], event["gear_id"]}; got != want[event["description"].(string)] {
			t.Errorf("work names %v: %v", got, event)
		}
	}
	if len(events) != 2 {
		t.Errorf("events: %v", events)
	}

	w = newGearReads(t)
	component := w.insertComponent(t, "Drive", "chain")
	w.maintenanceExec(t, `INSERT INTO gear_service_events (component_id,description,performed_at) VALUES ($1,'Oiled',now())`, component)
	events = w.read(t, "gear_service_events", `{"gear_id":"`+w.gearID+`"}`)["events"].([]any)
	if event := events[0].(map[string]any); len(events) != 1 || event["component_id"] != component || event["gear_id"] != nil {
		t.Errorf("without the workshop: %v", events)
	}
}

// An account without the workshop has entered dates only.
func TestMaintenanceMarksEnteredDates(t *testing.T) {
	w := newGearReads(t)
	component := w.insertComponent(t, "Drive", "chain")
	w.maintenanceExec(t, `INSERT INTO gear_service_intervals (component_id,name,metric_key,interval_type,interval_value,next_due_at)
 VALUES ($1,'Check','elapsed_days','elapsed_days',100,'2031-02-03T00:00:00Z'),($1,'Oil','distance_m','distance_m',1000,NULL)`, component)
	_, got := w.intervals(t, `{"component_id":"`+component+`"}`)
	if i := got["Check"]; i["next_due_at"] != "2031-02-03" || i["next_due_estimated"] != false {
		t.Errorf("entered date: %v", i)
	}
	if i := got["Oil"]; i["next_due_at"] != nil || i["next_due_estimated"] != nil {
		t.Errorf("no date: %v", i)
	}
	// Such an account has no tasks of the gear itself.
	if _, _, err := w.call(t, "query_gear_maintenance", `{"gear_id":"`+w.gearID+`","interval_offset":0}`); err == nil {
		t.Error("tasks of the gear itself were paged")
	}
}

// suggest adds equipment that the account never confirmed, next to an entry
// it did.
func (w *workshopReads) suggest(t *testing.T) {
	t.Helper()
	w.maintenanceExec(t, `INSERT INTO gear (user_id,name,type,scope,review_status) VALUES
 ($1,'Fixture open','bike','bike','pending_review'),($1,'Fixture declined','bike','bike','rejected'),($1,'Fixture kept','bike','bike','confirmed')`, w.userID)
}

// Suggested gear can still be found and says that it is only a suggestion.
func TestSuggestedGearIsMarked(t *testing.T) {
	w := newGearReads(t)
	w.suggest(t)
	want := map[string]any{"Fixture Bike": nil, "Fixture kept": nil, "Fixture open": "pending_review", "Fixture declined": "rejected"}
	for tool, args := range map[string]string{"gear_list": `{}`, "get_gear_stats": `{}`, "find_gear": `{"query":"fixture"}`} {
		rows := w.read(t, tool, args)["gear"].([]any)
		if len(rows) != len(want) {
			t.Errorf("%s: %v", tool, rows)
		}
		for _, item := range rows {
			row := item.(map[string]any)
			if got, named := row["review_status"]; got != want[row["name"].(string)] || named != (got != nil) {
				t.Errorf("%s: %v", tool, row)
			}
		}
	}
}

// Suggested gear comes from documents. A result that names it is marked like
// text from a document, on every way to its name. All other results are not.
func TestResultsWithSuggestedGearAreForeign(t *testing.T) {
	w := newGearReads(t)
	component := w.insertComponent(t, "Drive", "chain")
	w.maintenanceExec(t, `INSERT INTO gear_service_events (component_id,description,performed_at) VALUES ($1,'Oiled',now())`, component)
	w.maintenanceExec(t, `INSERT INTO gear_service_intervals (component_id,name,metric_key,interval_type,interval_value) VALUES ($1,'Oil','distance_m','distance_m',1000)`, component)
	w.ids["bike"] = w.gearID
	w.ride(t, 1)
	w.maintenanceExec(t, `UPDATE gear_components SET total_distance_m=20000 WHERE id=$1`, component)
	var activity string
	if err := w.pool.QueryRow(t.Context(), `SELECT activity_id::text FROM activity_gear_assignments WHERE gear_id=$1`, w.gearID).Scan(&activity); err != nil {
		t.Fatal(err)
	}
	other := w.insertUser(t)
	w.maintenanceExec(t, `INSERT INTO gear (user_id,name,type,scope,review_status) VALUES ($1,'Fixture other','bike','bike','pending_review')`, other)

	gear, part := `{"gear_id":"`+w.gearID+`"}`, `{"component_id":"`+component+`"}`
	reads := map[string]string{"gear_list": `{}`, "get_gear_stats": `{}`, "find_gear": `{"query":"fixture"}`,
		"resolve_entity": `{"entity_type":"gear","query":"fixture"}`, "gear_component_detail": gear, "gear_service_events": part,
		"query_gear_maintenance": part, "get_gear_for_activity": `{"activity_id":"` + activity + `"}`, "get_activity_detail": `{"activity_id":"` + activity + `"}`}
	check := func(state string, foreign func(tool string) bool) {
		t.Helper()
		for tool, args := range reads {
			result, data, err := w.call(t, tool, args)
			if err != nil {
				t.Fatalf("%s: %v", tool, err)
			}
			if result.NoForeignText == foreign(tool) || namesSuggestedGear(data) != foreign(tool) {
				t.Errorf("%s, %s: free of foreign text %t: %v", state, tool, result.NoForeignText, data)
			}
		}
	}
	alert := func(field string) any {
		t.Helper()
		alerts := w.read(t, "query_gear_maintenance", part)["alerts"].([]any)
		if len(alerts) != 1 {
			t.Fatalf("alerts: %v", alerts)
		}
		return alerts[0].(map[string]any)[field]
	}
	check("own gear", func(string) bool { return false })
	// The list of components and the service history name only the component.
	onlyPart := func(tool string) bool { return tool == "gear_component_detail" || tool == "gear_service_events" }
	for _, review := range []string{"pending_review", "rejected"} {
		w.maintenanceExec(t, `UPDATE gear SET review_status=$2 WHERE id=$1`, w.gearID, review)
		check("gear "+review, func(tool string) bool { return !onlyPart(tool) })
		if got := alert("gear_review_status"); got != review {
			t.Errorf("alert of %s gear: %v", review, got)
		}
		w.maintenanceExec(t, `UPDATE gear SET review_status='confirmed' WHERE id=$1`, w.gearID)
		w.maintenanceExec(t, `UPDATE gear_components SET review_status=$2 WHERE id=$1`, component, review)
		check("component "+review, func(tool string) bool { return onlyPart(tool) || tool == "query_gear_maintenance" })
		if got := alert("review_status"); got != review {
			t.Errorf("alert of a %s component: %v", review, got)
		}
		w.maintenanceExec(t, `UPDATE gear_components SET review_status='none' WHERE id=$1`, component)
	}
	for entity, query := range map[string]string{"activity": "ride", "tag": "a", "route": "a"} {
		if result, _, err := w.call(t, "resolve_entity", `{"entity_type":"`+entity+`","query":"`+query+`"}`); err != nil || !result.NoForeignText {
			t.Errorf("%s: %+v, %v", entity, result, err)
		}
	}
}
