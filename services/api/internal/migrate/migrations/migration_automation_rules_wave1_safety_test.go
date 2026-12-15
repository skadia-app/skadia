package migrations_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	wave1SafetyUpFile   = "000414_automation_rules_wave1_safety.up.sql"
	wave1SafetyDownFile = "000414_automation_rules_wave1_safety.down.sql"
)

func readWave1SafetySQL(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

// wave1SafetyTx opens a transaction that is always rolled back, so schema
// changes made by a down/up roundtrip never leak into the shared test DB.
func wave1SafetyTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return ctx, tx
}

func wave1SafetyUser(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "w1safe_"+userID[:8], "w1safe_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return userID
}

func wave1SafetyActivity(t *testing.T, ctx context.Context, tx pgx.Tx, userID string) string {
	t.Helper()
	activityID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, created_at)
		VALUES ($1, $2, 'wave1 safety test', 'cycling', NOW(), NOW())
	`, activityID, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func wave1SafetyTag(t *testing.T, ctx context.Context, tx pgx.Tx, userID, name string) string {
	t.Helper()
	var tagID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name) VALUES ($1, $2) RETURNING id::text
	`, userID, name).Scan(&tagID); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	return tagID
}

// wave1SafetyExpectError runs stmt inside a savepoint and requires it to
// fail with a message containing want.
func wave1SafetyExpectError(t *testing.T, ctx context.Context, tx pgx.Tx, want, stmt string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, `SAVEPOINT wave1_expect`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err := tx.Exec(ctx, stmt, args...)
	if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT wave1_expect`); rbErr != nil {
		t.Fatalf("rollback to savepoint: %v", rbErr)
	}
	if err == nil {
		t.Fatalf("expected error containing %q, got none", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
}

func TestMigration_AutomationRulesWave1Safety_ActivityTagsUserMatch(t *testing.T) {
	ctx, tx := wave1SafetyTx(t)
	userA := wave1SafetyUser(t, ctx, tx)
	userB := wave1SafetyUser(t, ctx, tx)
	activityA := wave1SafetyActivity(t, ctx, tx, userA)
	tagA := wave1SafetyTag(t, ctx, tx, userA, "W1 Own Tag")
	tagA2 := wave1SafetyTag(t, ctx, tx, userA, "W1 Own Tag 2")
	tagB := wave1SafetyTag(t, ctx, tx, userB, "W1 Foreign Tag")

	wave1SafetyExpectError(t, ctx, tx, "activity_tags_user_match user_id mismatch",
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'rule')`, activityA, tagB)

	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'rule')`, activityA, tagA); err != nil {
		t.Fatalf("same-user insert: %v", err)
	}

	wave1SafetyExpectError(t, ctx, tx, "activity_tags_user_match user_id mismatch",
		`UPDATE activity_tags SET tag_id = $1 WHERE activity_id = $2 AND tag_id = $3`, tagB, activityA, tagA)

	if _, err := tx.Exec(ctx,
		`UPDATE activity_tags SET tag_id = $1 WHERE activity_id = $2 AND tag_id = $3`, tagA2, activityA, tagA); err != nil {
		t.Fatalf("same-user update: %v", err)
	}
}

func TestMigration_AutomationRulesWave1Safety_BooleanColumnsNotNull(t *testing.T) {
	ctx, tx := wave1SafetyTx(t)
	userID := wave1SafetyUser(t, ctx, tx)
	activityID := wave1SafetyActivity(t, ctx, tx, userID)

	var isIndoor, hideMap, isRoundTrip bool
	if err := tx.QueryRow(ctx,
		`SELECT is_indoor, hide_map, is_round_trip FROM activities WHERE id = $1`, activityID,
	).Scan(&isIndoor, &hideMap, &isRoundTrip); err != nil {
		t.Fatalf("read defaults: %v", err)
	}
	if isIndoor || hideMap || isRoundTrip {
		t.Fatalf("defaults = (%v, %v, %v), want all false", isIndoor, hideMap, isRoundTrip)
	}

	for _, col := range []string{"is_indoor", "hide_map", "is_round_trip"} {
		wave1SafetyExpectError(t, ctx, tx, "violates not-null constraint",
			`UPDATE activities SET `+col+` = NULL WHERE id = $1`, activityID)
		wave1SafetyExpectError(t, ctx, tx, "violates not-null constraint",
			`INSERT INTO activities (id, user_id, title, sport_type, started_at, created_at, `+col+`)
			 VALUES ($1, $2, 'wave1 null test', 'cycling', NOW(), NOW(), NULL)`, uuid.NewString(), userID)
	}
}

func TestMigration_AutomationRulesWave1Safety_DownUpRoundtrip(t *testing.T) {
	ctx, tx := wave1SafetyTx(t)
	up := readWave1SafetySQL(t, wave1SafetyUpFile)
	down := readWave1SafetySQL(t, wave1SafetyDownFile)

	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("apply down: %v", err)
	}

	var triggerCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM pg_trigger
		WHERE tgname = 'trg_activity_tags_user_match' AND tgrelid = 'activity_tags'::regclass
	`).Scan(&triggerCount); err != nil {
		t.Fatalf("query trigger: %v", err)
	}
	if triggerCount != 0 {
		t.Fatalf("trigger still present after down")
	}

	// With the guard removed, seed the corrupt state the up migration must
	// repair: cross-user junction rows (with the foreign tag names cached in
	// activities.tags) and NULL booleans.
	userA := wave1SafetyUser(t, ctx, tx)
	userB := wave1SafetyUser(t, ctx, tx)
	activityA := wave1SafetyActivity(t, ctx, tx, userA)
	activityPlain := wave1SafetyActivity(t, ctx, tx, userA)
	activityCommute := wave1SafetyActivity(t, ctx, tx, userA)
	ownTag := wave1SafetyTag(t, ctx, tx, userA, "W1 Own")
	foreignTag := wave1SafetyTag(t, ctx, tx, userB, "W1 Foreign")
	ownShared := wave1SafetyTag(t, ctx, tx, userA, "W1 Shared")
	foreignShared := wave1SafetyTag(t, ctx, tx, userB, "W1 Shared")
	var foreignSystem string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, is_system) VALUES ($1, 'Pendeln', true)
		ON CONFLICT (user_id, name) DO UPDATE SET is_system = true
		RETURNING id::text
	`, userB).Scan(&foreignSystem); err != nil {
		t.Fatalf("insert foreign system tag: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		VALUES ($1, $2, 'rule'), ($1, $3, 'rule'), ($1, $4, 'rule'), ($1, $5, 'rule'), ($6, $7, 'rule')
	`, activityA, ownTag, foreignTag, ownShared, foreignShared, activityCommute, foreignSystem); err != nil {
		t.Fatalf("seed junctions: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE tags SET activity_count = 1 WHERE id = ANY($1::uuid[])`,
		[]string{ownTag, foreignTag, ownShared, foreignShared, foreignSystem}); err != nil {
		t.Fatalf("seed counts: %v", err)
	}
	// 'Indoor' is appended first (the trigger derives is_indoor = true from
	// it); setting is_indoor to NULL in a separate UPDATE does not change the
	// array, and the trigger leaves a NULL flag alone, so the activity reaches
	// the up migration with is_indoor NULL and 'Indoor' in tags.
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		SET tags = ARRAY['W1 Own', 'W1 Foreign', 'W1 Shared', 'Indoor']
		WHERE id = $1
	`, activityA); err != nil {
		t.Fatalf("seed tags: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		SET is_indoor = NULL, hide_map = NULL, is_round_trip = NULL
		WHERE id = ANY($1::uuid[])
	`, []string{activityA, activityPlain}); err != nil {
		t.Fatalf("seed NULL booleans: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET tags = ARRAY['Pendeln'], is_commute = true WHERE id = $1`, activityCommute); err != nil {
		t.Fatalf("seed commute tags: %v", err)
	}

	var seededIndoorNull, seededPlainNull bool
	var seededTags []string
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT is_indoor IS NULL FROM activities WHERE id = $1),
		       (SELECT tags FROM activities WHERE id = $1),
		       (SELECT is_indoor IS NULL FROM activities WHERE id = $2)
	`, activityA, activityPlain).Scan(&seededIndoorNull, &seededTags, &seededPlainNull); err != nil {
		t.Fatalf("read seeded state: %v", err)
	}
	if !seededIndoorNull || !seededPlainNull || !slices.Contains(seededTags, "Indoor") {
		t.Fatalf("seed precondition: indoor NULL=%v plain NULL=%v tags=%v", seededIndoorNull, seededPlainNull, seededTags)
	}

	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("apply up: %v", err)
	}

	var foreignJunctions, ownJunctions int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE tag_id = ANY($2::uuid[])), count(*) FILTER (WHERE tag_id = ANY($3::uuid[]))
		FROM activity_tags WHERE activity_id = ANY($1::uuid[])
	`, []string{activityA, activityCommute}, []string{foreignTag, foreignShared, foreignSystem}, []string{ownTag, ownShared}).Scan(&foreignJunctions, &ownJunctions); err != nil {
		t.Fatalf("count junctions: %v", err)
	}
	if foreignJunctions != 0 || ownJunctions != 2 {
		t.Fatalf("junctions foreign=%d own=%d, want 0 and 2", foreignJunctions, ownJunctions)
	}

	var foreignCount int
	if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, foreignTag).Scan(&foreignCount); err != nil {
		t.Fatalf("read foreign count: %v", err)
	}
	if foreignCount != 0 {
		t.Fatalf("foreign tag activity_count = %d, want 0", foreignCount)
	}

	// The foreign-only name is gone from the cache; the own same-named tag
	// and the reserved name stay, in their original order.
	var tagsA []string
	if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, activityA).Scan(&tagsA); err != nil {
		t.Fatalf("read activity tags: %v", err)
	}
	if !slices.Equal(tagsA, []string{"W1 Own", "W1 Shared", "Indoor"}) {
		t.Fatalf("activity tags = %v, want [W1 Own W1 Shared Indoor]", tagsA)
	}

	// A foreign system tag's name stays and the activity's modifier flag is
	// not flipped by the cleanup.
	var commuteTags []string
	var isCommute bool
	if err := tx.QueryRow(ctx, `SELECT tags, is_commute FROM activities WHERE id = $1`, activityCommute).Scan(&commuteTags, &isCommute); err != nil {
		t.Fatalf("read commute activity: %v", err)
	}
	if !slices.Equal(commuteTags, []string{"Pendeln"}) || !isCommute {
		t.Fatalf("commute activity tags=%v is_commute=%v, want [Pendeln] true", commuteTags, isCommute)
	}

	var isIndoor, hideMap, isRoundTrip bool
	if err := tx.QueryRow(ctx,
		`SELECT is_indoor, hide_map, is_round_trip FROM activities WHERE id = $1`, activityA,
	).Scan(&isIndoor, &hideMap, &isRoundTrip); err != nil {
		t.Fatalf("read backfilled booleans: %v", err)
	}
	if !isIndoor || hideMap || isRoundTrip {
		t.Fatalf("backfill = (indoor=%v, hide_map=%v, round_trip=%v), want (true, false, false)",
			isIndoor, hideMap, isRoundTrip)
	}
	var plainIndoor bool
	if err := tx.QueryRow(ctx, `SELECT is_indoor FROM activities WHERE id = $1`, activityPlain).Scan(&plainIndoor); err != nil {
		t.Fatalf("read plain backfill: %v", err)
	}
	if plainIndoor {
		t.Fatal("is_indoor NULL without 'Indoor' tag backfilled to true, want false")
	}

	var renameGate string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('skadia.tag_rename_in_progress', true), '')`).Scan(&renameGate); err != nil {
		t.Fatalf("read rename gate: %v", err)
	}
	if renameGate == "true" {
		t.Fatal("skadia.tag_rename_in_progress left enabled after the up migration")
	}

	var virtualGuardEnabled string
	if err := tx.QueryRow(ctx, `
		SELECT tgenabled::text FROM pg_trigger
		WHERE tgname = 'trg_prevent_virtual_tag_removal' AND tgrelid = 'activity_tags'::regclass
	`).Scan(&virtualGuardEnabled); err != nil {
		t.Fatalf("query virtual guard: %v", err)
	}
	if virtualGuardEnabled != "O" {
		t.Fatalf("trg_prevent_virtual_tag_removal enabled state = %q, want O", virtualGuardEnabled)
	}

	wave1SafetyExpectError(t, ctx, tx, "activity_tags_user_match user_id mismatch",
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'rule')`, activityA, foreignTag)
}
