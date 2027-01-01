package database

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func (f deletedFixture) route(user, platform, source string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO planned_routes (id, user_id, name, geometry, waypoints, segments, source_platform, source_id)
		VALUES ($1, $2, 'Synthetic', ST_GeomFromText('LINESTRING(1 1,1.1 1.1)', 4326), '[]', '[]', NULLIF($3, ''), NULLIF($4, ''))`,
		id, user, platform, source)
	return id
}

func TestDeletedPlannedTourIsRemembered(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		ctx := dbaccount.As(t.Context(), user)
		tour := f.route(user, "komoot", "41")
		if err := f.DeleteRoute(dbaccount.As(t.Context(), other), tour, other); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("route of another account: %v", err)
		}
		f.want("another account", other)
		f.deleted("kept", user, KomootRoute, []int64{41, 42}, nil, 1)
		for _, id := range []string{tour, f.route(user, "strava", "43"), f.route(user, "komoot", ""), f.route(user, "komoot", "x"), f.route(user, "", "")} {
			if err := f.DeleteRoute(ctx, id, user); err != nil {
				t.Fatal(err)
			}
		}
		f.want("routes", user, "komoot_route:41")
		f.deleted("deleted", user, KomootRoute, []int64{41, 42}, []int64{41}, 1)
		f.deleted("recorded tour", user, KomootTour, []int64{41}, nil, 1)
		f.route(user, "komoot", "41")
		f.deleted("imported again", user, KomootRoute, []int64{41}, nil, 0)
	})
}
