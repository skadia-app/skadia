package database

import "testing"

func TestFoldAdminLevels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		levels []AdminLevelName
		want   AdminArea
	}{
		{"deepest municipality, state at 4", []AdminLevelName{{8, "Town"}, {7, "Union"}, {6, "County"}, {5, "Region"}, {4, "State"}},
			AdminArea{Municipality: "Town", State: "State", Level5: "Region", Level6: "County"}},
		{"Greek region at 5", []AdminLevelName{{7, "Dimos"}, {5, "Periferia"}, {4, "Αποκεντρωμένη Διοίκηση Example"}},
			AdminArea{Municipality: "Dimos", State: "Periferia", Level5: "Periferia"}},
		{"no level 4", []AdminLevelName{{6, "County"}, {5, "Region"}},
			AdminArea{Municipality: "County", State: "Region", Level5: "Region", Level6: "County"}},
		{"nothing", nil, AdminArea{}},
	} {
		if got := FoldAdminLevels(tc.levels); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
