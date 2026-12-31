package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// deleteMode is one of the ways a client deletes activities.
type deleteMode struct {
	name string
	bulk bool
	// sources is the parameter of the single route and the field of the bulk one.
	sources string
}

func (f photoReturnFixture) deleteAs(t *testing.T, mode deleteMode, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := withUserAndAdmin(f.ctx(t), f.user, false)
	rr := httptest.NewRecorder()
	if !mode.bulk {
		req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/activities/"+ids[0]+"?sources="+mode.sources, nil)
		f.h.DeleteActivity(rr, injectChiURLParam(req, "id", ids[0]))
		return rr
	}
	body := `{"ids":["` + strings.Join(ids, `","`) + `"]`
	if mode.sources != "" {
		body += `,"sources":"` + mode.sources + `"`
	}
	f.h.DeleteActivities(rr, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/activities", strings.NewReader(body+"}")))
	return rr
}

// wantLeft checks which of the named activities are left and which of those the
// activity list shows.
func (f photoReturnFixture) wantLeft(t *testing.T, names map[string]string, left, shown []string) {
	t.Helper()
	ids := func(query string) []string {
		var got []string
		for name, id := range names {
			var found bool
			if err := f.pool.QueryRow(t.Context(), query, id).Scan(&found); err != nil {
				t.Fatal(err)
			}
			if found {
				got = append(got, name)
			}
		}
		slices.Sort(got)
		return got
	}
	if got := ids(`SELECT EXISTS (SELECT FROM activities WHERE id = $1)`); !slices.Equal(got, left) {
		t.Errorf("activities left: %v, want %v", got, left)
	}
	if got := ids(`SELECT EXISTS (SELECT FROM activities a WHERE id = $1 AND parent_id IS NULL AND NOT is_group_secondary
		AND ` + database.NotFusionSourceSQL("a") + `)`); !slices.Equal(got, shown) {
		t.Errorf("activities shown: %v, want %v", got, shown)
	}
}

// Only "delete" removes the sources, on both routes.
func TestDeletingKeepsSourcesUnlessAsked(t *testing.T) {
	for _, sources := range []string{"restore", "keep", "all", "DELETE"} {
		for _, bulk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/bulk %t", sources, bulk), func(t *testing.T) {
				f := newPhotoReturnFixture(t)
				names := map[string]string{"result": f.recorded(t, "cycling", "", 0)}
				names["source"] = f.recorded(t, "cycling", names["result"], 0)
				f.fused(t, names["result"], names["source"])
				if rr := f.deleteAs(t, deleteMode{bulk: bulk, sources: sources}, names["result"]); rr.Code >= http.StatusMultipleChoices {
					t.Fatalf("delete: %d %s", rr.Code, rr.Body)
				}
				f.wantLeft(t, names, []string{"source"}, []string{"source"})
			})
		}
	}
}
