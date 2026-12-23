package database

import (
	"slices"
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
