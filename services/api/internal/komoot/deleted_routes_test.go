package komoot

import (
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestDeletedPlannedTourStaysDeleted(t *testing.T) {
	i := newDeletedTourImport(t)
	const reason = importutil.ReviewRouteDeleted
	// One tour is enough, as others with its geometry would count as the same route.
	i.routes, i.serve = true, pagedTours("tour_planned", new(string), &i.downloads, "91")
	remove := func() {
		t.Helper()
		var id string
		if err := i.owner.QueryRow(t.Context(), `SELECT id FROM planned_routes WHERE user_id = $1 AND source_id = '91'`, i.UserID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := i.DB.DeleteRoute(i.ctx, id, i.UserID); err != nil {
			t.Fatal(err)
		}
	}
	i.run("first import", false, 1, 0, reason, "91")
	remove()
	i.run("deleted", false, 0, 1, reason)
	i.run("wanted", true, 1, 0, reason, "91")
	i.run("there again", false, 0, 0, reason, "91")
	remove()
	i.run("deleted again", false, 0, 1, reason)

	// Deleted while the import fetches it.
	i.run("wanted again", true, 1, 0, reason, "91")
	serve := i.serve
	i.serve = func(r *http.Request) (*http.Response, error) {
		if !r.URL.Query().Has("page") {
			remove()
		}
		return serve(r)
	}
	i.run("deleted meanwhile", false, 0, 1, reason, "91")
}
