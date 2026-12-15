package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const maxUserStorageSettingKey = "limits.max_user_storage_bytes"

// EngineConfig holds configuration for the import engine.
type EngineConfig struct {
	StorageBackend  string
	LibraryBasePath string
	MaxStorageBytes int64
}

// Engine orchestrates the GDPR data import.
type Engine struct {
	DB            *pgxpool.Pool
	ShadowFS      shadowfs.ShadowFS
	SettingsStore *settings.SettingsStore
	Config        EngineConfig

	// lookupLayerHost resolves map layer hosts; nil means the system
	// resolver. Tests replace it.
	lookupLayerHost model.HostLookup

	// afterPhase5TagResolve is an optional test hook invoked inside the Phase 5
	// activity transaction immediately after live tag-name resolution and before
	// inserting the activity row.
	afterPhase5TagResolve func(ctx context.Context)
}

type deferredFK struct {
	table    string
	rowID    string
	column   string
	oldValue string
}

// ImportInput describes a single import run.
type ImportInput struct {
	Source       Source
	TargetUserID string
	OnProgress   func(ProgressEvent)
}

// ValidationResult is the outcome of ValidateAccount.
type ValidationResult struct {
	CanImport bool
	Warnings  []string
}

// ---------------------------------------------------------------------------
// ValidateAccount
// ---------------------------------------------------------------------------

// ValidateAccount checks whether TargetUserID already owns activities or files
// that would conflict with a fresh import.
// Auto-generated defaults (tags, gear, zones, settings) are not checked here.
// Returns CanImport=false when activities or user_files are present.
func (e *Engine) ValidateAccount(ctx context.Context, userID string) (*ValidationResult, error) {
	var actCount, fileCount int
	if err := e.DB.QueryRow(ctx,
		"SELECT COUNT(*) FROM activities WHERE user_id = $1", userID,
	).Scan(&actCount); err != nil {
		return nil, fmt.Errorf("ValidateAccount: count activities: %w", err)
	}
	if err := e.DB.QueryRow(ctx,
		"SELECT COUNT(*) FROM user_files WHERE user_id = $1", userID,
	).Scan(&fileCount); err != nil {
		return nil, fmt.Errorf("ValidateAccount: count user_files: %w", err)
	}

	res := &ValidationResult{CanImport: true}
	if actCount > 0 || fileCount > 0 {
		res.CanImport = false
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"account has %d activities and %d files; import requires an account without activities or uploaded files — create a new account or delete existing data first",
			actCount, fileCount))
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// RunImport
// ---------------------------------------------------------------------------

// RunImport executes a full GDPR import from input.Source into TargetUserID.
func (e *Engine) RunImport(ctx context.Context, input ImportInput) (*ImportResult, error) {
	start := time.Now()
	result := &ImportResult{UserID: input.TargetUserID}

	// deferredFKs collects FK references that cannot be resolved immediately
	// (e.g. self-referential parent_id). Resolved in Phase 8 (runPhase5b).
	var deferredFKs []deferredFK

	// ── 1. Read + validate manifest ─────────────────────────────────────────
	manifest, err := input.Source.Manifest()
	if err != nil {
		return nil, fmt.Errorf("RunImport: read manifest: %w", err)
	}
	if manifest.FormatVersion != 1 {
		return nil, fmt.Errorf("RunImport: unsupported format_version %d (expected 1)", manifest.FormatVersion)
	}

	// ── 2. Schema-migration check ────────────────────────────────────────────
	currentMigration, err := migrate.CurrentVersion(ctx, e.DB)
	if err != nil {
		return nil, fmt.Errorf("RunImport: read schema_migrations: %w", err)
	}
	if int64(manifest.SchemaMigration) > currentMigration {
		return nil, fmt.Errorf(
			"RunImport: export requires schema migration %d but current is %d — upgrade the server first",
			manifest.SchemaMigration, currentMigration,
		)
	}

	// ── 3. Warn about incomplete tables ──────────────────────────────────────
	if len(manifest.IncompleteTables) > 0 {
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("export has incomplete tables: %s", strings.Join(manifest.IncompleteTables, ", ")))
	}

	// ── 5. ValidateAccount — hard gate: reject non-empty accounts ───────────
	validation, err := e.ValidateAccount(ctx, input.TargetUserID)
	if err != nil {
		return nil, fmt.Errorf("RunImport: ValidateAccount: %w", err)
	}
	if !validation.CanImport {
		return nil, fmt.Errorf("RunImport: %s", validation.Warnings[0])
	}

	// ── 6. IDMap + schema introspection ──────────────────────────────────────
	idMap := NewIDMap(manifest.UserID, input.TargetUserID)

	schemaMap, err := introspectAllTables(ctx, e.DB)
	if err != nil {
		return nil, fmt.Errorf("RunImport: introspectAllTables: %w", err)
	}

	// ── 7. Build ordered table list ───────────────────────────────────────────
	tables := allTables()
	tables = append(tables, healthTables()...)

	// ── 8. Run phases ────────────────────────────────────────────────────────
	byPhase := groupByPhase(tables)
	const totalPhases = 11 // phases 0–10

	// Phase 0: Disk-space check + import all files (except edit-sidecars).
	if maxStorageBytes := e.effectiveMaxStorageBytes(ctx); maxStorageBytes > 0 && e.ShadowFS != nil {
		est, err := quotaRelevantUserFileBytes(input.Source)
		if err != nil {
			return result, fmt.Errorf("RunImport phase 0 (quota preflight): %w", err)
		}
		if est > 0 {
			used, err := e.ShadowFS.DiskUsage(ctx, input.TargetUserID)
			if err != nil {
				return result, fmt.Errorf("RunImport phase 0 (quota preflight): %w", err)
			}
			if used+est > maxStorageBytes {
				return result, fmt.Errorf("%w: restore would use %d + %d > %d bytes", shadowfs.ErrQuotaExceeded, used, est, maxStorageBytes)
			}
		}
	}
	if e.Config.LibraryBasePath != "" && e.Config.StorageBackend == "local" {
		est := input.Source.EstimatedFileBytes()
		if est > 0 {
			var stat syscall.Statfs_t
			if err := syscall.Statfs(e.Config.LibraryBasePath, &stat); err == nil {
				available := int64(stat.Bavail) * int64(stat.Bsize)
				if est > available {
					return result, fmt.Errorf("RunImport: insufficient disk space — need ~%d bytes, have %d available", est, available)
				}
			}
		}
	}
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 0, PhaseName: "files", PhasesTotal: totalPhases, Message: "Importing files..."})
	}
	activityFileTags, activityFileTagWarnings, err := loadActivityFileTagIndex(input.Source)
	if err != nil {
		return result, fmt.Errorf("RunImport phase 0 (activity file tags): %w", err)
	}
	result.Warnings = append(result.Warnings, activityFileTagWarnings...)
	fileIndex, err := e.importAllFiles(ctx, input.Source, idMap, input.TargetUserID, result, input.OnProgress, activityFileTags)
	if err != nil {
		if errors.Is(err, shadowfs.ErrQuotaExceeded) {
			e.cleanupImportedFiles(ctx, input.TargetUserID, result)
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("Phase 0 partial failure: %v — imported files were rolled back where possible", err))
		return result, fmt.Errorf("RunImport phase 0 (files): %w", err)
	}
	result.PhasesCompleted = 1

	// Phase 1: profile
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 1, PhaseName: "profile", PhasesTotal: totalPhases, Message: "Updating profile..."})
	}
	if err := e.runPhase1(ctx, input, manifest); err != nil {
		return result, fmt.Errorf("RunImport phase 1: %w", err)
	}
	result.PhasesCompleted = 2

	// Phases 2, 3, 4 — single TX each
	for _, phase := range []int{2, 3, 4} {
		specs := byPhase[phase]
		if len(specs) == 0 {
			result.PhasesCompleted++
			continue
		}
		if input.OnProgress != nil {
			input.OnProgress(ProgressEvent{Phase: phase, PhasesTotal: totalPhases, Message: fmt.Sprintf("Importing phase %d...", phase)})
		}
		if err := e.runSingleTXPhase(ctx, phase, specs, input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs); err != nil {
			return result, fmt.Errorf("RunImport phase %d: %w", phase, err)
		}
		result.PhasesCompleted++
	}

	// Phase 5: Activities — per-activity TX (WAL safety, parent_id self-FK).
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 5, PhasesTotal: totalPhases, Message: "Importing activities..."})
	}
	result.gear = newRestoredGear(manifest)
	defer func() { result.gear = nil }()
	activityCount, err := e.runPhase5Activities(ctx, input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs)
	if err != nil {
		return result, fmt.Errorf("RunImport phase 5: %w", err)
	}
	result.PhasesCompleted++

	// Phase 6: Activity-dependent entities + edit-sidecars.
	phase6Specs := byPhase[6]
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 6, PhasesTotal: totalPhases, Message: "Importing activity-dependent data..."})
	}
	// Import edit-sidecars first (they need activity IDs in IDMap).
	if err := e.importEditSidecars(ctx, input.Source, idMap, input.TargetUserID, fileIndex, result); err != nil {
		if errors.Is(err, shadowfs.ErrQuotaExceeded) {
			e.cleanupImportedFiles(ctx, input.TargetUserID, result)
		}
		return result, fmt.Errorf("RunImport phase 6 (edit sidecars): %w", err)
	}
	// Then import Phase 6 tables.
	if len(phase6Specs) > 0 {
		if err := e.runSingleTXPhase(ctx, 6, phase6Specs, input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs); err != nil {
			return result, fmt.Errorf("RunImport phase 6: %w", err)
		}
	}
	// Only the fully processed assignment table can establish absence.
	if err := e.finishRestoredGear(ctx, input.TargetUserID, result.gear); err != nil {
		return result, fmt.Errorf("RunImport phase 6c (restore primary gear): %w", err)
	}
	// Phase 6d: legacy correction flags of an archive from before value
	// decisions become decisions (no-op for newer archives).
	if err := convertLegacyValueSources(ctx, e.DB, input.TargetUserID, manifest.SchemaMigration); err != nil {
		return result, fmt.Errorf("RunImport phase 6d (legacy value sources): %w", err)
	}
	result.PhasesCompleted++

	// Phase 6b: v_old_fusion backwards-compat — derive fusion memberships from
	// legacy fusion_sources JSONB when no activity_fusion_memberships.json was
	// present in the export (Spec §7.2).
	// This is a no-op for v_new (memberships file present) and v_regular exports.
	if err := RunLegacyFusionMembershipsIfNeeded(ctx, e.DB, input.Source, idMap, input.TargetUserID, manifest.SchemaMigration); err != nil {
		// Non-fatal: log + warn, do not abort the whole import.
		slog.Warn("dataimport: RunLegacyFusionMembershipsIfNeeded failed", "error", err)
		result.Warnings = append(result.Warnings, fmt.Sprintf("legacy fusion memberships derivation: %v", err))
	}

	// Phase 7: Health + External + file_attachments.
	phase7Specs := byPhase[7]
	if len(phase7Specs) > 0 {
		if input.OnProgress != nil {
			input.OnProgress(ProgressEvent{Phase: 7, PhasesTotal: totalPhases, Message: "Importing health data..."})
		}
		if err := e.runSingleTXPhase(ctx, 7, phase7Specs, input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs); err != nil {
			return result, fmt.Errorf("RunImport phase 7: %w", err)
		}
	}
	result.PhasesCompleted++

	// Phase 8: Deferred FK resolution.
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 8, PhasesTotal: totalPhases, Message: "Resolving deferred references..."})
	}
	if err := e.runPhase5b(ctx, input.TargetUserID, idMap, deferredFKs); err != nil {
		return result, fmt.Errorf("RunImport phase 8 (deferred FKs): %w", err)
	}
	result.PhasesCompleted++

	// Phase 9: Remap and validate rule JSON before writing imported rules.
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 9, PhasesTotal: totalPhases, Message: "Remapping JSONB references..."})
	}
	if err := e.runSingleTXPhase(ctx, 9, byPhase[9], input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs); err != nil {
		return result, fmt.Errorf("RunImport phase 9 (JSONB remap): %w", err)
	}
	if err := refreshImportedTargetObjectState(ctx, e.DB, input.TargetUserID); err != nil {
		return result, fmt.Errorf("RunImport phase 9 (target object state): %w", err)
	}
	result.PhasesCompleted++

	// Phase 10: Enrichment.
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 10, PhasesTotal: totalPhases, Message: "Triggering enrichment..."})
	}
	if err := triggerEnrichment(ctx, e.DB, input.TargetUserID, activityCount); err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("triggerEnrichment: %v", err))
	}
	result.PhasesCompleted++

	// ── 9. Write import_log entry ────────────────────────────────────────────
	if err := e.writeImportLog(ctx, input.TargetUserID, result, manifest, start); err != nil {
		// Non-fatal.
		result.Warnings = append(result.Warnings, fmt.Sprintf("import_log write: %v", err))
	}

	// ── 10. Result ────────────────────────────────────────────────────────────
	result.Duration = time.Since(start)
	return result, nil
}

func (e *Engine) effectiveMaxStorageBytes(ctx context.Context) int64 {
	if e.SettingsStore != nil {
		cs := e.SettingsStore.Get(maxUserStorageSettingKey)
		if cs.Value != "" {
			n, err := strconv.ParseInt(cs.Value, 10, 64)
			if err == nil && n >= 0 {
				return n
			}
			slog.WarnContext(ctx, "dataimport: ignoring invalid live storage quota",
				"value", cs.Value, "source", cs.Source, "error", err)
		}
	}
	return e.Config.MaxStorageBytes
}

func (e *Engine) cleanupImportedFiles(ctx context.Context, userID string, result *ImportResult) {
	if e.ShadowFS == nil || result == nil {
		return
	}
	for _, fileID := range slices.Backward(result.importedFileIDs) {

		if fileID == "" {
			continue
		}
		if err := e.ShadowFS.Delete(context.WithoutCancel(ctx), userID, fileID); err != nil {
			slog.Warn("dataimport: cleanup imported file after quota failure failed", "file_id", fileID, "error", err)
		}
	}
	result.importedFileIDs = nil
}

// recomputeTagActivityCountsTx recomputes tags.activity_count for userID from
// the authoritative activity_tags junctions inside tx. It locks the user's tag
// rows in deterministic PK order before recounting so READ COMMITTED sees a
// fresh post-lock snapshot.
func recomputeTagActivityCountsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE user_id = $1 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
		return fmt.Errorf("recompute tag activity counts: lock tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tags t
		SET activity_count = (
			SELECT COUNT(*)
			FROM activity_tags atg
			WHERE atg.tag_id = t.id
		)
		WHERE t.user_id = $1
	`, userID); err != nil {
		return fmt.Errorf("recompute tag activity counts: %w", err)
	}
	return nil
}

func refreshImportedTargetObjectState(ctx context.Context, pool *pgxpool.Pool, userID string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("target object state begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("target object state set RLS context: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM target_object_search_projection WHERE owner_user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete target object search projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO target_object_search_projection (
			object_kind, object_id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, object_subkind, visibility, access_scope_id, geom, bounds, centroid,
			external_ref_kind, updated_at, archived_at
		)
		SELECT
			'place', id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, place_kind, visibility, access_scope_id, geom, geom, geom,
			CASE WHEN external_ref_visibility IN ('shared_safe', 'public_safe') THEN external_ref_kind ELSE NULL END,
			updated_at, archived_at
		FROM target_places
		WHERE owner_user_id = $1 AND archived_at IS NULL
		UNION ALL
		SELECT
			'region', id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, region_kind, visibility, access_scope_id, geom, ST_Envelope(geom), ST_PointOnSurface(geom),
			CASE WHEN external_ref_visibility IN ('shared_safe', 'public_safe') THEN external_ref_kind ELSE NULL END,
			updated_at, archived_at
		FROM target_regions
		WHERE owner_user_id = $1 AND archived_at IS NULL
	`, userID); err != nil {
		return fmt.Errorf("rebuild target object search projection: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collection_member_reverse_index
		WHERE collection_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1)
	`, userID); err != nil {
		return fmt.Errorf("delete target collection reverse index: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO target_collection_member_reverse_index (
			member_kind, member_id, collection_id, collection_member_id, contributes_bounds
		)
		SELECT member_kind, member_id, collection_id, id,
		       member_kind IN ('course', 'place', 'region', 'collection')
		FROM target_collection_members
		WHERE collection_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1)
		  AND removed_at IS NULL
		  AND member_id IS NOT NULL
		  AND member_kind <> 'external_ref'
	`, userID); err != nil {
		return fmt.Errorf("rebuild target collection reverse index: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM target_collection_summary_projection WHERE owner_user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete target collection summary projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH collections AS (
			SELECT *
			FROM target_collections
			WHERE owner_user_id = $1 AND archived_at IS NULL
		),
		active_members AS (
			SELECT m.*
			FROM target_collection_members m
			JOIN collections c ON c.id = m.collection_id
			WHERE m.removed_at IS NULL
		),
		public_member_geoms AS (
			SELECT m.collection_id, p.geom
			FROM active_members m
			JOIN target_places p ON m.member_kind = 'place' AND p.id = m.member_id AND p.archived_at IS NULL
			WHERE m.membership_visibility <> 'owner_only' AND p.visibility = 'public'
			UNION ALL
			SELECT m.collection_id, r.geom
			FROM active_members m
			JOIN target_regions r ON m.member_kind = 'region' AND r.id = m.member_id AND r.archived_at IS NULL
			WHERE m.membership_visibility <> 'owner_only' AND r.visibility = 'public'
		),
		bounds AS (
			SELECT collection_id, ST_Envelope(ST_Collect(geom)) AS geom
			FROM public_member_geoms
			GROUP BY collection_id
		),
		member_counts AS (
			SELECT
				collection_id,
				COUNT(*)::int AS owner_member_count,
				COUNT(*) FILTER (
					WHERE membership_visibility <> 'owner_only'
					  AND (
						(member_kind = 'place' AND EXISTS (SELECT 1 FROM target_places p WHERE p.id = member_id AND p.visibility = 'public' AND p.archived_at IS NULL))
						OR (member_kind = 'region' AND EXISTS (SELECT 1 FROM target_regions r WHERE r.id = member_id AND r.visibility = 'public' AND r.archived_at IS NULL))
						OR (member_kind = 'collection' AND EXISTS (SELECT 1 FROM target_collections c WHERE c.id = member_id AND c.visibility = 'public' AND c.archived_at IS NULL))
					  )
				)::int AS public_member_count
			FROM active_members
			GROUP BY collection_id
		)
		INSERT INTO target_collection_summary_projection (
			collection_id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, collection_kind, visibility, access_scope_id, bounds,
			owner_member_count, public_member_count, updated_at, archived_at
		)
		SELECT
			c.id, c.owner_user_id, c.lifecycle_owner_kind, c.lifecycle_owner_ref,
			c.name, c.collection_kind, c.visibility, c.access_scope_id, b.geom,
			COALESCE(mc.owner_member_count, 0), COALESCE(mc.public_member_count, 0),
			c.updated_at, c.archived_at
		FROM collections c
		LEFT JOIN bounds b ON b.collection_id = c.id
		LEFT JOIN member_counts mc ON mc.collection_id = c.id
	`, userID); err != nil {
		return fmt.Errorf("rebuild target collection summary projection: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("target object state commit: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Phase helpers
// ---------------------------------------------------------------------------

// runPhase1 reads data/profile.json and applies allow-listed fields to users.
func (e *Engine) runPhase1(ctx context.Context, input ImportInput, manifest *Manifest) error {
	rc, err := input.Source.OpenDataStream("data/profile.json")
	if err != nil {
		// Profile file is optional.
		return nil
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("read profile.json: %w", err)
	}

	profile, err := decodeProfile(raw)
	if err != nil {
		return fmt.Errorf("decode profile.json: %w", err)
	}

	// Build SET clause from allow-listed fields that are present in the export.
	setClauses := make([]string, 0, len(profileAllowList))
	args := make([]any, 0, len(profileAllowList)+2)
	args = append(args, input.TargetUserID) // $1

	n := 2
	for _, col := range profileAllowList {
		val, ok := profile[col]
		if !ok {
			continue
		}
		setClauses = append(setClauses, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), n))
		args = append(args, val)
		n++
	}

	if len(setClauses) == 0 {
		return nil
	}

	// Also reset deleted_at so soft-deleted accounts are restored.
	setClauses = append(setClauses, "deleted_at = NULL")

	query := fmt.Sprintf(
		"UPDATE users SET %s WHERE id = $1",
		strings.Join(setClauses, ", "),
	)

	if _, err := e.DB.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update users profile: %w", err)
	}

	return nil
}

func decodeProfile(raw []byte) (map[string]any, error) {
	var profile map[string]any
	objectErr := json.Unmarshal(raw, &profile)
	if objectErr == nil {
		return profile, nil
	}

	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, objectErr
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > 1 {
		return nil, fmt.Errorf("expected one user row, got %d", len(rows))
	}
	return rows[0], nil
}

// runSingleTXPhase imports all tables for phase within a single DB transaction.
func (e *Engine) runSingleTXPhase(
	ctx context.Context,
	phase int,
	specs []tableSpec,
	input ImportInput,
	idMap *IDMap,
	schemaMap map[string][]targetColumn,
	exportMigration int,
	result *ImportResult,
	deferredFKs *[]deferredFK,
) error {
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("phase %d begin tx: %w", phase, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Acquire the per-user tag/automation lifecycle advisory lock before any
	// table row locks in phases that mutate tags, junctions, or rules.
	if phase == 2 || phase == 6 || phase == 9 {
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase %d lock tag automation lifecycle: %w", phase, err)
		}
	}
	if err := setImportUserRLS(ctx, tx, input.TargetUserID); err != nil {
		return fmt.Errorf("phase %d set RLS context: %w", phase, err)
	}

	if phase == 6 && len(result.legacyTagActivityIDs) > 0 {
		// Canonicalization writes activities.tags. Lock those rows before
		// the junction triggers can acquire tag locks during table import.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM activities
			WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR NO KEY UPDATE`,
			input.TargetUserID, result.legacyTagActivityIDs); err != nil {
			return fmt.Errorf("lock restored activities for tag repair: %w", err)
		}
	}

	for _, spec := range specs {
		if spec.Skip {
			continue
		}
		if input.OnProgress != nil {
			input.OnProgress(ProgressEvent{
				Phase:            phase,
				Table:            spec.Name,
				Message:          fmt.Sprintf("Importing %s...", spec.Name),
				EntitiesImported: result.EntitiesImported,
				EntitiesSkipped:  result.EntitiesSkipped,
				EntitiesFailed:   result.EntitiesFailed,
				FilesImported:    result.FilesImported,
				BytesImported:    result.BytesImported,
			})
		}
		targetCols := schemaMap[spec.Name]
		if err := e.importTable(ctx, tx, spec, input.Source, idMap, input.TargetUserID, targetCols, exportMigration, result, input.OnProgress, deferredFKs); err != nil {
			return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
		}
		if spec.Name == "activity_value_decisions" {
			if err := markImportedDEMDecisionsFallbackTx(ctx, tx, input.TargetUserID); err != nil {
				return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
			}
		}
	}

	if phase == 6 {
		if len(result.legacyTagActivityIDs) > 0 {
			if err := restoreLegacyTagMembershipsTx(ctx, tx, input.TargetUserID, result.legacyTagActivityIDs); err != nil {
				return fmt.Errorf("restore legacy tag memberships: %w", err)
			}
			result.legacyTagActivityIDs = nil
		}
		if err := recomputeTagActivityCountsTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase %d recompute tag activity counts: %w", phase, err)
		}
	}
	if phase == 9 {
		if err := database.RefreshTagAutomationTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase 9 refresh tag automation state: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("phase %d commit: %w", phase, err)
	}
	// Report reference clears only once the rows they belong to are committed.
	result.flushClearedRefWarnings()
	return nil
}

// runPhase5Activities imports activities with per-activity transactions.
// Files are already imported in Phase 0; no file handling here.
// Uses streaming JSON decoding to avoid loading all activities into memory.
func (e *Engine) runPhase5Activities(
	ctx context.Context,
	input ImportInput,
	idMap *IDMap,
	schemaMap map[string][]targetColumn,
	exportMigration int,
	result *ImportResult,
	deferredFKs *[]deferredFK,
) (int, error) {
	allTbls := allTables()
	allTbls = append(allTbls, healthTables()...)
	activitySpec := findSpec("activities", allTbls)

	rc, err := input.Source.OpenDataStream("data/activities.json")
	if err != nil {
		// No activities file — skip.
		return 0, nil
	}
	defer rc.Close()

	dec := json.NewDecoder(rc)
	openTok, err := dec.Token()
	if err != nil {
		return 0, fmt.Errorf("runPhase5Activities: read opening token: %w", err)
	}
	switch v := openTok.(type) {
	case json.Delim:
		if v != '[' {
			return 0, fmt.Errorf("runPhase5Activities: expected JSON array, got %q", v)
		}
	default:
		return 0, nil // null or scalar → no activities
	}

	// Determine export columns — lazy from first row if metadata unavailable.
	exportCols := exportColumnsForTable(input.Source, "activities")
	targetCols := schemaMap[activitySpec.Name]
	var insertCols []string
	var geometryCols map[string]bool
	colsReady := len(exportCols) > 0
	if colsReady {
		insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
	}

	activityCount := 0
	activitiesWithMissingFile := 0
	i := 0

	for dec.More() {
		var rawRow map[string]any
		if err := dec.Decode(&rawRow); err != nil {
			return activityCount, fmt.Errorf("runPhase5Activities: decode row %d: %w", i, err)
		}

		if !colsReady {
			exportCols = extractKeysFromRow(rawRow)
			insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
			colsReady = true
		}

		rawRow = applyTransformers(exportMigration, "activities", rawRow)

		oldID := extractOldID(rawRow, activitySpec)
		var normalizeErr error
		rawRow, normalizeErr = normalizeSportTaxonomyImportRow("activities", rawRow, targetCols)
		if normalizeErr != nil {
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    5,
				Table:    "activities",
				RowIndex: i,
				OldID:    oldID,
				Error:    normalizeErr.Error(),
			})
			i++
			continue
		}
		insertCols, geometryCols = augmentInsertColumnsForRow(insertCols, geometryCols, targetCols, rawRow)

		// Track files referenced but not in export (regression case).
		fileID, hasFileID := stringVal(rawRow["file_id"])
		if hasFileID && fileID != "" {
			if _, exists := idMap.GetIfExists(fileID); !exists {
				activitiesWithMissingFile++
			}
		}

		// Per-activity transaction.
		tx, err := e.DB.Begin(ctx)
		if err != nil {
			return activityCount, fmt.Errorf("activity row %d: begin tx: %w", i, err)
		}

		// Acquire the per-user tag/automation lifecycle advisory lock before
		// resolving live tag names and hold it through activity insert commit so
		// concurrent tag renames/deletes cannot race with activities.tags.
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, input.TargetUserID); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: lock tag automation lifecycle: %w", i, err)
		}
		if err := setImportUserRLS(ctx, tx, input.TargetUserID); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: set RLS context: %w", i, err)
		}

		rowIDMap := idMap.Clone()
		var localDeferred []deferredFK
		var localCleared []string
		prepared := e.prepareRow(activitySpec, rawRow, rowIDMap, input.TargetUserID, insertCols, &localDeferred, &localCleared)
		if err := rewriteActivityTagsTx(ctx, tx, input.TargetUserID, prepared, result.restoredTags); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: rewrite tags: %w", i, err)
		}
		if e.afterPhase5TagResolve != nil {
			e.afterPhase5TagResolve(ctx)
		}

		res, insertErr := e.insertRow(ctx, tx, activitySpec, prepared, rowIDMap, oldID, input.TargetUserID, insertCols, geometryCols, targetCols)

		if res == failed {
			tx.Rollback(ctx) //nolint:errcheck
			errMsg := ""
			if insertErr != nil {
				errMsg = insertErr.Error()
			}
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    5,
				Table:    "activities",
				RowIndex: i,
				OldID:    oldID,
				Error:    errMsg,
			})
			i++
			continue
		}

		if err := tx.Commit(ctx); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: commit: %w", i, err)
		}

		if shouldCommitRowState(activitySpec, res) {
			idMap.MergeFrom(rowIDMap)
			if len(localDeferred) > 0 {
				*deferredFKs = append(*deferredFKs, localDeferred...)
			}
		}

		switch res {
		case inserted:
			result.EntitiesImported++
			activityCount++
			result.gear.recordActivity(prepared, idMap)
			if exportMigration <= legacyTagMembershipsMaxMigration {
				if id, ok := stringVal(prepared["id"]); ok && id != "" {
					result.legacyTagActivityIDs = append(result.legacyTagActivityIDs, id)
				}
			}
			result.recordClearedRefs(activitySpec.Name, localCleared)
		case skipped:
			result.EntitiesSkipped++
		case skippedWithWarning:
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("table activities row %d: skipped (FK target missing)", i))
		}

		// Progress every 50 activities.
		if input.OnProgress != nil && (i+1)%50 == 0 {
			input.OnProgress(ProgressEvent{
				Phase:            5,
				PhaseName:        "activities",
				Table:            "activities",
				EntitiesImported: result.EntitiesImported,
				EntitiesSkipped:  result.EntitiesSkipped,
				EntitiesFailed:   result.EntitiesFailed,
				FilesImported:    result.FilesImported,
				BytesImported:    result.BytesImported,
			})
		}
		i++
	}

	if activitiesWithMissingFile > 0 {
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("%d activities reference files not found in the export — sensor data (streams) cannot be reconstructed", activitiesWithMissingFile))
	}
	result.flushClearedRefWarnings()

	return activityCount, nil
}

// finishRestoredGear fills legacy assignments and releases known empty
// activities. Primary assignment writes release their source via trigger.
func (e *Engine) finishRestoredGear(ctx context.Context, userID string, restored *restoredGear) error {
	empty := restored.knownEmpty()
	if len(restored.legacy) == 0 && len(empty) == 0 {
		return nil
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("backfill legacy aga: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("backfill legacy aga: set RLS context: %w", err)
	}

	for activityID, gearID := range restored.legacy {
		// Bind aga.user_id and assert via the activities/gear FK that they
		// actually belong to userID — the user_match trigger does the deep
		// check; this guard pre-rejects orphan keys early with a clean message.
		_, err := tx.Exec(ctx, `
			INSERT INTO activity_gear_assignments
				(id, user_id, activity_id, gear_id, role_key, source, quantity)
			SELECT gen_random_uuid(), $1::uuid, a.id, g.id, 'primary', 'legacy', 1
			FROM activities a
			JOIN gear g ON g.id = $3::uuid AND g.user_id = $1::uuid
			WHERE a.id = $2::uuid AND a.user_id = $1::uuid
			ON CONFLICT (activity_id) WHERE role_key = 'primary' DO NOTHING
		`, userID, activityID, gearID)
		if err != nil {
			return fmt.Errorf("backfill legacy aga (act=%s gear=%s): %w", activityID, gearID, err)
		}
	}

	if len(empty) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE activities SET rule_unavailable_sources=array_remove(rule_unavailable_sources,'gear')
			WHERE user_id=$1 AND id=ANY($2::uuid[]) AND 'gear'=ANY(rule_unavailable_sources)
		`, userID, empty); err != nil {
			return fmt.Errorf("confirm empty gear assignments: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("restore gear: commit: %w", err)
	}
	return nil
}

// runPhase5b resolves deferred FK columns collected during earlier phases.
// All updates are wrapped in a single transaction for atomicity.
func (e *Engine) runPhase5b(ctx context.Context, userID string, idMap *IDMap, deferredFKs []deferredFK) error {
	if len(deferredFKs) == 0 {
		return nil
	}

	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("phase5b begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("phase5b set RLS context: %w", err)
	}

	var groupIDs, unresolvedGroupIDs []string
	for _, dfk := range deferredFKs {
		isGroupPrimary := dfk.table == "recording_groups" && dfk.column == "primary_activity_id"
		if isGroupPrimary {
			groupIDs = append(groupIDs, dfk.rowID)
		}
		newValue, ok := idMap.GetIfExists(dfk.oldValue)
		if !ok {
			// Target was never imported — leave NULL.
			if isGroupPrimary {
				unresolvedGroupIDs = append(unresolvedGroupIDs, dfk.rowID)
			}
			continue
		}
		query := fmt.Sprintf(
			"UPDATE %s SET %s = $1 WHERE id = $2",
			pgx.Identifier{dfk.table}.Sanitize(),
			pgx.Identifier{dfk.column}.Sanitize(),
		)
		if _, err := tx.Exec(ctx, query, newValue, dfk.rowID); err != nil {
			return fmt.Errorf("phase5b deferred FK %s.%s row %s: %w", dfk.table, dfk.column, dfk.rowID, err)
		}
	}

	if err := settleImportedRecordingGroupPrimariesTx(ctx, tx, groupIDs, unresolvedGroupIDs); err != nil {
		return fmt.Errorf("phase5b: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("phase5b commit: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// import_log
// ---------------------------------------------------------------------------

// writeImportLog inserts a summary entry into import_log.
func (e *Engine) writeImportLog(
	ctx context.Context,
	userID string,
	result *ImportResult,
	manifest *Manifest,
	start time.Time,
) error {
	durationMs := int(time.Since(start).Milliseconds())

	meta, err := json.Marshal(map[string]any{
		"entities_imported": result.EntitiesImported,
		"entities_skipped":  result.EntitiesSkipped,
		"entities_failed":   result.EntitiesFailed,
		"files_imported":    result.FilesImported,
		"bytes_imported":    result.BytesImported,
		"phases_completed":  result.PhasesCompleted,
		"export_migration":  manifest.SchemaMigration,
		"skadia_version":    manifest.SkadiaVersion,
	})
	if err != nil {
		return fmt.Errorf("marshal import log metadata: %w", err)
	}

	status := "completed"
	if result.EntitiesFailed > 0 {
		status = "error"
	}

	id := uuid.New().String()
	_, err = e.DB.Exec(ctx, `
		INSERT INTO import_log
			(id, user_id, source_platform, filename, status, duration_ms, metadata, import_type)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, id, userID, "gdpr_import", "gdpr_export.zip", status, durationMs, meta, model.ImportTypeArchive)
	return err
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// groupByPhase groups tableSpecs by their Phase field.
func groupByPhase(tables []tableSpec) map[int][]tableSpec {
	result := make(map[int][]tableSpec)
	for _, spec := range tables {
		if spec.Skip {
			continue
		}
		result[spec.Phase] = append(result[spec.Phase], spec)
	}
	return result
}

// findSpec returns the tableSpec with the given name from the list.
// Returns a zero-value tableSpec if not found.
func findSpec(name string, tables []tableSpec) tableSpec {
	for _, spec := range tables {
		if spec.Name == name {
			return spec
		}
	}
	return tableSpec{}
}
