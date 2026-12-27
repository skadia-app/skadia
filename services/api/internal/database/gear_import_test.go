package database

import (
	"slices"
	"strings"
	"testing"
)

func TestMatchImportedRows(t *testing.T) {
	row := func(name, brand, model string) ImportedEquipment {
		return ImportedEquipment{Source: []string{"export", name, brand, model}, Name: name, Brand: brand, Model: model}
	}
	record := func(id, name, brand, model string) importedRecord {
		return importedRecord{id: id, name: name, brand: brand, model: model, review: "none"}
	}
	chain := func(r importedRecord) importedRecord {
		r.typeKey = "bike.chain"
		return r
	}
	chainRow := func(model string) ImportedEquipment {
		r := row("Chain "+model, "", model)
		r.Type = "bike.chain"
		return r
	}
	converted := func(r importedRecord, into string) importedRecord {
		r.review, r.mergedInto = "converted", into
		return r
	}
	own := importedRowID("user", row("Tour", "A", "").Source, 0)
	second := importedRowID("user", row("Tour", "A", "").Source, 1)
	tour := row("Tour", "A", "")
	primary := record("x", "Tour", "A", "")
	alias := converted(record("alias", "Tour", "A", ""), primary.id)
	other := record("y", "Tour", "A", "")
	for name, tc := range map[string]struct {
		rows     []ImportedEquipment
		records  []importedRecord
		imported bool
		want     []ImportMatch
	}{
		"own record after an edit":        {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record(own, "New", "B", ""), record("x", "Tour", "A", "")}, false, []ImportMatch{{ID: own}}},
		"own records of identical rows":   {[]ImportedEquipment{row("Tour", "A", ""), row("Tour", "A", "")}, []importedRecord{record(own, "Tour", "A", ""), record(second, "Tour", "A", "")}, false, []ImportMatch{{ID: own}, {ID: second}}},
		"further identical row is new":    {[]ImportedEquipment{row("Tour", "A", ""), row("Tour", "A", "")}, []importedRecord{record("x", "Tour", "A", "")}, false, []ImportMatch{{ID: "x"}, {}}},
		"other brand is another item":     {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record("x", "Tour", "B", ""), record("y", "Tour", "", "")}, false, []ImportMatch{{Similar: true}}},
		"other name is no hint":           {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record("x", "City", "A", "")}, false, []ImportMatch{{}}},
		"part with another model":         {[]ImportedEquipment{chainRow("A")}, []importedRecord{chain(record("x", "Chain B", "", "B"))}, false, []ImportMatch{{Similar: true}}},
		"further generation of a part":    {[]ImportedEquipment{chainRow("A"), chainRow("B")}, []importedRecord{chain(record("x", "Chain B", "", "B"))}, false, []ImportMatch{{}, {ID: "x"}}},
		"edited since an earlier import":  {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record("x", "Tour", "B", "")}, true, []ImportMatch{{ID: "x"}}},
		"several edited records":          {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record("x", "Tour", "B", ""), record("y", "Tour", "", "")}, true, []ImportMatch{{Candidates: []string{"x", "y"}}}},
		"several identical records":       {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{record("x", "Tour", "A", ""), record("y", "Tour", "A", "")}, false, []ImportMatch{{Candidates: []string{"x", "y"}}}},
		"merged into another record":      {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{converted(record("x", "Tour", "A", ""), "y"), record("y", "Tour", "A", "")}, false, []ImportMatch{{ID: "y"}}},
		"own record merged":               {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{converted(record(own, "Tour", "A", ""), "y"), record("y", "Other", "", "")}, false, []ImportMatch{{ID: "y"}}},
		"alias and two physical copies":   {[]ImportedEquipment{tour, tour}, []importedRecord{alias, primary, other}, false, []ImportMatch{{ID: "x"}, {ID: "y"}}},
		"alias is not a second copy":      {[]ImportedEquipment{tour, tour}, []importedRecord{primary, alias}, false, []ImportMatch{{ID: "x"}, {}}},
		"alias adds no candidate":         {[]ImportedEquipment{tour}, []importedRecord{alias, primary, other}, false, []ImportMatch{{Candidates: []string{"x", "y"}}}},
		"source claims primary via alias": {[]ImportedEquipment{tour, tour}, []importedRecord{converted(record(own, "Tour", "A", ""), "x"), primary, other}, false, []ImportMatch{{ID: "x"}, {ID: "y"}}},
		"later source claims primary":     {[]ImportedEquipment{tour, tour}, []importedRecord{converted(primary, second), record(second, "Tour", "A", ""), other}, false, []ImportMatch{{ID: "y"}, {ID: second}}},
		"later source claims via alias":   {[]ImportedEquipment{tour, tour}, []importedRecord{primary, converted(record(second, "Tour", "A", ""), "x")}, false, []ImportMatch{{}, {ID: "x"}}},
		"missing primary remains open":    {[]ImportedEquipment{tour}, []importedRecord{converted(alias, "missing"), primary}, false, []ImportMatch{{Converted: true, Candidates: []string{"x"}}}},
		"converted into a different kind": {[]ImportedEquipment{row("Tour", "A", "")}, []importedRecord{converted(record("x", "Tour", "A", ""), "")}, false, []ImportMatch{{Converted: true}}},
	} {
		got := matchImportedRows("user", tc.rows, tc.records, func(importedRecord) bool { return true }, func(string) bool { return tc.imported })
		for i, want := range tc.want {
			if got[i].ID != want.ID || got[i].Converted != want.Converted || got[i].Similar != want.Similar || !slices.Equal(got[i].Candidates, want.Candidates) || got[i].SourceID == "" {
				t.Errorf("%s, row %d: %+v, want %+v", name, i+1, got[i], want)
			}
		}
	}
}

func TestMatchImportedRowsOrder(t *testing.T) {
	old := ImportedEquipment{Name: "Old", Source: []string{"export", "Old"}}
	current := ImportedEquipment{Name: "Current", Source: []string{"export", "Current"}}
	third := ImportedEquipment{Name: "Third", Source: []string{"export", "Third"}}
	x := importedRecord{id: "x", name: current.Name}
	y := importedRecord{id: "y", name: old.Name}
	z := importedRecord{id: "z", name: third.Name}
	alias := importedRecord{id: "alias", name: old.Name, review: "converted", mergedInto: x.id}
	next := importedRecord{id: "next", name: current.Name, review: "converted", mergedInto: z.id}
	missing := importedRecord{id: "missing", name: old.Name, review: "converted", mergedInto: "absent"}
	source := alias
	source.id = importedRowID("user", third.Source, 0)
	second := alias
	second.id = importedRowID("user", old.Source, 1)
	own := importedRecord{id: importedRowID("user", current.Source, 0), name: current.Name}
	ownAlias := alias
	ownAlias.mergedInto = own.id
	sourceAlias := ownAlias
	sourceAlias.id = importedRowID("user", old.Source, 0)
	copied := ImportedEquipment{Name: old.Name, Source: []string{"export", "Old", "copy"}}
	for _, tc := range []struct {
		name    string
		rows    []ImportedEquipment
		records []importedRecord
		want    []ImportMatch
	}{
		{"renamed and separate", []ImportedEquipment{old, current}, []importedRecord{x, alias, y},
			[]ImportMatch{{ID: "y"}, {ID: "x"}}},
		{"one shared target", []ImportedEquipment{old, current}, []importedRecord{x, alias},
			[]ImportMatch{{Candidates: []string{"x"}}, {Candidates: []string{"x"}}}},
		{"chain", []ImportedEquipment{old, current, third}, []importedRecord{x, alias, y, z, next},
			[]ImportMatch{{ID: "y"}, {ID: "x"}, {ID: "z"}}},
		{"chain without enough copies", []ImportedEquipment{old, current, third}, []importedRecord{x, alias, z, next},
			[]ImportMatch{{Candidates: []string{"x"}}, {Candidates: []string{"x", "z"}}, {Candidates: []string{"z"}}}},
		{"source through alias", []ImportedEquipment{old, current, third}, []importedRecord{x, source, y, z, next},
			[]ImportMatch{{ID: "y"}, {ID: "z"}, {ID: "x"}}},
		{"later copy claims alias", []ImportedEquipment{old, current, old}, []importedRecord{x, second, y, z, next},
			[]ImportMatch{{ID: "y"}, {ID: "z"}, {ID: "x"}}},
		{"current name has its own source", []ImportedEquipment{old, current}, []importedRecord{own, ownAlias},
			[]ImportMatch{{Candidates: []string{own.id}}, {ID: own.id}}},
		{"merged sources and a further copy", []ImportedEquipment{old, current, copied}, []importedRecord{own, sourceAlias},
			[]ImportMatch{{ID: own.id}, {ID: own.id}, {}}},
		{"lost destination", []ImportedEquipment{old, current}, []importedRecord{x, alias, missing},
			[]ImportMatch{{Converted: true}, {ID: "x"}}},
		{"identical copies", []ImportedEquipment{old, old, current}, []importedRecord{x, alias, y, {id: "w", name: old.Name}},
			[]ImportMatch{{ID: "w"}, {ID: "y"}, {ID: "x"}}},
		{"extra row competes with current name", []ImportedEquipment{old, old, current}, []importedRecord{x, alias, y},
			[]ImportMatch{{ID: "y"}, {Candidates: []string{"x"}}, {Candidates: []string{"x"}}}},
		{"ambiguous copies", []ImportedEquipment{old, current}, []importedRecord{x, alias, y, {id: "w", name: old.Name}},
			[]ImportMatch{{Candidates: []string{"w", "y"}}, {ID: "x"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rowOrder := range permutations(len(tc.rows)) {
				rows := make([]ImportedEquipment, len(tc.rows))
				want := make([]ImportMatch, len(rows))
				// Identical rows have no identity beyond their occurrence.
				bySource := map[string][]ImportMatch{}
				for i, row := range tc.rows {
					key := strings.Join(row.Source, "\x00")
					bySource[key] = append(bySource[key], tc.want[i])
				}
				for i, j := range rowOrder {
					rows[i] = tc.rows[j]
					key := strings.Join(rows[i].Source, "\x00")
					want[i] = bySource[key][0]
					bySource[key] = bySource[key][1:]
				}
				for _, order := range permutations(len(tc.records)) {
					records := make([]importedRecord, len(order))
					for i, j := range order {
						records[i] = tc.records[j]
					}
					got := matchImportedRows("user", rows, records, func(importedRecord) bool { return true }, func(string) bool { return false })
					for i, m := range got {
						w := want[i]
						if m.ID != w.ID || m.Converted != w.Converted || !slices.Equal(m.Candidates, w.Candidates) {
							t.Fatalf("rows %v records %v: %s got %+v, want %+v", rowOrder, order, rows[i].Name, m, w)
						}
					}
				}
			}
		})
	}
}

func TestMatchImportedGearAfterMerge(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	current := f.bike(t, "Current", "bike.road")
	alias := f.bike(t, "Old", "bike.road")
	other := f.bike(t, "Old", "bike.road")
	x := workshopMergeTest{t, db, f.owner}
	x.commit(x.merge(WorkshopRef{Kind: "gear", ID: alias}, current, nil).Changes...)
	rows := []ImportedEquipment{{Name: "Old", Source: []string{"export", "Old"}}, {Name: "Current", Source: []string{"export", "Current"}}}
	got, err := db.MatchImportedGear(t.Context(), f.owner, "export", "bike", rows)
	if err != nil || len(got) != 2 || got[0].ID != other || got[1].ID != current {
		t.Fatalf("gear after merge: %+v %v, want %s and %s", got, err, other, current)
	}
}
