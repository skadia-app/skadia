package migrations_test

// Integration tests for the value_plausibility_legacy_sources migration
// (legacy distance/elevation correction flags -> value decisions,
// enable_value_auto_correction, activities.streams_rev).
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back. The test first
// applies the down SQL inside that transaction, seeds legacy rows, then
// applies the up SQL against them.
//
// The activity with an invalid distance_source is inserted after dropping
// chk_distance_source inside the transaction (it is validated on a migrated
// database, so no such row can be inserted otherwise); the rollback restores
// the constraint. The unknown elevation_source is inserted while
// chk_elevation_source is absent after the down SQL.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readMigrationValuePlausibilityLegacySourcesSQL(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		matches, err := filepath.Glob(pattern)
		if err != nil || len(matches) != 1 {
			t.Fatalf("locate %s: %v (matches %v)", pattern, err, matches)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("*_value_plausibility_legacy_sources.up.sql"), read("*_value_plausibility_legacy_sources.down.sql")
}

// legacySourcesUpdatedAt is the updated_at of every seeded activity; the
// migration must leave it alone.
var legacySourcesUpdatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type legacySourcesFixture struct {
	user                 string
	computed, dem, gps   string
	device, badDistance  string
	unknownElevation     string
	computedWithDecision string
}

// seedLegacySources inserts one user with an enrichment settings row and one
// activity per legacy flag state. Must run after the down SQL.
func seedLegacySources(t *testing.T, ctx context.Context, tx pgx.Tx) legacySourcesFixture {
	t.Helper()
	f := legacySourcesFixture{
		user:                 uuid.NewString(),
		computed:             uuid.NewString(),
		dem:                  uuid.NewString(),
		gps:                  uuid.NewString(),
		device:               uuid.NewString(),
		badDistance:          uuid.NewString(),
		unknownElevation:     uuid.NewString(),
		computedWithDecision: uuid.NewString(),
	}
	name := "vl_" + f.user[:8]
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, f.user, name, name+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_enrichment_settings (user_id) VALUES ($1)`, f.user); err != nil {
		t.Fatalf("insert enrichment settings: %v", err)
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE activities DROP CONSTRAINT chk_distance_source`); err != nil {
		t.Fatalf("drop chk_distance_source: %v", err)
	}
	for _, a := range []struct {
		id, distSrc, elevSrc string
		dist, gain, loss     float64
	}{
		{f.computed, "computed", "device", 42195, 300, 290},
		{f.dem, "device", "dem", 50000, 812.5, 798.25},
		{f.gps, "device", "gps", 30000, 450, 440},
		{f.device, "device", "device", 20000, 100, 100},
		{f.badDistance, "estimated", "device", 10000, 50, 50},
		{f.unknownElevation, "device", "manual", 15000, 60, 60},
		{f.computedWithDecision, "computed", "device", 25000, 200, 200},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at,
				distance_m, elevation_gain_m, elevation_loss_m, distance_source, elevation_source, updated_at)
			VALUES ($1, $2, 'cycling', now(), $3, $4, $5, $6, $7, $8)
		`, a.id, f.user, a.dist, a.gain, a.loss, a.distSrc, a.elevSrc, legacySourcesUpdatedAt); err != nil {
			t.Fatalf("insert activity %s/%s: %v", a.distSrc, a.elevSrc, err)
		}
	}

	// An existing decision for a corrected activity must survive the
	// migration unchanged (ON CONFLICT DO NOTHING).
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions
			(activity_id, user_id, metric, source, origin, file_value, applied_value, reason_code, review_state)
		VALUES ($1, $2, 'distance', 'gps', 'auto', 26000, 25000, 'pre_existing', 'open')
	`, f.computedWithDecision, f.user); err != nil {
		t.Fatalf("insert existing decision: %v", err)
	}
	return f
}

// decisionsSnapshot returns all decision rows of the user as one text value,
// timestamps included, for exact before/after comparison.
func decisionsSnapshot(t *testing.T, ctx context.Context, tx pgx.Tx, user string) string {
	t.Helper()
	var snap *string
	if err := tx.QueryRow(ctx, `
		SELECT string_agg(d::text, E'\n' ORDER BY d.activity_id, d.metric)
		FROM activity_value_decisions d WHERE d.user_id = $1
	`, user).Scan(&snap); err != nil {
		t.Fatalf("snapshot decisions: %v", err)
	}
	if snap == nil {
		return ""
	}
	return *snap
}

func TestMigration_ValuePlausibilityLegacySources_Up(t *testing.T) {
	upSQL, downSQL := readMigrationValuePlausibilityLegacySourcesSQL(t)
	ctx, tx := beginValueDecisionsTx(t)

	// Remove the later views before dropping the stored stream revision.
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	if _, err := tx.Exec(ctx, zoneProfileDown); err != nil {
		t.Fatalf("apply activity zone profile down: %v", err)
	}
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	f := seedLegacySources(t, ctx, tx)
	before := decisionsSnapshot(t, ctx, tx, f.user)

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("apply up: %v", err)
	}

	// Distance: computed -> user gps decision.
	var (
		source, origin, reason, review string
		verdict, fileOrigin            *string
		fileValue, fileAvg, fileMax    *float64
		applied                        *float64
		algorithm                      *int
		acknowledged                   bool
	)
	if err := tx.QueryRow(ctx, `
		SELECT source, origin, reason_code, review_state, verdict, file_origin,
		       file_value, file_avg_speed_ms, file_max_speed_ms, applied_value,
		       algorithm_version, acknowledged_at IS NOT NULL
		FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'
	`, f.computed).Scan(&source, &origin, &reason, &review, &verdict, &fileOrigin,
		&fileValue, &fileAvg, &fileMax, &applied, &algorithm, &acknowledged); err != nil {
		t.Fatalf("read distance decision: %v", err)
	}
	if source != "gps" || origin != "user" || reason != "migrated" || review != "acknowledged" || !acknowledged {
		t.Errorf("distance decision = %s/%s/%s/%s ack=%v, want gps/user/migrated/acknowledged ack=true",
			source, origin, reason, review, acknowledged)
	}
	if fileValue != nil || fileAvg != nil || fileMax != nil || verdict != nil || fileOrigin != nil {
		t.Errorf("distance decision file columns/verdict not NULL: file=%v avg=%v max=%v verdict=%v origin=%v",
			fileValue, fileAvg, fileMax, verdict, fileOrigin)
	}
	if applied == nil || *applied != 42195 {
		t.Errorf("distance applied_value = %v, want 42195", applied)
	}
	if algorithm == nil || *algorithm != 1 {
		t.Errorf("distance algorithm_version = %v, want 1", algorithm)
	}

	// Elevation: dem -> user dem decision with gain and loss.
	var fileLoss, appliedLoss *float64
	if err := tx.QueryRow(ctx, `
		SELECT source, origin, reason_code, review_state, file_value, file_loss_value,
		       applied_value, applied_loss_value, algorithm_version, acknowledged_at IS NOT NULL
		FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'elevation'
	`, f.dem).Scan(&source, &origin, &reason, &review, &fileValue, &fileLoss,
		&applied, &appliedLoss, &algorithm, &acknowledged); err != nil {
		t.Fatalf("read elevation decision: %v", err)
	}
	if source != "dem" || origin != "user" || reason != "migrated" || review != "acknowledged" || !acknowledged {
		t.Errorf("elevation decision = %s/%s/%s/%s ack=%v, want dem/user/migrated/acknowledged ack=true",
			source, origin, reason, review, acknowledged)
	}
	if fileValue != nil || fileLoss != nil {
		t.Errorf("elevation file values = %v/%v, want NULL/NULL", fileValue, fileLoss)
	}
	if applied == nil || *applied != 812.5 || appliedLoss == nil || *appliedLoss != 798.25 {
		t.Errorf("elevation applied = %v/%v, want 812.5/798.25", applied, appliedLoss)
	}
	if algorithm == nil || *algorithm != 1 {
		t.Errorf("elevation algorithm_version = %v, want 1", algorithm)
	}

	// Exactly these two new rows; the pre-existing decision is untouched.
	var perActivity = map[string]int{}
	rows, err := tx.Query(ctx, `SELECT activity_id::text, count(*) FROM activity_value_decisions WHERE user_id = $1 GROUP BY 1`, f.user)
	if err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			t.Fatalf("scan count: %v", err)
		}
		perActivity[id] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	want := map[string]int{f.computed: 1, f.dem: 1, f.computedWithDecision: 1}
	if len(perActivity) != len(want) {
		t.Errorf("activities with decisions = %v, want %v", perActivity, want)
	}
	for id, n := range want {
		if perActivity[id] != n {
			t.Errorf("decisions for %s = %d, want %d", id, perActivity[id], n)
		}
	}
	var existingReason string
	var existingApplied float64
	if err := tx.QueryRow(ctx, `
		SELECT origin, reason_code, applied_value FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'
	`, f.computedWithDecision).Scan(&origin, &existingReason, &existingApplied); err != nil {
		t.Fatalf("read existing decision: %v", err)
	}
	if origin != "auto" || existingReason != "pre_existing" || existingApplied != 25000 {
		t.Errorf("existing decision changed: %s/%s/%v", origin, existingReason, existingApplied)
	}
	if before == "" {
		t.Fatal("snapshot before up is empty; fixture missing")
	}

	// Mirrors and normalisation.
	for _, c := range []struct {
		id, wantDist, wantElev string
	}{
		{f.computed, "computed", "device"},
		{f.dem, "device", "dem"},
		{f.gps, "device", "device"},
		{f.device, "device", "device"},
		{f.badDistance, "estimated", "device"},
		{f.unknownElevation, "device", "device"},
	} {
		var dist, elev string
		var rev int64
		if err := tx.QueryRow(ctx, `
			SELECT distance_source, elevation_source, streams_rev FROM activities WHERE id = $1
		`, c.id).Scan(&dist, &elev, &rev); err != nil {
			t.Fatalf("read activity: %v", err)
		}
		if dist != c.wantDist || elev != c.wantElev {
			t.Errorf("activity %s sources = %s/%s, want %s/%s", c.id, dist, elev, c.wantDist, c.wantElev)
		}
		if rev != 0 {
			t.Errorf("activity %s streams_rev = %d, want 0", c.id, rev)
		}
	}

	// The normalisation leaves updated_at alone and enables the trigger
	// again.
	var changed int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM activities WHERE user_id = $1 AND updated_at <> $2
	`, f.user, legacySourcesUpdatedAt).Scan(&changed); err != nil {
		t.Fatalf("read updated_at: %v", err)
	}
	if changed != 0 {
		t.Errorf("%d activities got a new updated_at, want none", changed)
	}
	var enabled string
	if err := tx.QueryRow(ctx, `
		SELECT tgenabled FROM pg_trigger
		WHERE tgname = 'trg_activities_updated_at' AND tgrelid = 'activities'::regclass
	`).Scan(&enabled); err != nil || enabled != "O" {
		t.Errorf("updated_at trigger after the migration: %q, %v", enabled, err)
	}

	// Setting column backfilled with the default.
	var autoCorrect bool
	if err := tx.QueryRow(ctx, `
		SELECT enable_value_auto_correction FROM user_enrichment_settings WHERE user_id = $1
	`, f.user).Scan(&autoCorrect); err != nil {
		t.Fatalf("read setting: %v", err)
	}
	if !autoCorrect {
		t.Error("enable_value_auto_correction default = false, want true")
	}

	// chk_elevation_source exists as NOT VALID and rejects the old reset value.
	var validated bool
	if err := tx.QueryRow(ctx, `
		SELECT convalidated FROM pg_constraint
		WHERE conrelid = 'activities'::regclass AND conname = 'chk_elevation_source'
	`).Scan(&validated); err != nil {
		t.Fatalf("read chk_elevation_source: %v", err)
	}
	if validated {
		t.Error("chk_elevation_source is validated, want NOT VALID")
	}
	expectExecFails(t, ctx, tx, "elevation_source gps", "chk_elevation_source",
		`UPDATE activities SET elevation_source = 'gps' WHERE id = $1`, f.device)

	// Re-running up is a no-op.
	afterFirst := decisionsSnapshot(t, ctx, tx, f.user)
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if again := decisionsSnapshot(t, ctx, tx, f.user); again != afterFirst {
		t.Errorf("re-run changed decisions:\nfirst:\n%s\nagain:\n%s", afterFirst, again)
	}
	var constraints int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'activities'::regclass AND conname = 'chk_elevation_source'
	`).Scan(&constraints); err != nil {
		t.Fatalf("count constraints: %v", err)
	}
	if constraints != 1 {
		t.Errorf("chk_elevation_source count after re-run = %d, want 1", constraints)
	}
}

func TestMigration_ValuePlausibilityLegacySources_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationValuePlausibilityLegacySourcesSQL(t)
	ctx, tx := beginValueDecisionsTx(t)

	columnExists := func(table, column string) bool {
		t.Helper()
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM information_schema.columns
			               WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)
		`, table, column).Scan(&exists); err != nil {
			t.Fatalf("column %s.%s: %v", table, column, err)
		}
		return exists
	}
	constraintExists := func() bool {
		t.Helper()
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_constraint
			               WHERE conrelid = 'activities'::regclass AND conname = 'chk_elevation_source')
		`).Scan(&exists); err != nil {
			t.Fatalf("constraint: %v", err)
		}
		return exists
	}
	decisionCount := func(user string) (migrated, other int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE reason_params ->> 'migrated' = '1'),
			       count(*) FILTER (WHERE reason_params ->> 'migrated' IS NULL)
			FROM activity_value_decisions WHERE user_id = $1
		`, user).Scan(&migrated, &other); err != nil {
			t.Fatalf("count decisions: %v", err)
		}
		return migrated, other
	}

	if !columnExists("activities", "streams_rev") || !columnExists("user_enrichment_settings", "enable_value_auto_correction") || !constraintExists() {
		t.Fatal("migration not applied before the test; is the test DB migrated?")
	}

	// Remove the later views before dropping the stored stream revision.
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	if _, err := tx.Exec(ctx, zoneProfileDown); err != nil {
		t.Fatalf("apply activity zone profile down: %v", err)
	}
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	f := seedLegacySources(t, ctx, tx)
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("apply up: %v", err)
	}
	if m, o := decisionCount(f.user); m != 2 || o != 1 {
		t.Fatalf("decisions after up: migrated=%d other=%d, want 2/1", m, o)
	}
	// A re-check replaces the reason code and keeps the marker parameter;
	// down still removes the row.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_value_decisions SET reason_code = 'rechecked'
		WHERE activity_id = $1 AND metric = 'distance'`, f.computed); err != nil {
		t.Fatalf("simulate re-check: %v", err)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down after up: %v", err)
	}
	if columnExists("activities", "streams_rev") || columnExists("user_enrichment_settings", "enable_value_auto_correction") {
		t.Error("columns still present after down")
	}
	if constraintExists() {
		t.Error("chk_elevation_source still present after down")
	}
	if m, o := decisionCount(f.user); m != 0 || o != 1 {
		t.Errorf("decisions after down: migrated=%d other=%d, want 0/1", m, o)
	}
	// The legacy flags are still in place, so up recreates the decisions.
	var dist, elev string
	if err := tx.QueryRow(ctx, `SELECT distance_source, elevation_source FROM activities WHERE id = $1`, f.computed).Scan(&dist, &elev); err != nil {
		t.Fatalf("read computed activity: %v", err)
	}
	if dist != "computed" {
		t.Errorf("distance_source after down = %s, want computed", dist)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if !columnExists("activities", "streams_rev") || !columnExists("user_enrichment_settings", "enable_value_auto_correction") || !constraintExists() {
		t.Error("schema objects missing after re-applied up")
	}
	if m, o := decisionCount(f.user); m != 2 || o != 1 {
		t.Errorf("decisions after down/up: migrated=%d other=%d, want 2/1", m, o)
	}
}
