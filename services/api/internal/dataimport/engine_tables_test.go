package dataimport

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 2: TestConflictMergeID
// ---------------------------------------------------------------------------

// TestConflictMergeID verifies that importing a tag with a name that already
// exists for the user reuses the existing tag's ID and does not create a duplicate.
// The activity that references the tag must end up pointing at the existing tag.
func TestConflictMergeID(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Create an existing tag "Commute" in the DB.
	existingTagID := uuid.New().String()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO tags (id, user_id, name, color, text_color, category)
		VALUES ($1, $2, 'Commute', '#000000', '#FFFFFF', 'custom')
	`, existingTagID, userID)
	if err != nil {
		t.Fatalf("insert existing tag: %v", err)
	}

	// Build an activity that we'll insert first, then we'll link via activity_tags.
	// The activity needs to exist before phase 6 runs.
	activityOldID := uuid.New().String()
	tagOldID := uuid.New().String() // different UUID than existingTagID

	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"tags":          {"id", "user_id", "name", "color", "text_color", "category"},
			"activities":    {"id", "user_id", "title", "sport_type", "started_at"},
			"activity_tags": {"activity_id", "tag_id", "assigned_by"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    uuid.New().String(), // source user — will be remapped
				"name":       "Commute",
				"color":      "#FF0000",
				"text_color": "#000000",
				"category":   "custom",
			},
		},
		activities: []map[string]any{
			{
				"id":         activityOldID,
				"user_id":    uuid.New().String(),
				"title":      "Morning Commute",
				"sport_type": "cycling",
				"started_at": now.Format(time.RFC3339),
			},
		},
		activityTags: []map[string]any{
			{
				"activity_id": activityOldID,
				"tag_id":      tagOldID,
				"assigned_by": "manual",
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	_ = result

	// Exactly one tag named "Commute" for this user.
	assertNamedRowCount(t, pool, "tags", userID, "Commute", 1)

	// The activity_tags row must reference the existing tag ID.
	var linkedTagID string
	err = pool.QueryRow(context.Background(), `
		SELECT at.tag_id
		FROM activity_tags at
		JOIN activities a ON a.id = at.activity_id
		WHERE a.user_id = $1
		  AND a.title   = 'Morning Commute'
	`, userID).Scan(&linkedTagID)
	if err != nil {
		t.Fatalf("select activity_tags: %v", err)
	}
	if linkedTagID != existingTagID {
		t.Errorf("activity_tags.tag_id: want existing %q, got %q", existingTagID, linkedTagID)
	}
}

// ---------------------------------------------------------------------------
// Test 3: TestConflictReplace
// ---------------------------------------------------------------------------

// TestConflictReplace verifies that cmReplace tables (training_zones) delete
// pre-existing rows and then insert the imported ones.
func TestConflictReplace(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Insert an existing training zone that should be wiped.
	_, err := pool.Exec(context.Background(), `
		INSERT INTO training_zones (id, user_id, sport, sub_sport, zone_type, source_type)
		VALUES (gen_random_uuid(), $1, 2, 0, 'heart_rate', 'manual')
	`, userID)
	if err != nil {
		t.Fatalf("insert existing training_zone: %v", err)
	}

	assertRowCount(t, pool, "training_zones", userID, 1)

	newZoneID := uuid.New().String()
	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"training_zones": {"id", "user_id", "sport", "sub_sport", "zone_type", "source_type"},
		},
		trainingZones: []map[string]any{
			{
				"id":          newZoneID,
				"user_id":     uuid.New().String(),
				"sport":       4, // running
				"sub_sport":   0,
				"zone_type":   "power",
				"source_type": "device",
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err = eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Old zone gone, new zone imported.
	assertRowCount(t, pool, "training_zones", userID, 1)

	var gotSport int
	var gotZoneType string
	if err := pool.QueryRow(context.Background(),
		"SELECT sport, zone_type FROM training_zones WHERE user_id = $1",
		userID,
	).Scan(&gotSport, &gotZoneType); err != nil {
		t.Fatalf("select training_zone: %v", err)
	}
	if gotSport != 4 {
		t.Errorf("training_zones.sport: want 4 (running), got %d", gotSport)
	}
	if gotZoneType != "power" {
		t.Errorf("training_zones.zone_type: want %q, got %q", "power", gotZoneType)
	}
}

// ---------------------------------------------------------------------------
// Test 4: TestConflictSkipWarn
// ---------------------------------------------------------------------------

// TestConflictSkipWarn verifies that segment_favorites referencing a segment
// that does not exist on the target server are skipped with a warning.
func TestConflictSkipWarn(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	nonexistentSegmentID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"segment_favorites": {"user_id", "segment_id"},
		},
		segmentFavorites: []map[string]any{
			{
				"user_id":    uuid.New().String(),
				"segment_id": nonexistentSegmentID,
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// No segment_favorites should be imported.
	var count int
	if err := pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM segment_favorites WHERE user_id = $1", userID,
	).Scan(&count); err != nil {
		t.Fatalf("count segment_favorites: %v", err)
	}
	if count != 0 {
		t.Errorf("segment_favorites count: want 0, got %d", count)
	}

	// At least one warning should mention the skip.
	hasWarn := false
	for _, w := range result.Warnings {
		if strings.Contains(strings.ToLower(w), "segment_favorites") ||
			strings.Contains(strings.ToLower(w), "skipped") {
			hasWarn = true
			break
		}
	}
	if !hasWarn {
		t.Errorf("expected a skip warning for segment_favorites, got warnings: %v", result.Warnings)
	}
}

// ---------------------------------------------------------------------------
// Test 18: TestCompositePKTables
// ---------------------------------------------------------------------------

// TestCompositePKTables verifies that best_effort_exclusions (composite PK:
// user_id + activity_id + category, no "id" column) imports correctly.
func TestCompositePKTables(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Check that the table exists.
	var tableExists bool
	if err := pool.QueryRow(context.Background(), `
		SELECT EXISTS(
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = 'best_effort_exclusions'
		)
	`).Scan(&tableExists); err != nil {
		t.Fatalf("check table: %v", err)
	}
	if !tableExists {
		t.Skip("best_effort_exclusions table not present")
	}

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities":             {"id", "user_id", "title", "sport_type", "started_at"},
			"best_effort_exclusions": {"user_id", "activity_id", "category"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Composite PK Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
			},
		},
		extraFiles: map[string][]byte{
			"data/best_effort_exclusions.json": mustMarshalJSON(t, []map[string]any{
				{
					"user_id":     srcUser,
					"activity_id": actOldID,
					"category":    "5km",
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// One activity must exist.
	assertRowCount(t, pool, "activities", userID, 1)

	// best_effort_exclusions row must exist with correct user_id.
	var count int
	if err := pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM best_effort_exclusions WHERE user_id = $1 AND category = '5km'",
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count best_effort_exclusions: %v", err)
	}
	if count != 1 {
		t.Errorf("best_effort_exclusions count: want 1, got %d", count)
	}
}

// ---------------------------------------------------------------------------
// Test 21: TestUserColumnMapping
// ---------------------------------------------------------------------------

// TestUserColumnMapping verifies that:
//   - segments uses "created_by" (not "user_id") to identify the owner
//   - chat_messages has UserCol="none" so no user_id is injected
func TestUserColumnMapping(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Segments have NO ACTION FK on created_by, so prior test runs may leave
	// orphaned rows. Clean them up before the test so the count query is unambiguous.
	// (Cleanup at the end handles our own rows.)
	_, _ = pool.Exec(context.Background(),
		"DELETE FROM segments WHERE name = 'UserColSeg'")

	srcUser := uuid.New().String()
	segOldID := uuid.New().String()
	sessionOldID := uuid.New().String()
	msgOldID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"segments": {
				"id", "created_by", "name", "sport_group", "segment_type",
			},
			"chat_sessions": {"id", "user_id", "title"},
			"chat_messages": {"id", "session_id", "role", "content"},
		},
		segments: []map[string]any{
			{
				"id":           segOldID,
				"created_by":   srcUser,
				"name":         "UserColSeg",
				"sport_group":  "running",
				"segment_type": "standard",
			},
		},
		extraFiles: map[string][]byte{
			"data/chat_sessions.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":      sessionOldID,
					"user_id": srcUser,
					"title":   "Test Session",
				},
			}),
			"data/chat_messages.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         msgOldID,
					"session_id": sessionOldID,
					"role":       "user",
					"content":    "Hello",
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// segments.created_by must equal the target userID.
	// Filter by created_by = userID to avoid picking up leftover rows from prior runs
	// (segments.created_by has NO ACTION delete, so user cleanup does not cascade).
	var segCount int
	if err := pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM segments WHERE name = 'UserColSeg' AND created_by = $1",
		userID,
	).Scan(&segCount); err != nil {
		t.Fatalf("count segments: %v", err)
	}
	if segCount != 1 {
		t.Errorf("segments with name='UserColSeg' and created_by=userID: want 1, got %d", segCount)
	}
	// Cleanup: segments aren't CASCADE-deleted when user is deleted (NO ACTION FK).
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DELETE FROM segments WHERE name = 'UserColSeg' AND created_by = $1", userID)
	})

	// chat_messages has no user_id column in the schema (UserCol="none").
	// Verify the message was imported and session_id was remapped.
	var msgCount int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM chat_messages cm
		 JOIN chat_sessions cs ON cs.id = cm.session_id
		 WHERE cs.user_id = $1`,
		userID,
	).Scan(&msgCount); err != nil {
		t.Fatalf("count chat_messages: %v", err)
	}
	if msgCount != 1 {
		t.Errorf("chat_messages count via session: want 1, got %d", msgCount)
	}
}

// ---------------------------------------------------------------------------
// Test 22: TestRecordingGroupMembersPhase6
// ---------------------------------------------------------------------------

// TestRecordingGroupMembersPhase6 verifies that recording_group_members (Phase 6,
// FK to recording_groups Phase 2 and activities Phase 5) imports correctly.
// The group needs at least 2 members: the trigger fn_sync_group_secondary deletes
// groups with fewer than 2 members (via cascade), which would also delete the members.
func TestRecordingGroupMembersPhase6(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	groupOldID := uuid.New().String()
	act1OldID := uuid.New().String()
	act2OldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"recording_groups":        {"id", "user_id", "sport_type"},
			"activities":              {"id", "user_id", "title", "sport_type", "started_at"},
			"recording_group_members": {"group_id", "activity_id", "is_fused"},
		},
		// Two activities so the group trigger keeps the group alive (requires >= 2 members).
		activities: []map[string]any{
			{
				"id":         act1OldID,
				"user_id":    srcUser,
				"title":      "Group Member Activity 1",
				"sport_type": "cycling",
				"started_at": now.Format(time.RFC3339),
			},
			{
				"id":         act2OldID,
				"user_id":    srcUser,
				"title":      "Group Member Activity 2",
				"sport_type": "cycling",
				"started_at": now.Add(time.Minute).Format(time.RFC3339),
			},
		},
		extraFiles: map[string][]byte{
			"data/recording_groups.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         groupOldID,
					"user_id":    srcUser,
					"sport_type": "cycling",
				},
			}),
			"data/recording_group_members.json": mustMarshalJSON(t, []map[string]any{
				{
					"group_id":    groupOldID,
					"activity_id": act1OldID,
					"is_fused":    false,
				},
				{
					"group_id":    groupOldID,
					"activity_id": act2OldID,
					"is_fused":    false,
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Both members must survive — group has >= 2 activities so trigger keeps it.
	var memberCount int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM recording_group_members rgm
		JOIN recording_groups rg ON rg.id = rgm.group_id
		JOIN activities a         ON a.id  = rgm.activity_id
		WHERE rg.user_id = $1
	`, userID).Scan(&memberCount); err != nil {
		t.Fatalf("count recording_group_members: %v", err)
	}
	if memberCount != 2 {
		t.Errorf("recording_group_members count: want 2, got %d", memberCount)
	}
}
