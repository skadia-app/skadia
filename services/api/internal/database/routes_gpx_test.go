package database

import (
	"context"
	"errors"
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
