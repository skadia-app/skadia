package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopCatalogVersions(t *testing.T) {
	db, owner := gearTestDB(t)
	other := insertTestUser(t, db)
	ctx := t.Context()
	at := time.Now().UTC()
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "catalog", Order: 1, At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"catalog":{"componentTypes":[{"key":"personal.seat","parentKey":"watercraft.seat","labels":{"en":"Custom seat"}}]}}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string, expected bool) {
		t.Helper()
		schema, err := db.GetEffectiveGearSchema(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, found := schema.WorkshopCatalog().ComponentTypes["personal.seat"]
		if found != expected {
			t.Fatalf("personal seat present=%v want %v", found, expected)
		}
	}
	check(owner, false)
	req.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	check(owner, true)
	check(other, false)
	req = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "catalog", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"catalog":{"componentTypes":[{"key":"bike.chain","labels":{"en":"Wrong"}}]}}`)},
	}}
	if _, err := db.PreviewWorkshop(ctx, owner, req); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("system type override: %v", err)
	}
	req.Changes[0] = WorkshopChange{Kind: "cancel", At: at, Target: WorkshopRef{Kind: "account"}, Supersedes: result.OperationIDs[1], Data: json.RawMessage(`{}`)}
	preview, err = db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, req); err != nil {
		t.Fatal(err)
	}
	check(owner, false)
}

// Values recorded in an own field keep its kind: another one would refuse them
// and lock the item. The field itself stays free to change otherwise.
func TestWorkshopCatalogKeepsKindOfUsedField(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -5)
	account := WorkshopRef{Kind: "account"}
	catalog := func(label, kind string) json.RawMessage {
		return json.RawMessage(`{"catalog":{"attributes":[{"key":"personal.note","labels":{"en":"` + label + `"},"valueType":"` + kind + `"}],
			"componentTypes":[{"key":"personal.chain","labels":{"en":"Own"},"parentKey":"bike.chain","attributeKeys":["personal.note"]}]}}`)
	}
	x.commit(
		WorkshopChange{Kind: "takeover", At: at, Target: account, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "catalog", At: at, Order: 1, Target: account, Data: catalog("Note", "string")},
	)
	x.commit(WorkshopChange{Kind: "catalog", At: at, Target: account, Data: catalog("Number", "number")})
	x.commit(WorkshopChange{Kind: "catalog", At: at, Target: account, Data: catalog("Note", "string")})
	r := x.commit(WorkshopChange{Kind: "create", At: at, Target: WorkshopRef{Kind: "part", LocalRef: "chain"},
		Data: json.RawMessage(`{"identity":{"typeKey":"personal.chain","name":"Chain","attributes":{"personal.note":"blue"}}}`)})
	x.commit(WorkshopChange{Kind: "catalog", At: at, Target: account, Data: catalog("Remark", "string")})

	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{{Kind: "catalog", At: at, Target: account, Data: catalog("Remark", "number")}}}
	preview, err := db.PreviewWorkshop(t.Context(), owner, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Issues) != 1 || preview.Issues[0].Code != workshop.CodeFieldInUse || preview.Issues[0].Severity != WorkshopBlocking ||
		preview.Issues[0].Target != workshopPart(r.References["chain"].ID) || preview.Issues[0].Parameters["field"] != "personal.note" {
		t.Fatalf("issues: %+v", preview.Issues)
	}
	req.Digest = preview.Digest
	if _, err := db.CommitWorkshop(t.Context(), owner, req); err == nil {
		t.Fatal("changed the kind of a used field")
	}
}

// An item keeps the layout it was recorded with, so its details stay
// editable after the account deletes or reassigns the template.
func TestWorkshopEditKeepsRemovedTemplate(t *testing.T) {
	templates := func(gearType, partType string) string {
		return `{"catalog":{"templates":[
			{"key":"personal.tourer","labels":{"en":"Tourer"},"gearType":"` + gearType + `","slots":[]},
			{"key":"personal.disc","labels":{"en":"Disc wheel"},"componentType":"` + partType + `","attributeKeys":["bike.speeds"],"slots":[{"key":"rotor","componentType":"bike.brake_rotor"}]}]}}`
	}
	for name, catalog := range map[string]string{
		"deleted":    `{"catalog":{}}`,
		"reassigned": templates("shoes", "bike.chain"),
	} {
		t.Run(name, func(t *testing.T) {
			db, owner := gearTestDB(t)
			x := workshopMergeTest{t, db, owner}
			at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -10)
			account := WorkshopRef{Kind: "account"}
			r := x.commit(
				WorkshopChange{Kind: "takeover", At: at, Target: account, Data: json.RawMessage(`{"zone":"UTC"}`)},
				WorkshopChange{Kind: "catalog", At: at, Order: 1, Target: account, Data: json.RawMessage(templates("bike.road", "bike.wheel"))},
				WorkshopChange{Kind: "create", At: at, Order: 2, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","templateKey":"personal.tourer","name":"Bike"}}`)},
				WorkshopChange{Kind: "create", At: at, Order: 3, Target: WorkshopRef{Kind: "part", LocalRef: "wheel"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.wheel","templateKey":"personal.disc","name":"Wheel","attributes":{"bike.speeds":11}}}`)},
				WorkshopChange{Kind: "create", At: at, Order: 4, Target: WorkshopRef{Kind: "part", LocalRef: "plain"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.wheel","name":"Plain"}}`)},
			)
			bike, wheel, plain := WorkshopRef{Kind: "gear", ID: r.References["bike"].ID}, workshopPartRef(r.References["wheel"].ID), workshopPartRef(r.References["plain"].ID)
			x.commit(WorkshopChange{Kind: "catalog", At: at.AddDate(0, 0, 1), Target: account, Data: json.RawMessage(catalog)})

			const details = `{"identity":{"typeKey":"bike.wheel","templateKey":"personal.disc","name":"Renamed","attributes":{"bike.speeds":12}}}`
			x.commit(
				WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 2), Target: bike, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","templateKey":"personal.tourer","name":"Renamed"}}`)},
				WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 2), Order: 1, Target: wheel, Data: json.RawMessage(details)},
			)
			x.commit(WorkshopChange{Kind: "retype", At: at.AddDate(0, 0, 3), Target: bike, Data: json.RawMessage(`{"typeKey":"bike.gravel"}`)})
			s, err := loadWorkshopSnapshot(t.Context(), db.Pool, owner)
			if err != nil {
				t.Fatal(err)
			}
			got := s.projection.Identities[workshopPart(wheel.ID)]
			if layout := got.Definition.Template; got.Name != "Renamed" || got.Attributes["bike.speeds"] != 12.0 || layout == nil ||
				layout.Labels["en"] != "Disc wheel" || len(layout.Slots) != 1 || layout.ComponentType != "bike.wheel" {
				t.Fatalf("wheel lost its layout: %+v", got)
			}
			if before := s.projection.IdentityAt(workshopGear(bike.ID), at.AddDate(0, 0, 2)); before.Name != "Renamed" || before.Definition.Template == nil {
				t.Fatalf("bike lost its layout: %+v", before)
			}

			for name, change := range map[string]WorkshopChange{
				"another part": {Kind: "edit", At: at.AddDate(0, 0, 4), Target: plain, Data: json.RawMessage(details)},
				"a new part":   {Kind: "create", At: at.AddDate(0, 0, 4), Target: WorkshopRef{Kind: "part", LocalRef: "new"}, Data: json.RawMessage(details)},
				"another type": {Kind: "edit", At: at.AddDate(0, 0, 4), Target: wheel, Data: json.RawMessage(`{"identity":{"typeKey":"bike.saddle","templateKey":"personal.disc","name":"Saddle"}}`)},
			} {
				req := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{change}}
				if _, err := db.PreviewWorkshop(t.Context(), owner, req); !errors.Is(err, ErrWorkshopInvalid) {
					t.Errorf("%s took up the layout: %v", name, err)
				}
			}
		})
	}
}

// Deleting an own type, field or option does not touch the items recorded
// with it: they keep it with its definition and stay editable, while no other
// item can take it up.
func TestWorkshopEditKeepsRemovedDefinitions(t *testing.T) {
	const types = `"gearTypes":[{"key":"personal.tourer","labels":{"en":"Tourer"},"parentKey":"bike.road","scope":"bike","attributeKeys":["personal.mode"]}],
		"componentTypes":[
			{"key":"personal.base","labels":{"en":"Base chain"},"parentKey":"bike.chain","attributeKeys":["personal.mode"],
			 "workshop":{"measurements":[{"key":"personal.gap","labels":{"en":"Gap"},"unitGroup":"length","unit":"mm","direction":"increasing"}]}},
			{"key":"personal.child","labels":{"en":"Child chain"},"parentKey":"personal.base","attributeKeys":["personal.depth"]}],`
	const fields = `"optionSets":[{"key":"personal.modes","options":[{"key":"personal.wax","labels":{"en":"Wax"}},{"key":"personal.oil","labels":{"en":"Oil"}}]}],
		"attributes":[
			{"key":"personal.mode","labels":{"en":"Mode"},"valueType":"enum","optionSetKey":"personal.modes"},
			{"key":"personal.depth","labels":{"en":"Depth"},"valueType":"unit_number","unitGroup":"length","showWhen":{"field":"personal.mode","value":"personal.wax"}}],
		"componentOverrides":{"bike.saddle":{"attributeKeys":["personal.mode"]}}`
	const depth = `"personal.depth":{"value":%d,"unit":"mm"}`
	for name, catalog := range map[string]string{
		"everything": `{"catalog":{}}`,
		"types":      `{"catalog":{` + fields + `}}`,
		"fields":     `{"catalog":{` + strings.TrimSuffix(strings.NewReplacer(`,"attributeKeys":["personal.mode"]`, "", `,"attributeKeys":["personal.depth"]`, "").Replace(types), ",") + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			db, owner := gearTestDB(t)
			x := workshopMergeTest{t, db, owner}
			at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -10)
			account := WorkshopRef{Kind: "account"}
			identity := func(typeKey, name, attributes string) json.RawMessage {
				return json.RawMessage(`{"identity":{"typeKey":"` + typeKey + `","name":"` + name + `","attributes":{` + attributes + `}}}`)
			}
			chain := func(name string, value int) json.RawMessage {
				return identity("personal.child", name, `"personal.mode":"personal.wax",`+fmt.Sprintf(depth, value))
			}
			// Made for bikes of the own type only.
			preset := func(name string) json.RawMessage {
				return json.RawMessage(`{"identity":{"typeKey":"bike.saddle","name":"` + name + `","presetGearTypeKey":"personal.tourer"}}`)
			}
			r := x.commit(
				WorkshopChange{Kind: "takeover", At: at, Target: account, Data: json.RawMessage(`{"zone":"UTC"}`)},
				WorkshopChange{Kind: "catalog", At: at, Order: 1, Target: account, Data: json.RawMessage(`{"catalog":{` + types + fields + `}}`)},
				WorkshopChange{Kind: "create", At: at, Order: 2, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: identity("personal.tourer", "Bike", `"personal.mode":"personal.oil"`)},
				WorkshopChange{Kind: "create", At: at, Order: 3, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: chain("Chain", 1)},
				WorkshopChange{Kind: "create", At: at, Order: 4, Target: WorkshopRef{Kind: "part", LocalRef: "saddle"}, Data: identity("bike.saddle", "Saddle", `"personal.mode":"personal.oil"`)},
				WorkshopChange{Kind: "create", At: at, Order: 5, Target: WorkshopRef{Kind: "part", LocalRef: "plain"}, Data: identity("bike.saddle", "Plain", "")},
				WorkshopChange{Kind: "create", At: at, Order: 6, Target: WorkshopRef{Kind: "part", LocalRef: "preset"}, Data: preset("Preset")},
			)
			ref := func(kind, name string) WorkshopRef { return WorkshopRef{Kind: kind, ID: r.References[name].ID} }
			x.commit(WorkshopChange{Kind: "catalog", At: at.AddDate(0, 0, 1), Target: account, Data: json.RawMessage(catalog)})
			later := at.AddDate(0, 0, 2)
			x.commit(
				WorkshopChange{Kind: "edit", At: later, Target: ref("gear", "bike"), Data: identity("personal.tourer", "Renamed", `"personal.mode":"personal.oil"`)},
				WorkshopChange{Kind: "edit", At: later, Order: 1, Target: ref("part", "chain"), Data: chain("Renamed", 2)},
				WorkshopChange{Kind: "edit", At: later, Order: 2, Target: ref("part", "saddle"), Data: identity("bike.saddle", "Renamed", `"personal.mode":"personal.oil"`)},
				WorkshopChange{Kind: "move", At: later, Order: 3, Target: ref("part", "chain"), Data: json.RawMessage(`{"moves":[{"partId":"` + ref("part", "chain").ID + `","gearId":"` + ref("gear", "bike").ID + `"}]}`)},
				WorkshopChange{Kind: "edit", At: later, Order: 4, Target: ref("part", "preset"), Data: preset("Renamed")},
			)
			// The result of a kept edit can be edited again.
			x.commit(WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 3), Target: ref("part", "chain"), Data: chain("Again", 3)})

			s, err := loadWorkshopSnapshot(t.Context(), db.Pool, owner)
			if err != nil {
				t.Fatal(err)
			}
			got := s.projection.Identities[workshopPart(ref("part", "chain").ID)]
			d := got.Definition
			if got.Name != "Again" || got.Labels["en"] != "Child chain" || got.Fields["personal.depth"].Labels["en"] != "Depth" || got.Fields["personal.depth"].ShowWhen == nil ||
				!slices.Equal(d.TypePath, []string{"personal.child", "personal.base", "bike.chain"}) || d.Options["personal.mode"] != "personal.wax" ||
				d.Defaults.RotationMeasurement != "chain_elongation" || !slices.ContainsFunc(d.Defaults.Measurements, func(m gear.MeasurementDefault) bool { return m.Key == "personal.gap" }) ||
				!slices.ContainsFunc(got.OptionSets["personal.modes"].Options, func(o gear.OptionValue) bool { return o.Key == "personal.wax" && o.Labels["en"] == "Wax" }) {
				t.Fatalf("chain lost its definitions: %+v", got)
			}
			bike := s.projection.Identities[workshopGear(ref("gear", "bike").ID)]
			if bike.Name != "Renamed" || bike.Labels["en"] != "Tourer" || bike.Scope != "bike" || len(bike.ApplicableSportPredicates) == 0 {
				t.Fatalf("bike lost its type: %+v", bike)
			}
			v, err := db.WorkshopView(t.Context(), owner, WorkshopQuery{View: "inventory", Mount: "all", Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range v.Items {
				if row.Classification != "" {
					t.Errorf("%s needs a review: %q", row.Name, row.Classification)
				}
			}

			// Clients can name a removed type but are not to offer it.
			display, _, err := db.GetGearCatalogForDisplay(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			valid, err := db.GetEffectiveGearSchema(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			for key, label := range map[string]string{"personal.tourer": "Tourer", "personal.child": "Child chain"} {
				named := func(s gear.GearSchema) (found, hidden bool) {
					for _, t := range s.GearTypes {
						if t.Key == key && t.Labels["en"] == label {
							return true, t.Hidden
						}
					}
					for _, t := range s.ComponentTypes {
						if t.Key == key && t.Labels["en"] == label {
							return true, t.Hidden
						}
					}
					return false, false
				}
				removed := name != "fields"
				if found, hidden := named(display.GearSchema); !found || hidden != removed {
					t.Errorf("%s for display: found %v, hidden %v", key, found, hidden)
				}
				if found, _ := named(valid); found == removed {
					t.Errorf("%s for changes: found %v", key, found)
				}
			}
			if i := slices.IndexFunc(display.ComponentTypes, func(t gear.ComponentType) bool { return t.Key == "personal.child" }); name == "everything" && display.ComponentTypes[i].ParentKey != "bike.chain" {
				t.Errorf("the removed type hangs below %q", display.ComponentTypes[i].ParentKey)
			}

			refused := map[string]WorkshopChange{
				"another part's field": {Kind: "edit", At: at.AddDate(0, 0, 4), Target: ref("part", "plain"), Data: identity("bike.saddle", "Plain", `"personal.mode":"personal.oil"`)},
				"a new part":           {Kind: "create", At: at.AddDate(0, 0, 4), Target: WorkshopRef{Kind: "part", LocalRef: "new"}, Data: chain("New", 1)},
				"another type":         {Kind: "edit", At: at.AddDate(0, 0, 4), Target: ref("part", "chain"), Data: identity("bike.cassette", "Cassette", `"personal.mode":"personal.wax"`)},
			}
			if name != "fields" {
				refused["another part's preset"] = WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 4), Target: ref("part", "plain"), Data: preset("Plain")}
				refused["another part's type"] = WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 4), Target: ref("part", "plain"), Data: identity("personal.child", "Plain", "")}
			}
			if name == "types" {
				delete(refused, "another part's field")
			} else {
				refused["an option it never had"] = WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 4), Target: ref("part", "saddle"), Data: identity("bike.saddle", "Saddle", `"personal.mode":"personal.wax"`)}
			}
			for name, change := range refused {
				req := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{change}}
				if _, err := db.PreviewWorkshop(t.Context(), owner, req); !errors.Is(err, ErrWorkshopInvalid) {
					t.Errorf("accepted %s: %v", name, err)
				}
			}
		})
	}
}
