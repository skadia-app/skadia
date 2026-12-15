package database

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSegmentWritesWithSingleConnection(t *testing.T) {
	fixture, owner := segmentPRTestDB(t)
	viewer := insertObjectAccessTestUser(t, fixture)
	scope, err := fixture.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: owner, CreatedBy: owner, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &viewer}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixture.Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &DB{Pool: pool}
	t.Cleanup(func() {
		_, _ = fixture.Pool.Exec(context.Background(), "DELETE FROM segments WHERE created_by = $1", owner)
	})
	segment := createCompletedFilterSegment(t, fixture, owner, "single connection")

	t.Run("empty update", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		got, err := db.UpdateSegment(ctx, segment.ID, owner, false, &model.SegmentUpdate{})
		if err != nil || got == nil || got.ID != segment.ID {
			t.Fatalf("read unchanged segment: got %v, error %v", got, err)
		}
	})
	t.Run("shared create", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		got, err := db.CreateSegment(ctx, owner, objectAccessSegmentCreate("single connection create", "shared", &scope.ID))
		if err != nil || got == nil || got.AccessScopeID == nil || *got.AccessScopeID != scope.ID {
			t.Fatalf("create shared segment: got %v, error %v", got, err)
		}
	})
	t.Run("shared update", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		got, err := db.UpdateSegment(ctx, segment.ID, owner, false, &model.SegmentUpdate{
			NewVersion: true, Visibility: new("shared"), AccessScopeID: &scope.ID,
		})
		if err != nil || got == nil || got.AccessScopeID == nil || *got.AccessScopeID != scope.ID {
			t.Fatalf("share segment: got %v, error %v", got, err)
		}
	})
}
