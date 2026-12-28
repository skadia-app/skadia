package automation

// Phase 4b.A — System-Artefakt-Architektur entkoppeln.
//
// This file is the single source of truth for system tags + automation rules
// that every user must have. Adding a new system tag or system rule is now a
// single-file Go change here (plus a SystemArtifactsVersion bump) instead of
// a SQL migration.
//
// The previous design — inline INSERTs in tags_db.SeedSystemDefaults plus an
// SQL CHECK whitelist on automation_rules.system_type — required a new
// migration for every system_type addition (000176, 000220, 000260, 000261,
// 000268, 000288 — all just to expand the whitelist or seed a row). The CHECK
// constraint was dropped in migration 000356_drop_system_type_check_for_code_validation;
// validation is now done in IsValidSystemType below.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// SystemTagSpec describes a system tag that should exist for every user.
//
// All system tags are inserted with category='system', is_system=true,
// is_auto=false. is_auto=false is intentional: tags are managed by automation
// rules (or DB triggers for the *_sync rules), not by the legacy autotag engine.
type SystemTagSpec struct {
	Name           string
	Code           string
	Color          string
	TextColor      string
	Description    string
	DisplayKey     string
	DescriptionKey string
}

// SystemRuleSpec describes the automation rule that pairs with a SystemTagSpec.
// Conditions are stored as JSON-strings to keep the spec declarative.
//
// Action params support a single template token "{{TAG_ID}}" which is resolved
// to the per-user tag UUID at insert time (see EnsureSystemArtifacts).
type SystemRuleSpec struct {
	TagName        string // matches a SystemTagSpec.Name (default rule name)
	TagCode        string // matches a SystemTagSpec.Code (stable system_code)
	SystemType     string // unique per (user_id, is_system=true)
	LabelKey       string
	DescriptionKey string
	Priority       int              // negative = system priority band
	Conditions     string           // JSON array, may be "[]"
	Actions        []map[string]any // serialised at insert time; tag_id resolved per user
	TriggerEvent   string           // MUST be one of the chk_trigger_event whitelist:
	// "on_import", "on_enrichment_complete", "on_manual_apply"
	// (CHECK enforced by migration 000267).
}

// SystemTags is the single source of truth for all system tags.
// Adding a new system tag is a one-line append here.
//
// Order matches the historical order from tags_db.SeedSystemDefaults so the
// behavioural diff in Phase 4b.A is zero (verified by tags_db_test.go).
var SystemTags = []SystemTagSpec{
	{Name: "Rundtour", Code: "round_trip", Color: "#10B981", TextColor: "#1a1a1a",
		Description: "Automatisch bei Aktivitaeten die als Rundtour erkannt wurden (Sync mit is_round_trip)",
		DisplayKey:  "tags.system.round_trip.label", DescriptionKey: "tags.system.round_trip.description"},
	{Name: "E-Bike", Code: "is_electric", Color: "#16A34A", TextColor: "#FFFFFF",
		Description: "Automatisch bei E-Bike-Aktivitäten (Sync mit is_electric)",
		DisplayKey:  "tags.system.is_electric.label", DescriptionKey: "tags.system.is_electric.description"},
	{Name: "Pendeln", Code: "is_commute", Color: "#6B7280", TextColor: "#FFFFFF",
		Description: "Automatisch bei Pendel-Aktivitäten (Sync mit is_commute)",
		DisplayKey:  "tags.system.is_commute.label", DescriptionKey: "tags.system.is_commute.description"},
	{Name: "Indoor", Code: "is_indoor", Color: "#3B82F6", TextColor: "#FFFFFF",
		Description: "Automatisch bei Indoor-Aktivitäten (Sync mit is_indoor)",
		DisplayKey:  "tags.system.is_indoor.label", DescriptionKey: "tags.system.is_indoor.description"},
	{Name: "virtuell", Code: "is_virtual", Color: "#8B5CF6", TextColor: "#FFFFFF",
		Description: "Automatisch bei virtuellen Aktivitäten (Sync mit is_virtual)",
		DisplayKey:  "tags.system.is_virtual.label", DescriptionKey: "tags.system.is_virtual.description"},
	{Name: "Frost", Code: "frost", Color: "#38BDF8", TextColor: "#0C4A6E",
		Description: "Automatisch ab einer Tiefsttemperatur von 0 °C oder weniger laut Wetterdaten oder ersatzweise Gerätesensor",
		DisplayKey:  "tags.system.frost.label", DescriptionKey: "tags.system.frost.description"},
	{Name: "Nacht", Code: "nacht", Color: "#1E293B", TextColor: "#E2E8F0",
		Description: "Automatisch, wenn die Aktivität eine Lichtphase mit einem Sonnenstand von −6° oder tiefer berührt. Maßgeblich sind Starttag und Startort.",
		DisplayKey:  "tags.system.nacht.label", DescriptionKey: "tags.system.nacht.description"},
	// Phase 4b.B.1 — Lift tag for activities with detected lift rides
	// (Method A: OSM-matched, auto-confirmed; Method B: heuristic, gated
	// by user confirm via the lift-candidate UI).
	{Name: "Lift", Code: "lift", Color: "#6366F1", TextColor: "#FFFFFF",
		Description: "Automatisch bei Aktivitäten mit erkannten Liftfahrten",
		DisplayKey:  "tags.system.lift.label", DescriptionKey: "tags.system.lift.description"},
	{Name: "Wettkampf", Code: "race", Color: "#DC2626", TextColor: "#FFFFFF",
		Description: "Automatisch bei Wettkampf-Aktivitäten",
		DisplayKey:  "tags.system.race.label", DescriptionKey: "tags.system.race.description"},
	{Name: "manuell", Code: "manual_entry", Color: "#6B7280", TextColor: "#FFFFFF",
		Description: "Manuell erstellte Aktivität",
		DisplayKey:  "tags.system.manual_entry.label", DescriptionKey: "tags.system.manual_entry.description"},
}

// WeatherTagSpecs lists the weather system tags and their localization keys.
var WeatherTagSpecs = []SystemTagSpec{
	{Name: "sonnig", Code: "weather_sunny", Color: "#FCD34D", TextColor: "#1a1a1a",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_sunny.label", DescriptionKey: "tags.system.weather_sunny.description"},
	{Name: "bewölkt", Code: "weather_cloudy", Color: "#9CA3AF", TextColor: "#1a1a1a",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_cloudy.label", DescriptionKey: "tags.system.weather_cloudy.description"},
	{Name: "Regen", Code: "weather_rain", Color: "#3B82F6", TextColor: "#FFFFFF",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_rain.label", DescriptionKey: "tags.system.weather_rain.description"},
	{Name: "Schnee", Code: "weather_snow", Color: "#F3F4F6", TextColor: "#1a1a1a",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_snow.label", DescriptionKey: "tags.system.weather_snow.description"},
	{Name: "Nebel", Code: "weather_fog", Color: "#D1D5DB", TextColor: "#1a1a1a",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_fog.label", DescriptionKey: "tags.system.weather_fog.description"},
	{Name: "Gewitter", Code: "weather_thunderstorm", Color: "#7C3AED", TextColor: "#FFFFFF",
		Description: "Automatisch erkannt aus Wetterdaten",
		DisplayKey:  "tags.system.weather_thunderstorm.label", DescriptionKey: "tags.system.weather_thunderstorm.description"},
}

// SystemTagDisplayKeysByCode returns localization keys for any system or weather tag code.
func SystemTagDisplayKeysByCode(code string) (displayKey, descriptionKey string, ok bool) {
	for _, t := range SystemTags {
		if t.Code == code {
			return t.DisplayKey, t.DescriptionKey, true
		}
	}
	for _, t := range WeatherTagSpecs {
		if t.Code == code {
			return t.DisplayKey, t.DescriptionKey, true
		}
	}
	return "", "", false
}

// SystemRules is the matching automation-rule list. Empty conditions/actions =
// fully managed by DB trigger or import pipeline (electric_sync, indoor_sync,
// virtual_sync).
//
// Intentional split: the "Pendeln" SystemTag is default-seeded for every user
// (above), but the matching "commute_auto" SystemRule is NOT in this list —
// it is created on-demand by handler/commute_rule.go when a user enables
// commute detection. Default-seeding the rule would waste a row for every
// user who never enables commute detection. See OnDemandSystemTypes below for
// the validation hook that keeps commute_auto in the IsValidSystemType
// whitelist.
//
// User-edit preservation contract: EnsureSystemArtifacts uses
// ON CONFLICT (user_id, system_type) WHERE is_system=true DO NOTHING, so
// changing a SystemRuleSpec field (priority/conditions/actions) only affects
// NEW users who haven't been seeded yet. Existing users keep whatever's in
// their row — both their is_active toggle (intentional preservation) AND any
// spec field that was updated since they were seeded (unintentional staleness).
// If a future spec change MUST reach existing users it requires a separate
// one-shot UPDATE migration; the version-bump mechanism alone won't propagate
// it. Trade-off accepted because it's the only way to preserve user
// customisations without dirty-bit tracking.
//
// Frost and lift detection depend on values available after enrichment.
// Other system rules use the import trigger.
var SystemRules = []SystemRuleSpec{
	{TagName: "Rundtour", TagCode: "round_trip", SystemType: "round_trip", LabelKey: "automation.system_rules.round_trip.label", DescriptionKey: "automation.system_rules.round_trip.description", Priority: -99,
		Conditions: `[{"field":"start_end_distance_m","op":"lte","value":200}]`,
		Actions: []map[string]any{
			{"action": "add_tag", "params": map[string]any{"tag_id": "{{TAG_ID}}"}},
			{"action": "set_field", "params": map[string]any{"field": "is_round_trip", "value": true}},
		},
		TriggerEvent: "on_import"},
	{TagName: "E-Bike", TagCode: "is_electric", SystemType: "electric_sync", LabelKey: "automation.system_rules.electric_sync.label", DescriptionKey: "automation.system_rules.electric_sync.description", Priority: -100,
		Conditions: `[]`, Actions: []map[string]any{}, TriggerEvent: "on_import"},
	{TagName: "Indoor", TagCode: "is_indoor", SystemType: "indoor_sync", LabelKey: "automation.system_rules.indoor_sync.label", DescriptionKey: "automation.system_rules.indoor_sync.description", Priority: -100,
		Conditions: `[]`, Actions: []map[string]any{}, TriggerEvent: "on_import"},
	{TagName: "virtuell", TagCode: "is_virtual", SystemType: "virtual_sync", LabelKey: "automation.system_rules.virtual_sync.label", DescriptionKey: "automation.system_rules.virtual_sync.description", Priority: -100,
		Conditions: `[]`, Actions: []map[string]any{}, TriggerEvent: "on_import"},
	{TagName: "Frost", TagCode: "frost", SystemType: "frost", LabelKey: "automation.system_rules.frost.label", DescriptionKey: "automation.system_rules.frost.description", Priority: -98,
		Conditions: `[{"field":"effective_min_temp_c","op":"lte","value":0}]`,
		Actions: []map[string]any{
			{"action": "add_tag", "params": map[string]any{"tag_id": "{{TAG_ID}}"}},
		},
		TriggerEvent: "on_enrichment_complete"},
	{TagName: "Nacht", TagCode: "nacht", SystemType: "nacht", LabelKey: "automation.system_rules.nacht.label", DescriptionKey: "automation.system_rules.nacht.description", Priority: -97,
		Conditions: `[{"field":"time_of_day","op":"contains","value":["nacht","astronomische-daemmerung","nautische-daemmerung"]}]`,
		Actions: []map[string]any{
			{"action": "add_tag", "params": map[string]any{"tag_id": "{{TAG_ID}}"}},
		},
		TriggerEvent: "on_import"},
	// Phase 4b.B.1 — lift_detected. Trigger 'on_enrichment_complete' because
	// lift_count is populated during enrichment, not at import. Re-fired by
	// handler/lift_candidates.go after recomputeLiftStats so heuristic
	// (Method B) confirms also reach the rule (Phase 4b.B.4).
	{TagName: "Lift", TagCode: "lift", SystemType: "lift_detected", LabelKey: "automation.system_rules.lift_detected.label", DescriptionKey: "automation.system_rules.lift_detected.description", Priority: -96,
		Conditions: `[{"field":"has_lift","op":"eq","value":true}]`,
		Actions: []map[string]any{
			{"action": "add_tag", "params": map[string]any{"tag_id": "{{TAG_ID}}"}},
		},
		TriggerEvent: "on_enrichment_complete"},
}

// SystemArtifactsVersion gates the EnsureSystemArtifactsForAllUsers sweep.
// Increment by +1 whenever SystemTags or SystemRules changes. Users whose
// users.system_artifacts_version equals this value are skipped on subsequent
// sweeps — O(changed users) rather than O(all users) per pod start.
//
// Numbering policy: monotonically increasing integer.
//   - Version 1 = the initial snapshot (7 system tags + 6 default-seeded rules,
//     Phase 4b.A).
//   - Version 2 = adds the "Lift" SystemTag + lift_detected SystemRule
//     (Phase 4b.B). Bumping is REQUIRED — otherwise the startup sweep would
//     skip every existing user and only freshly-registered users would receive
//     the new artefact.
//
// Future PRs that add or alter a spec MUST bump this constant in the same
// commit that changes the spec list.
//   - Version 3 = adds "Wettkampf" (race) and "manuell" (manual_entry) SystemTags
//     and moves system tag seeding onto stable system_code identity.
//   - Version 4 = uses the effective minimum temperature and light periods.
const SystemArtifactsVersion = 4

// sweepAdvisoryLockKey serialises EnsureSystemArtifactsForAllUsers across
// multiple API instances via pg_try_advisory_lock. Today the deployment is
// single-compose, but the lock costs a single round-trip at pod start and
// makes the architecture safe for any future multi-instance setup — without
// the lock, N parallel instances would each run the sweep at once and
// trigger N×O(users) INSERTs.
//
// Value chosen as a random fixed int64; collision check via grep over
// services/api/internal/handler/advisory_locks.go at plan time.
const sweepAdvisoryLockKey int64 = 0x5c46c1f770b0 // "SCA L1FT" mnemonic

// IsValidSystemType replaces the SQL CHECK constraint that migration
// 000356_drop_system_type_check_for_code_validation dropped. Verified
// callsites that write automation_rules.system_type
// (grep at plan time, services/api/internal/):
//
//  1. system_artifacts.go::EnsureSystemArtifacts — iterates SystemRules whose
//     entries are validated by TestSystemTypeWhitelist_RejectsUnknown at
//     compile-test time, so the runtime check is belt-and-braces.
//  2. handler/commute_rule.go createCommuteRule + createCommuteRuleRaw —
//     the per-user "commute_auto" system rule is created on demand when
//     the user enables commute detection. Phase 4b.A.2.1b patches both
//     INSERTs to call IsValidSystemType("commute_auto") first; an invalid
//     result returns 500 with a logged invariant breach.
//
// The previous tags_db.go INSERT block (round_trip/electric_sync/indoor_sync/
// virtual_sync) is REPLACED by EnsureSystemArtifacts in Phase 4b.A.3.
func IsValidSystemType(s string) bool {
	for _, r := range SystemRules {
		if r.SystemType == s {
			return true
		}
	}
	return slices.Contains(OnDemandSystemTypes, s)
}

// OnDemandSystemTypes lists system_types that are NOT default-seeded by
// EnsureSystemArtifacts (they're created per-user on demand) but are still
// legitimate system_type values. Keeping this list separate from SystemRules
// makes the "default-seeded vs on-demand" distinction explicit instead of
// implicit.
var OnDemandSystemTypes = []string{"commute_auto"}

func SystemRuleDisplayKeysBySystemType(systemType string) (labelKey, descriptionKey string, ok bool) {
	for _, r := range SystemRules {
		if r.SystemType == systemType {
			return r.LabelKey, r.DescriptionKey, true
		}
	}
	if slices.Contains(OnDemandSystemTypes, systemType) {
		return "automation.system_rules." + systemType + ".label",
			"automation.system_rules." + systemType + ".description",
			true
	}
	return "", "", false
}

// SystemRuleSpecByType returns the canonical SystemRuleSpec for a default-seeded
// system rule type. On-demand types (commute_auto) and unknown types report
// ok == false.
func SystemRuleSpecByType(systemType string) (SystemRuleSpec, bool) {
	for _, r := range SystemRules {
		if r.SystemType == systemType {
			return r, true
		}
	}
	return SystemRuleSpec{}, false
}

// EnsureSystemArtifacts is idempotent. Safe to call multiple times per user.
// Respects user deactivation: never sets is_active back to true on existing
// rules. Runs unconditionally (no version gate) — the gate sits in the batch
// sweep, NOT here, because callers like the SeedSystemDefaults handler want
// the freshest snapshot regardless of stored version.
//
// On success the user's system_artifacts_version is bumped to
// SystemArtifactsVersion so subsequent sweeps skip the user.
func EnsureSystemArtifacts(ctx context.Context, db *database.DB, userID string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		return EnsureSystemArtifactsTx(ctx, tx, userID)
	})
}

// EnsureSystemArtifactsTx seeds system artifacts inside the caller-owned
// transaction. The caller controls commit/rollback, so user creation can keep
// required account state and system artifacts in one atomic boundary.
func EnsureSystemArtifactsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("lock system artifact lifecycle: %w", err)
	}
	if err := dbaccount.SetAccount(ctx, tx, userID); err != nil {
		return fmt.Errorf("set system artifact RLS context: %w", err)
	}
	for _, t := range SystemTags {
		if _, _, err := database.EnsureSystemTagTx(ctx, tx, userID, t.Code, t.Name, t.Color, t.TextColor, "system", t.Description); err != nil {
			return fmt.Errorf("ensure tag %s: %w", t.Code, err)
		}
	}
	for _, r := range SystemRules {
		tagID, _, err := database.GetSystemTagByCodeTx(ctx, tx, userID, r.TagCode)
		if err != nil {
			return fmt.Errorf("lookup tag %s for rule %s: %w", r.TagCode, r.SystemType, err)
		}
		// Resolve {{TAG_ID}} placeholders inside action params.
		actions := make([]map[string]any, len(r.Actions))
		for i, a := range r.Actions {
			cp := map[string]any{"action": a["action"]}
			if p, ok := a["params"].(map[string]any); ok {
				resolved := map[string]any{}
				for k, v := range p {
					if vs, ok := v.(string); ok && vs == "{{TAG_ID}}" {
						resolved[k] = tagID
					} else {
						resolved[k] = v
					}
				}
				cp["params"] = resolved
			}
			actions[i] = cp
		}
		actionsJSON, err := json.Marshal(actions)
		if err != nil {
			return fmt.Errorf("marshal actions for %s: %w", r.SystemType, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO automation_rules (
				user_id, name, is_system, system_type, is_active, priority,
				conditions, conditions_logic, actions, trigger_event
			)
			VALUES ($1, $2, true, $3, true, $4, $5::jsonb, 'and', $6::jsonb, $7)
			ON CONFLICT (user_id, system_type) WHERE is_system = true DO NOTHING`,
			userID, r.TagName, r.SystemType, r.Priority,
			r.Conditions, string(actionsJSON), r.TriggerEvent,
		); err != nil {
			return fmt.Errorf("ensure rule %s: %w", r.SystemType, err)
		}
	}
	if err := database.RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET system_artifacts_version = $1 WHERE id = $2`,
		SystemArtifactsVersion, userID,
	); err != nil {
		return fmt.Errorf("update system_artifacts_version: %w", err)
	}
	return nil
}

// EnsureSystemArtifactsForAllUsers backfills users whose stored version is
// below SystemArtifactsVersion. Designed for future multi-instance startup:
//
//   - pg_try_advisory_lock serialises the sweep across pods. If another pod
//     holds the lock, this call returns nil without work (the other pod will
//     finish for everyone).
//   - users.system_artifacts_version gates per-user work — only outdated
//     users are touched, even if SystemArtifactsVersion has bumped only for
//     some specs.
//   - paginated via BTree idx_users_system_artifacts_version, batch size 1000,
//     so memory footprint is bounded regardless of total user count.
//
// Per-user failures are logged (slog.Warn) but do not abort the sweep; the
// failed user's version stays below SystemArtifactsVersion so the next sweep
// retries them.
func EnsureSystemArtifactsForAllUsers(ctx context.Context, db *database.DB) error {
	ctx = dbaccount.System(ctx, dbaccount.Upkeep)
	lock, err := dbutil.TrySessionLock(ctx, db.Pool, sweepAdvisoryLockKey, "system artifacts sweep")
	if err != nil {
		return err
	}
	if lock == nil {
		slog.Info("system artifacts sweep skipped — another pod holds the advisory lock")
		return nil
	}
	defer lock.Unlock()

	var failed, processed int
	lastID := ""
	for {
		batch, err := staleArtifactUsers(ctx, db, lastID)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		n, err := seedArtifactBatch(ctx, batch, func(ctx context.Context, id string) error { return EnsureSystemArtifacts(ctx, db, id) })
		if err != nil {
			return err
		}
		failed += n
		processed += len(batch)
		lastID = batch[len(batch)-1]
	}
	level := slog.LevelInfo
	if failed > 0 {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "system artifacts sweep done", "processed", processed, "failed", failed)
	return nil
}

func seedArtifactBatch(ctx context.Context, users []string, ensure func(context.Context, string) error) (int, error) {
	failed := 0
	for _, uid := range users {
		if err := ctx.Err(); err != nil {
			return failed, err
		}
		err := ensure(dbaccount.As(ctx, uid), uid)
		if ctx.Err() != nil {
			return failed, ctx.Err()
		}
		if err != nil {
			// Leave the version unchanged so the next sweep retries this account.
			slog.Warn("ensure system artifacts failed (non-fatal)", "user_id", uid, "error", err)
			failed++
		}
	}
	return failed, nil
}

func staleArtifactUsers(ctx context.Context, db *database.DB, lastID string) ([]string, error) {
	const batchSize = 1000
	rows, err := db.Pool.Query(ctx, `
			SELECT id::text FROM users
			WHERE system_artifacts_version < $1
			  AND ($3::text = '' OR id > NULLIF($3::text,'')::uuid)
			ORDER BY id
			LIMIT $2`, SystemArtifactsVersion, batchSize, lastID)
	if err != nil {
		return nil, fmt.Errorf("query stale users: %w", err)
	}
	var batch []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan user id: %w", err)
		}
		batch = append(batch, uid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read stale users: %w", err)
	}
	return batch, nil
}
