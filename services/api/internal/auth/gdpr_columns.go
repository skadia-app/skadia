package auth

import (
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// exportWithoutRouteKeys names JSON columns with stored tool data, which can
// contain the short-lived keys of places and route previews. The export
// keeps the data and leaves out the keys.
var exportWithoutRouteKeys = map[string][]string{
	"chat_messages": {"tool_calls", "metadata"},
}

func removeRouteKeys(table string, row map[string]any) {
	for _, column := range exportWithoutRouteKeys[table] {
		if raw, ok := row[column].(json.RawMessage); ok {
			row[column] = model.WithoutRouteKeys(raw)
		}
	}
}

// ExportDenyColumns lists security-sensitive columns that must NEVER appear
// in a GDPR export. All other columns are exported automatically via SELECT *.
//
// Usually for tables in Export/External category (GDPRRegistry). System-category
// tables are never exported, but may still be listed here as defense-in-depth
// for especially sensitive columns. The registry controls which tables are
// exported; the deny-list controls which columns within those tables are
// suppressed.
//
// When adding a security-sensitive column to an Export/External table,
// add it here. The gdpr_registry_test.go verifies these columns exist.
//
// NOTE: The old S3/storage columns (s3_key, s3_bucket, s3_key_thumb, etc.)
// were dropped in migration 000236. No deny-list entry needed.
//
// NOTE: TOTP/2FA is not yet implemented. When totp_secret and recovery_codes
// are introduced, add them back here.
var ExportDenyColumns = map[string][]string{
	// Old request receipts are meaningful only on their original installation.
	"workshop_requests": {"body_hash", "digest", "result"},
	// Scheduling state of the background job on this installation.
	"workshop_takeover_checks": {"details", "checked_revision", "attempts", "next_attempt_at", "last_error", "skips", "skipped_until", "admin_notified_at"},
	// session_generation belongs to the sign-in of this installation.
	// system_artifacts_version and fusion_* cache columns are internal pipeline
	// metadata (not PII) — exposing them in GDPR exports would leak internal
	// server state with no value to the user.
	"users": {
		"password_hash",
		"session_generation",
		"system_artifacts_version",
		"fusion_invalidation_seq",
		"fusion_computed_seq",
		"fusion_invalidated_at",
	},
	// Only the individual counting areas describe the current settings.
	"activities":             {"exclude_from_stats", "rule_pending_gear_ids", "rule_unavailable_sources", "rule_gear_handoff_until"},
	"automation_rules":       {"gear_delivery_digest", "version"},
	"agent_audit_log":        {"args", "result_detail"},
	"agent_import_origins":   {"attempt_id", "file_id"}, // state of the running import on this installation
	"agent_confirmations":    {"args", "metadata"},
	"agent_operations":       {"request", "preview", "preview_hash", "has_request", "fingerprint"},
	"agent_route_references": {"id", "payload"},
	"object_access_grants":   {"link_token_hash"},
	"user_api_keys":          {"key_hash"},
	"tags":                   {"activity_count"}, // not maintained, the number is calculated
	"user_map_layers":        {"auth_secret_enc"},
	// Terminal embedding markers bind a source server's work attempt and
	// registry revision; portable photo and embedding data are still exported.
	"activity_photos": {"clip_embedding_error", "clip_embedding_error_file_id", "clip_embedding_error_file_updated_at"},
	// When the background job of this installation calculates the meters of a
	// ride. Without it a restored ride starts as due.
	"activity_lift_candidates": {"meters_due_at"},
	// Engine bookkeeping that refers to server-side state (runs, admins,
	// built-in keys) rather than to what the user configured.
	"task_schedules": {"requested_by", "last_job_id", "pending_event", "builtin_key", "retired", "last_rule_triggered_at", "disabled_run_requested_at"},
	// The deciding admin is another user of the source server.
	"geo_area_requests": {"decided_by"},
}
