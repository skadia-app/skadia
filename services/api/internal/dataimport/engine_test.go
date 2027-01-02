package dataimport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ---------------------------------------------------------------------------
// DB helpers
// ---------------------------------------------------------------------------

func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

// createTestUser inserts a minimal user row and returns its UUID.
// A t.Cleanup deletes the row (CASCADE handles child rows).
func createTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.New().String()
	email := fmt.Sprintf("test-%s@example.com", id[:8])
	username := fmt.Sprintf("testuser_%s", id[:8])

	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, display_name, timezone)
		VALUES ($1, $2, $3, 'Test User', 'UTC')
	`, id, username, email)
	if err != nil {
		t.Fatalf("createTestUser: %v", err)
	}

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id)
	})
	testdb.CleanupUserJobs(t, pool, id)
	return id
}

// assertRowCount checks COUNT(*) FROM table WHERE user_id = userID.
func assertRowCount(t *testing.T, pool *pgxpool.Pool, table, userID string, expected int) {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(),
		fmt.Sprintf("SELECT COUNT(*) FROM %q WHERE user_id = $1", table),
		userID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("assertRowCount(%s): %v", table, err)
	}
	if count != expected {
		t.Errorf("assertRowCount(%s, user=%s): want %d, got %d", table, userID, expected, count)
	}
}

func assertNamedRowCount(t *testing.T, pool *pgxpool.Pool, table, userID, name string, expected int) {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(),
		fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE user_id = $1 AND name = $2`, table),
		userID, name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("assertNamedRowCount(%s): %v", table, err)
	}
	if count != expected {
		t.Errorf("assertNamedRowCount(%s, user=%s, name=%s): want %d, got %d", table, userID, name, expected, count)
	}
}

// currentSchemaMigration returns the MAX(version) from schema_migrations.
func currentSchemaMigration(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var v int
	if err := pool.QueryRow(context.Background(),
		"SELECT COALESCE(MAX(version), 0) FROM schema_migrations",
	).Scan(&v); err != nil {
		t.Fatalf("currentSchemaMigration: %v", err)
	}
	return v
}

// ---------------------------------------------------------------------------
// mockShadowFS
// ---------------------------------------------------------------------------

// mockShadowFS implements shadowfs.ShadowFS in memory.
// Put() stores file content and returns a synthetic FileRecord.
// All other methods are no-ops or return reasonable zero values.
type mockShadowFS struct {
	mu         sync.Mutex
	files      map[string][]byte // fileID → content
	entries    map[string]shadowfs.FileEntry
	companions map[string][]byte // fileID + suffix → content
}

func newMockShadowFS() *mockShadowFS {
	return &mockShadowFS{files: make(map[string][]byte), entries: make(map[string]shadowfs.FileEntry)}
}

func (m *mockShadowFS) Put(_ context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	content, err := io.ReadAll(data)
	if err != nil {
		return shadowfs.FileRecord{}, err
	}
	id := uuid.New().String()
	m.mu.Lock()
	m.files[id] = content
	m.entries[id] = entry
	m.mu.Unlock()
	return shadowfs.FileRecord{
		ID:        id,
		UserID:    entry.UserID,
		FileType:  entry.FileType,
		SizeBytes: int64(len(content)),
		Status:    "active",
	}, nil
}

func (m *mockShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

func (m *mockShadowFS) entryByFileName(name string) (shadowfs.FileEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.entries {
		if entry.FileName == name {
			return entry, true
		}
	}
	return shadowfs.FileEntry{}, false
}

func (m *mockShadowFS) PutCompanion(_ context.Context, _, fileID, suffix string, data []byte) error {
	// Same rule as the real implementation: suffixes start with a dot.
	if !strings.HasPrefix(suffix, ".") {
		return fmt.Errorf("mock shadowfs: invalid companion suffix %q", suffix)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.companions == nil {
		m.companions = make(map[string][]byte)
	}
	m.companions[fileID+suffix] = data
	return nil
}

func (m *mockShadowFS) Get(_ context.Context, _, _ string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (m *mockShadowFS) Delete(_ context.Context, _, _ string) error { return nil }
func (m *mockShadowFS) CheckFile(context.Context, string, string, int64) (shadowfs.FileState, error) {
	return shadowfs.FileMissing, errors.New("not implemented")
}

func (m *mockShadowFS) DeleteAllForUser(_ context.Context, _ string) error    { return nil }
func (m *mockShadowFS) DeleteCompanions(_ context.Context, _, _ string) error { return nil }

func (m *mockShadowFS) List(_ context.Context, _ string, _ *string) ([]shadowfs.FileRecord, error) {
	return nil, nil
}

func (m *mockShadowFS) StreamToZip(_ context.Context, _ string, _ *zip.Writer) ([]string, error) {
	return nil, nil
}

func (m *mockShadowFS) StreamExportFiles(_ context.Context, _ string, _ shadowfs.ExportFileSink) ([]string, error) {
	return nil, nil
}

func (m *mockShadowFS) Resolve(_ context.Context, _, _ string) (shadowfs.ResolvedFile, error) {
	return shadowfs.ResolvedFile{}, nil
}

func (m *mockShadowFS) DiskUsage(_ context.Context, _ string) (int64, error) { return 0, nil }

func (m *mockShadowFS) Archive(_ context.Context, _, _, _ string) error { return nil }

func (m *mockShadowFS) GetCompanion(_ context.Context, _, _, _ string) ([]byte, error) {
	return nil, nil
}

func (m *mockShadowFS) PutCompanionAt(_ context.Context, path string, data []byte) error {
	m.mu.Lock()
	m.files[path] = data
	m.mu.Unlock()
	return nil
}

func (m *mockShadowFS) GetCompanionAt(_ context.Context, path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.files[path]; ok {
		return d, nil
	}
	return nil, shadowfs.ErrNotFound
}

func (m *mockShadowFS) DeleteCompanionAt(_ context.Context, _ string) error {
	return nil
}

// ---------------------------------------------------------------------------
// buildExportZip
// ---------------------------------------------------------------------------

// zipBuildOpts configures what tables/rows go into the test export ZIP.
type zipBuildOpts struct {
	// sourceUserID is embedded in manifest.json user_id.
	// Defaults to a random UUID if empty.
	sourceUserID string

	// schemaMigration overrides the manifest's schema_migration.
	// Defaults to 293 if zero.
	schemaMigration int

	// profile is written to data/profile.json.
	// nil = omit the file entirely.
	profile map[string]any

	// tags is written to data/tags.json. nil = omit.
	tags []map[string]any

	// trainingZones is written to data/training_zones.json. nil = omit.
	trainingZones []map[string]any

	// activities is written to data/activities.json. nil = omit.
	activities []map[string]any

	// gear is written to data/gear.json. nil = omit.
	gear []map[string]any

	// segmentFavorites is written to data/segment_favorites.json. nil = omit.
	segmentFavorites []map[string]any

	// segments is written to data/segments.json. nil = omit.
	segments []map[string]any

	// oauthConnections is written to data/oauth_connections.json. nil = omit.
	oauthConnections []map[string]any

	// activityTags is written to data/activity_tags.json. nil = omit.
	activityTags []map[string]any

	// chatUserPreferences is written to data/chat_user_preferences.json, the
	// file of archives from before agent_accesses. nil = omit.
	chatUserPreferences []map[string]any

	// agentAccesses is written to data/agent_accesses.json. nil = omit.
	agentAccesses []map[string]any

	// columns is written to columns.json. nil = omit.
	columns map[string][]string

	// extraFiles allows injecting arbitrary entries (path → bytes).
	extraFiles map[string][]byte
}

// buildExportZip creates a temp ZIP file according to opts and returns its path.
// t.Cleanup removes the file.
func buildExportZip(t *testing.T, opts zipBuildOpts) string {
	t.Helper()

	if opts.sourceUserID == "" {
		opts.sourceUserID = uuid.New().String()
	}
	if opts.schemaMigration == 0 {
		opts.schemaMigration = 293
	}

	f, err := os.CreateTemp(t.TempDir(), "gdpr-export-*.zip")
	if err != nil {
		t.Fatalf("buildExportZip: create temp: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)

	writeJSON := func(name string, v any) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("buildExportZip: create entry %q: %v", name, err)
		}
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Fatalf("buildExportZip: encode %q: %v", name, err)
		}
	}

	// manifest.json — always written
	writeJSON("manifest.json", map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": opts.schemaMigration,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
		"user_id":          opts.sourceUserID,
	})

	// columns.json — optional
	if opts.columns != nil {
		writeJSON("columns.json", opts.columns)
	}

	// profile.json — optional
	if opts.profile != nil {
		writeJSON("data/profile.json", opts.profile)
	}

	// data tables — optional
	type tableEntry struct {
		path string
		rows []map[string]any
	}
	tables := []tableEntry{
		{"data/tags.json", opts.tags},
		{"data/training_zones.json", opts.trainingZones},
		{"data/activities.json", opts.activities},
		{"data/gear.json", opts.gear},
		{"data/segment_favorites.json", opts.segmentFavorites},
		{"data/segments.json", opts.segments},
		{"data/oauth_connections.json", opts.oauthConnections},
		{"data/activity_tags.json", opts.activityTags},
		{"data/chat_user_preferences.json", opts.chatUserPreferences},
		{"data/agent_accesses.json", opts.agentAccesses},
	}
	for _, te := range tables {
		if te.rows != nil {
			writeJSON(te.path, te.rows)
		}
	}

	// Extra arbitrary files.
	for path, content := range opts.extraFiles {
		w, err := zw.Create(path)
		if err != nil {
			t.Fatalf("buildExportZip: create extra entry %q: %v", path, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("buildExportZip: write extra entry %q: %v", path, err)
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("buildExportZip: close zip: %v", err)
	}

	return f.Name()
}

// newEngine is a convenience constructor for tests.
func newEngine(pool *pgxpool.Pool) *Engine {
	return &Engine{
		DB:       pool,
		ShadowFS: newMockShadowFS(),
		Config:   EngineConfig{},
	}
}

// newBoundEngine is newEngine with sessions that belong to an account.
func newBoundEngine(t *testing.T) *Engine {
	t.Helper()
	pool, accounts := strict.Open(t)
	eng := newEngine(pool)
	eng.Accounts = accounts
	return eng
}

// openZipSource opens a ZipSource from path, failing the test on error.
func openZipSource(t *testing.T, path string) *ZipSource {
	t.Helper()
	src, err := NewZipSource(path)
	if err != nil {
		t.Fatalf("NewZipSource(%s): %v", path, err)
	}
	t.Cleanup(func() { src.Close() })
	return src
}

// ---------------------------------------------------------------------------
// Test 9: TestRunImportDoesNotQueryBackgroundJobsForConflict
// ---------------------------------------------------------------------------

// TestRunImportDoesNotQueryBackgroundJobsForConflict verifies that RunImport
// does not own auth-layer admission control. API handlers reserve background
// jobs before calling the engine; CLI/source callers can run the engine without
// inserting a data_import job first.
func TestRunImportDoesNotQueryBackgroundJobsForConflict(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Insert a running GDPR transfer. The engine must ignore this table.
	jobID := uuid.New().String()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, 'gdpr_export', 'running')
	`, jobID, userID)
	if err != nil {
		t.Fatalf("insert background_job: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", jobID)
	})

	zipPath := buildExportZip(t, zipBuildOpts{})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err = eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport should ignore background_jobs conflict state: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Test 10: TestSchemaVersionCheck
// ---------------------------------------------------------------------------

// TestSchemaVersionCheck verifies that RunImport rejects exports whose
// schema_migration is higher than the server's current migration.
func TestSchemaVersionCheck(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	current := currentSchemaMigration(t, pool)
	future := current + 1000 // definitely higher than current

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: future,
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})

	if err == nil {
		t.Fatal("RunImport should have returned an error for future schema_migration")
	}
	if !strings.Contains(err.Error(), "upgrade the server first") {
		t.Errorf("error should mention 'upgrade the server first', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Test 11: TestExportImportRoundtrip
// ---------------------------------------------------------------------------

// TestExportImportRoundtrip verifies that a realistic export covering multiple
// tables (tags, activities, training_zones, activity_tags) can be imported onto
// a new user with correct row counts and consistent FK references.
func TestExportImportRoundtrip(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	tagOldID := uuid.New().String()
	actOldID := uuid.New().String()
	zoneOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"tags":           {"id", "user_id", "name", "color", "text_color", "category"},
			"activities":     {"id", "user_id", "title", "sport_type", "started_at"},
			"training_zones": {"id", "user_id", "sport", "sub_sport", "zone_type", "source_type"},
			"activity_tags":  {"activity_id", "tag_id", "assigned_by"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "Roundtrip Tag",
				"color":      "#ABCDEF",
				"text_color": "#000000",
				"category":   "custom",
			},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Roundtrip Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
			},
		},
		trainingZones: []map[string]any{
			{
				"id":          zoneOldID,
				"user_id":     srcUser,
				"sport":       1,
				"sub_sport":   0,
				"zone_type":   "heart_rate",
				"source_type": "manual",
			},
		},
		activityTags: []map[string]any{
			{
				"activity_id": actOldID,
				"tag_id":      tagOldID,
				"assigned_by": "manual",
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	notifications := 0
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:           src,
		ActivityImported: func() { notifications++; assertRowCount(t, pool, "activities", userID, 1) },
		TargetUserID:     userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	_ = result
	if notifications != 1 {
		t.Fatalf("got %d committed activity notifications, want 1", notifications)
	}

	// Verify row counts.
	assertNamedRowCount(t, pool, "tags", userID, "Roundtrip Tag", 1)
	assertRowCount(t, pool, "activities", userID, 1)
	assertRowCount(t, pool, "training_zones", userID, 1)

	// Verify activity_tags → both activity and tag belong to the new user.
	var linkedActivityUserID, linkedTagUserID string
	err = pool.QueryRow(context.Background(), `
		SELECT a.user_id, tg.user_id
		FROM activity_tags at
		JOIN activities a ON a.id = at.activity_id
		JOIN tags tg       ON tg.id = at.tag_id
		WHERE a.user_id = $1
	`, userID).Scan(&linkedActivityUserID, &linkedTagUserID)
	if err != nil {
		t.Fatalf("query activity_tags join: %v", err)
	}
	if linkedActivityUserID != userID {
		t.Errorf("activity_tags.activity_id user_id: want %q, got %q", userID, linkedActivityUserID)
	}
	if linkedTagUserID != userID {
		t.Errorf("activity_tags.tag_id user_id: want %q, got %q", userID, linkedTagUserID)
	}
}

// mustMarshalJSON encodes v to JSON, failing the test on error.
func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("mustMarshalJSON: %v", err)
	}
	return b
}

func TestGearImportMapsLegacyDefaultSportPredicatesToApplicableSportPredicates(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	gearOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: 354,
		columns: map[string][]string{
			"gear": {
				"id", "user_id", "name", "type", "status",
				"default_sport_predicates", "created_at", "updated_at",
			},
		},
		gear: []map[string]any{
			{
				"id": gearOldID, "user_id": srcUser, "name": "Legacy Predicate Bike",
				"type": "bike", "status": "active",
				"default_sport_predicates": []map[string]any{
					{"sport_type": "cycling"},
				},
				"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
			},
		},
	})

	src := openZipSource(t, zipPath)
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var predicates []byte
	if err := pool.QueryRow(ctx, `
		SELECT applicable_sport_predicates
		FROM gear
		WHERE user_id = $1 AND name = 'Legacy Predicate Bike'
	`, userID).Scan(&predicates); err != nil {
		t.Fatalf("query gear predicates: %v", err)
	}
	if !bytes.Contains(predicates, []byte(`"sport_type": "cycling"`)) &&
		!bytes.Contains(predicates, []byte(`"sport_type":"cycling"`)) {
		t.Fatalf("applicable_sport_predicates did not receive legacy predicate: %s", predicates)
	}
}

func TestGearImportPreservesCurrentApplicableSportPredicates(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	gearOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"gear": {
				"id", "user_id", "name", "type", "status",
				"applicable_sport_predicates", "created_at", "updated_at",
			},
		},
		gear: []map[string]any{
			{
				"id": gearOldID, "user_id": srcUser, "name": "Current Predicate Shoes",
				"type": "shoes", "status": "active",
				"applicable_sport_predicates": []map[string]any{
					{"sport_type": "running"},
				},
				"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
			},
		},
	})

	src := openZipSource(t, zipPath)
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var predicates []byte
	if err := pool.QueryRow(ctx, `
		SELECT applicable_sport_predicates
		FROM gear
		WHERE user_id = $1 AND name = 'Current Predicate Shoes'
	`, userID).Scan(&predicates); err != nil {
		t.Fatalf("query gear predicates: %v", err)
	}
	if !bytes.Contains(predicates, []byte(`"sport_type": "running"`)) &&
		!bytes.Contains(predicates, []byte(`"sport_type":"running"`)) {
		t.Fatalf("applicable_sport_predicates did not preserve current predicate: %s", predicates)
	}
}

// An export made before a type correction restores into the corrected item.
// Matching only name and type would violate the unique Garmin identifier.
func TestGearImportMergesByGarminIDAfterTypeChange(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID := createTestUser(t, pool)
	srcUser, oldGear, removedGear, oldActivity := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	existing := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,garmin_gear_id)
		VALUES ($1,$2,'Synthetic bike','bike.road','bike','item-1')`, existing, userID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"gear":                      {"id", "user_id", "name", "type", "scope", "status", "garmin_gear_id"},
			"activities":                {"id", "user_id", "title", "sport_type", "started_at", "ended_at", "visibility", "is_manual_entry"},
			"activity_gear_assignments": {"id", "user_id", "activity_id", "gear_id", "role_key", "source"},
			"activity_gear_removals":    {"activity_id", "gear_id", "removed_at"},
		},
		gear: []map[string]any{{"id": oldGear, "user_id": srcUser, "name": "Synthetic bike", "type": "bike",
			"scope": "bike", "status": "active", "garmin_gear_id": "item-1"},
			{"id": removedGear, "user_id": srcUser, "name": "Removed bike", "type": "bike", "scope": "bike", "status": "active"}},
		extraFiles: map[string][]byte{
			"data/activities.json": mustMarshalJSON(t, []map[string]any{{"id": oldActivity, "user_id": srcUser, "title": "Synthetic ride",
				"sport_type": "cycling", "started_at": now.Format(time.RFC3339), "ended_at": now.Add(time.Hour).Format(time.RFC3339),
				"visibility": "private", "is_manual_entry": false}}),
			"data/activity_gear_assignments.json": mustMarshalJSON(t, []map[string]any{{"id": uuid.NewString(), "user_id": srcUser,
				"activity_id": oldActivity, "gear_id": oldGear, "role_key": "primary", "source": "import"}}),
			"data/activity_gear_removals.json": mustMarshalJSON(t, []map[string]any{{"activity_id": oldActivity, "gear_id": removedGear,
				"removed_at": now.Format(time.RFC3339)},
				// The activity has this item, so its entry is dropped.
				{"activity_id": oldActivity, "gear_id": oldGear, "removed_at": now.Format(time.RFC3339)}}),
		},
	})
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var id, gearType, linked string
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*),min(id::text),min(type) FROM gear WHERE user_id=$1 AND name='Synthetic bike'`, userID).Scan(&count, &id, &gearType); err != nil {
		t.Fatal(err)
	}
	if count != 1 || id != existing || gearType != "bike.road" {
		t.Errorf("gear rows=%d id=%s type=%s, want the existing bike.road only", count, id, gearType)
	}
	if err := pool.QueryRow(ctx, `SELECT gear_id::text FROM activity_gear_assignments WHERE user_id=$1`, userID).Scan(&linked); err != nil || linked != existing {
		t.Errorf("restored assignment points to %q, want %s: %v", linked, existing, err)
	}
	var removed string
	if err := pool.QueryRow(ctx, `SELECT string_agg(g.name, ',') FROM activity_gear_removals r JOIN gear g ON g.id=r.gear_id AND g.user_id=$1
		JOIN activities a ON a.id=r.activity_id AND a.user_id=$1`, userID).Scan(&removed); err != nil || removed != "Removed bike" {
		t.Errorf("restored removal names %q: %v", removed, err)
	}
}

// Two items can share name and type. Their Garmin identifiers keep them apart,
// and merging keeps the user's settled type.
func TestGearImportKeepsSameNamedItemsApart(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID, srcUser := createTestUser(t, pool), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,garmin_gear_id) VALUES ($1,'Twin shoes','shoes','shoes','twin-a')`, userID); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, id := range []string{"twin-a", "twin-b", "twin-c"} {
		rows = append(rows, map[string]any{"id": uuid.NewString(), "user_id": srcUser, "name": "Twin shoes", "type": "shoes",
			"scope": "shoes", "status": "active", "garmin_gear_id": id, "garmin_type_settled": true})
	}
	zipPath := buildExportZip(t, zipBuildOpts{sourceUserID: srcUser, schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{"gear": {"id", "user_id", "name", "type", "scope", "status", "garmin_gear_id", "garmin_type_settled"}}, gear: rows})
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID}); err != nil {
		t.Fatal(err)
	}
	var count, settled int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT garmin_gear_id), count(*) FILTER (WHERE garmin_type_settled) FROM gear WHERE user_id=$1`, userID).Scan(&count, &settled); err != nil {
		t.Fatal(err)
	}
	if count != 3 || settled != 3 {
		t.Errorf("items=%d settled=%d, want 3 and 3", count, settled)
	}
}

// A manual item and independently identified Garmin items may share a name
// and type without sharing identity or activity assignments. That also holds
// for an existing manual item: a name does not identify equipment, so the
// restore keeps both and the duplicate suggestions offer to merge them.
func TestGearImportKeepsManualAndGarminIdentitiesApart(t *testing.T) {
	pool := testDB(t)
	migration := currentSchemaMigration(t, pool)
	for _, tc := range []struct {
		name       string
		seedManual bool
		garminIDs  []any
	}{
		{"existing manual", true, []any{nil, "twin-a", "twin-b"}},
		{"archived manual", false, []any{"twin-b", "twin-a", nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			userID, srcUser := createTestUser(t, pool), uuid.NewString()
			const archivedNotes = "archived manual notes"
			const existingNotes = "existing manual notes"
			wantItems := len(tc.garminIDs)
			if tc.seedManual {
				wantItems++
				if _, err := pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,notes)
					VALUES ($1,$2,'Twin shoes','shoes','shoes',$3)`, uuid.NewString(), userID, existingNotes); err != nil {
					t.Fatal(err)
				}
			}

			opts := zipBuildOpts{
				sourceUserID: srcUser, schemaMigration: migration,
				columns: map[string][]string{
					"gear":                      {"id", "user_id", "name", "type", "scope", "status", "garmin_gear_id", "garmin_type_settled", "notes"},
					"activities":                {"id", "user_id", "title", "sport_type", "started_at", "ended_at", "visibility", "is_manual_entry"},
					"activity_gear_assignments": {"id", "user_id", "activity_id", "gear_id", "role_key", "source"},
				},
			}
			var activities, assignments []map[string]any
			now := time.Now().UTC()
			for i, garminID := range tc.garminIDs {
				gearID, activityID := uuid.NewString(), uuid.NewString()
				row := map[string]any{"id": gearID, "user_id": srcUser, "name": "Twin shoes", "type": "shoes",
					"scope": "shoes", "status": "active", "garmin_gear_id": garminID, "garmin_type_settled": garminID != nil}
				if garminID == nil {
					row["notes"] = archivedNotes
				}
				opts.gear = append(opts.gear, row)
				start := now.Add(time.Duration(i) * time.Hour)
				activities = append(activities, map[string]any{"id": activityID, "user_id": srcUser, "title": fmt.Sprintf("Synthetic run %d", i),
					"sport_type": "running", "started_at": start.Format(time.RFC3339), "ended_at": start.Add(time.Minute).Format(time.RFC3339),
					"visibility": "private", "is_manual_entry": false})
				assignments = append(assignments, map[string]any{"id": uuid.NewString(), "user_id": srcUser,
					"activity_id": activityID, "gear_id": gearID, "role_key": "primary", "source": "import"})
			}
			run := func(opts zipBuildOpts) {
				t.Helper()
				zipPath := buildExportZip(t, opts)
				if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID}); err != nil {
					t.Fatalf("RunImport: %v", err)
				}
			}
			// Restore gear first, while the target remains eligible for a full
			// restore. The next archive also exercises exact-ID reuse and FKs.
			run(opts)
			assertRowCount(t, pool, "gear", userID, wantItems)
			wantIDs := make([]string, len(tc.garminIDs))
			for i, garminID := range tc.garminIDs {
				if err := pool.QueryRow(ctx, `SELECT id::text FROM gear
					WHERE user_id=$1 AND garmin_gear_id IS NOT DISTINCT FROM $2 AND notes IS DISTINCT FROM $3`, userID, garminID, existingNotes).Scan(&wantIDs[i]); err != nil {
					t.Fatalf("lookup gear %v: %v", garminID, err)
				}
			}

			opts.activities = activities
			opts.extraFiles = map[string][]byte{"data/activity_gear_assignments.json": mustMarshalJSON(t, assignments)}
			run(opts)
			assertRowCount(t, pool, "gear", userID, wantItems)
			assertRowCount(t, pool, "activity_gear_assignments", userID, 3)
			for i, wantID := range wantIDs {
				var linked string
				if err := pool.QueryRow(ctx, `SELECT aga.gear_id::text FROM activity_gear_assignments aga
					JOIN activities a ON a.id=aga.activity_id WHERE aga.user_id=$1 AND a.title=$2`,
					userID, activities[i]["title"]).Scan(&linked); err != nil || linked != wantID {
					t.Errorf("assignment for gear %v points to %q, want %s: %v", tc.garminIDs[i], linked, wantID, err)
				}
			}

			wantManual := []string{archivedNotes}
			if tc.seedManual {
				wantManual = append(wantManual, existingNotes)
			}
			var notes []string
			var settled bool
			if err := pool.QueryRow(ctx, `SELECT array_agg(notes ORDER BY notes), bool_or(garmin_type_settled) FROM gear
				WHERE user_id=$1 AND garmin_gear_id IS NULL`, userID).Scan(&notes, &settled); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(notes, wantManual) || settled {
				t.Errorf("manual gear changed: notes=%q settled=%v", notes, settled)
			}
		})
	}
}

// The settled state survives a restore, so a later import cannot undo the
// user's type. Older exports lack the column and keep the one-time check.
func TestGearImportRestoresSettledGarminType(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID := createTestUser(t, pool)
	srcUser := uuid.NewString()
	for _, withColumn := range []bool{true, false} {
		name := map[bool]string{true: "current", false: "older"}[withColumn]
		columns := []string{"id", "user_id", "name", "type", "scope", "status", "garmin_gear_id"}
		row := map[string]any{"id": uuid.NewString(), "user_id": srcUser, "name": name, "type": "bike",
			"scope": "bike", "status": "active", "garmin_gear_id": name}
		if withColumn {
			columns, row["garmin_type_settled"] = append(columns, "garmin_type_settled"), true
		}
		zipPath := buildExportZip(t, zipBuildOpts{sourceUserID: srcUser, schemaMigration: currentSchemaMigration(t, pool),
			columns: map[string][]string{"gear": columns}, gear: []map[string]any{row}})
		if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID}); err != nil {
			t.Fatalf("RunImport: %v", err)
		}
		var settled bool
		if err := pool.QueryRow(ctx, `SELECT garmin_type_settled FROM gear WHERE user_id=$1 AND name=$2`, userID, name).Scan(&settled); err != nil || settled != withColumn {
			t.Errorf("%s export: settled=%v err=%v", name, settled, err)
		}
	}
}

// ---------------------------------------------------------------------------
// DB-backed mockShadowFS
// ---------------------------------------------------------------------------

// dbMockShadowFS is a variant of mockShadowFS that also inserts into the
// user_files table so that FK constraints on activities.file_id are satisfied.
type dbMockShadowFS struct {
	*mockShadowFS
	pool *pgxpool.Pool
}

func newDBMockShadowFS(pool *pgxpool.Pool) *dbMockShadowFS {
	return &dbMockShadowFS{mockShadowFS: newMockShadowFS(), pool: pool}
}

func (m *dbMockShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	rec, err := m.mockShadowFS.Put(ctx, entry, data)
	if err != nil {
		return rec, err
	}
	// Insert a minimal user_files row so FK constraints are satisfied.
	_, dbErr := m.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, $3, 'local', $4, $5, $6, $7, false, false, 'active')
		ON CONFLICT (id) DO NOTHING
	`, rec.ID, rec.UserID, entry.FileType,
		"/mock/"+rec.ID,
		entry.ContentType, entry.FileName, rec.SizeBytes)
	if dbErr != nil {
		return shadowfs.FileRecord{}, fmt.Errorf("dbMockShadowFS: insert user_files: %w", dbErr)
	}
	return rec, nil
}

func (m *dbMockShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

// ---------------------------------------------------------------------------
// Test 17: TestForwardCompat
// ---------------------------------------------------------------------------

// TestForwardCompat verifies that importing an export whose schema_migration
// is lower than the current DB (i.e. fewer columns) succeeds and DB defaults
// fill the missing columns.
func TestForwardCompat(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	current := currentSchemaMigration(t, pool)
	older := current - 10
	if older <= 0 {
		older = 1
	}

	tagOldID := uuid.New().String()
	srcUser := uuid.New().String()

	// Export only the bare minimum columns — omit optional columns like description.
	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: older,
		columns: map[string][]string{
			// Only include columns that definitely existed from migration 1:
			"tags": {"id", "user_id", "name", "color", "text_color", "category"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "ForwardCompat Tag",
				"color":      "#123456",
				"text_color": "#FFFFFF",
				"category":   "custom",
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport with older schema migration: %v", err)
	}

	// The tag should have been imported despite missing columns.
	assertRowCount(t, pool, "tags", userID, 1)
}

// ---------------------------------------------------------------------------
// Test 26: TestNonEmptyAccount
// ---------------------------------------------------------------------------

// TestNonEmptyAccount verifies that importing onto a user who already has
// activities is rejected with a hard error (CanImport=false).
func TestNonEmptyAccount(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Insert an existing activity for this user.
	existingActID := uuid.New().String()
	now := time.Now().UTC()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO activities (id, user_id, title, sport_type, started_at)
		VALUES ($1, $2, 'Existing Activity', 'cycling', $3)
	`, existingActID, userID, now)
	if err != nil {
		t.Fatalf("insert existing activity: %v", err)
	}

	// Build an export with a new activity.
	srcUser := uuid.New().String()
	newActOldID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at"},
		},
		activities: []map[string]any{
			{
				"id":         newActOldID,
				"user_id":    srcUser,
				"title":      "Imported Activity",
				"sport_type": "running",
				"started_at": now.Add(time.Hour).Format(time.RFC3339),
			},
		},
	})
	src := openZipSource(t, zipPath)

	// ValidateAccount must report CanImport=false.
	eng := newEngine(pool)
	vr, err := eng.ValidateAccount(context.Background(), userID)
	if err != nil {
		t.Fatalf("ValidateAccount: %v", err)
	}
	if vr.CanImport {
		t.Errorf("ValidateAccount: expected CanImport=false for account with activities, got true")
	}
	if len(vr.Warnings) == 0 || !strings.Contains(vr.Warnings[0], "activities") {
		t.Errorf("ValidateAccount: expected warning mentioning 'activities', got: %v", vr.Warnings)
	}

	// RunImport must return an error (hard gate).
	_, importErr := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if importErr == nil {
		t.Fatalf("RunImport: expected error for non-empty account, got nil")
	}
	if !strings.Contains(importErr.Error(), "activities") {
		t.Errorf("RunImport error should mention 'activities', got: %v", importErr)
	}

	// The existing activity must not have been affected.
	assertRowCount(t, pool, "activities", userID, 1)
}
