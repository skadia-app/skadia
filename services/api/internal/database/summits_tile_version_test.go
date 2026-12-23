package database

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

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
	if !strings.HasPrefix(empty, "v3-") {
		t.Fatalf("version %q does not start with content version v3", empty)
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
	withoutSummit := version(userID)
	if withoutSummit == withPass {
		t.Fatalf("version did not change after removing a tag: %q", withoutSummit)
	}

	// The same number of tags with the same time, but of another activity.
	second := newActivity(userID)
	if _, err := pool.Exec(ctx, `UPDATE activity_geo_tags SET activity_id = $2 WHERE activity_id = $1 AND category = 'pass'`, activityID, second); err != nil {
		t.Fatal(err)
	}
	moved := version(userID)
	if moved == withoutSummit {
		t.Fatalf("version did not change with the activities: %q", moved)
	}
	for _, column := range []string{"exclude_from_stats", "is_group_secondary"} {
		if _, err := pool.Exec(ctx, `UPDATE activities SET `+column+` = true WHERE id = $1`, second); err != nil {
			t.Fatal(err)
		}
		if got := version(userID); got == moved {
			t.Fatalf("version did not change with %s", column)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET `+column+` = false WHERE id = $1`, second); err != nil {
			t.Fatal(err)
		}
		if got := version(userID); got != moved {
			t.Fatalf("version did not return with %s: %q, want %q", column, got, moved)
		}
	}
}

// TestSummitTileVersionTokenIsV3 pins the content version in the token.
// Tiles cached in browsers before the low-zoom visited summits (zoom 7 to 9)
// were served are empty at those zooms; the v3 prefix makes the map request
// them again.
func TestSummitTileVersionTokenIsV3(t *testing.T) {
	for _, tc := range []struct {
		count   int64
		newest  time.Time
		geodata int64
	}{
		{0, time.Unix(0, 0).UTC(), 0},
		{42, time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC), 7},
	} {
		token := summitTileVersionToken(tc.count, tc.newest, "0a1b2c", tc.geodata)
		if !strings.HasPrefix(token, "v3-") {
			t.Fatalf("token %q does not start with v3-", token)
		}
		// The geodata version is the last part: a change of the map data
		// changes the token.
		want := "v3-" + strconv.FormatInt(tc.count, 10) + "-" + strconv.FormatInt(tc.newest.UnixMicro(), 10) +
			"-0a1b2c-" + strconv.FormatInt(tc.geodata, 10)
		if token != want {
			t.Fatalf("token = %q, want %q", token, want)
		}
	}
}
