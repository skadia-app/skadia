package dataimport

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestActivityTagsTableSpecCompositeKey(t *testing.T) {
	spec := findSpecByName("activity_tags")
	if spec.Name != "activity_tags" {
		t.Fatalf("activity_tags spec not found")
	}
	if spec.Phase != 6 {
		t.Fatalf("activity_tags Phase = %d, want 6", spec.Phase)
	}
	if spec.PKField != "" {
		t.Fatalf("activity_tags PKField = %q, want empty (composite PK)", spec.PKField)
	}
	if spec.UserCol != "none" {
		t.Fatalf("activity_tags UserCol = %q, want \"none\"", spec.UserCol)
	}
	if !slices.Equal(spec.FKFields, []string{"activity_id", "tag_id"}) {
		t.Fatalf("activity_tags FKFields = %v, want [activity_id tag_id]", spec.FKFields)
	}
	if spec.Conflict != cmUpsert {
		t.Fatalf("activity_tags Conflict = %v, want cmUpsert", spec.Conflict)
	}
	if !slices.Equal(spec.ConflictKeys, []string{"activity_id", "tag_id"}) {
		t.Fatalf("activity_tags ConflictKeys = %v, want [activity_id tag_id]", spec.ConflictKeys)
	}
	if !nullDefaultColumns["activity_tags"]["assigned_by"] {
		t.Fatalf("activity_tags.assigned_by should fall back to default on explicit NULL")
	}
}

func TestRestoredTagIndexExactCaseFirstAndAmbiguousFallback(t *testing.T) {
	frostSysID := uuid.NewString()
	frostCustomID := uuid.NewString()
	coldSysID := uuid.NewString()

	idx := newRestoredTagIndex()
	idx.record("Frost", frostSysID, "Frost")
	idx.record("frost", frostCustomID, "frost")
	idx.record("Kälte", coldSysID, "Frost")

	// Exact case-sensitive resolution succeeds even when case variants coexist.
	if got, ok := idx.resolveTargetTagID("Frost"); !ok || got != frostSysID {
		t.Fatalf("resolveTargetTagID(\"Frost\") = (%q, %v), want (%q, true)", got, ok, frostSysID)
	}
	if got, ok := idx.resolveTargetTagID("frost"); !ok || got != frostCustomID {
		t.Fatalf("resolveTargetTagID(\"frost\") = (%q, %v), want (%q, true)", got, ok, frostCustomID)
	}
	// Ambiguous case variant that does not match an exact entry must NOT guess.
	if got, ok := idx.resolveTargetTagID("FROST"); ok || got != "" {
		t.Fatalf("resolveTargetTagID(\"FROST\") = (%q, %v), want (\"\", false)", got, ok)
	}

	// Unambiguous tag permits case-insensitive fallback.
	if got, ok := idx.resolveTargetTagID("Kälte"); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"Kälte\") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
	if got, ok := idx.resolveTargetTagID("kälte"); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"kälte\") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
	if got, ok := idx.resolveTargetTagID("  KÄLTE  "); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"  KÄLTE  \") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
}

func TestRewriteActivityTagsPreservesCaseVariantsAndDeduplicates(t *testing.T) {
	idx := newRestoredTagIndex()
	idx.record("Frost", uuid.NewString(), "Frost")
	idx.record("frost", uuid.NewString(), "frost (Import)")
	idx.record("Kälte", uuid.NewString(), "Frost")
	idx.record("Lift", uuid.NewString(), "Lift (Import)")

	row := map[string]any{
		"tags": []any{"Kälte", "Lift", "Frost", "frost", "FROST", "Morning"},
	}
	rewriteActivityTags(row, idx)

	got, ok := row["tags"].([]string)
	if !ok {
		t.Fatalf("expected rewritten tags as []string, got %T (%#v)", row["tags"], row["tags"])
	}
	want := []string{"Frost", "Lift (Import)", "frost (Import)", "FROST", "Morning"}
	if !slices.Equal(got, want) {
		t.Fatalf("rewritten tags = %v, want %v", got, want)
	}
}

func TestDeriveLegacySystemTagCode(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"Rundtour", "round_trip"},
		{"E-Bike", "is_electric"},
		{"Pendeln", "is_commute"},
		{"Indoor", "is_indoor"},
		{"virtuell", "is_virtual"},
		{"Frost", "frost"},
		{"Nacht", "nacht"},
		{"Lift", "lift"},
		{"Wettkampf", "race"},
		{"manuell", "manual_entry"},
		{"sonnig", "weather_sunny"},
		{"bewölkt", "weather_cloudy"},
		{"Regen", "weather_rain"},
		{"Schnee", "weather_snow"},
		{"Nebel", "weather_fog"},
		{"Gewitter", "weather_thunderstorm"},
		{"CustomTag", ""},
	}
	for _, tc := range cases {
		if got := deriveLegacySystemTagCode(tc.name); got != tc.want {
			t.Errorf("deriveLegacySystemTagCode(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestResolveLegacyTagConditionNamesExactCaseFirst(t *testing.T) {
	frostTargetID := strings.ToLower(uuid.NewString())
	liftImportTargetID := strings.ToLower(uuid.NewString())
	liftLowerTargetID := strings.ToLower(uuid.NewString())
	existingUpperUUID := strings.ToUpper(uuid.NewString())

	idx := newRestoredTagIndex()
	idx.record("Kälte", frostTargetID, "Frost")
	idx.record("Lift", liftImportTargetID, "Lift (Import)")
	idx.record("lift", liftLowerTargetID, "lift")

	row := map[string]any{
		"conditions": []any{
			map[string]any{"field": "has_tag", "op": "eq", "value": "Kälte"},
			map[string]any{"field": "tags", "op": "contains", "value": "Lift"},
			map[string]any{"field": "has_tag", "op": "neq", "value": "lift"},
			map[string]any{"field": "has_tag", "op": "eq", "value": "LIFT"},
			map[string]any{"field": "has_tag", "op": "eq", "value": existingUpperUUID},
		},
		"condition_groups": []any{
			map[string]any{
				"logic": "and",
				"conditions": []any{
					map[string]any{"field": "tags", "op": "contains", "value": []any{"Lift", "lift", "kälte"}},
				},
			},
		},
		"branches": []any{
			map[string]any{
				"type": "if",
				"condition_groups": []any{
					map[string]any{
						"logic": "and",
						"conditions": []any{
							map[string]any{"field": "has_tag", "op": "eq", "value": "kälte"},
						},
					},
				},
				"actions": []any{},
			},
		},
	}

	put := func(key string, value any) {
		row[key] = value
	}
	if err := resolveLegacyTagConditionNames(context.Background(), nil, "", row, idx, put); err != nil {
		t.Fatalf("resolveLegacyTagConditionNames: %v", err)
	}

	conds := row["conditions"].([]any)
	if got := conds[0].(map[string]any)["value"]; got != frostTargetID {
		t.Fatalf("conditions[0] value = %v, want %s", got, frostTargetID)
	}
	if got := conds[1].(map[string]any)["value"]; got != liftImportTargetID {
		t.Fatalf("conditions[1] value = %v, want %s", got, liftImportTargetID)
	}
	if got := conds[2].(map[string]any)["value"]; got != liftLowerTargetID {
		t.Fatalf("conditions[2] value = %v, want %s", got, liftLowerTargetID)
	}
	// Ambiguous "LIFT" has both "Lift" and "lift" in the backup, so it must stay unchanged.
	if got := conds[3].(map[string]any)["value"]; got != "LIFT" {
		t.Fatalf("conditions[3] ambiguous value = %v, want LIFT", got)
	}
	if got := conds[4].(map[string]any)["value"]; got != strings.ToLower(existingUpperUUID) {
		t.Fatalf("conditions[4] UUID value = %v, want %s", got, strings.ToLower(existingUpperUUID))
	}

	groups := row["condition_groups"].([]any)
	groupConds := groups[0].(map[string]any)["conditions"].([]any)
	gotArr := groupConds[0].(map[string]any)["value"].([]any)
	wantArr := []any{liftImportTargetID, liftLowerTargetID, frostTargetID}
	if !slices.Equal(gotArr, wantArr) {
		t.Fatalf("condition_groups[0] value = %v, want %v", gotArr, wantArr)
	}

	branches := row["branches"].([]any)
	brGroups := branches[0].(map[string]any)["condition_groups"].([]any)
	brConds := brGroups[0].(map[string]any)["conditions"].([]any)
	if got := brConds[0].(map[string]any)["value"]; got != frostTargetID {
		t.Fatalf("branches[0] value = %v, want %s", got, frostTargetID)
	}
}

func TestJSONSemanticEqual(t *testing.T) {
	a := json.RawMessage(`[{"op": "eq", "field": "sport_type", "value": "running"}]`)
	b := json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`)
	c := json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`)
	if !jsonSemanticEqual(a, b) {
		t.Fatalf("expected semantically identical JSON to compare equal")
	}
	if jsonSemanticEqual(a, c) {
		t.Fatalf("expected different JSON to compare unequal")
	}
}

func TestRewriteActivityTagsOmitsVanishedMappedIDsAndPreservesUnmapped(t *testing.T) {
	keptID := uuid.NewString()
	vanishedID := uuid.NewString()

	idx := newRestoredTagIndex()
	idx.record("Kept", keptID, "KeptLive")
	idx.record("Vanished", vanishedID, "Vanished")
	// Simulate vanishedID being deleted after Phase 2 by removing it from the
	// fallback live-name table (analogous to missing DB row in resolveLiveTagNamesTx).
	delete(idx.targetNamesByID, normalizeIDKey(vanishedID))

	row := map[string]any{
		"tags": []any{"Vanished", "Kept", "FreeformUnmapped"},
	}
	rewriteActivityTags(row, idx)

	got, ok := row["tags"].([]string)
	if !ok {
		t.Fatalf("expected rewritten tags as []string, got %T (%#v)", row["tags"], row["tags"])
	}
	want := []string{"KeptLive", "FreeformUnmapped"}
	if !slices.Equal(got, want) {
		t.Fatalf("rewritten tags = %v, want %v", got, want)
	}

	allVanishedRow := map[string]any{
		"tags": []any{"Vanished"},
	}
	rewriteActivityTags(allVanishedRow, idx)
	gotEmpty, ok := allVanishedRow["tags"].([]string)
	if !ok {
		t.Fatalf("expected empty []string for all-vanished tags, got %T (%#v)", allVanishedRow["tags"], allVanishedRow["tags"])
	}
	if len(gotEmpty) != 0 {
		t.Fatalf("all-vanished tags = %v, want []", gotEmpty)
	}
}

func TestInferLegacySystemTagCode(t *testing.T) {
	cases := []struct {
		name         string
		tagName      string
		isSystem     bool
		isAuto       bool
		explicitCol  bool
		wantCode     string
		wantPromoted bool
	}{
		{
			name:         "pre_column_legacy_auto_wettkampf_consolidates_to_race",
			tagName:      "Wettkampf",
			isSystem:     false,
			isAuto:       true,
			explicitCol:  false,
			wantCode:     "race",
			wantPromoted: true,
		},
		{
			name:         "pre_column_legacy_auto_wettkampf_case_and_trim",
			tagName:      "  wettkampf  ",
			isSystem:     false,
			isAuto:       true,
			explicitCol:  false,
			wantCode:     "race",
			wantPromoted: true,
		},
		{
			name:         "pre_column_manual_wettkampf_stays_custom",
			tagName:      "Wettkampf",
			isSystem:     false,
			isAuto:       false,
			explicitCol:  false,
			wantCode:     "",
			wantPromoted: false,
		},
		{
			name:         "pre_column_system_wettkampf_derives_race",
			tagName:      "Wettkampf",
			isSystem:     true,
			isAuto:       false,
			explicitCol:  false,
			wantCode:     "race",
			wantPromoted: false,
		},
		{
			name:         "pre_column_auto_non_race_stays_custom",
			tagName:      "Frost",
			isSystem:     false,
			isAuto:       true,
			explicitCol:  false,
			wantCode:     "",
			wantPromoted: false,
		},
		{
			name:         "explicit_null_auto_wettkampf_stays_custom",
			tagName:      "Wettkampf",
			isSystem:     false,
			isAuto:       true,
			explicitCol:  true,
			wantCode:     "",
			wantPromoted: false,
		},
		{
			name:         "explicit_null_system_wettkampf_stays_uncoded",
			tagName:      "Wettkampf",
			isSystem:     true,
			isAuto:       false,
			explicitCol:  true,
			wantCode:     "",
			wantPromoted: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCode, gotPromoted := inferLegacySystemTagCode(tc.tagName, tc.isSystem, tc.isAuto, tc.explicitCol)
			if gotCode != tc.wantCode || gotPromoted != tc.wantPromoted {
				t.Fatalf("inferLegacySystemTagCode(%q, sys=%v, auto=%v, explicit=%v) = (%q, %v), want (%q, %v)",
					tc.tagName, tc.isSystem, tc.isAuto, tc.explicitCol, gotCode, gotPromoted, tc.wantCode, tc.wantPromoted)
			}
		})
	}
}

func waitForTagLifecycleAdvisoryWaiter(t *testing.T, pool *pgxpool.Pool, userID string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var waiting bool
		err := pool.QueryRow(context.Background(), `
			SELECT EXISTS (
				SELECT 1
				FROM pg_locks
				WHERE locktype = 'advisory'
				  AND NOT granted
				  AND objsubid = 2
				  AND classid = (hashtext('skadia_tag_automation_lifecycle')::bigint & 4294967295)::oid
				  AND objid = (hashtext($1::text)::bigint & 4294967295)::oid
			)`, userID,
		).Scan(&waiting)
		if err != nil {
			t.Fatalf("query pg_locks for advisory waiter: %v", err)
		}
		if waiting {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func buildPhase5ConcurrencyZip(t *testing.T, schemaMigration int, tagName, activityTitle string) string {
	t.Helper()
	srcUser := uuid.NewString()
	oldTagID := uuid.NewString()
	oldActID := uuid.NewString()

	zipPath := filepath.Join(t.TempDir(), "phase5-race.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	writeJSON := func(name string, payload any) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	writeJSON("manifest.json", map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": schemaMigration,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
		"user_id":          srcUser,
	})
	writeJSON("columns.json", map[string][]string{
		"tags":          {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
		"activities":    {"id", "user_id", "title", "sport_type", "started_at", "tags"},
		"activity_tags": {"activity_id", "tag_id", "assigned_by"},
	})
	writeJSON("data/tags.json", []map[string]any{
		{
			"id": oldTagID, "user_id": srcUser, "name": tagName,
			"color": "#10B981", "text_color": "#FFFFFF", "category": "custom",
			"is_system": false, "system_code": nil,
		},
	})
	writeJSON("data/activities.json", []map[string]any{
		{
			"id": oldActID, "user_id": srcUser, "title": activityTitle,
			"sport_type": "running", "started_at": "2026-06-15T08:00:00Z",
			"tags": []any{tagName},
		},
	})
	writeJSON("data/activity_tags.json", []map[string]any{
		{"activity_id": oldActID, "tag_id": oldTagID, "assigned_by": "manual"},
	})
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
	return zipPath
}

func TestPhase5ActivityRestoreSerializesWithConcurrentTagRename(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	var schemaMig int
	if err := pool.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&schemaMig); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}

	createUser := func(t *testing.T) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, display_name, timezone, is_active, email_verified, registration_source)
			VALUES ($1, $2, $3, 'Phase5 Race User', 'UTC', true, true, 'test')
		`, id, fmt.Sprintf("p5race_%s", id[:8]), fmt.Sprintf("p5race-%s@example.com", id[:8])); err != nil {
			t.Fatalf("create user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}

	t.Run("rename_holds_lifecycle_lock_until_commit_then_phase5_sees_new_name", func(t *testing.T) {
		targetUserID := createUser(t)
		zipPath := buildPhase5ConcurrencyZip(t, schemaMig, "TrailRaceBefore", "Concurrent Rename Before")
		src, err := NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()

		var (
			renameDone = make(chan error, 1)
			sawWaiter  bool
			started    bool
		)

		eng := &Engine{DB: pool}
		res, err := eng.RunImport(ctx, ImportInput{
			Source:       src,
			TargetUserID: targetUserID,
			OnProgress: func(ev ProgressEvent) {
				if started || ev.Phase != 5 {
					return
				}
				started = true

				var tagID string
				if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'TrailRaceBefore'`, targetUserID).Scan(&tagID); err != nil {
					t.Fatalf("load restored tag before phase 5: %v", err)
				}

				// Acquire the tag automation lifecycle lock synchronously before Phase 5 begins.
				renameTx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin renameTx: %v", err)
				}
				if err := database.LockUserTagAutomationLifecycleTx(ctx, renameTx, targetUserID); err != nil {
					_ = renameTx.Rollback(ctx)
					t.Fatalf("lock lifecycle in renameTx: %v", err)
				}

				go func() {
					defer func() { _ = renameTx.Rollback(ctx) }()
					sawWaiter = waitForTagLifecycleAdvisoryWaiter(t, pool, targetUserID, 5*time.Second)
					if _, err := db.UpdateTagTx(ctx, renameTx, tagID, targetUserID, "TrailRenamedBeforePhase5", "#10B981", "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
						renameDone <- fmt.Errorf("UpdateTagTx: %w", err)
						return
					}
					renameDone <- renameTx.Commit(ctx)
				}()
			},
		})
		if err != nil {
			t.Fatalf("RunImport: %v", err)
		}
		if res.EntitiesFailed != 0 {
			t.Fatalf("EntitiesFailed = %d, errors = %+v", res.EntitiesFailed, res.Errors)
		}
		if !started {
			t.Fatalf("expected Phase 5 progress event")
		}
		if err := <-renameDone; err != nil {
			t.Fatalf("concurrent rename failed: %v", err)
		}
		if !sawWaiter {
			t.Fatalf("expected Phase 5 activity transaction to block on LockUserTagAutomationLifecycleTx while renameTx held the lock")
		}

		var actTags []string
		if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Concurrent Rename Before'`, targetUserID).Scan(&actTags); err != nil {
			t.Fatalf("query activity tags: %v", err)
		}
		if !slices.Equal(actTags, []string{"TrailRenamedBeforePhase5"}) {
			t.Fatalf("activities.tags = %v, want [TrailRenamedBeforePhase5]", actTags)
		}
	})

	t.Run("phase5_holds_lifecycle_lock_across_resolve_and_insert_so_concurrent_rename_propagates", func(t *testing.T) {
		targetUserID := createUser(t)
		zipPath := buildPhase5ConcurrencyZip(t, schemaMig, "TrailRaceAfter", "Concurrent Rename After")
		src, err := NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()

		var (
			renameDone    = make(chan error, 1)
			hookFired     bool
			renameBlocked bool
		)

		eng := &Engine{
			DB: pool,
			afterPhase5TagResolve: func(hookCtx context.Context) {
				if hookFired {
					return
				}
				hookFired = true

				var tagID string
				if err := pool.QueryRow(hookCtx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'TrailRaceAfter'`, targetUserID).Scan(&tagID); err != nil {
					t.Fatalf("load restored tag during phase 5 hook: %v", err)
				}

				// Launch a real concurrent tag rename AFTER Phase 5 resolved "TrailRaceAfter"
				// and BEFORE Phase 5 executes INSERT INTO activities. Without the Phase 5
				// advisory lock, UpdateTag would commit immediately without seeing the
				// uncommitted activity, leaving stale "TrailRaceAfter" in activities.tags.
				go func() {
					_, err := db.UpdateTag(ctx, tagID, targetUserID, "TrailRenamedDuringPhase5", "#10B981", "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false)
					renameDone <- err
				}()

				renameBlocked = waitForTagLifecycleAdvisoryWaiter(t, pool, targetUserID, 5*time.Second)
				select {
				case err := <-renameDone:
					t.Fatalf("concurrent UpdateTag completed before Phase 5 commit (err=%v); Phase 5 did not hold lifecycle lock", err)
				default:
				}
			},
		}

		res, err := eng.RunImport(ctx, ImportInput{
			Source:       src,
			TargetUserID: targetUserID,
		})
		if err != nil {
			t.Fatalf("RunImport: %v", err)
		}
		if res.EntitiesFailed != 0 {
			t.Fatalf("EntitiesFailed = %d, errors = %+v", res.EntitiesFailed, res.Errors)
		}
		if !hookFired {
			t.Fatalf("expected afterPhase5TagResolve hook to fire")
		}
		if !renameBlocked {
			t.Fatalf("expected concurrent UpdateTag to block on LockUserTagAutomationLifecycleTx until Phase 5 committed")
		}
		if err := <-renameDone; err != nil {
			t.Fatalf("concurrent UpdateTag failed: %v", err)
		}

		var liveTagName string
		if err := pool.QueryRow(ctx, `SELECT name FROM tags WHERE user_id = $1 AND name = 'TrailRenamedDuringPhase5'`, targetUserID).Scan(&liveTagName); err != nil {
			t.Fatalf("query renamed tag: %v", err)
		}
		var actTags []string
		if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Concurrent Rename After'`, targetUserID).Scan(&actTags); err != nil {
			t.Fatalf("query activity tags: %v", err)
		}
		if !slices.Equal(actTags, []string{"TrailRenamedDuringPhase5"}) {
			t.Fatalf("activities.tags = %v, want [TrailRenamedDuringPhase5] (stale backup tag name leaked)", actTags)
		}
	})
}
