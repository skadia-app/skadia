package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Preserve the warning order in the response and keep a missing title
// distinct from an absent source.
func (h *Handler) applyFusionSelections(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) ([]fusionWarning, error) {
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
		} else {
			ok, err := optionalFusionStep(ctx, tx, "fusion_merge_title_copy_nonfatal", func(sp pgx.Tx) error {
				_, err := sp.Exec(ctx,
					`UPDATE activities SET title = $2, has_edits = true WHERE id = $1`,
					p.merged.ID, *src.Title)
				return err
			}, "title_source", *p.titleSource)
			if err != nil {
				return nil, fmt.Errorf("copy title: %w", err)
			}
			if !ok {
				warnings = append(warnings, fusionWarning{Code: "title_not_copied", Message: "title copy failed — merged activity retains metadata-source title"})
			}
		}
	}

	gearWarnings, err := applyFusionGear(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, gearWarnings...)

	tagWarnings, err := applyFusionTags(ctx, tx, p)
	if err != nil {
		return nil, fmt.Errorf("copy tags: %w", err)
	}
	return append(warnings, tagWarnings...), nil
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
//   - If gear cannot be copied, the merge continues with a warning.
func applyFusionGear(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) ([]fusionWarning, error) {
	gearID, warnings, err := applyFusionPrimaryGear(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	inherited := database.GearInheritance{ActivityID: p.merged.ID, PrimaryGearID: gearID, SourceIDs: p.allSourceIDs, Source: "fusion"}
	if p.gearSource != nil {
		inherited.GearSourceID = *p.gearSource
	}
	var outcome model.GearOutcome
	ok, err := optionalFusionStep(ctx, tx, "fusion_merge_secondary_gear_copy_nonfatal", func(sp pgx.Tx) error {
		var err error
		outcome, err = database.InheritGearTx(ctx, sp, inherited)
		return err
	}, "merged_id", p.merged.ID)
	if err != nil {
		return nil, fmt.Errorf("copy secondary gear: %w", err)
	}
	var warning *fusionWarning
	switch {
	case !ok:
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
func applyFusionPrimaryGear(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) (string, []fusionWarning, error) {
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
	var assigned bool
	ok, err := optionalFusionStep(ctx, tx, "fusion_merge_gear_copy_nonfatal", func(sp pgx.Tx) error {
		var err error
		assigned, err = database.SetPrimaryGearForActivityTx(ctx, sp, p.merged.ID, gearID, "fusion")
		return err
	}, "merged_id", p.merged.ID, "src", chosenID)
	if err != nil {
		return "", nil, fmt.Errorf("copy gear: %w", err)
	}
	if !ok {
		return gearID, []fusionWarning{*fusionGearNotCopied()}, nil
	}
	if !assigned {
		return gearID, []fusionWarning{*fusionGearUnavailable(map[string]any{"gear_id": gearID})}, nil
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

// The activity row already holds the metadata source's tag names. Its links
// must still be copied even when no override was requested. The names and
// links of a source are copied together or not at all.
func applyFusionTags(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) ([]fusionWarning, error) {
	var warnings []fusionWarning
	if p.tagsMerge {
		failed := 0
		for _, sourceID := range p.allSourceIDs {
			ok, err := optionalFusionStep(ctx, tx, "fusion_merge_tags_union_nonfatal", func(sp pgx.Tx) error {
				return addFusionSourceTags(ctx, sp, p.merged.ID, sourceID, p.groupMode)
			}, "merged_id", p.merged.ID, "source", sourceID)
			if err != nil {
				return nil, err
			}
			if !ok {
				failed++
			}
		}
		if failed == 0 {
			return nil, nil
		}
		warnings = append(warnings, fusionWarning{
			Code: "tags_incomplete", Params: map[string]any{"sources": failed},
			Message: fmt.Sprintf("tags merge failed for %d source(s) — tags may be incomplete", failed),
		})
	} else {
		sourceID, replaceNames := p.metadataSourceID, false
		message := "tags could not be copied — please add them manually after merge"
		if p.tagsSource != nil {
			sourceID, replaceNames = *p.tagsSource, true
			message = "tags could not be copied from the selected source"
		} else if sourceID == "" {
			return nil, nil
		}
		ok, err := optionalFusionStep(ctx, tx, "fusion_merge_tags_copy_nonfatal", func(sp pgx.Tx) error {
			return copyFusionSourceTags(ctx, sp, p.merged.ID, sourceID, replaceNames, p.groupMode)
		}, "merged_id", p.merged.ID, "source", sourceID)
		if err != nil {
			return nil, err
		}
		if ok {
			return nil, nil
		}
		warnings = append(warnings, fusionWarning{Code: "tags_incomplete", Message: message})
	}

	// The row was created with the names of the metadata source. After a
	// failed copy they may lack their links, so keep only the linked names.
	if err := syncFusionTagNames(ctx, tx, p.merged.ID); err != nil {
		return nil, fmt.Errorf("reconcile tag names: %w", err)
	}
	return warnings, nil
}

func copyFusionSourceTags(ctx context.Context, tx pgx.Tx, mergedID, sourceID string, replaceNames, groupMode bool) error {
	if groupMode && replaceNames {
		// At this point only the system tags of the new result are linked.
		// Rebuild the names from those links and the selected source.
		return addFusionSourceTags(ctx, tx, mergedID, sourceID, true)
	}
	if replaceNames {
		if _, err := tx.Exec(ctx,
			`UPDATE activities t SET tags = s.tags, has_edits = true
			 FROM activities s WHERE t.id = $1 AND s.id = $2`,
			mergedID, sourceID,
		); err != nil {
			return fmt.Errorf("copy tag names: %w", err)
		}
	}
	_, err := linkFusionSourceTags(ctx, tx, mergedID, sourceID, groupMode)
	return err
}

// addFusionSourceTags adds the tags of one source to those already linked. A
// source without linked tags leaves the names as they are.
func addFusionSourceTags(ctx context.Context, tx pgx.Tx, mergedID, sourceID string, groupMode bool) error {
	hasTags, err := linkFusionSourceTags(ctx, tx, mergedID, sourceID, groupMode)
	if err != nil || !hasTags && !groupMode {
		return err
	}
	return syncFusionTagNames(ctx, tx, mergedID)
}

// Group sport flags already have their system tags. Copying these links
// again can change the flags when the tag names are synchronized.
func linkFusionSourceTags(ctx context.Context, tx pgx.Tx, mergedID, sourceID string, groupMode bool) (hasTags bool, err error) {
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		 SELECT $1, tag_id, 'merge' FROM activity_tags atg WHERE activity_id = $2
		   AND (NOT $3 OR NOT EXISTS (SELECT FROM tags t WHERE t.id=atg.tag_id AND t.is_system
		       AND t.system_code IN ('is_virtual','is_indoor','is_electric')))
		 ORDER BY tag_id
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		mergedID, sourceID, groupMode,
	); err != nil {
		return false, fmt.Errorf("link tags: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1)`, sourceID,
	).Scan(&hasTags); err != nil {
		return false, fmt.Errorf("check source tags: %w", err)
	}
	return hasTags, nil
}

// syncFusionTagNames rebuilds the names on the activity row from its links.
func syncFusionTagNames(ctx context.Context, tx pgx.Tx, mergedID string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE activities a
		SET tags = COALESCE(
			ARRAY(
				SELECT DISTINCT t.name
				FROM activity_tags at_join
				JOIN tags t ON t.id = at_join.tag_id
				WHERE at_join.activity_id = a.id
			), '{}'::TEXT[]
		)
		WHERE a.id = $1`, mergedID,
	); err != nil {
		return fmt.Errorf("sync tag names: %w", err)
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
