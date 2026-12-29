package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// EngineConfig holds configuration for the import engine.
type EngineConfig struct {
	StorageBackend  string
	LibraryBasePath string
	MaxStorageBytes int64
}

// Engine orchestrates the GDPR data import.
type Engine struct {
	Accounts      *dbaccount.Switch
	DB            *pgxpool.Pool
	ShadowFS      shadowfs.ShadowFS
	SettingsStore *settings.SettingsStore
	Config        EngineConfig

	// MapLayerProxyTarget decides which servers map layers of the account may
	// load tiles from through the Skadia server; nil: none.
	MapLayerProxyTarget model.ProxyTargetCheck

	// lookupLayerHost resolves map layer hosts; nil means the system
	// resolver. Tests replace it.
	lookupLayerHost model.HostLookup

	// afterPhase5TagResolve is an optional test hook invoked inside the Phase 5
	// activity transaction immediately after live tag-name resolution and before
	// inserting the activity row.
	afterPhase5TagResolve func(ctx context.Context)
}

// ImportInput describes a single import run.
type ImportInput struct {
	Source           Source
	TargetUserID     string
	OnProgress       func(ProgressEvent)
	ActivityImported func() // called after each committed activity insert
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
	var currentMigration int64
	if e.Accounts.Enabled() {
		currentMigration, err = migrate.ReadSchemaVersion(ctx, e.DB)
	} else {
		currentMigration, err = migrate.CurrentVersion(ctx, e.DB)
	}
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

	archive, err := openWorkshopArchive(input.Source, manifest)
	if err == nil {
		err = validateConversionOrigins(archive)
	}
	if err != nil {
		return nil, fmt.Errorf("workshop origins: %w", err)
	}
	workshopPlan, err := e.prepareWorkshopTarget(ctx, input, archive)
	if err != nil {
		return nil, fmt.Errorf("RunImport: workshop: %w", err)
	}
	result.workshop = workshopPlan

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
		result.warnFailure("the files of the export were not imported completely", err)
		return result, fmt.Errorf("RunImport phase 0 (files): %w", err)
	}
	result.PhasesCompleted = 1

	// Phase 1: profile
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 1, PhaseName: "profile", PhasesTotal: totalPhases, Message: "Updating profile..."})
	}
	result.restoredMapViewport, err = e.runPhase1(ctx, input, manifest, result)
	if err != nil {
		return result, fmt.Errorf("RunImport phase 1: %w", err)
	}
	result.PhasesCompleted = 2

	result.gear = newRestoredGear(manifest)
	defer func() { result.gear = nil }()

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
		if phase == 2 {
			if err := e.restoreMapViewportLayer(ctx, input.TargetUserID, result.restoredMapViewport); err != nil {
				return result, fmt.Errorf("RunImport phase 2 (map view): %w", err)
			}
			if err := convertLegacyChatPreferences(ctx, e.DB, input.Source, input.TargetUserID, result); err != nil {
				return result, fmt.Errorf("RunImport phase 2 (chat settings): %w", err)
			}
		}
		result.PhasesCompleted++
	}

	// Phase 5: Activities — per-activity TX (WAL safety, parent_id self-FK).
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 5, PhasesTotal: totalPhases, Message: "Importing activities..."})
	}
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
	if err := database.DropAssignedGearRemovalsTx(ctx, e.DB, input.TargetUserID, "", ""); err != nil {
		return result, fmt.Errorf("RunImport phase 6c (removed gear): %w", err)
	}
	// Phase 6d: legacy correction flags of an archive from before value
	// decisions become decisions (no-op for newer archives).
	if err := convertLegacyValueSources(ctx, e.DB, input.TargetUserID, manifest.SchemaMigration); err != nil {
		return result, fmt.Errorf("RunImport phase 6d (legacy value sources): %w", err)
	}
	result.PhasesCompleted++

	// Phase 6b: v_old_fusion backwards-compat — derive fusion memberships from
	// legacy fusion_sources JSONB when no activity_fusion_memberships.json was
	// present in the export.
	// This is a no-op for v_new (memberships file present) and v_regular exports.
	if err := RunLegacyFusionMembershipsIfNeeded(ctx, e.DB, input.Source, idMap, input.TargetUserID, manifest.SchemaMigration); err != nil {
		// Non-fatal: log + warn, do not abort the whole import.
		result.warnFailure("legacy fusion memberships derivation", err)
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
	if err := e.runPhase5b(ctx, input.TargetUserID, idMap, deferredFKs, result); err != nil {
		return result, fmt.Errorf("RunImport phase 8 (deferred FKs): %w", err)
	}
	if err := e.restoreActivityOriginalOwners(ctx, input.TargetUserID, fileIndex, idMap); err != nil {
		return result, fmt.Errorf("RunImport phase 8 (activity original owners): %w", err)
	}
	result.PhasesCompleted++

	// Phase 9: Remap and validate rule JSON before writing imported rules.
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 9, PhasesTotal: totalPhases, Message: "Remapping JSONB references..."})
	}
	if err := e.runSingleTXPhase(ctx, 9, byPhase[9], input, idMap, schemaMap, manifest.SchemaMigration, result, &deferredFKs); err != nil {
		return result, fmt.Errorf("RunImport phase 9 (JSONB remap): %w", err)
	}
	// The journal restores in its own transaction, as a whole or not at
	// all. A journal the restore cannot complete leaves the restored
	// equipment to switch like an archive from before the workshop history,
	// and the workshop review says why.
	journalErr := e.restoreWorkshopJournal(ctx, input, archive, idMap, result)
	if journalErr != nil && (ctx.Err() != nil || database.IsTransientDBError(journalErr)) {
		return result, fmt.Errorf("restore workshop: %w", journalErr)
	}
	if err := e.finishWorkshopRestore(ctx, input.TargetUserID, workshopPlan, journalErr, result); err != nil {
		return result, fmt.Errorf("restore workshop: %w", err)
	}
	if err := e.dropUnusedDocumentFiles(ctx, archive, idMap, input.TargetUserID, result); err != nil {
		result.warnFailure("unused document files not removed", err)
	}
	if err := refreshImportedTargetObjectState(ctx, e.DB, input.TargetUserID); err != nil {
		return result, fmt.Errorf("RunImport phase 9 (target object state): %w", err)
	}
	result.PhasesCompleted++

	// Phase 10: Enrichment.
	if input.OnProgress != nil {
		input.OnProgress(ProgressEvent{Phase: 10, PhasesTotal: totalPhases, Message: "Triggering enrichment..."})
	}
	if err := e.restoreSplitStreams(ctx, input.TargetUserID, idMap, result); err != nil {
		return result, fmt.Errorf("restore split recordings: %w", err)
	}
	e.triggerRecalculations(ctx, input.TargetUserID, activityCount, idMap, result)
	result.PhasesCompleted++

	// ── 9. Write import_log entry ────────────────────────────────────────────
	if err := e.writeImportLog(ctx, input.TargetUserID, result, manifest, start); err != nil {
		// Non-fatal.
		result.warnFailure("entry in the import history not written", err)
	}

	// ── 10. Result ────────────────────────────────────────────────────────────
	result.Duration = time.Since(start)
	return result, nil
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
