package database

import (
	"context"
	"errors"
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
		state := segmentEditStateForTest(t, fixture, segment.ID, owner, false)
		got, err := db.UpdateSegment(ctx, segment.ID, owner, false, &model.SegmentUpdate{
			State: state, VersionChange: changedSinceDaysAgo(0, false), Visibility: new("shared"), AccessScopeID: &scope.ID,
		})
		if err != nil || got == nil || got.AccessScopeID == nil || *got.AccessScopeID != scope.ID {
			t.Fatalf("share segment: got %v, error %v", got, err)
		}
	})
}

func TestSegmentUpdateRejectsEmptyScopeForNonSharedVisibility(t *testing.T) {
	db, owner := segmentPRTestDB(t)
	segment := createCompletedFilterSegment(t, db, owner, "scope validation")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
	})
	for _, visibility := range []string{"private", "public"} {
		got, err := updateSegmentWithState(t, db, segment.ID, owner, false, model.SegmentUpdate{
			VersionChange: changedSinceDaysAgo(0, false), Visibility: &visibility, AccessScopeID: new(""),
		})
		if got != nil || !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("%s with empty scope: got %v, error %v, want validation error", visibility, got, err)
		}
	}
}

func TestSegmentCreateRejectsEmptyScopeForNonSharedVisibility(t *testing.T) {
	db, owner := segmentPRTestDB(t)
	for _, visibility := range []string{"private", "public"} {
		input := objectAccessSegmentCreate("empty scope", visibility, new(""))
		got, err := db.CreateSegment(t.Context(), owner, input)
		if got != nil || !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("%s with empty scope: got %v, error %v, want validation error", visibility, got, err)
		}
	}
}

func TestSegmentSharedVisibilityClearsScopeWhenMadePrivate(t *testing.T) {
	db, owner := segmentPRTestDB(t)
	viewer := insertObjectAccessTestUser(t, db)
	scope := createTargetObjectAccessScope(t, db, owner, viewer)
	segment, err := db.CreateSegment(t.Context(), owner, objectAccessSegmentCreate("withdraw share", "shared", &scope.ID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
	})
	got, err := updateSegmentWithState(t, db, segment.ID, owner, false, model.SegmentUpdate{
		VersionChange: changedSinceDaysAgo(0, false), Visibility: new("private"),
	})
	if err != nil || got == nil || got.Visibility != "private" || got.AccessScopeID != nil {
		t.Fatalf("make segment private: got %v, error %v, want private without a scope", got, err)
	}
}

func TestCreateSegmentReturnsStoredSegment(t *testing.T) {
	db, owner := segmentPRTestDB(t)
	created, err := db.CreateSegment(t.Context(), owner, objectAccessSegmentCreate("create response", "private", nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", created.ID)
	})
	stored, err := db.GetSegment(t.Context(), created.ID, owner, false, false)
	if err != nil || stored == nil {
		t.Fatalf("load segment: %v, error %v", stored, err)
	}
	if !created.Bidirectional || created.Bidirectional != stored.Bidirectional || created.CourseKind != stored.CourseKind {
		t.Fatalf("created = %t/%q, stored = %t/%q", created.Bidirectional, created.CourseKind, stored.Bidirectional, stored.CourseKind)
	}
}
