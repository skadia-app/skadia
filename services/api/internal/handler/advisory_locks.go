// services/api/internal/handler/advisory_locks.go
package handler

// Advisory-Lock-Keys (int64) used across Skadia. Centralized here as a
// registry to document all existing keys and prevent value collisions.
//
// Convention:
//   - Fixed constants (global serialization) are listed here with their value.
//   - Per-entity keys (derived at runtime from userID, regionID, etc.) are
//     listed as "derived" with their derivation formula — actual const definitions
//     remain in their packages.
//
// When adding a new FIXED key, choose a value from a DIFFERENT numeric range
// than existing entries (e.g. derive from a bit-shift of a hash of the lock
// name, or manually pick a distinct constant).
//
// Advisory-Lock-Key Registry (R2 LOW #10)
//
//	Location                                    | Key / Derivation                           | Purpose
//	────────────────────────────────────────────────────────────────────────────────────────────────────────────
//	handler/advisory_locks.go                   | bulkRenameAdvisoryLockKey (fixed constant) | serializes global admin bulk-rename runs
//	handler/shadowfs_settings.go                | derived: dbutil.AdvisoryLockKey(userID+":"+fileType)    | per-user/type rename run (renameRunLockKey); session-level on a connection of its own
//	handler/commute_rule.go                     | derived: dbutil.AdvisoryLockKey(userID+"_commute_rule") | per-user commute rule update
//	handler/developer_field_reimport.go         | database.LockDeveloperFieldReimport (fixed constant) | one API instance at a time runs the one-off developer field reimport
//	automation/system_artifacts.go              | sweepAdvisoryLockKey (fixed constant, 0x5c46c1f770b0) | one API instance at a time runs the sweep of system artifacts at startup
//	database/recording_group_join.go (TryFusionLockTx) | derived: dbutil.AdvisoryLockKey("fusion:"+userID) | per-user serialization of fusion merge, revert and recording group changes
//	handler/media_limits.go                      | derived: hashtextextended("activity_photo_limit:"+userID+":"+activityID, 0) | per-activity media-count limit
//	handler/media_limits.go                      | derived: hashtextextended("route_photo_limit:"+userID+":"+routeID, 0)       | per-route media-count limit
//	handler/library_dir_validation.go           | derived: dbutil.AdvisoryLockKey("shadowfs:library-names") | global serialization of library directory assignments (tx-scoped)
//	shadowfs/purge.go                           | derived: dbutil.AdvisoryLockKey("shadowfs:"+userID)      | per-user purge of all files (session-level; its statements on user_files run on the locked connection)
//	shadowfs/relocate.go                        | derived: dbutil.AdvisoryLockKey("shadowfs:register:"+userID) | per-user registration of edits and files with a quota or stored once per content, moves of local files and clean-up after failed ones (tx-scoped)
//	database/best_efforts.go                    | derived: dbutil.AdvisoryLockKey("best_effort:"+userID)   | per-user best-effort computation
//	database/workshop_takeover.go (HoldWorkshopRestore) | derived: hashtextextended('workshop_restore:'||userID, 0) | mark of a restore without a job row, read by the automatic workshop takeover (session-level; the server computes the key)
//	database/lift_detection_db.go (TryLiftLock) | derived: 0x4C494654<<32 | fnv32a(activityID)             | per-activity lift enrichment run and insert of a single lift candidate
//	database/stream_rewrite.go                  | derived: hashtextextended('activity_postprocess:'||id, 0) | per-activity postprocess / fusion cleanup / delete serialization (outer)
//	database/stream_rewrite.go                  | derived: hashtextextended('activity_streams:'||id, 0)     | per-activity stream rewrite / delete serialization (inner, tx-scoped)
//	database/gdpr_lock.go (userPurgeLockKey)    | derived: hashtextextended('gdpr_purge:'||userID, 0)      | per-user GDPR purge (exclusive), hotfolder setup, file claims and import runs of external programs (shared), session-level. External writes take it shared per transaction (TrySharePurgeLockTx)
//	database/agent_import_attempts.go           | derived: hashtextextended('agent_import_origins:'||userID, 0) | per-user changes of imports of external programs (tx-scoped; after the multisport lock, before the workshop, tags, activities and the GPX lock). Receipts are decided and uploaded documents that will be evaluated are stored under it
//	database/agent_import_attempts.go           | derived: hashtextextended('agent_import_run:'||userID, 0)     | one run per user processes these imports (session-level; decides on the locked connection)
//	database/map_layers_db.go                   | derived: hashtextextended('user_map_layers:'||userID, 0) | per-user limit of own map layers
//	osm/pipeline.go                             | derived: int64(fnv32a(regionID))           | per-OSM-region import serialization
//	osm/country_boundary_index.go               | CountryBoundaryIndexLockKey (fixed constant, see database.LockCountryBoundaryIndex) | country boundary index build
//	osm/required_indexes.go                     | OSMRequiredIndexesLockKey (fixed constant, see database.LockOSMRequiredIndexes) | required OSM index maintenance
//	reencrypt/reencrypt.go                      | reencrypt.LockKey, derived: dbutil.AdvisoryLockKey("reencrypt credentials") | one process at a time stores the credentials again with its key (session-level; runs on the locked connection)
//	migrate/migrate.go                          | dbutil.SchemaMigrationsLockKey (fixed constant, see database.LockSchemaMigrations) | one process at a time applies migrations; session-level, migrations run on the locked connection; the start check of a server with bound connections (migrate/start_check.go) holds it shared
//	pmc/service.go                              | derived: pmcLockBase ^ int64(fnv32a(userID)); pmcLockBase = 0x504D4343 | per-user PMC recalculation
//
// Note: dbutil.AdvisoryLockKey uses FNV-64a.
// The PMC key uses FNV-32a XOR'd with a base constant to place it in a distinct numeric range.
const (
	bulkRenameAdvisoryLockKey int64 = 0x1E_BB6A_CA0FE_BA5E1
)
