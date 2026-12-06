package database

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestGetSummitTileVersionTracksSummitAndPassTags(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	newUser := func() string {
		t.Helper()
		var id string
		name := "summit-version-" + uuid.NewString()
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (username, email, registration_source)
			VALUES ($1, $2, 'test')
			RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	newActivity := func(userID string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at)
			VALUES ($1, 'hiking', now())
			RETURNING id`, userID).Scan(&id); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return id
	}
	addTag := func(activityID, category string, osmID int64) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activity_geo_tags (activity_id, category, name, osm_id)
			VALUES ($1, $2, 'Synthetic POI', $3)
			RETURNING id`, activityID, category, osmID).Scan(&id); err != nil {
			t.Fatalf("insert geo tag: %v", err)
		}
		return id
	}
	version := func(userID string) string {
		t.Helper()
		v, err := db.GetSummitTileVersion(ctx, userID)
		if err != nil {
			t.Fatalf("GetSummitTileVersion: %v", err)
		}
		return v
	}

	userID, otherID := newUser(), newUser()
	activityID, otherActivityID := newActivity(userID), newActivity(otherID)

	empty := version(userID)
	// Tiles cached under a token from before a content change must not be
	// reused: every token carries the current content version.
	if !strings.HasPrefix(empty, summitTileContentVersion+"-") {
		t.Fatalf("version %q does not start with content version %q", empty, summitTileContentVersion)
	}
	if again := version(userID); again != empty {
		t.Fatalf("version changed without data change: %q -> %q", empty, again)
	}

	summitTag := addTag(activityID, "summit", 990000000101)
	withSummit := version(userID)
	if withSummit == empty {
		t.Fatalf("version did not change after adding a summit tag: %q", withSummit)
	}

	addTag(activityID, "pass", 990000000102)
	withPass := version(userID)
	if withPass == withSummit {
		t.Fatalf("version did not change after adding a pass tag: %q", withPass)
	}

	// Tags of other categories and of other users do not affect the version.
	addTag(activityID, "forest", 990000000103)
	addTag(otherActivityID, "summit", 990000000104)
	if got := version(userID); got != withPass {
		t.Fatalf("version changed for unrelated tags: %q -> %q", withPass, got)
	}
	if got := version(otherID); got == empty {
		t.Fatalf("other user's version did not change after its own summit tag")
	}

	if _, err := pool.Exec(ctx, `DELETE FROM activity_geo_tags WHERE id = $1`, summitTag); err != nil {
		t.Fatalf("delete geo tag: %v", err)
	}
	if got := version(userID); got == withPass {
		t.Fatalf("version did not change after removing a tag: %q", got)
	}
}
