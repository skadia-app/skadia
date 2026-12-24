package agent

import (
	"slices"
	"strings"
	"testing"
)

func TestReadScopesAreConsistent(t *testing.T) {
	byID := map[ReadScope]ReadScopeInfo{}
	for _, scope := range ReadScopes() {
		if _, dup := byID[scope.ID]; dup || scope.ID == "" || scope.ID == ScopePublic {
			t.Errorf("scope %q is empty, duplicate or internal", scope.ID)
		}
		byID[scope.ID] = scope
	}
	areas := 0
	for id, scope := range byID {
		if scope.Kind == ScopeKindArea {
			areas++
		}
		if isOption := scope.Kind == ScopeKindOption; isOption != (scope.Parent != "") {
			t.Errorf("scope %s: kind %s with parent %q", id, scope.Kind, scope.Parent)
		}
		if scope.Parent != "" && byID[scope.Parent].Kind != ScopeKindArea {
			t.Errorf("scope %s: parent %q is not an area", id, scope.Parent)
		}
		if want := id != ScopeDocumentsText; scope.Default != want {
			t.Errorf("scope %s: default %t, want %t", id, scope.Default, want)
		}
	}
	if areas != 8 || len(byID) != 10 {
		t.Errorf("%d areas of %d scopes, want 8 of 10", areas, len(byID))
	}
}

// Every table with user data that free queries can read has exactly one area.
func TestSQLTableAreasCoverWhitelist(t *testing.T) {
	counts := map[ReadScope]int{}
	for table, area := range sqlTableAreas {
		counts[area]++
		if !TableWhitelist[table] || strings.HasPrefix(table, "osm_") {
			t.Errorf("%s has an area but is no whitelisted table with user data", table)
		}
		if !slices.ContainsFunc(readScopes, func(s ReadScopeInfo) bool { return s.ID == area && s.Kind == ScopeKindArea }) {
			t.Errorf("%s: %q is not an area", table, area)
		}
	}
	for table := range TableWhitelist {
		if _, ok := SQLTableArea(table); ok == strings.HasPrefix(table, "osm_") {
			t.Errorf("%s: has area = %t", table, ok)
		}
	}
	want := map[ReadScope]int{ScopeActivities: 19, ScopeHealth: 6, ScopeGear: 5, ScopePhotos: 1, ScopeTags: 2, ScopeRoutes: 1}
	for area, n := range want {
		if counts[area] != n {
			t.Errorf("%s has %d tables, want %d", area, counts[area], n)
		}
	}
	if len(counts) != len(want) {
		t.Errorf("tables per area = %v, want %v", counts, want)
	}
}
