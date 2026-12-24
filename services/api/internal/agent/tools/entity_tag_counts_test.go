package tools

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The assistant finds a tag with the number of activities the app shows, with
// the rights of its restricted database login. The recordings are those of
// testdb.SeedRecordingGroups.
func TestResolveTagCountsOutings(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	find := func(user, query string, limit int) []string {
		t.Helper()
		result, err := executeResolveEntity(t.Context(), deps, user, json.RawMessage(fmt.Sprintf(`{"entity_type":"tag","query":%q,"limit":%d}`, query, limit)))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, match := range result.(map[string]any)["matches"].([]map[string]any) {
			got = append(got, fmt.Sprintf("%v %v %v", match["entity_type"], match["name"], match["activity_count"]))
		}
		return got
	}
	for _, tt := range []struct {
		user, query string
		limit       int
		want        []string
	}{
		{seed.UserID, "", 20, []string{"tag both 2", "tag brick 1", "tag dropped 0", "tag lone 1", "tag second 2"}},
		{seed.UserID, "", 2, []string{"tag both 2", "tag brick 1"}},
		{seed.UserID, "SEC", 20, []string{"tag second 2"}},
		{seed.UserID, "missing", 20, nil},
		{seed.OtherID, "", 20, []string{"tag both 1"}},
	} {
		if got := find(tt.user, tt.query, tt.limit); !slices.Equal(got, tt.want) {
			t.Errorf("%q: %v, want %v", tt.query, got, tt.want)
		}
	}
}
