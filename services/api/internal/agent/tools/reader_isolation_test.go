package tools

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// Document search, the documents of a gear item and geo features answer for
// the calling account only. One read-only pool serves account A, then B, then
// A again, so a context left over from the call before would show.
func TestDocumentAndGeoToolsKeepAccountsApart(t *testing.T) {
	ctx := reading(t.Context(), agent.ScopeDocumentsText)
	a, b := newGearToolFixture(t), newGearToolFixture(t)
	accounts := []struct {
		fx                   gearToolFixture
		file, summit         string
		foreignGear, foreign string
	}{
		{a, "account-a.pdf", "Summit Of A", b.gearID, "account-b.pdf"},
		{b, "account-b.pdf", "Summit Of B", a.gearID, "account-a.pdf"},
	}
	for _, acc := range accounts {
		insertSearchDocument(t, acc.fx, acc.file, "Synthetic warranty note", "")
		activityID := insertActivityToolActivity(t, acc.fx.pool, acc.fx.userID, "Synthetic Tour")
		acc.fx.maintenanceExec(t, `UPDATE activities SET sport_type = 'hiking', started_at = '2025-07-01T10:00:00Z' WHERE id = $1`, activityID)
		acc.fx.maintenanceExec(t, `INSERT INTO activity_geo_tags (activity_id, category, name, ele_m) VALUES ($1, 'summit', $2, 1234)`, activityID, acc.summit)
	}
	deps := readerDeps(t, a.db)
	call := func(fn func() (any, error)) map[string]any {
		t.Helper()
		got, err := fn()
		if err != nil {
			t.Fatal(err)
		}
		return got.(map[string]any)
	}
	for _, i := range []int{0, 1, 0} {
		acc := accounts[i]
		user := acc.fx.userID

		found := call(func() (any, error) {
			return executeSearchDocuments(ctx, deps, user, json.RawMessage(`{"query":"warranty","limit":10}`))
		})
		if docs := found["documents"].([]map[string]any); len(docs) != 1 || docs[0]["original_filename"] != acc.file {
			t.Fatalf("search_documents for %s = %v", acc.file, found)
		}

		own := call(func() (any, error) {
			return executeGetGearDocuments(ctx, deps, user, json.RawMessage(`{"gear_id":"`+acc.fx.gearID+`"}`))
		})
		if docs := own["documents"].([]map[string]any); len(docs) != 1 || docs[0]["original_filename"] != acc.file {
			t.Fatalf("get_gear_documents for %s = %v", acc.file, own)
		}
		other := call(func() (any, error) {
			return executeGetGearDocuments(ctx, deps, user, json.RawMessage(`{"gear_id":"`+acc.foreignGear+`"}`))
		})
		if other["count"] != 0 {
			t.Fatalf("get_gear_documents shows %s to the other account: %v", acc.foreign, other)
		}

		geo := call(func() (any, error) {
			return executeQueryGeoFeatures(ctx, deps, user, json.RawMessage(`{"feature_type":"summit","date_from":"2025-01-01","date_to":"2025-12-31","limit":10}`))
		})
		if features := geo["features"].([]map[string]any); geo["total_count"] != int64(1) || len(features) != 1 || features[0]["name"] != acc.summit {
			t.Fatalf("query_geo_features for %s = %v", acc.summit, geo)
		}
	}
}
