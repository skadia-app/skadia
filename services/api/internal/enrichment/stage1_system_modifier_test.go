package enrichment

// Tests for the atomic system-modifier-tag block introduced for the
// system-modifier-tag-sync hardening follow-up. Run against the per-worktree
// test database via TEST_DATABASE_URL; skipped automatically when the env
// var is unset (testdb.RequireSafeDSN handles that gate).
//
//   - SystemModifierTagBlockSyncsCommuteIndoorAndEBike: pins the happy path.
//     A cycling activity with the FIT 'commuting' sub_type plus IsIndoor=true
//     plus IsElectric=true must end up with is_commute, is_indoor, is_electric
//     all true; activities.tags must contain Pendeln, Indoor, E-Bike;
//     activity_tags must have one junction per system tag; tags.activity_count
//     must equal 1 for each of those three system tags.
//
//   - SystemModifierTagBlockRollsBackOnInjectedFault: pins the atomicity
//     contract. With stage1ModifierTagFaultHook returning a non-nil error,
//     none of the modifier flags / tags array / junction rows / activity_count
//     fields may be observable as "applied" after Stage1 returns — the entire
//     helper transaction rolls back, leaving the pre-Stage1 state intact.
//
// The helpers in this file are self-contained — they do NOT reuse the
// integration-tagged helpers from stage1_test.go because the verification
// command for this task runs the targeted tests under the default build
// (no -tags=integration). Each helper skips the test if the per-worktree
// test database is unavailable via TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// stmtbPool opens the per-worktree test pool. Skips when TEST_DATABASE_URL
// is unset.
func stmtbPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

// stmtbUser inserts a minimal user row + the four reserved system tags
// and registers cleanup of every row that this test creates.
func stmtbUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "stmtb-"+userID[:8], "stmtb-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	for _, tag := range []struct{ code, name, color string }{
		{"is_indoor", "Indoor", "#3B82F6"},
		{"is_commute", "Pendeln", "#6B7280"},
		{"is_virtual", "virtuell", "#8B5CF6"},
		{"is_electric", "E-Bike", "#16A34A"},
		{"race", "Wettkampf", "#DC2626"},
		{"manual_entry", "manuell", "#6B7280"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
			 VALUES ($1, $2, $3, '#FFFFFF', 'system', true, false, $4)
			 ON CONFLICT (user_id, name) DO NOTHING`,
			userID, tag.name, tag.color, tag.code); err != nil {
			t.Fatalf("insert system tag %s: %v", tag.name, err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

// stmtbActivity inserts a minimal cycling activity with all modifier flags
// false and an empty tags array.
func stmtbActivity(t *testing.T, pool *pgxpool.Pool, userID string) string {
	t.Helper()
	ctx := context.Background()
	activityID := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at,
			tags, is_indoor, is_electric, is_virtual, is_commute, has_gps)
		VALUES ($1, $2, 'cycling', $3, $4, ARRAY[]::text[],
			false, false, false, false, false)
	`, activityID, userID, now, now.Add(30*time.Minute)); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

// TestStage1SystemModifierTagBlockSyncsCommuteIndoorAndEBike verifies the
// happy-path atomic block: cycling + commuting + IsIndoor + IsElectric must
// produce a fully consistent (modifier flag, tag array, junction row,
// activity_count) tuple after Stage1 returns.
func TestStage1SystemModifierTagBlockSyncsCommuteIndoorAndEBike(t *testing.T) {
	pool := stmtbPool(t)
	db := &database.DB{Pool: pool}
	userID := stmtbUser(t, pool)
	activityID := stmtbActivity(t, pool, userID)

	// HasGPS=false so RunStage1 takes neither the weather nor the geocoder
	// path. Stage1Deps can stay nil.
	startedAt := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	data := &model.ActivityData{
		SportType:    "cycling",
		SubType:      "commuting",
		StartedAt:    startedAt,
		EndedAt:      startedAt.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
		HasGPS:       false,
		IsIndoor:     true,
		IsElectric:   true,
		IsVirtual:    false,
	}

	RunStage1(context.Background(), db, userID, activityID, data,
		false, true, nil, true, nil)

	ctx := context.Background()
	var (
		isCommute, isIndoor, isElectric    bool
		hasPendeln, hasIndoorTag, hasEBike bool
	)
	if err := pool.QueryRow(ctx, `
		SELECT is_commute, is_indoor, is_electric,
			'Pendeln' = ANY(COALESCE(tags, '{}')),
			'Indoor'  = ANY(COALESCE(tags, '{}')),
			'E-Bike'  = ANY(COALESCE(tags, '{}'))
		FROM activities WHERE id = $1
	`, activityID).Scan(&isCommute, &isIndoor, &isElectric,
		&hasPendeln, &hasIndoorTag, &hasEBike); err != nil {
		t.Fatalf("read activity state: %v", err)
	}
	if !isCommute {
		t.Errorf("is_commute = false; want true after cycling+commuting")
	}
	if !isIndoor {
		t.Errorf("is_indoor = false; want true")
	}
	if !isElectric {
		t.Errorf("is_electric = false; want true")
	}
	if !hasPendeln || !hasIndoorTag || !hasEBike {
		t.Errorf("tags array missing system tags: pendeln=%v indoor=%v ebike=%v",
			hasPendeln, hasIndoorTag, hasEBike)
	}

	for _, tagName := range []string{"Pendeln", "Indoor", "E-Bike"} {
		var junctionRows int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM activity_tags at JOIN tags t ON t.id = at.tag_id
			WHERE at.activity_id = $1 AND t.name = $2 AND t.is_system = true
		`, activityID, tagName).Scan(&junctionRows); err != nil {
			t.Fatalf("query junction for %s: %v", tagName, err)
		}
		if junctionRows != 1 {
			t.Errorf("activity_tags rows for %s = %d, want 1", tagName, junctionRows)
		}

		var activityCount int
		if err := pool.QueryRow(ctx, `
			SELECT activity_count FROM tags WHERE user_id = $1 AND name = $2
		`, userID, tagName).Scan(&activityCount); err != nil {
			t.Fatalf("query activity_count for %s: %v", tagName, err)
		}
		if activityCount != 1 {
			t.Errorf("tags.activity_count for %s = %d, want 1", tagName, activityCount)
		}
	}
}

// TestStage1SystemModifierTagBlockRollsBackOnInjectedFault uses the
// stage1ModifierTagFaultHook seam to inject an error mid-block and asserts
// that none of the writes survive: modifier flags stay false, tags array
// stays empty, no junction rows are created, and the per-tag
// activity_count stays at 0.
func TestStage1SystemModifierTagBlockRollsBackOnInjectedFault(t *testing.T) {
	pool := stmtbPool(t)
	db := &database.DB{Pool: pool}
	userID := stmtbUser(t, pool)
	activityID := stmtbActivity(t, pool, userID)

	// Install the fault hook for the duration of this test only. The hook
	// is stored as an atomic.Pointer in production code; we Store a typed
	// closure and restore the previous value on cleanup so concurrent tests
	// in this package never race against the read in runStage1ModifierTagBlock.
	prev := stage1ModifierTagFaultHook.Load()
	hook := stage1ModifierTagFault(func(ctx context.Context, tx pgx.Tx, gotActivityID string) error {
		if gotActivityID != activityID {
			t.Errorf("hook activity_id = %q, want %q", gotActivityID, activityID)
		}
		return errors.New("injected stage1 modifier-tag fault")
	})
	stage1ModifierTagFaultHook.Store(&hook)
	t.Cleanup(func() { stage1ModifierTagFaultHook.Store(prev) })

	startedAt := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	data := &model.ActivityData{
		SportType:    "cycling",
		SubType:      "commuting",
		StartedAt:    startedAt,
		EndedAt:      startedAt.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
		HasGPS:       false,
		IsIndoor:     true,
		IsElectric:   true,
	}

	RunStage1(context.Background(), db, userID, activityID, data,
		false, true, nil, true, nil)

	ctx := context.Background()
	var (
		isCommute, isIndoor, isElectric bool
		tagsLen                         int
	)
	if err := pool.QueryRow(ctx, `
		SELECT is_commute, is_indoor, is_electric, COALESCE(array_length(tags, 1), 0)
		FROM activities WHERE id = $1
	`, activityID).Scan(&isCommute, &isIndoor, &isElectric, &tagsLen); err != nil {
		t.Fatalf("read activity state: %v", err)
	}
	if isCommute || isIndoor || isElectric {
		t.Errorf("modifier flags partially applied after injected fault: commute=%v indoor=%v electric=%v",
			isCommute, isIndoor, isElectric)
	}
	if tagsLen != 0 {
		t.Errorf("activities.tags has %d entries after rollback, want 0", tagsLen)
	}

	for _, tagName := range []string{"Pendeln", "Indoor", "E-Bike"} {
		var junctionRows int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM activity_tags at JOIN tags t ON t.id = at.tag_id
			WHERE at.activity_id = $1 AND t.name = $2
		`, activityID, tagName).Scan(&junctionRows); err != nil {
			t.Fatalf("query junction for %s: %v", tagName, err)
		}
		if junctionRows != 0 {
			t.Errorf("activity_tags rows for %s = %d after rollback, want 0", tagName, junctionRows)
		}

		var activityCount int
		if err := pool.QueryRow(ctx, `
			SELECT activity_count FROM tags WHERE user_id = $1 AND name = $2
		`, userID, tagName).Scan(&activityCount); err != nil {
			t.Fatalf("query activity_count for %s: %v", tagName, err)
		}
		if activityCount != 0 {
			t.Errorf("tags.activity_count for %s = %d after rollback, want 0", tagName, activityCount)
		}
	}

	// Sanity: the activity row still exists (the tx rolled back the writes
	// inside Stage1, not the seed inserts).
	var stillThere bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1)`, activityID,
	).Scan(&stillThere); err != nil {
		t.Fatalf("existence check: %v", err)
	}
	if !stillThere {
		t.Fatalf("activity row disappeared after rollback")
	}

	_ = uuid.Nil
}

func TestRunImportStage1KeepsFinalLoad(t *testing.T) {
	pool := stmtbPool(t)
	user := stmtbUser(t, pool)
	id := stmtbActivity(t, pool, user)
	db := &database.DB{Pool: pool}
	if _, err := pool.Exec(t.Context(), "UPDATE activities SET trimp=123 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	data := &model.ActivityData{SportType: "cycling", MovingTimeS: 120}
	for range 120 {
		data.Streams = append(data.Streams, model.StreamPoint{HeartRate: new(int16(162))})
	}
	if err := RunImportStage1(t.Context(), db, user, id, data, nil); err != nil {
		t.Fatal(err)
	}
	var trimp float64
	var intensity *string
	if err := pool.QueryRow(t.Context(), "SELECT trimp, intensity FROM activities WHERE id=$1", id).Scan(&trimp, &intensity); err != nil {
		t.Fatal(err)
	}
	if trimp != 123 || data.TRIMP <= 0 || data.TRIMP == trimp || intensity == nil {
		t.Fatalf("stored TRIMP %v, estimate %v, intensity %v", trimp, data.TRIMP, intensity)
	}
}

func TestStage1ResolvesRenamedSystemTagsBySystemCode(t *testing.T) {
	pool := stmtbPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "s1code-"+userID[:8], "s1code-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})

	// Seed a custom tag literally named "Wettkampf" and disambiguated system tags.
	var customRaceID, sysRaceID, sysManualID, sysCommuteID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'Wettkampf', '#111111', '#FFFFFF', 'custom', false, false) RETURNING id::text
	`, userID).Scan(&customRaceID); err != nil {
		t.Fatalf("insert custom Wettkampf: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
		VALUES ($1, 'Wettkampf (System)', '#DC2626', '#FFFFFF', 'system', true, false, 'race') RETURNING id::text
	`, userID).Scan(&sysRaceID); err != nil {
		t.Fatalf("insert system race tag: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
		VALUES ($1, 'manuell', '#6B7280', '#FFFFFF', 'system', true, false, 'manual_entry') RETURNING id::text
	`, userID).Scan(&sysManualID); err != nil {
		t.Fatalf("insert system manual tag: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
		VALUES ($1, 'Pendeln (System)', '#6B7280', '#FFFFFF', 'system', true, false, 'is_commute') RETURNING id::text
	`, userID).Scan(&sysCommuteID); err != nil {
		t.Fatalf("insert system commute tag: %v", err)
	}

	// Activity 1: ultra race + manual entry -> attaches disambiguated system race tag and manuell.
	actRace := stmtbActivity(t, pool, userID)
	started := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	RunStage1(ctx, db, userID, actRace, &model.ActivityData{
		SportType:     "running",
		SubType:       "ultra",
		StartedAt:     started,
		EndedAt:       started.Add(time.Hour),
		ElapsedTimeS:  3600,
		IsManualEntry: true,
	}, false, true, nil, true, nil)

	var raceActTags []string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`, actRace).Scan(&raceActTags); err != nil {
		t.Fatalf("read actRace tags: %v", err)
	}
	if !slices.Contains(raceActTags, "Wettkampf (System)") || !slices.Contains(raceActTags, "manuell") || slices.Contains(raceActTags, "Wettkampf") {
		t.Fatalf("actRace tags = %v, want [Wettkampf (System), manuell] without hijacking custom Wettkampf", raceActTags)
	}
	var sysRaceCount, sysManualCount, customRaceCount int
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, sysRaceID).Scan(&sysRaceCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, sysManualID).Scan(&sysManualCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, customRaceID).Scan(&customRaceCount); err != nil {
		t.Fatal(err)
	}
	if sysRaceCount != 1 || sysManualCount != 1 || customRaceCount != 0 {
		t.Fatalf("activity_count = (sysRace=%d sysManual=%d customRace=%d), want (1, 1, 0)", sysRaceCount, sysManualCount, customRaceCount)
	}

	// Activity 2: cycling + commuting resolves disambiguated is_commute system tag.
	actCommute := stmtbActivity(t, pool, userID)
	RunStage1(ctx, db, userID, actCommute, &model.ActivityData{
		SportType:    "cycling",
		SubType:      "commuting",
		StartedAt:    started,
		EndedAt:      started.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
	}, false, true, nil, true, nil)

	var commuteTags []string
	var isCommute bool
	if err := pool.QueryRow(ctx, `SELECT is_commute, COALESCE(tags, '{}') FROM activities WHERE id = $1`, actCommute).Scan(&isCommute, &commuteTags); err != nil {
		t.Fatal(err)
	}
	if !isCommute || !slices.Contains(commuteTags, "Pendeln (System)") {
		t.Fatalf("commute activity = (is_commute=%v tags=%v), want true + Pendeln (System)", isCommute, commuteTags)
	}
	var sysCommuteCount int
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, sysCommuteID).Scan(&sysCommuteCount); err != nil {
		t.Fatal(err)
	}
	if sysCommuteCount != 1 {
		t.Fatalf("sysCommute activity_count = %d, want 1", sysCommuteCount)
	}

	// AMRAP + EMOM workout tags materialize as custom tags (is_system=false, is_auto=false)
	// with accurate activity_count during suspended modifier synchronization.
	actAMRAP := stmtbActivity(t, pool, userID)
	actEMOM := stmtbActivity(t, pool, userID)
	RunStage1(ctx, db, userID, actAMRAP, &model.ActivityData{
		SportType:    "hiit",
		SubType:      "amrap",
		StartedAt:    started,
		EndedAt:      started.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
	}, false, true, nil, true, nil)
	RunStage1(ctx, db, userID, actEMOM, &model.ActivityData{
		SportType:    "strength_training",
		SubType:      "emom",
		StartedAt:    started,
		EndedAt:      started.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
	}, false, true, nil, true, nil)

	for _, tc := range []struct {
		name  string
		actID string
	}{
		{"AMRAP", actAMRAP},
		{"EMOM", actEMOM},
	} {
		var isSystem, isAuto bool
		var count int
		var assignedBy string
		if err := pool.QueryRow(ctx, `
			SELECT t.is_system, t.is_auto, t.activity_count, atg.assigned_by
			FROM tags t
			JOIN activity_tags atg ON atg.tag_id = t.id
			WHERE t.user_id = $1 AND t.name = $2 AND atg.activity_id = $3
		`, userID, tc.name, tc.actID).Scan(&isSystem, &isAuto, &count, &assignedBy); err != nil {
			t.Fatalf("query materialized %s tag: %v", tc.name, err)
		}
		if isSystem || isAuto || count != 1 || assignedBy != "enrichment" {
			t.Fatalf("%s tag = (is_system=%v is_auto=%v count=%d assigned_by=%q), want (false, false, 1, enrichment)",
				tc.name, isSystem, isAuto, count, assignedBy)
		}
	}
}

func TestStage1RespectsTagRemovalsIncludingMigrationProvenance(t *testing.T) {
	pool := stmtbPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := stmtbUser(t, pool)

	started := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)

	// 1. Seed a 'migration'-assigned AMRAP tag and remove it via UnassignActivitiesFromTag.
	//    User removal must create an activity_tag_removals record and prevent Stage 1 re-attachment.
	actAMRAP := stmtbActivity(t, pool, userID)
	var amrapTagID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'AMRAP', '#6B7280', '#FFFFFF', 'custom', false, false) RETURNING id::text
	`, userID).Scan(&amrapTagID); err != nil {
		t.Fatalf("insert AMRAP tag: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'migration')
	`, actAMRAP, amrapTagID); err != nil {
		t.Fatalf("link migration AMRAP: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET tags = ARRAY['AMRAP'] WHERE id = $1`, actAMRAP); err != nil {
		t.Fatalf("seed AMRAP tags array: %v", err)
	}

	if _, err := db.UnassignActivitiesFromTag(ctx, amrapTagID, userID, []string{actAMRAP}); err != nil {
		t.Fatalf("UnassignActivitiesFromTag(AMRAP): %v", err)
	}
	var removalRecorded bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
		actAMRAP, amrapTagID,
	).Scan(&removalRecorded); err != nil {
		t.Fatal(err)
	}
	if !removalRecorded {
		t.Fatal("removing migration-assigned AMRAP tag must record activity_tag_removals")
	}

	// Re-run Stage 1 on the same AMRAP activity -> must NOT re-link or re-append to activities.tags.
	RunStage1(ctx, db, userID, actAMRAP, &model.ActivityData{
		SportType:    "hiit",
		SubType:      "amrap",
		StartedAt:    started,
		EndedAt:      started.Add(30 * time.Minute),
		ElapsedTimeS: 1800,
	}, false, true, nil, true, nil)

	var amrapLinked bool
	var amrapActTags []string
	var amrapCount int
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       COALESCE(tags, '{}'),
		       (SELECT activity_count FROM tags WHERE id = $2)
		FROM activities WHERE id = $1
	`, actAMRAP, amrapTagID).Scan(&amrapLinked, &amrapActTags, &amrapCount); err != nil {
		t.Fatal(err)
	}
	if amrapLinked || slices.Contains(amrapActTags, "AMRAP") || amrapCount != 0 {
		t.Fatalf("after Stage1 with AMRAP removal: linked=%v tags=%v count=%d, want false / no AMRAP / 0",
			amrapLinked, amrapActTags, amrapCount)
	}

	// 2. Also verify race ("Wettkampf") and manual_entry ("manuell") respect activity_tag_removals.
	actRaceManual := stmtbActivity(t, pool, userID)
	raceID, err := db.GetSystemTagIDByCode(ctx, userID, "race")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode(race): %v", err)
	}
	manualID, err := db.GetSystemTagIDByCode(ctx, userID, "manual_entry")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode(manual_entry): %v", err)
	}
	for _, tid := range []string{raceID, manualID} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`,
			actRaceManual, tid,
		); err != nil {
			t.Fatalf("seed removal %s: %v", tid, err)
		}
	}

	RunStage1(ctx, db, userID, actRaceManual, &model.ActivityData{
		SportType:     "running",
		SubType:       "ultra",
		StartedAt:     started,
		EndedAt:       started.Add(45 * time.Minute),
		ElapsedTimeS:  2700,
		IsManualEntry: true,
	}, false, true, nil, true, nil)

	var blockedLinks int
	var blockedTags []string
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = ANY($2::uuid[])),
		       COALESCE(tags, '{}')
		FROM activities WHERE id = $1
	`, actRaceManual, []string{raceID, manualID}).Scan(&blockedLinks, &blockedTags); err != nil {
		t.Fatal(err)
	}
	if blockedLinks != 0 || slices.Contains(blockedTags, "Wettkampf") || slices.Contains(blockedTags, "manuell") {
		t.Fatalf("removed race/manual_entry tags re-attached: links=%d tags=%v", blockedLinks, blockedTags)
	}
}

func TestRunImportStage1IntensityPrecedenceAndThresholds(t *testing.T) {
	pool := stmtbPool(t)
	user := stmtbUser(t, pool)
	db := &database.DB{Pool: pool}
	for _, tc := range []struct {
		name       string
		np         float64
		ftp        *int
		tss, trimp float64
		seconds    int
		want       string
	}{
		{"empty", 0, nil, 0, 0, 3600, ""},
		{"zero duration", 0, nil, 100, 100, 0, ""},
		{"negative duration", 0, nil, 100, 100, -1, ""},
		{"tss below 60", 0, nil, math.Nextafter(60, 0), 200, 3600, "locker"},
		{"tss at 60", 0, nil, 60, 200, 3600, "moderat"},
		{"tss below 100", 0, nil, math.Nextafter(100, 0), 200, 3600, "moderat"},
		{"tss at 100", 0, nil, 100, 20, 3600, "hochintensiv"},
		{"tss scaled", 0, nil, 30, 200, 1800, "moderat"},
		{"trimp below 60", 0, nil, 0, math.Nextafter(60, 0), 3600, "locker"},
		{"trimp at 60", 0, nil, -1, 60, 3600, "moderat"},
		{"trimp below 100", 0, nil, 0, math.Nextafter(100, 0), 3600, "moderat"},
		{"trimp at 100", 0, nil, 0, 100, 3600, "hochintensiv"},
		{"nan tss uses trimp", 0, nil, math.NaN(), 60, 3600, "moderat"},
		{"nan trimp ignored", 0, nil, 0, math.NaN(), 3600, ""},
		{"nan np uses tss", math.NaN(), new(200), 60, 100, 3600, "moderat"},
		{"np below .65", 129, new(200), 100, 100, 0, "locker"},
		{"np at .65", 130, new(200), 100, 100, 3600, "aerob"},
		{"np at .80", 160, new(200), 100, 100, 0, "schwellenbereich"},
		{"np at .95", 190, new(200), 10, 10, 0, "hochintensiv"},
		{"missing ftp falls back", 160, nil, 30, 100, 3600, "locker"},
		{"zero ftp falls back", 160, new(0), 30, 100, 3600, "locker"},
		{"negative load ignored", 0, nil, -1, -1, 3600, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(t.Context(), `UPDATE users SET ftp_w=$2 WHERE id=$1`, user, tc.ftp); err != nil {
				t.Fatal(err)
			}
			id := stmtbActivity(t, pool, user)
			data := &model.ActivityData{SportType: "cycling", NormalizedPowerW: tc.np, TSS: tc.tss, TRIMP: tc.trimp, MovingTimeS: tc.seconds}
			if err := RunImportStage1(t.Context(), db, user, id, data, nil); err != nil {
				t.Fatal(err)
			}
			var intensity *string
			if err := pool.QueryRow(t.Context(), `SELECT intensity FROM activities WHERE id=$1`, id).Scan(&intensity); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if intensity != nil {
					t.Fatalf("intensity=%q want SQL NULL", *intensity)
				}
			} else {
				if intensity == nil {
					t.Fatalf("intensity is SQL NULL, want %q", tc.want)
				}
				if *intensity != tc.want {
					t.Fatalf("intensity=%q want %q", *intensity, tc.want)
				}
			}
		})
	}
}
