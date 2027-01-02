package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// gpxImport is the import of the first line of a GPX file.
func gpxImport(t *testing.T, user, file string) GPXImport {
	t.Helper()
	lines, err := routing.ReadGPXFile([]byte(file))
	if err != nil || len(lines) == 0 {
		t.Fatalf("lines = %v, %v", lines, err)
	}
	route, err := lines[0].Route()
	if err != nil {
		t.Fatal(err)
	}
	route.UserID, route.Name, route.SportType, route.Profile = user, "Ridge", "hiking", "hiking"
	path, err := routing.NormalizeGPXRoute(route)
	if err != nil {
		t.Fatal(err)
	}
	return GPXImport{Route: *route, Line: path.Line, OperationID: uuid.NewString(), InputHash: "one"}
}

func TestSaveGPXRouteNamesAndAdmits(t *testing.T) {
	const ridge = `<gpx version="1.1"><rte><rtept lat="1" lon="2"><ele>10</ele></rtept><rtept lat="1.01" lon="2"/></rte></gpx>`
	_, user := userTestDB(t)
	db, ctx := strictDB(t), dbaccount.As(t.Context(), user)
	save := func(in GPXImport) (route *model.PlannedRoute, err error) {
		err = db.WithUserTx(ctx, user, func(tx pgx.Tx) error {
			route, _, err = db.SaveGPXRouteTx(ctx, tx, in)
			return err
		})
		return route, err
	}

	refused := errors.New("refused")
	in := gpxImport(t, user, ridge)
	in.Admit = func(context.Context, pgx.Tx) error { return refused }
	if _, err := save(in); !errors.Is(err, refused) {
		t.Fatalf("refused route: %v", err)
	}
	first, err := save(gpxImport(t, user, ridge))
	if err != nil {
		t.Fatal(err)
	}

	again := gpxImport(t, user, ridge)
	again.Admit = func(context.Context, pgx.Tx) error { t.Error("asked about a route that exists"); return nil }
	_, err = save(again)
	if duplicate, ok := errors.AsType[*GPXDuplicateError](err); !ok || duplicate.RouteID != first.ID {
		t.Errorf("same line: %v, want the route %s", err, first.ID)
	}
}

func TestVisitRouteCandidates(t *testing.T) {
	_, user := userTestDB(t)
	db, ctx := strictDB(t), dbaccount.As(t.Context(), user)
	ids := map[string]string{}
	for name, r := range map[string]struct{ lat, lengthM float64 }{"close": {1, 5000}, "longer": {1, 9000}, "length unknown": {1, 0}, "far away": {2, 5000}} {
		in := gpxImport(t, user, fmt.Sprintf(`<gpx version="1.1"><rte><rtept lat="%g" lon="2"/><rtept lat="%g" lon="%g"/></rte></gpx>`, r.lat, r.lat+0.01, 2+r.lengthM/1e7))
		if err := db.WithUserTx(ctx, user, func(tx pgx.Tx) error {
			route, _, err := db.SaveGPXRouteTx(ctx, tx, in)
			if err != nil {
				return err
			}
			ids[route.ID] = name
			_, err = tx.Exec(ctx, `UPDATE planned_routes SET total_distance_m = NULLIF($3::float8, 0) WHERE user_id = $1 AND id = $2`, user, route.ID, r.lengthM)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		lengthM float64
		want    []string
	}{{5000, []string{"close", "length unknown"}}, {6000, []string{"close", "length unknown"}}, {6001, []string{"length unknown"}}, {0, []string{"close", "length unknown", "longer"}}} {
		var got []string
		if err := VisitRouteCandidates(ctx, db.Pool, user, `{"type":"LineString","coordinates":[[2,1],[2,1.01]]}`, c.lengthM, 1000, func(r RouteCandidate) bool {
			if len(r.Line) != 2 {
				t.Errorf("line = %v", r.Line)
			}
			got = append(got, ids[r.ID])
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if slices.Sort(got); !slices.Equal(got, c.want) {
			t.Errorf("near a route of %g m: %v, want %v", c.lengthM, got, c.want)
		}
	}
}
