package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Preserve the warning order in the response and keep a missing title
// distinct from an absent source.
func (h *Handler) applyFusionSelections(ctx context.Context, tx database.Querier, p fusionFinalizeParams) ([]string, error) {
	var warnings []string
	if p.titleSource != nil {
		src, ok := p.activities[*p.titleSource]
		if !ok {
			return nil, fmt.Errorf("title-source %s not found in activities map", *p.titleSource)
		}
		if src.Title == nil {
			slog.Warn("fusion-merge: title-source has no title, merged activity retains metadata-source title",
				"title_source", *p.titleSource)
			warnings = append(warnings, "title-source has no title — merged activity retains its default title")
		} else if _, err := tx.Exec(ctx,
			`UPDATE activities SET title = $2, has_edits = true WHERE id = $1`,
			p.merged.ID, *src.Title,
		); err != nil {
			slog.Warn("fusion-merge: title-source copy failed",
				"action", "fusion_merge_title_copy_nonfatal",
				"title_source", *p.titleSource, "error", err)
			warnings = append(warnings, "title copy failed — merged activity retains metadata-source title")
		}
	}

	if p.gearSource != nil {
		if src, ok := p.activities[*p.gearSource]; ok {
			if src.GearID == nil {
				slog.Info("fusion-merge: gearSource has no gear_id set, merged activity retains metadata-source gear",
					"gear_source", *p.gearSource)
			} else if w := h.copyGearIfPresent(ctx, tx, p.merged.ID, src.ID, src.GearID); w != "" {
				warnings = append(warnings, w)
			}
		}
	}

	return append(warnings, applyFusionTags(ctx, tx, p)...), nil
}

// The activity row already holds the metadata source's tag names. Its
// junction rows must still be copied even when no override was requested.
func applyFusionTags(ctx context.Context, tx database.Querier, p fusionFinalizeParams) []string {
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
			return []string{"tags could not be copied from the selected source"}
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

	var warnings []string
	if err != nil {
		slog.Warn("fusion-merge: copy activity_tags junction from source failed",
			"action", "fusion_merge_tags_junction_nonfatal",
			"source", sourceID, "error", err)
		warnings = append(warnings, "tags junction copy failed — tag filters may not include this activity")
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
func unionFusionTags(ctx context.Context, tx database.Querier, p fusionFinalizeParams) []string {
	var warnings []string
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
			if !seenTagWarns[w] {
				seenTagWarns[w] = true
				warnings = append(warnings, w)
			}
		}
	}
	if tagFailCount > 0 {
		warnings = append(warnings, fmt.Sprintf("tags merge failed for %d source(s) — tags may be incomplete", tagFailCount))
	}
	return warnings
}

// fusionMergeActivityTags copies all tag associations from sourceID to targetID
// using the provided Querier (pool or transaction).
// Returns (warnings, nil) on partial failure (inner-loop INSERT or TEXT[] sync errors).
// Returns (nil, err) only on fatal query errors (SELECT or row-scan).
func fusionMergeActivityTags(ctx context.Context, q database.Querier, targetID, sourceID string) ([]string, error) {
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

	var warnings []string

	// Link each tag to target (ON CONFLICT DO NOTHING to skip existing links).
	for _, tagID := range tagIDs {
		if _, err := q.Exec(ctx,
			`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'merge')
			 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			targetID, tagID,
		); err != nil {
			slog.Warn("fusion-merge: link tag failed", "tag_id", tagID, "error", err)
			warnings = append(warnings, fmt.Sprintf("tag %s could not be linked — may be missing from merged activity", tagID))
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
		warnings = append(warnings, "tags text-array cache could not be synced — tag display may be stale")
	}
	return warnings, nil
}

// copyGearIfPresent copies the gear from a source activity to the merged activity
// by upserting the merged activity's primary aga row. Also flips has_edits=true.
// Non-fatal: gear is user-visible but can be reassigned manually after merge.
// The guard on gearID prevents an unnecessary write when the source has no gear set.
// Returns a non-empty warning string if the copy failed; returns "" on success.
func (h *Handler) copyGearIfPresent(ctx context.Context, tx database.Querier, mergedID, srcID string, gearID *string) string {
	if gearID == nil || *gearID == "" {
		return ""
	}
	if err := database.SetPrimaryGearForActivityTx(ctx, tx, mergedID, *gearID, "fusion"); err != nil {
		slog.Warn("fusion-merge: gear copy failed",
			"action", "fusion_merge_gear_copy_nonfatal",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return "gear could not be copied — please reassign it manually after merge"
	}
	if _, err := tx.Exec(ctx,
		`UPDATE activities SET has_edits = true WHERE id = $1`,
		mergedID,
	); err != nil {
		slog.Warn("fusion-merge: has_edits flip after gear copy failed",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return "gear could not be copied — please reassign it manually after merge"
	}
	return ""
}
