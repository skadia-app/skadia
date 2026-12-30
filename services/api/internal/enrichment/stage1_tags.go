package enrichment

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func collectStage1AutoTags(data *model.ActivityData, fields map[string]any) ([]string, []stage1SystemTagIntent) {
	// Auto-tags we want to ensure are present on the activity, plus system-tag
	// intents resolved by system_code inside runStage1ModifierTagBlock. We
	// intentionally do NOT load the current tags array here and write it back —
	// that pattern has a read-modify-write race against parallel automation-rule
	// workers that also touch activities.tags. Instead we collect intents up
	// front, resolve live tag names and removal locks atomically inside the
	// helper tx, and merge them atomically in SQL via array || + unnest DISTINCT.
	var customAutoTags []string
	addCustomAutoTag := func(name string) {
		if slices.Contains(customAutoTags, name) {
			return
		}
		customAutoTags = append(customAutoTags, name)
	}

	var systemTagPlan []stage1SystemTagIntent

	// Sub-type to automatic tag conversion:
	// - cycling + commuting sub_type  → system tag is_commute ("Pendeln"), clear sub_type
	// - strength_training/hiit + amrap → tag "AMRAP"
	// - strength_training/hiit + emom  → tag "EMOM"
	// - sail_race / ultra sub_type     → system tag race ("Wettkampf")
	if data.SubType == "commuting" && data.SportType == "cycling" {
		// Set is_commute=true and queue the live is_commute tag name for merge.
		// Under the skip-flag transaction the trigger's Direction-B (is_commute
		// -> tag append) is suspended, while Direction-A updates is_commute from
		// tags when tags change. Resolving the live name via system_code and
		// merging it keeps is_commute in sync before resync runs at commit.
		fields["is_commute"] = true
		fields["sub_type"] = ""
		data.SubType = "" // prevent downstream use
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_commute",
			defaultName: "Pendeln",
			color:       "#6B7280",
			textColor:   "#FFFFFF",
			description: "Automatisch bei Pendel-Aktivitäten (Sync mit is_commute)",
			assignedBy:  "system",
		})
	}
	if (data.SportType == "strength_training" || data.SportType == "hiit") && data.SubType == "amrap" {
		addCustomAutoTag("AMRAP")
	}
	if (data.SportType == "strength_training" || data.SportType == "hiit") && data.SubType == "emom" {
		addCustomAutoTag("EMOM")
	}

	// Race sub-sports (FIT SubSport) → system tag race ("Wettkampf")
	raceSubSports := map[string]bool{
		"sail_race": true,
		"ultra":     true,
	}
	if raceSubSports[data.SubType] {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:   "race",
			defaultName:  "Wettkampf",
			color:        "#DC2626",
			textColor:    "#FFFFFF",
			description:  "Automatisch bei Wettkampf-Aktivitäten",
			assignedBy:   "enrichment",
			checkRemoval: true,
		})
	}

	// E-Bike tag is cycling-specific. Other electric sports keep the generic
	// is_electric flag without receiving this system tag.
	if shouldSyncEBikeSystemTag(data) {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_electric",
			defaultName: "E-Bike",
			color:       "#16A34A",
			textColor:   "#FFFFFF",
			description: "Automatisch bei elektrischen Radfahrten",
			assignedBy:  "auto",
		})
	}

	// Indoor tag: if is_indoor is true, ensure Indoor system tag is in tags array
	// and link in activity_tags junction table.
	if data.IsIndoor {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_indoor",
			defaultName: "Indoor",
			color:       "#3B82F6",
			textColor:   "#FFFFFF",
			description: "Automatisch bei Indoor-Aktivitäten (Sync mit is_indoor)",
			assignedBy:  "auto",
		})
	}

	// Virtual: enforce exclude_from_heatmap.
	// Tag sync ("virtuell" <-> is_virtual) runs via DB trigger, not enrichment,
	// so activities without GPS also receive the tag.
	if data.IsVirtual {
		fields["exclude_from_heatmap"] = true
	}

	// Manual activity tag: if is_manual_entry is true, ensure manual_entry ("manuell") tag
	if data.IsManualEntry {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:   "manual_entry",
			defaultName:  "manuell",
			color:        "#6B7280",
			textColor:    "#FFFFFF",
			description:  "Manuell erstellte Aktivität",
			assignedBy:   "enrichment",
			checkRemoval: true,
		})
	}

	return customAutoTags, systemTagPlan
}

func shouldSyncEBikeSystemTag(data *model.ActivityData) bool {
	return data != nil && data.SportType == "cycling" && data.IsElectric
}

// stage1SystemTagIntent represents one system tag that Stage 1 wants to resolve
// via system_code and link to the activity inside the atomic modifier-tag block.
// The plan is collected up front (purely in memory) so the block can run inside
// the helper transaction without per-tag pool queries.
type stage1SystemTagIntent struct {
	systemCode   string
	defaultName  string
	color        string
	textColor    string
	description  string
	assignedBy   string
	checkRemoval bool
}

type stage1ResolvedTag struct {
	tagID        string
	liveName     string
	assignedBy   string
	checkRemoval bool
	label        string
}

// stage1ModifierTagFault is the signature of the fault-injection hook that
// runStage1ModifierTagBlock invokes for tests after queuing all of its
// writes. Returning a non-nil error forces the helper transaction to roll
// back, letting tests assert observable consistency under partial failure.
type stage1ModifierTagFault func(ctx context.Context, tx pgx.Tx, activityID string) error

// stage1ModifierTagFaultHook holds the active fault hook (or nil). It uses
// atomic.Pointer so concurrent tests can install/clear it without racing
// against the production read in runStage1ModifierTagBlock. Production
// builds never store a non-nil pointer here.
var stage1ModifierTagFaultHook atomic.Pointer[stage1ModifierTagFault]

// runStage1ModifierTagBlock writes the modifier columns, the system tag
// upserts, the junction rows, and the auto-tag merge into activities.tags
// in one helper transaction. WithSystemModifierTagSyncSuspendedForUser acquires
// LockUserTagAutomationLifecycleTx first, locks the activity row
// (ORDER BY id FOR NO KEY UPDATE), sets skadia.skip_system_modifier_tag_sync,
// invokes fn, and runs skadia_resync_system_modifier_tags($1) once at commit.
// Inside fn, all resolved tag rows together with all 4 modifier system tags are
// locked in one deterministic PK-ordered query (ORDER BY id FOR NO KEY UPDATE)
// so lock order stays strictly lifecycle -> activities -> tags (complete set).
//
// Any failure inside the block rolls back every write: a partial state
// where modifier flags are set but the system tag is missing (or vice
// versa) is no longer reachable.
func runStage1ModifierTagBlock(
	ctx context.Context,
	db *database.DB,
	activityID, userID string,
	fields map[string]any,
	customAutoTags []string,
	systemTagPlan []stage1SystemTagIntent,
) error {
	return db.WithSystemModifierTagSyncSuspendedForUser(ctx, "stage1_enrichment", userID, []string{activityID}, func(ctx context.Context, tx pgx.Tx) error {
		// 1. Resolve/ensure all planned system tags via system_code (with
		// skadia_ensure_system_tag fallback so existing custom tags are never hijacked).
		resolved := make([]stage1ResolvedTag, 0, len(systemTagPlan)+len(customAutoTags))
		resolvedIDs := make([]string, 0, len(systemTagPlan)+len(customAutoTags))
		seenTagIDs := make(map[string]struct{}, len(systemTagPlan)+len(customAutoTags))

		for _, intent := range systemTagPlan {
			tagID, liveName, err := database.EnsureSystemTagTx(
				ctx, tx, userID, intent.systemCode, intent.defaultName,
				intent.color, intent.textColor, "system", intent.description,
			)
			if err != nil {
				return fmt.Errorf("stage1: ensure tag %q: %w", intent.systemCode, err)
			}
			resolved = append(resolved, stage1ResolvedTag{
				tagID:        tagID,
				liveName:     liveName,
				assignedBy:   intent.assignedBy,
				checkRemoval: intent.checkRemoval,
				label:        intent.systemCode,
			})
			if _, ok := seenTagIDs[tagID]; !ok {
				seenTagIDs[tagID] = struct{}{}
				resolvedIDs = append(resolvedIDs, tagID)
			}
		}

		for _, tagName := range customAutoTags {
			if _, err := tx.Exec(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
				VALUES ($1, $2, '#6B7280', '#FFFFFF', 'custom', false, false)
				ON CONFLICT (user_id, name) DO NOTHING
			`, userID, tagName); err != nil {
				return fmt.Errorf("stage1: ensure custom tag %q: %w", tagName, err)
			}
			var tagID string
			if err := tx.QueryRow(ctx, `
				SELECT id::text FROM tags WHERE user_id = $1 AND name = $2 AND NOT is_system
			`, userID, tagName).Scan(&tagID); err != nil {
				return fmt.Errorf("stage1: lookup custom tag %q: %w", tagName, err)
			}
			resolved = append(resolved, stage1ResolvedTag{
				tagID:        tagID,
				liveName:     tagName,
				assignedBy:   "enrichment",
				checkRemoval: true,
				label:        tagName,
			})
			if _, ok := seenTagIDs[tagID]; !ok {
				seenTagIDs[tagID] = struct{}{}
				resolvedIDs = append(resolvedIDs, tagID)
			}
		}

		// 2. Lock the complete required tag set (all resolved tags UNION all 4
		// modifier system tags since resync runs at commit) in one deterministic
		// PK-ordered query AFTER the activity lock, and reload live names.
		liveNames := make(map[string]string, len(resolvedIDs)+4)
		rows, err := tx.Query(ctx, `
			SELECT id::text, name
			FROM tags
			WHERE user_id = $1
			  AND (
			      id = ANY($2::uuid[])
			      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
			  )
			ORDER BY id
			FOR NO KEY UPDATE
		`, userID, resolvedIDs)
		if err != nil {
			return fmt.Errorf("stage1: lock resolved tags: %w", err)
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return fmt.Errorf("stage1: scan locked tag: %w", err)
			}
			liveNames[id] = name
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("stage1: iterate locked tags: %w", err)
		}

		tagsToMerge := make([]string, 0, len(resolved))
		appendTagName := func(name string) {
			if name == "" || slices.Contains(tagsToMerge, name) {
				return
			}
			tagsToMerge = append(tagsToMerge, name)
		}

		// 3. Link each resolved tag after checking activity_tag_removals
		// (for non-modifier system and custom tags) so removed tags are neither linked nor
		// merged into activities.tags.
		for _, item := range resolved {
			if item.checkRemoval {
				var removed bool
				if err := tx.QueryRow(ctx,
					`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
					activityID, item.tagID,
				).Scan(&removed); err != nil {
					return fmt.Errorf("stage1: check removal %q: %w", item.label, err)
				}
				if removed {
					continue
				}
			}
			if err := db.LinkActivityTagTx(ctx, tx, activityID, item.tagID, item.assignedBy); err != nil {
				return fmt.Errorf("stage1: link tag %q: %w", item.label, err)
			}
			name := liveNames[item.tagID]
			if name == "" {
				name = item.liveName
			}
			appendTagName(name)
		}

		// 4. Write enrichment fields (is_commute, sub_type, exclude_from_heatmap,
		// timezone, …) inside the same tx so they roll back on any later error.
		if len(fields) > 0 {
			if err := db.UpdateEnrichmentFieldsTx(ctx, tx, activityID, fields); err != nil {
				return fmt.Errorf("stage1: update enrichment fields: %w", err)
			}
		}

		// 5. Merge resolved tag names atomically. The Direction-A leg of the
		// trigger (tags array → modifier flag) still runs even with the skip
		// flag set, so writing the live modifier tag names here keeps the
		// modifier flags in sync; resync at commit handles the modifier
		// junction denormalization once for the activity.
		if len(tagsToMerge) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE activities
				SET tags = (
					SELECT ARRAY(SELECT DISTINCT unnest(COALESCE(tags, '{}') || $2::text[]))
				)
				WHERE id = $1
			`, activityID, tagsToMerge); err != nil {
				return fmt.Errorf("stage1: merge auto-tags: %w", err)
			}
		}

		// 6. Test fault-injection seam. Production builds leave the pointer
		// nil; tests Store a hook to assert rollback behaviour without having
		// to corrupt the SQL surface. atomic.Pointer keeps this race-free
		// when other tests in the same package run in parallel.
		if hookPtr := stage1ModifierTagFaultHook.Load(); hookPtr != nil {
			if err := (*hookPtr)(ctx, tx, activityID); err != nil {
				return err
			}
		}
		return nil
	})
}

// fetchAndInsertWeather fetches weather data for an activity and inserts readings + tags.
