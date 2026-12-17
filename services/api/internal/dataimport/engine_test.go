package dataimport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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

func (m *mockShadowFS) Delete(_ context.Context, _, _ string) error           { return nil }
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

	// chatUserPreferences is written to data/chat_user_preferences.json. nil = omit.
	chatUserPreferences []map[string]any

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
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	_ = result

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
// Test 24: TestMultiPartSource
// ---------------------------------------------------------------------------

// TestMultiPartSource verifies that a multi-part export (manifest.json with
// multipart:true, metadata.zip for data/, files-0001.zip for files/) is read
// correctly by MultiPartSource and imported via RunImport.
func TestMultiPartSource(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	tagOldID := uuid.New().String()

	dir := t.TempDir()

	// ── Build metadata.zip (contains data/ + columns.json) ──────────────────
	metaZipPath := dir + "/metadata.zip"
	writeZipFile(t, metaZipPath, map[string][]byte{
		"columns.json": mustMarshalJSON(t, map[string][]string{
			"tags": {"id", "user_id", "name", "color", "text_color", "category"},
		}),
		"data/tags.json": mustMarshalJSON(t, []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "MultiPart Tag",
				"color":      "#AABBCC",
				"text_color": "#000000",
				"category":   "custom",
			},
		}),
	})

	// ── Build files-0001.zip (contains files/ entries) ───────────────────────
	part1Path := dir + "/files-0001.zip"
	writeZipFile(t, part1Path, map[string][]byte{
		// No actual file entries needed for this test — tags have no files.
	})

	// ── Compute SHA-256 of files-0001.zip ────────────────────────────────────
	part1SHA256 := fileSHA256(t, part1Path)
	part1Size := fileSize(t, part1Path)

	// ── Write top-level manifest.json ─────────────────────────────────────────
	current := currentSchemaMigration(t, pool)
	manifest := map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": current,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
		"user_id":          srcUser,
		"multipart":        true,
		"parts": []map[string]any{
			{
				"name":       "files-0001.zip",
				"sha256":     part1SHA256,
				"size_bytes": part1Size,
			},
		},
	}
	manifestBytes := mustMarshalJSON(t, manifest)
	if err := os.WriteFile(dir+"/manifest.json", manifestBytes, 0o644); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}

	// ── Open as MultiPartSource ───────────────────────────────────────────────
	mps, err := NewMultiPartSource(dir)
	if err != nil {
		t.Fatalf("NewMultiPartSource: %v", err)
	}
	t.Cleanup(func() { mps.Close() })

	eng := newEngine(pool)
	_, err = eng.RunImport(context.Background(), ImportInput{
		Source:       mps,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport with MultiPartSource: %v", err)
	}

	assertRowCount(t, pool, "tags", userID, 1)
}

// writeZipFile creates a ZIP archive at path containing the given entries.
func writeZipFile(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("writeZipFile create %q: %v", path, err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("writeZipFile entry %q: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("writeZipFile write %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("writeZipFile close: %v", err)
	}
}

// fileSHA256 returns the hex-encoded SHA-256 of the file at path.
func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("fileSHA256 open %q: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("fileSHA256 hash %q: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fileSize returns the size of the file at path in bytes.
func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("fileSize stat %q: %v", path, err)
	}
	return info.Size()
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
