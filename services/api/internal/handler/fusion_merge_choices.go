package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Preserve the warning order in the response and keep a missing title
// distinct from an absent source.
func (h *Handler) applyFusionSelections(ctx context.Context, tx database.Querier, p fusionFinalizeParams) ([]fusionWarning, error) {
	var warnings []fusionWarning
	if p.titleSource != nil {
		src, ok := p.activities[*p.titleSource]
		if !ok {
			return nil, fmt.Errorf("title-source %s not found in activities map", *p.titleSource)
		}
		if src.Title == nil {
			slog.Warn("fusion-merge: title-source has no title, merged activity retains metadata-source title",
				"title_source", *p.titleSource)
			warnings = append(warnings, fusionWarning{Code: "title_missing", Message: "title-source has no title — merged activity retains its default title"})
		} else if _, err := tx.Exec(ctx,
			`UPDATE activities SET title = $2, has_edits = true WHERE id = $1`,
			p.merged.ID, *src.Title,
		); err != nil {
			slog.Warn("fusion-merge: title-source copy failed",
				"action", "fusion_merge_title_copy_nonfatal",
				"title_source", *p.titleSource, "error", err)
			warnings = append(warnings, fusionWarning{Code: "title_not_copied", Message: "title copy failed — merged activity retains metadata-source title"})
		}
	}

	gearWarnings, err := h.applyFusionGear(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, gearWarnings...)

	return append(warnings, applyFusionTags(ctx, tx, p)...), nil
}

// applyFusionGear copies the primary gear assignment from the chosen gear
// source to the merged activity, and what the sources have next to it. Unlike
// title and cached tag names, gear lives in activity_gear_assignments and is not
// seeded by createMergedActivity. Source assignments are read inside tx so gear
// edits committed before the gear read are observed rather than stale
// pre-transaction assignments.
//
// Default behavior:
//   - If gear_source is omitted, the metadata source's primary gear is copied.
//   - If gear_source points to a source without primary gear, the merged
//     activity retains the metadata source's primary gear (if any) and emits a
//     warning when that fallback applies.
//   - If gear is only proposed for gear_source, it is proposed for the merged
//     activity as well, and no other gear takes its place.
//   - If neither has primary gear, the merged activity has none.
//   - Open proposals of the sources move to the merged activity.
//   - Shoes, helmets and other gear in a secondary role come from all sources.
func (h *Handler) applyFusionGear(ctx context.Context, tx database.Querier, p fusionFinalizeParams) ([]fusionWarning, error) {
	gearID, warnings, err := h.applyFusionPrimaryGear(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	inherited := database.GearInheritance{ActivityID: p.merged.ID, PrimaryGearID: gearID, SourceIDs: p.allSourceIDs, Source: "fusion"}
	if p.gearSource != nil {
		inherited.GearSourceID = *p.gearSource
	}
	outcome, err := database.InheritGearTx(ctx, tx, inherited)
	var warning *fusionWarning
	switch {
	case err != nil:
		slog.Warn("fusion-merge: secondary gear copy failed",
			"action", "fusion_merge_secondary_gear_copy_nonfatal",
			"merged_id", p.merged.ID, "error", err)
		warning = fusionGearNotCopied()
	case outcome.Proposed || outcome.Inactive || outcome.Missing:
		warning = fusionGearUnavailable(nil)
	}
	if warning != nil && !slices.ContainsFunc(warnings, func(w fusionWarning) bool { return w.Code == warning.Code }) {
		warnings = append(warnings, *warning)
	}
	return warnings, nil
}

// applyFusionPrimaryGear returns the primary gear of the merged activity, also
// if it could not be assigned.
func (h *Handler) applyFusionPrimaryGear(ctx context.Context, tx database.Querier, p fusionFinalizeParams) (string, []fusionWarning, error) {
	var chosenID, gearID string
	fallbackFromEmpty := false

	if p.gearSource != nil {
		if src, ok := p.activities[*p.gearSource]; !ok || src == nil {
			return "", nil, fmt.Errorf("gear-source %s not found in activities map", *p.gearSource)
		}
		var err error
		gearID, err = lookupPrimaryGearTx(ctx, tx, *p.gearSource)
		if err != nil {
			return "", nil, fmt.Errorf("lookup primary gear for source %s: %w", *p.gearSource, err)
		}
		if gearID != "" {
			chosenID = *p.gearSource
		} else if waits, err := database.PrimaryGearProposedTx(ctx, tx, *p.gearSource, p.allSourceIDs); err != nil {
			return "", nil, fmt.Errorf("gear source %s: %w", *p.gearSource, err)
		} else if waits {
			return "", nil, nil
		} else if *p.gearSource != p.metadataSourceID {
			fallbackFromEmpty = true
		}
	}

	if gearID == "" && p.metadataSourceID != "" && (p.gearSource == nil || *p.gearSource != p.metadataSourceID) {
		var err error
		gearID, err = lookupPrimaryGearTx(ctx, tx, p.metadataSourceID)
		if err != nil {
			return "", nil, fmt.Errorf("lookup primary gear for metadata source %s: %w", p.metadataSourceID, err)
		}
		if gearID != "" {
			chosenID = p.metadataSourceID
		}
	}

	if gearID == "" {
		return gearID, nil, nil
	}
	if w := h.copyGearIfPresent(ctx, tx, p.merged.ID, chosenID, &gearID); w != nil {
		return gearID, []fusionWarning{*w}, nil
	}
	if fallbackFromEmpty {
		slog.Info("fusion-merge: gearSource has no gear_id set, merged activity retains metadata-source gear",
			"gear_source", *p.gearSource)
		return gearID, []fusionWarning{{Code: "gear_missing", Message: "gear-source has no gear — merged activity retains its default gear"}}, nil
	}
	return gearID, nil, nil
}

func lookupPrimaryGearTx(ctx context.Context, tx database.Querier, activityID string) (string, error) {
	var gearID string
	err := tx.QueryRow(ctx, `
		SELECT gear_id::text
		FROM activity_gear_assignments
		WHERE activity_id = $1::uuid AND role_key = 'primary'
		LIMIT 1`, activityID,
	).Scan(&gearID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return gearID, nil
}

// The activity row already holds the metadata source's tag names. Its
// junction rows must still be copied even when no override was requested.
func applyFusionTags(ctx context.Context, tx database.Querier, p fusionFinalizeParams) []fusionWarning {
	if p.tagsMerge {
		warnings := unionFusionTags(ctx, tx, p)
		recountFusionTags(ctx, tx, p.merged.ID, "fusion-merge: recompute tags.activity_count after tagsMerge failed")
		return warnings
	}

	sourceID := p.metadataSourceID
	if p.tagsSource != nil {
		sourceID = *p.tagsSource
		if _, err := tx.Exec(ctx,
			`UPDATE activities t SET tags = s.tags, has_edits = true
			 FROM activities s WHERE t.id = $1 AND s.id = $2`,
			p.merged.ID, sourceID,
		); err != nil {
			slog.Warn("fusion-merge: set tags TEXT[] from source failed",
				"action", "fusion_merge_tags_text_array_nonfatal",
				"source", sourceID, "error", err)
			return []fusionWarning{{Code: "tags_incomplete", Message: "tags could not be copied from the selected source"}}
		}
	} else if sourceID == "" {
		return nil
	}

	_, err := tx.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		 SELECT $1, tag_id, 'merge' FROM activity_tags WHERE activity_id = $2
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		p.merged.ID, sourceID,
	)
	if p.tagsSource == nil {
		if err != nil {
			slog.Warn("fusion-merge: copy default tags junction failed",
				"action", "fusion_merge_tags_junction_nonfatal",
				"merged_id", p.merged.ID, "error", err)
			return nil
		}
		recountFusionTags(ctx, tx, p.merged.ID, "fusion-merge: recompute default tags.activity_count failed")
		return nil
	}

	var warnings []fusionWarning
	if err != nil {
		slog.Warn("fusion-merge: copy activity_tags junction from source failed",
			"action", "fusion_merge_tags_junction_nonfatal",
			"source", sourceID, "error", err)
		warnings = append(warnings, fusionWarning{Code: "tags_outdated", Message: "tags junction copy failed — tag filters may not include this activity"})
	}
	recountFusionTags(ctx, tx, p.merged.ID, "fusion-merge: recompute tags.activity_count failed")
	return warnings
}

func recountFusionTags(ctx context.Context, tx database.Querier, mergedID, logMessage string) {
	if _, err := tx.Exec(ctx,
		`UPDATE tags SET activity_count = (
		    SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = tags.id
		 ) WHERE id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $1)`,
		mergedID,
	); err != nil {
		slog.Warn(logMessage, "action", "fusion_merge_tag_count_recompute_nonfatal",
			"merged_id", mergedID, "error", err)
	}
}

// Report a warning once per distinct issue, plus one count of failed sources.
func unionFusionTags(ctx context.Context, tx database.Querier, p fusionFinalizeParams) []fusionWarning {
	var warnings []fusionWarning
	seenTagWarns := make(map[string]bool)
	tagFailCount := 0
	for _, srcID := range p.allSourceIDs {
		tagWarns, err := fusionMergeActivityTags(ctx, tx, p.merged.ID, srcID)
		if err != nil {
			slog.Warn("fusion-merge: merge tags failed",
				"action", "fusion_merge_tags_union_nonfatal",
				"source", srcID, "error", err)
			tagFailCount++
		}
		for _, w := range tagWarns {
			if !seenTagWarns[w.Message] {
				seenTagWarns[w.Message] = true
				warnings = append(warnings, w)
			}
		}
	}
	if tagFailCount > 0 {
		warnings = append(warnings, fusionWarning{
			Code: "tags_incomplete", Params: map[string]any{"sources": tagFailCount},
			Message: fmt.Sprintf("tags merge failed for %d source(s) — tags may be incomplete", tagFailCount),
		})
	}
	return warnings
}

// fusionMergeActivityTags copies all tag associations from sourceID to targetID
// using the provided Querier (pool or transaction).
// Returns (warnings, nil) on partial failure (inner-loop INSERT or TEXT[] sync errors).
// Returns (nil, err) only on fatal query errors (SELECT or row-scan).
func fusionMergeActivityTags(ctx context.Context, q database.Querier, targetID, sourceID string) ([]fusionWarning, error) {
	// Get all tag IDs from source.
	rows, err := q.Query(ctx,
		`SELECT tag_id FROM activity_tags WHERE activity_id = $1`, sourceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tagIDs []string
	for rows.Next() {
		var tagID string
		if err := rows.Scan(&tagID); err != nil {
			return nil, err
		}
		tagIDs = append(tagIDs, tagID)
	}
	rows.Close()

	if len(tagIDs) == 0 {
		return nil, nil
	}

	var warnings []fusionWarning

	// Link each tag to target (ON CONFLICT DO NOTHING to skip existing links).
	for _, tagID := range tagIDs {
		if _, err := q.Exec(ctx,
			`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'merge')
			 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			targetID, tagID,
		); err != nil {
			slog.Warn("fusion-merge: link tag failed", "tag_id", tagID, "error", err)
			warnings = append(warnings, fusionWarning{
				Code: "tags_incomplete", Params: map[string]any{"tag_id": tagID},
				Message: fmt.Sprintf("tag %s could not be linked — may be missing from merged activity", tagID),
			})
		}
		// Update denormalized activity_count.
		q.Exec(ctx, //nolint:errcheck
			`UPDATE tags
			 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
			 WHERE id = $1`,
			tagID,
		)
	}

	// Sync the denormalized tags TEXT[] cache on the target.
	if _, err := q.Exec(ctx, `
		UPDATE activities a
		SET tags = COALESCE(
			ARRAY(
				SELECT DISTINCT t.name
				FROM activity_tags at_join
				JOIN tags t ON t.id = at_join.tag_id
				WHERE at_join.activity_id = a.id
			), '{}'::TEXT[]
		)
		WHERE a.id = $1`, targetID,
	); err != nil {
		slog.Warn("fusion-merge: sync tags TEXT[] cache failed", "target_id", targetID, "error", err)
		warnings = append(warnings, fusionWarning{Code: "tags_outdated", Message: "tags text-array cache could not be synced — tag display may be stale"})
	}
	return warnings, nil
}

// copyGearIfPresent copies the primary gear from a source activity to the
// merged activity by upserting the merged activity's primary aga row inside a
// savepoint. createMergedActivity already sets has_edits = true.
// Non-fatal: gear is user-visible but can be reassigned manually after merge,
// and the savepoint keeps the enclosing merge transaction usable on SQL error.
// Returns a warning if the merged activity did not get the gear, else nil.
func (h *Handler) copyGearIfPresent(ctx context.Context, tx database.Querier, mergedID, srcID string, gearID *string) *fusionWarning {
	if gearID == nil || *gearID == "" {
		return nil
	}
	warning := fusionGearNotCopied()
	if _, err := tx.Exec(ctx, "SAVEPOINT fusion_gear_copy"); err != nil {
		slog.Warn("fusion-merge: SAVEPOINT fusion_gear_copy failed",
			"action", "fusion_merge_gear_copy_savepoint_failed",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return warning
	}
	assigned, err := database.SetPrimaryGearForActivityTx(ctx, tx, mergedID, *gearID, "fusion")
	if err != nil {
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT fusion_gear_copy"); rbErr != nil {
			slog.Warn("fusion-merge: ROLLBACK TO SAVEPOINT fusion_gear_copy failed",
				"action", "fusion_merge_gear_copy_rollback_failed",
				"merged_id", mergedID,
				"src", srcID,
				"error", rbErr)
		}
		if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT fusion_gear_copy"); relErr != nil {
			slog.Warn("fusion-merge: RELEASE SAVEPOINT fusion_gear_copy failed",
				"action", "fusion_merge_gear_copy_release_failed",
				"merged_id", mergedID,
				"src", srcID,
				"error", relErr)
		}
		slog.Warn("fusion-merge: gear copy failed",
			"action", "fusion_merge_gear_copy_nonfatal",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return warning
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT fusion_gear_copy"); err != nil {
		slog.Warn("fusion-merge: RELEASE SAVEPOINT fusion_gear_copy failed",
			"action", "fusion_merge_gear_copy_release_failed",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
	}
	if !assigned {
		return fusionGearUnavailable(map[string]any{"gear_id": *gearID})
	}
	return nil
}

func fusionGearNotCopied() *fusionWarning {
	return &fusionWarning{Code: "gear_not_copied", Message: "gear could not be copied — please reassign it manually after merge"}
}

func fusionGearUnavailable(params map[string]any) *fusionWarning {
	return &fusionWarning{
		Code: "gear_unavailable", Params: params,
		Message: "Gear was unavailable or its status needs review at the merged activity start. Check its workshop history.",
	}
}
