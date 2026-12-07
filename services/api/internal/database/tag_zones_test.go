package database

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func tagZonesTestPool(t *testing.T) *DB {
	t.Helper()
	return &DB{Pool: testdb.Open(t)}
}

func tagZonesTestUserAndTag(t *testing.T, ctx context.Context, db *DB) (userID, tagID string) {
	t.Helper()
	userID = uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "tagzone_"+userID[:8], "tagzone_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	if err := db.Pool.QueryRow(ctx,
		`INSERT INTO tags (user_id, name) VALUES ($1, 'Zone Test Tag') RETURNING id::text`, userID,
	).Scan(&tagID); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	return userID, tagID
}

func TestUpsertTagZone_InsertAndSwitchTypes(t *testing.T) {
	db := tagZonesTestPool(t)
	ctx := context.Background()
	userID, tagID := tagZonesTestUserAndTag(t, ctx, db)

	radius := 250.0
	circle := model.TagZone{ZoneType: "circle", Center: &[2]float64{8.5, 47.3}, RadiusM: &radius}

	z, err := db.UpsertTagZone(ctx, tagID, userID, circle)
	if err != nil {
		t.Fatalf("circle insert: %v", err)
	}
	if z.ZoneType != "circle" || z.RadiusM == nil || *z.RadiusM != radius || z.Center == nil || z.Polygon != nil {
		t.Fatalf("circle insert returned %+v", z)
	}

	polygon := `{"type":"Polygon","coordinates":[[[8.5,47.3],[8.6,47.3],[8.6,47.4],[8.5,47.4],[8.5,47.3]]]}`
	z, err = db.UpsertTagZone(ctx, tagID, userID, model.TagZone{ZoneType: "polygon", Polygon: &polygon})
	if err != nil {
		t.Fatalf("circle -> polygon update: %v", err)
	}
	if z.ZoneType != "polygon" || z.Polygon == nil || z.Center != nil || z.RadiusM != nil {
		t.Fatalf("polygon update returned %+v", z)
	}

	z, err = db.UpsertTagZone(ctx, tagID, userID, circle)
	if err != nil {
		t.Fatalf("polygon -> circle update: %v", err)
	}
	if z.ZoneType != "circle" || z.Polygon != nil || z.RadiusM == nil {
		t.Fatalf("circle update returned %+v", z)
	}

	var rows int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM tag_zones WHERE tag_id = $1`, tagID).Scan(&rows); err != nil {
		t.Fatalf("count zones: %v", err)
	}
	if rows != 1 {
		t.Fatalf("zone rows = %d, want 1", rows)
	}
}

func TestUpsertTagZone_RejectsForeignTag(t *testing.T) {
	db := tagZonesTestPool(t)
	ctx := context.Background()
	_, tagID := tagZonesTestUserAndTag(t, ctx, db)
	otherUserID, _ := tagZonesTestUserAndTag(t, ctx, db)

	radius := 100.0
	if _, err := db.UpsertTagZone(ctx, tagID, otherUserID,
		model.TagZone{ZoneType: "circle", Center: &[2]float64{8.5, 47.3}, RadiusM: &radius}); err == nil {
		t.Fatal("expected foreign-user upsert to fail")
	}
	var rows int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM tag_zones WHERE tag_id = $1`, tagID).Scan(&rows); err != nil {
		t.Fatalf("count zones: %v", err)
	}
	if rows != 0 {
		t.Fatalf("zone rows = %d, want 0", rows)
	}
}
