package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopOffer(t *testing.T) {
	reg := catalogTestRegistry()
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess()}))
	for _, tc := range []struct {
		budget, capability string
		shown              bool
	}{
		{"", "", false}, {"tiny", "large", false}, {"small", "large", false}, {"large", "small", false}, {"large", "tiny", false},
		{"medium", "medium", true}, {"large", "large", true},
	} {
		profile := agent.ProfileResolution{BudgetProfile: tc.budget, CapabilityProfile: tc.capability}
		ctx := agent.WithProfileResolution(t.Context(), profile)
		catalog := runtime.ToolCatalog(ctx, agent.ToolCatalogRequest{Profile: profile})
		manifest, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{UserID: "user", ToolName: "get_agent_capability_manifest", Args: json.RawMessage(`{}`)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range workshopTools() {
			name := tool.Name
			_, known := catalog.ReadTools[name]
			if known != tc.shown || offers(catalog, name) != tc.shown || catalog.Unavailable[name] != "" || strings.Contains(manifest.Summary, name) != tc.shown {
				t.Errorf("%+v: %s offer differs", tc, name)
			}
			if !tc.shown {
				_, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{UserID: "user", ToolName: name}, nil)
				if !errors.Is(err, agent.ErrUnknownTool) {
					t.Errorf("%s guessed: %v", name, err)
				}
			}
		}
	}
	access := agent.ExternalAccess(uuid.NewString())
	for _, scope := range []agent.ReadScope{agent.ScopeGear, agent.ScopeDocuments, agent.ScopePublic} {
		catalog := reg.Catalog(agent.ToolCatalogRequest{Access: access}, defaultRights().Without(scope), nil)
		for _, tool := range workshopTools() {
			want := scope != agent.ScopeGear && (scope != agent.ScopeDocuments || tool.Name != "workshop_costs")
			if offers(catalog, tool.Name) != want {
				t.Errorf("without %s: %s", scope, tool.Name)
			}
		}
	}
}

func TestWorkshopReadsValidateBeforeQuery(t *testing.T) {
	reg := catalogTestRegistry()
	gateway := NewGateway(reg, &Deps{Access: grantedAccess()})
	for _, tc := range []struct{ name, args string }{
		{"mounts", `{}`}, {"costs", `{"gear_id":""}`}, {"parts", `{"holder_kind":"part"}`},
		{"costs", `{"part_id":null}`}, {"parts", `{"part_id":"00000000000000000000000000000000"}`},
		{"mounts", `{"gear_id":"11111111-1111-4111-8111-111111111111","part_id":"22222222-2222-4222-8222-222222222222"}`},
		{"costs", `{"from":"2026-02-01"}`}, {"costs", `{"from":"2026-02-30","through":"2026-03-01"}`},
		{"costs", `{"gear_id":"11111111-1111-4111-8111-11111111111x"}`}, {"costs", `{"offset":-1}`}, {"parts", `{"limit":201}`},
		{"places", `{"gear_id":"11111111-1111-4111-8111-111111111111"}`}, {"places", `{"type_key":"bike.chain"}`},
		{"places", `{"gear_id":"11111111-1111-4111-8111-111111111111","part_id":"22222222-2222-4222-8222-222222222222","type_key":"bike.chain"}`},
		{"places", `{"gear_id":"11111111-1111-4111-8111-111111111111","type_key":"bike.chain","day":"2026-02-30"}`},
	} {
		_, err := gateway.Read(t.Context(), ReadRequest{UserID: "user", Access: agent.ExternalAccess(uuid.NewString()), ToolName: "workshop_" + tc.name, Args: json.RawMessage(tc.args)})
		if err == nil || errors.Is(err, agent.ReaderUnavailableError{}) {
			t.Errorf("%s reached the reader: %v", tc.args, err)
		}
	}
}

func firstWorkshopEntry(t *testing.T, page map[string]any) map[string]any {
	t.Helper()
	rows, ok := page["entries"].([]any)
	if !ok || len(rows) == 0 || page["count"] != float64(len(rows)) || page["as_of"] == nil || page["revision"] == nil {
		t.Fatalf("page: %v", page)
	}
	return rows[0].(map[string]any)
}

func TestWorkshopPartsAndMounts(t *testing.T) {
	w := newWorkshopReads(t, "Europe/Berlin")
	w.at = w.at.Add(time.Hour)
	w.record(t,
		w.change("create", "part", "wheel", `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`),
		w.change("create", "part", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire","brand":"Fixture","model":"Tour"}}`),
		w.change("create", "part", "spare", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`),
		w.change("move", "part", "wheel", `{"moves":[{"partId":"wheel","gearId":"`+w.ids["bike"]+`","slot":"wheel_rear"},{"partId":"tire","parentId":"wheel","slot":"tire"}]}`))
	w.ride(t, 40)
	w.ride(t, 10)
	part, wheel, bike := w.ids["tire"], w.ids["wheel"], w.ids["bike"]
	checkFree := func() {
		t.Helper()
		page := w.read(t, "workshop_parts", `{"type_key":"bike.tire","status":"available"}`)
		if firstWorkshopEntry(t, page)["part_id"] != w.ids["spare"] || page["total"] != 1.0 {
			t.Fatal(page)
		}
	}
	checkFree()
	view, err := w.db.WorkshopView(w.ctx, w.userID, database.WorkshopQuery{Part: part})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"Fixture", "Tour", "Tire", fmt.Sprintf("#%d", view.Part.Number)} {
		page := w.read(t, "workshop_parts", fmt.Sprintf(`{"query":%q,"gear_id":%q,"holder_kind":"part","holder_id":%q}`, query, bike, wheel))
		row := firstWorkshopEntry(t, page)
		if row["part_id"] != part || row["holder_id"] != wheel || row["holder_kind"] != "part" || row["gear_id"] != bike || row["slot"] != "tire" || row["position"] != view.Part.Today.Position || row["bike_position"] != view.Part.Today.BikePosition {
			t.Fatal(row)
		}
		for name, totals := range map[string]database.WorkshopTotals{"lifetime": view.Part.Lifetime, "since_mount": view.Part.SinceMount, "since_attachment": view.Part.SinceDirect} {
			for metric, c := range totals {
				m := row[name].(map[string]any)[string(metric)].(map[string]any)
				if m["value"] != c.Value || m["certainty"] != string(c.Certainty) || m["unit"] != metric.Unit() {
					t.Fatal(m, c)
				}
			}
		}
	}
	first := w.read(t, "workshop_parts", `{"query":"Tire","limit":1}`)
	last := w.read(t, "workshop_parts", `{"query":"Tire","limit":1,"offset":1}`)
	if first["next_offset"] != 1.0 || last["next_offset"] != nil || first["revision"] != last["revision"] || firstWorkshopEntry(t, first)["part_id"] == firstWorkshopEntry(t, last)["part_id"] {
		t.Fatal(first, last)
	}
	w.at = time.Now().UTC().AddDate(0, 0, -5)
	w.record(t, w.change("move", "part", "wheel", `{"moves":[{"partId":"`+wheel+`"}]}`))
	checkFree()
	from, through := w.at.AddDate(0, 0, -12).Format(time.DateOnly), w.at.AddDate(0, 0, -2).Format(time.DateOnly)
	page := w.read(t, "workshop_mounts", fmt.Sprintf(`{"part_id":%q,"from":%q,"through":%q}`, part, from, through))
	mount := firstWorkshopEntry(t, page)
	distance := mount["usage"].(map[string]any)["distance_m"].(map[string]any)
	if mount["part_name"] != "Tire" || mount["gear_name"] != "Road" || mount["type_key"] != "bike.tire" || page["zone"] != "Europe/Berlin" || mount["gear_id"] != bike || mount["ongoing"] != false || mount["continues_before"] != true || mount["continues_after"] != true || distance["value"] != 20000.0 {
		t.Fatal(page)
	}
}

func TestWorkshopCostsAndAccounts(t *testing.T) {
	w := newWorkshopReads(t, "UTC")
	if _, _, err := w.call(t, "workshop_costs", `{}`); err == nil {
		t.Fatal("read costs without documents")
	}
	w.gateway.Deps.Access = grantedAccess()
	other := newWorkshopReads(t, "UTC")
	for _, name := range []string{"workshop_parts", "workshop_mounts", "workshop_costs", "workshop_places"} {
		for _, id := range []string{other.ids["bike"], uuid.NewString()} {
			args := `{"gear_id":"` + id + `"}`
			if name == "workshop_places" {
				args = `{"gear_id":"` + id + `","type_key":"bike.chain"}`
			}
			if got := w.read(t, name, args); !reflect.DeepEqual(got, map[string]any{"status": "not_found"}) {
				t.Fatal(got)
			}
		}
	}
	doc, bike := uuid.NewString(), w.ids["bike"]
	w.maintenanceExec(t, `INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,$3,'receipt','hidden.pdf','application/pdf',123)`, doc, w.userID, bike)
	w.at = w.at.Add(time.Hour)
	w.record(t, w.change("cost", "gear", "bike", `{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"45","currency":"EUR","payerGearId":"`+bike+`","receiptIds":["`+doc+`"]}}}`),
		w.change("cost", "part", "chain", `{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"20","currency":"USD","storage":true}}}`))
	w.ride(t, 30)
	all := w.read(t, "workshop_costs", `{"limit":1}`)
	last := w.read(t, "workshop_costs", `{"limit":1,"offset":1}`)
	if all["total"] != 2.0 || !reflect.DeepEqual(all["totals"], last["totals"]) || len(all["totals"].([]any)) != 2 || firstWorkshopEntry(t, all)["id"] == firstWorkshopEntry(t, last)["id"] {
		t.Fatal(all, last)
	}
	for _, sum := range all["totals"].([]any) {
		for _, rate := range []string{"per_km", "per_moving_hour"} {
			if _, present := sum.(map[string]any)[rate]; present {
				t.Fatal(sum)
			}
		}
	}
	for _, exists := range []bool{true, false} {
		if !exists {
			w.maintenanceExec(t, `DELETE FROM gear_documents WHERE id=$1`, doc)
		}
		page := w.read(t, "workshop_costs", `{"gear_id":"`+bike+`"}`)
		entry := firstWorkshopEntry(t, page)
		receipt := entry["receipts"].([]any)[0].(map[string]any)
		view, err := w.db.WorkshopView(w.ctx, w.userID, database.WorkshopQuery{Gear: bike, View: "costs"})
		if err != nil {
			t.Fatal(err)
		}
		want := view.Costs.Totals[0]
		sum := page["totals"].([]any)[0].(map[string]any)
		if sum["amount"] != want.Amount || sum["currency"] != want.Currency || sum["complete"] != want.Complete ||
			sum["per_km"] != *want.PerKm || sum["per_moving_hour"] != *want.PerMovingHour || entry["target_name"] != "Road" {
			t.Fatal(page)
		}
		if page["total"] != 1.0 || receipt["id"] != doc || receipt["exists"] != exists || strings.Contains(marshalToolResult(page), "hidden.pdf") {
			t.Fatal(page)
		}
	}
}

func TestWorkshopUnknownCost(t *testing.T) {
	ledger, err := workshop.BuildLedger(workshop.LedgerInput{Postings: []workshop.CostPosting{
		{ID: "unknown", Kind: workshop.CostPurchase, State: workshop.CostUnknownPrice, Storage: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	report, err := ledger.Costs(workshop.CostQuery{}, workshop.UsageIndex{})
	if err != nil {
		t.Fatal(err)
	}
	page := workshopResult(&database.WorkshopPage{Costs: report, Total: 1}, database.WorkshopRead{Collection: "costs"})
	issues := page["issue_counts"].(map[workshop.CostIssueCode]int)
	if page["known_total"] != false || issues[workshop.CostIssueUnknownPrice] != 1 || issues[workshop.CostIssueUnknownDate] != 1 {
		t.Fatal(page)
	}
}

func TestWorkshopReadsFollowOldIDs(t *testing.T) {
	w := newWorkshopReads(t, "UTC")
	w.gateway.Deps.Access = grantedAccess()
	w.at = w.at.Add(time.Hour)
	w.record(t,
		w.change("create", "gear", "former", `{"identity":{"typeKey":"bike.road","name":"Earlier bike"}}`),
		w.change("create", "part", "duplicate", `{"identity":{"typeKey":"bike.chain","name":"Earlier chain","attributes":{"bike.speeds":12}}}`))
	w.at = w.at.Add(time.Hour)
	for _, pair := range []struct{ kind, old, primary string }{{"gear", "former", "bike"}, {"part", "duplicate", "chain"}} {
		id, primary := w.ids[pair.old], w.ids[pair.primary]
		w.record(t, w.change("merge", pair.kind, pair.old, `{"primaryId":"`+primary+`"}`))
		checkWorkshopRedirect(t, w, pair.kind, id, pair.kind, primary)
	}
}

func TestWorkshopReadsFollowConvertedGear(t *testing.T) {
	w := newGearReads(t)
	w.gateway.Deps.Access = grantedAccess()
	source := uuid.NewString()
	w.maintenanceExec(t, `INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Chain','bike.chain','bike')`, source, w.userID)
	w.ids["source"] = source
	w.record(t, w.change("takeover", "account", "", `{"zone":"UTC"}`))
	w.record(t, w.change("create", "part", "converted", `{"sourceGearId":"`+source+`"}`),
		w.change("conversion", "gear", "source", `{"conversion":{"action":"convert","partId":"converted"}}`))
	checkWorkshopRedirect(t, w, "gear", source, "part", w.ids["converted"])
}

func checkWorkshopRedirect(t *testing.T, w *workshopReads, kind, id, newKind, primary string) {
	t.Helper()
	for _, tool := range workshopTools() {
		if tool.Name == "workshop_places" {
			continue
		}
		read := func(k, v string) map[string]any {
			return w.read(t, tool.Name, fmt.Sprintf(`{"%s_id":%q}`, k, v))
		}
		old, current := read(kind, id), read(newKind, primary)
		redirect, ok := old[kind].(map[string]any)
		if !ok || redirect["requested"].(map[string]any)["id"] != id || redirect["current"].(map[string]any)["id"] != primary ||
			!reflect.DeepEqual(old["entries"], current["entries"]) || !reflect.DeepEqual(old["totals"], current["totals"]) {
			t.Fatalf("%s: %v / %v", tool.Name, old, current)
		}
	}
}

func TestWorkshopTakeoverAndProposals(t *testing.T) {
	w := newGearReads(t)
	w.gateway.Deps.Access = grantedAccess()
	w.suggest(t)
	for _, tool := range workshopTools() {
		args := `{"gear_id":"` + w.gearID + `"}`
		if tool.Name == "workshop_places" {
			args = `{"gear_id":"` + w.gearID + `","type_key":"bike.chain"}`
		}
		page := w.read(t, tool.Name, args)
		if page["status"] != "workshop_inactive" || !strings.Contains(fmt.Sprint(page["message"]), "gear_list") {
			t.Fatal(page)
		}
	}
	w.record(t, w.change("takeover", "account", "", `{"zone":"UTC"}`))
	got := w.read(t, "workshop_parts", `{}`)
	if got["pending_proposals"] != 1.0 || got["total"] != 0.0 || strings.Contains(marshalToolResult(got), "Fixture") {
		t.Fatal(got)
	}
}

func TestWorkshopUndatedMount(t *testing.T) {
	w := newGearReads(t)
	id := w.insertComponent(t, "Chain", "bike.chain")
	w.maintenanceExec(t, `UPDATE gear_components SET type_key='bike.chain',slot_key='chain',installed_at=NULL WHERE id=$1`, id)
	w.ids["bike"] = w.gearID
	w.record(t, w.change("takeover", "account", "", `{"zone":"UTC"}`))
	w.ride(t, 10)
	for tool, flag := range map[string]string{"workshop_parts": "mount_start_unknown", "workshop_mounts": "start_unknown"} {
		row := firstWorkshopEntry(t, w.read(t, tool, `{"part_id":"`+id+`"}`))
		usage := "usage"
		if tool == "workshop_parts" {
			usage = "since_mount"
		}
		distance := row[usage].(map[string]any)["distance_m"].(map[string]any)
		if row[flag] != true || distance["certainty"] != string(workshop.CertaintyMinimum) || distance["value"] != 20000.0 {
			t.Fatal(row)
		}
	}
}

func TestWorkshopWheelChangeAndPageContinuation(t *testing.T) {
	w := newWorkshopReads(t, "UTC")
	w.at = w.at.Add(time.Hour)
	wheel := func(ref string) database.WorkshopChange {
		return w.change("create", "part", ref, `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`)
	}
	w.record(t, wheel("rear"), wheel("other"),
		w.change("create", "part", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`),
		w.change("create", "part", "new", `{"identity":{"typeKey":"bike.tire","name":"New"}}`),
		w.change("move", "part", "rear", `{"moves":[{"partId":"rear","gearId":"`+w.ids["bike"]+`","slot":"wheel_rear"},{"partId":"tire","parentId":"rear","slot":"tire"}]}`))
	w.ride(t, 40)
	id := w.ids["tire"]
	row := firstWorkshopEntry(t, w.read(t, "workshop_parts", `{"part_id":"`+id+`"}`))
	if row["holder_kind"] != "part" || row["holder_id"] != w.ids["rear"] {
		t.Fatal(row)
	}
	w.at = time.Now().UTC().AddDate(0, 0, -30)
	// The replacement uses the identifiers returned by the reader. record
	// runs the real preview and commits its digest.
	moves := []workshop.Move{
		{PartID: w.ids["new"], ParentID: row["holder_id"].(string), Slot: row["slot"].(string), BikePosition: row["bike_position"].(string)},
		{PartID: w.ids["other"], GearID: row["gear_id"].(string), Slot: "wheel_front"},
		{PartID: row["part_id"].(string), ParentID: w.ids["other"], Slot: "tire"},
	}
	w.record(t, w.change("move", "part", "new", marshalToolResult(map[string]any{"moves": moves})))
	w.ride(t, 10)
	history := w.read(t, "workshop_mounts", `{"part_id":"`+id+`"}`)
	if history["total"] != 2.0 {
		t.Fatal(history)
	}
	for _, entry := range history["entries"].([]any) {
		distance := entry.(map[string]any)["usage"].(map[string]any)["distance_m"].(map[string]any)
		if distance["value"] != 20000.0 {
			t.Fatal(history)
		}
	}
	all := w.read(t, "workshop_parts", `{}`)
	rows := all["entries"].([]any)
	var seen []any
	for offset := 0; offset < len(rows); {
		page := w.read(t, "workshop_parts", fmt.Sprintf(`{"offset":%d}`, offset))
		remaining := page["entries"].([]any)
		if len(remaining) > 1 {
			budget := len(marshalToolResult(remaining[0])) + 350
			raw, ok := agent.FitWorkshopPage(marshalToolResult(page), budget)
			if !ok || json.Unmarshal([]byte(raw), &page) != nil || page["details_limited"] != true || page["next_offset"] != float64(offset+1) {
				t.Fatal(page)
			}
		}
		seen = append(seen, page["entries"].([]any)...)
		if page["next_offset"] == nil {
			break
		}
		offset = int(page["next_offset"].(float64))
	}
	if !reflect.DeepEqual(rows, seen) {
		t.Fatalf("expected %d entries, saw %d", len(rows), len(seen))
	}
}
